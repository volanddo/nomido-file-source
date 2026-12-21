// SPDX-License-Identifier: Apache-2.0

package staticroutes

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	gateway "github.com/cs3org/go-cs3apis/cs3/gateway/v1beta1"
	userv1beta1 "github.com/cs3org/go-cs3apis/cs3/identity/user/v1beta1"
	rpcpb "github.com/cs3org/go-cs3apis/cs3/rpc/v1beta1"
	rpcv1beta1 "github.com/cs3org/go-cs3apis/cs3/rpc/v1beta1"
	provider "github.com/cs3org/go-cs3apis/cs3/storage/provider/v1beta1"
	"github.com/opencloud-eu/opencloud/pkg/log"
	"github.com/opencloud-eu/opencloud/pkg/nomidohome"
	settingsmsg "github.com/opencloud-eu/opencloud/protogen/gen/opencloud/messages/settings/v0"
	settingssvc "github.com/opencloud-eu/opencloud/protogen/gen/opencloud/services/settings/v0"
	"github.com/opencloud-eu/opencloud/services/proxy/pkg/config"
	"github.com/opencloud-eu/opencloud/services/proxy/pkg/config/defaults"
	"github.com/opencloud-eu/opencloud/services/proxy/pkg/user/backend/mocks"
	settingsdefaults "github.com/opencloud-eu/opencloud/services/settings/pkg/store/defaults"
	"github.com/opencloud-eu/reva/v3/pkg/rgrpc/todo/pool"
	cs3mocks "github.com/opencloud-eu/reva/v3/tests/cs3mocks/mocks"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go-micro.dev/v4/client"
	"go-micro.dev/v4/registry"
	"go-micro.dev/v4/selector"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/emptypb"
)

type fakeHomeRoleService struct {
	mu          sync.Mutex
	assignments map[string]string
}

func (f *fakeHomeRoleService) ListRoles(context.Context, *settingssvc.ListBundlesRequest, ...client.CallOption) (*settingssvc.ListBundlesResponse, error) {
	return &settingssvc.ListBundlesResponse{}, nil
}

func (f *fakeHomeRoleService) ListRoleAssignments(_ context.Context, in *settingssvc.ListRoleAssignmentsRequest, _ ...client.CallOption) (*settingssvc.ListRoleAssignmentsResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var list []*settingsmsg.UserRoleAssignment
	if rid, ok := f.assignments[in.GetAccountUuid()]; ok {
		list = append(list, &settingsmsg.UserRoleAssignment{AccountUuid: in.GetAccountUuid(), RoleId: rid})
	}
	return &settingssvc.ListRoleAssignmentsResponse{Assignments: list}, nil
}

func (f *fakeHomeRoleService) ListRoleAssignmentsFiltered(context.Context, *settingssvc.ListRoleAssignmentsFilteredRequest, ...client.CallOption) (*settingssvc.ListRoleAssignmentsResponse, error) {
	return &settingssvc.ListRoleAssignmentsResponse{}, nil
}

func (f *fakeHomeRoleService) AssignRoleToUser(_ context.Context, in *settingssvc.AssignRoleToUserRequest, _ ...client.CallOption) (*settingssvc.AssignRoleToUserResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.assignments == nil {
		f.assignments = make(map[string]string)
	}
	f.assignments[in.GetAccountUuid()] = in.GetRoleId()
	return &settingssvc.AssignRoleToUserResponse{}, nil
}

func (f *fakeHomeRoleService) RemoveRoleFromUser(context.Context, *settingssvc.RemoveRoleFromUserRequest, ...client.CallOption) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

type fakeHomeGraphSelector struct {
	addr     string
	protocol string
}

func (s *fakeHomeGraphSelector) Init(...selector.Option) error { return nil }
func (s *fakeHomeGraphSelector) Options() selector.Options     { return selector.Options{} }
func (s *fakeHomeGraphSelector) Select(string, ...selector.SelectOption) (selector.Next, error) {
	return func() (*registry.Node, error) {
		return &registry.Node{Address: s.addr, Metadata: map[string]string{"protocol": s.protocol}}, nil
	}, nil
}
func (s *fakeHomeGraphSelector) Mark(string, *registry.Node, error) {}
func (s *fakeHomeGraphSelector) Reset(string)                       {}
func (s *fakeHomeGraphSelector) Close() error                       { return nil }
func (s *fakeHomeGraphSelector) String() string                     { return "fake-graph" }

type fakeStorageResolver struct {
	mu          sync.Mutex
	invalidated []string
}

func (r *fakeStorageResolver) Resolve(context.Context, string) (*nomidohome.UserStorage, error) {
	return nil, nil
}

func (r *fakeStorageResolver) Invalidate(userUUID string) {
	r.mu.Lock()
	r.invalidated = append(r.invalidated, userUUID)
	r.mu.Unlock()
}

type fakeHomeGatewayPool struct {
	client gateway.GatewayAPIClient
}

func (f *fakeHomeGatewayPool) Next(...pool.Option) (gateway.GatewayAPIClient, error) {
	return f.client, nil
}

func TestHandleHomeUserProvisioning(t *testing.T) {
	const userUUID = "44444444-4444-4444-8444-444444444444"
	const provToken = "super-secret-provisioning-token"

	var graphMu sync.Mutex
	users := map[string]map[string]any{}
	var patchCalls, deleteCalls int

	graphSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		graphMu.Lock()
		defer graphMu.Unlock()

		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/graph/v1.0/users/"):
			id := strings.TrimPrefix(r.URL.Path, "/graph/v1.0/users/")
			u, ok := users[id]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "itemNotFound"}})
				return
			}
			_ = json.NewEncoder(w).Encode(u)
		case r.Method == http.MethodPost && r.URL.Path == "/graph/v1.0/users":
			var body map[string]any
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			id, _ := body["id"].(string)
			users[id] = body
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(body)
		case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/graph/v1.0/users/"):
			patchCalls++
			id := strings.TrimPrefix(r.URL.Path, "/graph/v1.0/users/")
			u, ok := users[id]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "itemNotFound"}})
				return
			}
			var body map[string]any
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			for k, v := range body {
				u[k] = v
			}
			_ = json.NewEncoder(w).Encode(u)
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/graph/v1.0/users/"):
			deleteCalls++
			id := strings.TrimPrefix(r.URL.Path, "/graph/v1.0/users/")
			if _, ok := users[id]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			delete(users, id)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer graphSrv.Close()

	var notifyUUIDs []string
	notifySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body homeMovedRequest
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		notifyUUIDs = append(notifyUUIDs, body.UserUUID)
		w.WriteHeader(http.StatusOK)
	}))
	defer notifySrv.Close()

	var handlerMoved []string
	unreg := nomidohome.RegisterMoveHandler(func(_ context.Context, uid string) error {
		handlerMoved = append(handlerMoved, uid)
		return nil
	})
	defer unreg()

	gwClient := cs3mocks.NewGatewayAPIClient(t)
	gwClient.On("Authenticate", mock.Anything, mock.MatchedBy(func(r *gateway.AuthenticateRequest) bool {
		return r.Type == "serviceaccounts"
	})).Return(&gateway.AuthenticateResponse{
		Status: &rpcpb.Status{Code: rpcpb.Code_CODE_OK},
		Token:  "svc-token",
	}, nil)
	var createHomeCount int
	gwClient.On("CreateHome", mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
		createHomeCount++
	}).Return(&provider.CreateHomeResponse{
		Status: &rpcv1beta1.Status{Code: rpcv1beta1.Code_CODE_OK},
	}, nil)
	_ = ([]grpc.CallOption)(nil)

	gwPool := &fakeHomeGatewayPool{client: gwClient}

	ub := mocks.NewUserBackend(t)
	ub.On("GetUserByClaims", mock.Anything, "userid", userUUID).Return(&userv1beta1.User{
		Id: &userv1beta1.UserId{OpaqueId: userUUID},
	}, "user-cs3-tok", nil)

	graphURL, err := url.Parse(graphSrv.URL)
	require.NoError(t, err)

	roleSvc := &fakeHomeRoleService{}
	storageResolver := &fakeStorageResolver{}
	h := &StaticRouteHandler{
		Prefix: "/",
		Proxy:  http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }),
		Logger: log.NewLogger(),
		Config: config.Config{
			ServiceAccount: config.ServiceAccount{ServiceAccountID: "svc", ServiceAccountSecret: "sec"},
			NomidocloudHub: config.NomidocloudHub{
				Home: nomidohome.HomeConfig{
					HomeID:            "home-1",
					ProvisioningToken: provToken,
					StorageNotifyURL:  notifySrv.URL,
				},
			},
		},
		UserProvider:      ub,
		GatewaySelector:   gwPool,
		ServiceSelector:   &fakeHomeGraphSelector{addr: graphURL.Host, protocol: graphURL.Scheme},
		RoleService:       roleSvc,
		HomeStorageClient: storageResolver,
	}
	router := h.Handler()

	// 1. PUT provisions new super_admin user with explicit UUID, assigns Admin role, creates personal space, refreshes storage.
	putReq := httptest.NewRequest(http.MethodPut, "/internal/home/users/"+userUUID,
		strings.NewReader(`{"email":"alice@home.local","display_name":"Alice","username":"alice","role":"super_admin"}`))
	putReq.RemoteAddr = "172.18.0.5:4444"
	putReq.Header.Set("Authorization", "Bearer "+provToken)
	putRec := httptest.NewRecorder()
	router.ServeHTTP(putRec, putReq)
	require.Equal(t, http.StatusOK, putRec.Code)

	graphMu.Lock()
	require.Contains(t, users, userUUID)
	require.Equal(t, userUUID, users[userUUID]["id"])
	require.Equal(t, "Alice", users[userUUID]["displayName"])
	graphMu.Unlock()
	require.Equal(t, settingsdefaults.BundleUUIDRoleAdmin, roleSvc.assignments[userUUID])
	require.Equal(t, 1, createHomeCount)
	require.Equal(t, []string{userUUID}, handlerMoved)
	require.Equal(t, []string{userUUID}, notifyUUIDs)
	require.Equal(t, []string{userUUID}, storageResolver.invalidated)

	// 2. Second PUT updates existing user and demotes role to member -> User.
	putReq2 := httptest.NewRequest(http.MethodPut, "/internal/home/users/"+userUUID,
		strings.NewReader(`{"email":"alice2@home.local","display_name":"Alice Two","username":"alice","role":"member"}`))
	putReq2.RemoteAddr = "127.0.0.1:4444"
	putReq2.Header.Set("Authorization", "Bearer "+provToken)
	putRec2 := httptest.NewRecorder()
	router.ServeHTTP(putRec2, putReq2)
	require.Equal(t, http.StatusOK, putRec2.Code)
	require.Equal(t, 1, patchCalls)
	require.Equal(t, settingsdefaults.BundleUUIDRoleUser, roleSvc.assignments[userUUID])

	// 3. DELETE disables + deletes user cleanly, refreshes storage (NotifyHomeMoved + StorageNotifyURL), and repeated DELETE is idempotent.
	delReq := httptest.NewRequest(http.MethodDelete, "/internal/home/users/"+userUUID, nil)
	delReq.RemoteAddr = "10.0.0.10:5555"
	delReq.Header.Set("Authorization", "Bearer "+provToken)
	delRec := httptest.NewRecorder()
	router.ServeHTTP(delRec, delReq)
	require.Equal(t, http.StatusOK, delRec.Code)
	require.Equal(t, 1, deleteCalls)
	require.Equal(t, []string{userUUID, userUUID, userUUID}, handlerMoved)
	require.Equal(t, []string{userUUID, userUUID, userUUID}, notifyUUIDs)
	require.Equal(t, []string{userUUID, userUUID, userUUID}, storageResolver.invalidated)

	delReq2 := httptest.NewRequest(http.MethodDelete, "/internal/home/users/"+userUUID, nil)
	delReq2.RemoteAddr = "10.0.0.10:5555"
	delReq2.Header.Set("Authorization", "Bearer "+provToken)
	delRec2 := httptest.NewRecorder()
	router.ServeHTTP(delRec2, delReq2)
	require.Equal(t, http.StatusOK, delRec2.Code)
	require.Equal(t, []string{userUUID, userUUID, userUUID, userUUID}, handlerMoved)

	// 4. Rejects non-UUID user_uuid with 400.
	badUUIDReq := httptest.NewRequest(http.MethodPut, "/internal/home/users/not-a-uuid", strings.NewReader(`{}`))
	badUUIDReq.RemoteAddr = "127.0.0.1:5555"
	badUUIDReq.Header.Set("Authorization", "Bearer "+provToken)
	badUUIDRec := httptest.NewRecorder()
	router.ServeHTTP(badUUIDRec, badUUIDReq)
	require.Equal(t, http.StatusBadRequest, badUUIDRec.Code)
}

func TestHandleHomeMoved(t *testing.T) {
	const userUUID = "55555555-5555-4555-8555-555555555555"

	var notifiedBody string
	notifySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodPost, r.Method)
		b, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		notifiedBody = string(b)
		w.WriteHeader(http.StatusOK)
	}))
	defer notifySrv.Close()

	var movedUsers []string
	var failHandler bool
	unreg := nomidohome.RegisterMoveHandler(func(_ context.Context, uid string) error {
		if failHandler {
			return errors.New("move handler error")
		}
		movedUsers = append(movedUsers, uid)
		return nil
	})
	defer unreg()

	storageResolver := &fakeStorageResolver{}
	h := &StaticRouteHandler{
		Prefix: "/",
		Proxy:  http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }),
		Logger: log.NewLogger(),
		Config: config.Config{
			NomidocloudHub: config.NomidocloudHub{
				Home: nomidohome.HomeConfig{
					HomeID:           "home-1",
					StorageNotifyURL: notifySrv.URL,
				},
			},
		},
		HomeStorageClient: storageResolver,
	}
	router := h.Handler()

	t.Run("notifies move handlers and optional storage notify URL", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/internal/home-moved", strings.NewReader(`{"user_uuid":"`+userUUID+`"}`))
		req.RemoteAddr = "192.168.1.50:9999"
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Contains(t, rec.Body.String(), `"ok":true`)
		require.Equal(t, []string{userUUID}, movedUsers)
		require.Equal(t, []string{userUUID}, storageResolver.invalidated)
		require.JSONEq(t, `{"user_uuid":"`+userUUID+`"}`, notifiedBody)
	})

	t.Run("rejects invalid user_uuid and propagates move handler errors", func(t *testing.T) {
		badReq := httptest.NewRequest(http.MethodPost, "/internal/home-moved", strings.NewReader(`{"user_uuid":"bad"}`))
		badReq.RemoteAddr = "127.0.0.1:9999"
		badRec := httptest.NewRecorder()
		router.ServeHTTP(badRec, badReq)
		require.Equal(t, http.StatusBadRequest, badRec.Code)

		failHandler = true
		errReq := httptest.NewRequest(http.MethodPost, "/internal/home-moved", strings.NewReader(`{"user_uuid":"`+userUUID+`"}`))
		errReq.RemoteAddr = "127.0.0.1:9999"
		errRec := httptest.NewRecorder()
		router.ServeHTTP(errRec, errReq)
		require.Equal(t, http.StatusBadGateway, errRec.Code)
	})
}

func TestInternalRouteSecurityGuards(t *testing.T) {
	const userUUID = "66666666-6666-4666-8666-666666666666"
	const provToken = "guard-token"

	h := &StaticRouteHandler{
		Prefix: "/",
		Proxy:  http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }),
		Logger: log.NewLogger(),
		Config: config.Config{
			NomidocloudHub: config.NomidocloudHub{
				Home: nomidohome.HomeConfig{
					HomeID:            "home-1",
					ProvisioningToken: provToken,
				},
			},
		},
	}
	router := h.Handler()

	routes := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPut, "/internal/home/users/" + userUUID, `{}`},
		{http.MethodDelete, "/internal/home/users/" + userUUID, ""},
		{http.MethodPost, "/internal/home-moved", `{"user_uuid":"` + userUUID + `"}`},
	}

	for _, rt := range routes {
		t.Run(rt.method+" "+rt.path+" rejects tunnel, forwarded headers, and public peers", func(t *testing.T) {
			cases := []struct {
				name       string
				remoteAddr string
				headers    map[string]string
			}{
				{"webrtc tunnel header", "127.0.0.1:1234", map[string]string{"x-webrtc-tunnel": "true"}},
				{"Forwarded header", "127.0.0.1:1234", map[string]string{"Forwarded": "for=127.0.0.1"}},
				{"X-Forwarded-For header", "10.0.0.1:1234", map[string]string{"X-Forwarded-For": "10.0.0.1"}},
				{"public IPv4 peer", "198.51.100.20:1234", nil},
				{"public IPv4 peer 8.8.8.8", "8.8.8.8:443", nil},
			}
			for _, tc := range cases {
				req := httptest.NewRequest(rt.method, rt.path, strings.NewReader(rt.body))
				req.RemoteAddr = tc.remoteAddr
				req.Header.Set("Authorization", "Bearer "+provToken)
				for k, v := range tc.headers {
					req.Header.Set(k, v)
				}
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				require.Equal(t, http.StatusForbidden, rec.Code, tc.name)
			}
		})
	}

	t.Run("provisioning endpoints fail-closed 401 when token unset or mismatched", func(t *testing.T) {
		for _, method := range []string{http.MethodPut, http.MethodDelete} {
			// Missing Authorization
			reqNoAuth := httptest.NewRequest(method, "/internal/home/users/"+userUUID, strings.NewReader(`{}`))
			reqNoAuth.RemoteAddr = "127.0.0.1:1234"
			recNoAuth := httptest.NewRecorder()
			router.ServeHTTP(recNoAuth, reqNoAuth)
			require.Equal(t, http.StatusUnauthorized, recNoAuth.Code)

			// Wrong Bearer token
			reqBadAuth := httptest.NewRequest(method, "/internal/home/users/"+userUUID, strings.NewReader(`{}`))
			reqBadAuth.RemoteAddr = "127.0.0.1:1234"
			reqBadAuth.Header.Set("Authorization", "Bearer wrong-token")
			recBadAuth := httptest.NewRecorder()
			router.ServeHTTP(recBadAuth, reqBadAuth)
			require.Equal(t, http.StatusUnauthorized, recBadAuth.Code)
		}

		// Empty HOME_PROVISIONING_TOKEN must fail-closed with 401 even if empty Bearer sent.
		unsetHandler := &StaticRouteHandler{
			Prefix: "/",
			Proxy:  http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }),
			Logger: log.NewLogger(),
		}
		reqUnset := httptest.NewRequest(http.MethodPut, "/internal/home/users/"+userUUID, strings.NewReader(`{}`))
		reqUnset.RemoteAddr = "127.0.0.1:1234"
		reqUnset.Header.Set("Authorization", "Bearer ")
		recUnset := httptest.NewRecorder()
		unsetHandler.Handler().ServeHTTP(recUnset, reqUnset)
		require.Equal(t, http.StatusUnauthorized, recUnset.Code)
	})

	t.Run("default policies mark internal home routes unprotected", func(t *testing.T) {
		policies := defaults.DefaultPolicies()
		foundHomeUsers, foundHomeMoved := false, false
		for _, pol := range policies {
			for _, rt := range pol.Routes {
				if rt.Endpoint == "/internal/home/" && rt.Unprotected {
					foundHomeUsers = true
				}
				if rt.Endpoint == "/internal/home-moved" && rt.Unprotected {
					foundHomeMoved = true
				}
			}
		}
		require.True(t, foundHomeUsers)
		require.True(t, foundHomeMoved)
	})
}
