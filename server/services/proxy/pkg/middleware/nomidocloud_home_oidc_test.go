// SPDX-License-Identifier: Apache-2.0

package middleware

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gateway "github.com/cs3org/go-cs3apis/cs3/gateway/v1beta1"
	userv1beta1 "github.com/cs3org/go-cs3apis/cs3/identity/user/v1beta1"
	rpcpb "github.com/cs3org/go-cs3apis/cs3/rpc/v1beta1"
	"github.com/golang-jwt/jwt/v5"
	"github.com/opencloud-eu/opencloud/pkg/log"
	"github.com/opencloud-eu/opencloud/pkg/nomidohome"
	"github.com/opencloud-eu/opencloud/pkg/oidc"
	settingsmsg "github.com/opencloud-eu/opencloud/protogen/gen/opencloud/messages/settings/v0"
	settingssvc "github.com/opencloud-eu/opencloud/protogen/gen/opencloud/services/settings/v0"
	"github.com/opencloud-eu/opencloud/services/proxy/pkg/config"
	"github.com/opencloud-eu/opencloud/services/proxy/pkg/user/backend"
	"github.com/opencloud-eu/opencloud/services/proxy/pkg/user/backend/mocks"
	settingsdefaults "github.com/opencloud-eu/opencloud/services/settings/pkg/store/defaults"
	revactx "github.com/opencloud-eu/reva/v3/pkg/ctx"
	"github.com/opencloud-eu/reva/v3/pkg/rgrpc/todo/pool"
	"github.com/opencloud-eu/reva/v3/pkg/utils"
	cs3mocks "github.com/opencloud-eu/reva/v3/tests/cs3mocks/mocks"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go-micro.dev/v4/client"
	"go-micro.dev/v4/registry"
	"go-micro.dev/v4/selector"
	"google.golang.org/protobuf/types/known/emptypb"
)

type fakeRoleService struct {
	mu          sync.Mutex
	assignments map[string]string
	assignCalls []string
}

func (f *fakeRoleService) ListRoles(context.Context, *settingssvc.ListBundlesRequest, ...client.CallOption) (*settingssvc.ListBundlesResponse, error) {
	return &settingssvc.ListBundlesResponse{}, nil
}

func (f *fakeRoleService) ListRoleAssignments(_ context.Context, in *settingssvc.ListRoleAssignmentsRequest, _ ...client.CallOption) (*settingssvc.ListRoleAssignmentsResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var list []*settingsmsg.UserRoleAssignment
	if rid, ok := f.assignments[in.GetAccountUuid()]; ok {
		list = append(list, &settingsmsg.UserRoleAssignment{AccountUuid: in.GetAccountUuid(), RoleId: rid})
	}
	return &settingssvc.ListRoleAssignmentsResponse{Assignments: list}, nil
}

func (f *fakeRoleService) ListRoleAssignmentsFiltered(context.Context, *settingssvc.ListRoleAssignmentsFilteredRequest, ...client.CallOption) (*settingssvc.ListRoleAssignmentsResponse, error) {
	return &settingssvc.ListRoleAssignmentsResponse{}, nil
}

func (f *fakeRoleService) AssignRoleToUser(_ context.Context, in *settingssvc.AssignRoleToUserRequest, _ ...client.CallOption) (*settingssvc.AssignRoleToUserResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.assignments == nil {
		f.assignments = make(map[string]string)
	}
	f.assignments[in.GetAccountUuid()] = in.GetRoleId()
	f.assignCalls = append(f.assignCalls, in.GetAccountUuid()+":"+in.GetRoleId())
	return &settingssvc.AssignRoleToUserResponse{}, nil
}

func (f *fakeRoleService) RemoveRoleFromUser(context.Context, *settingssvc.RemoveRoleFromUserRequest, ...client.CallOption) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func encodeRSAJWK(kid string, pub *rsa.PublicKey) map[string]any {
	return map[string]any{
		"kty": "RSA",
		"kid": kid,
		"use": "sig",
		"alg": "RS256",
		"n":   base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
		"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
	}
}

func TestHomeOIDCAuthenticator(t *testing.T) {
	const homeID = "home-01"
	const userUUID = "11111111-1111-4111-8111-111111111111"

	priv1 := generateTestRSAKey(t)
	priv2 := generateTestRSAKey(t)

	var mu sync.Mutex
	activeKeys := []map[string]any{encodeRSAJWK("home-k1", &priv1.PublicKey)}
	var jwksFetches atomic.Int32

	jwksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		jwksFetches.Add(1)
		mu.Lock()
		keys := append([]map[string]any(nil), activeKeys...)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": keys})
	}))
	defer jwksSrv.Close()

	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return now }

	validClaims := func(sub, role string) jwt.MapClaims {
		return jwt.MapClaims{
			"iss":                "nomido-home:" + homeID,
			"sub":                sub,
			"aud":                []string{"file:" + homeID},
			"email":              "alice@home.local",
			"name":               "Alice Home",
			"preferred_username": "alice",
			"role":               role,
			"nbf":                now.Add(-time.Minute).Unix(),
			"exp":                now.Add(10 * time.Minute).Unix(),
		}
	}

	t.Run("skips when HomeID empty, missing Bearer, or Hub issuer", func(t *testing.T) {
		disabledAuth := NewHomeOIDCAuthenticator(WithHomeID(""))
		req := httptest.NewRequest(http.MethodGet, "/dav/files", nil)
		req.Header.Set("Authorization", "Bearer something")
		require.Equal(t, AuthenticationNotApplicable, disabledAuth.Authenticate(req).State)

		auth := NewHomeOIDCAuthenticator(WithHomeID(homeID), WithHomeJWKSURL(jwksSrv.URL))
		require.Equal(t, AuthenticationNotApplicable, auth.Authenticate(httptest.NewRequest(http.MethodGet, "/", nil)).State)

		basicReq := httptest.NewRequest(http.MethodGet, "/", nil)
		basicReq.Header.Set("Authorization", "Basic dXNlcjpwYXNz")
		require.Equal(t, AuthenticationNotApplicable, auth.Authenticate(basicReq).State)

		hubTok := signTestHubJWT(t, priv1, "hub-k1", jwt.MapClaims{"iss": HubJWTIssuer, "sub": userUUID, "exp": now.Add(time.Minute).Unix()})
		hubReq := httptest.NewRequest(http.MethodGet, "/", nil)
		hubReq.Header.Set("Authorization", "Bearer "+hubTok)
		require.Equal(t, AuthenticationNotApplicable, auth.Authenticate(hubReq).State)
	})

	t.Run("caches JWKS, enforces 60s unknown-kid cooldown, auto-provisions user and maps roles", func(t *testing.T) {
		ub := mocks.NewUserBackend(t)
		roleSvc := &fakeRoleService{}

		// First lookup misses, CreateUserFromClaims creates with sub, second lookup returns user + token.
		provisioned := &userv1beta1.User{
			Id:       &userv1beta1.UserId{OpaqueId: userUUID, Type: userv1beta1.UserType_USER_TYPE_PRIMARY},
			Username: "alice",
		}
		ub.On("GetUserByClaims", mock.Anything, "userid", userUUID).Return(nil, "", backend.ErrAccountNotFound).Once()
		ub.On("CreateUserFromClaims", mock.Anything, mock.MatchedBy(func(c map[string]any) bool {
			return c[oidc.Sub] == userUUID && c[oidc.Iss] == "nomido-home:"+homeID
		})).Return(provisioned, nil).Once()
		ub.On("GetUserByClaims", mock.Anything, "userid", userUUID).Return(provisioned, "cs3-tok-1", nil)

		auth := NewHomeOIDCAuthenticator(
			WithHomeID(homeID),
			WithHomeJWKSURL(jwksSrv.URL),
			WithHomeHTTPClient(jwksSrv.Client()),
			WithHomeUserBackend(ub),
			WithHomeRoleService(roleSvc),
			WithHomeNowFunc(nowFn),
			WithHomeLogger(log.NewLogger()),
		)

		// 1st request: fetches JWKS once, auto-provisions user, assigns Admin role for super_admin.
		tok1 := signTestHubJWT(t, priv1, "home-k1", validClaims(userUUID, "super_admin"))
		req1 := httptest.NewRequest(http.MethodGet, "/dav/files/alice", nil)
		req1.Header.Set("Authorization", "Bearer "+tok1)
		res1 := auth.Authenticate(req1)
		require.Equal(t, AuthenticationSucceeded, res1.State)
		require.Equal(t, int32(1), jwksFetches.Load())

		resolvedUser, ok := revactx.ContextGetUser(res1.Request.Context())
		require.True(t, ok)
		require.Equal(t, userUUID, resolvedUser.GetId().GetOpaqueId())
		cs3Tok, ok := revactx.ContextGetToken(res1.Request.Context())
		require.True(t, ok)
		require.Equal(t, "cs3-tok-1", cs3Tok)
		var roleIDs []string
		require.NoError(t, utils.ReadJSONFromOpaque(resolvedUser.Opaque, "roles", &roleIDs))
		require.Equal(t, []string{settingsdefaults.BundleUUIDRoleAdmin}, roleIDs)

		// 2nd request with same kid uses cached JWKS (no additional HTTP fetch).
		res2 := auth.Authenticate(req1)
		require.Equal(t, AuthenticationSucceeded, res2.State)
		require.Equal(t, int32(1), jwksFetches.Load())

		// Rotate key on JWKS server to home-k2, but request within 60s cooldown must NOT refetch.
		mu.Lock()
		activeKeys = []map[string]any{encodeRSAJWK("home-k2", &priv2.PublicKey)}
		mu.Unlock()
		tok2 := signTestHubJWT(t, priv2, "home-k2", validClaims(userUUID, "member"))
		req2 := httptest.NewRequest(http.MethodGet, "/dav/files/alice", nil)
		req2.Header.Set("Authorization", "Bearer "+tok2)
		resCooldown := auth.Authenticate(req2)
		require.Equal(t, AuthenticationFailed, resCooldown.State)
		require.Equal(t, int32(1), jwksFetches.Load())

		// Advance clock by 60s: cooldown expires, JWKS refetches, and member role maps to User.
		now = now.Add(60 * time.Second)
		res3 := auth.Authenticate(req2)
		require.Equal(t, AuthenticationSucceeded, res3.State)
		require.Equal(t, int32(2), jwksFetches.Load())
		resolvedUser3, ok := revactx.ContextGetUser(res3.Request.Context())
		require.True(t, ok)
		var roleIDs3 []string
		require.NoError(t, utils.ReadJSONFromOpaque(resolvedUser3.Opaque, "roles", &roleIDs3))
		require.Equal(t, []string{settingsdefaults.BundleUUIDRoleUser}, roleIDs3)
	})
}

func TestHomeOIDCSecurity(t *testing.T) {
	const homeID = "home-sec"
	const validUUID = "22222222-2222-4222-8222-222222222222"

	priv := generateTestRSAKey(t)
	jwksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{encodeRSAJWK("sec-k1", &priv.PublicKey)}})
	}))
	defer jwksSrv.Close()

	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	auth := NewHomeOIDCAuthenticator(
		WithHomeID(homeID),
		WithHomeJWKSURL(jwksSrv.URL),
		WithHomeHTTPClient(jwksSrv.Client()),
		WithHomeNowFunc(func() time.Time { return now }),
		WithHomeLogger(log.NewLogger()),
	)

	baseClaims := func() jwt.MapClaims {
		return jwt.MapClaims{
			"iss": "nomido-home:" + homeID,
			"sub": validUUID,
			"aud": []string{"file:" + homeID},
			"nbf": now.Add(-time.Minute).Unix(),
			"exp": now.Add(5 * time.Minute).Unix(),
		}
	}
	send := func(a Authenticator, tok string) AuthenticationResult {
		req := httptest.NewRequest(http.MethodGet, "/dav/files", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		return a.Authenticate(req)
	}

	t.Run("rejects non-RS256 and missing kid", func(t *testing.T) {
		noneTok, err := jwt.NewWithClaims(jwt.SigningMethodNone, baseClaims()).SignedString(jwt.UnsafeAllowNoneSignatureType)
		require.NoError(t, err)
		require.Equal(t, AuthenticationFailed, send(auth, noneTok).State)

		hsTok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, baseClaims()).SignedString([]byte("secret"))
		require.NoError(t, err)
		require.Equal(t, AuthenticationFailed, send(auth, hsTok).State)

		noKidTok, err := jwt.NewWithClaims(jwt.SigningMethodRS256, baseClaims()).SignedString(priv)
		require.NoError(t, err)
		require.Equal(t, AuthenticationFailed, send(auth, noKidTok).State)
	})

	t.Run("rejects expired, future nbf, mismatched iss/aud, and non-UUID sub", func(t *testing.T) {
		expired := baseClaims()
		expired["exp"] = now.Add(-time.Second).Unix()
		require.Equal(t, AuthenticationFailed, send(auth, signTestHubJWT(t, priv, "sec-k1", expired)).State)

		futureNBF := baseClaims()
		futureNBF["nbf"] = now.Add(2 * time.Minute).Unix()
		require.Equal(t, AuthenticationFailed, send(auth, signTestHubJWT(t, priv, "sec-k1", futureNBF)).State)

		badIss := baseClaims()
		badIss["iss"] = "nomido-home:other"
		require.Equal(t, AuthenticationFailed, send(auth, signTestHubJWT(t, priv, "sec-k1", badIss)).State)

		badAud := baseClaims()
		badAud["aud"] = []string{"file:other"}
		require.Equal(t, AuthenticationFailed, send(auth, signTestHubJWT(t, priv, "sec-k1", badAud)).State)

		badSub := baseClaims()
		badSub["sub"] = "not-a-uuid"
		require.Equal(t, AuthenticationFailed, send(auth, signTestHubJWT(t, priv, "sec-k1", badSub)).State)
	})

	t.Run("rejects HTTP redirect responses on JWKS fetch", func(t *testing.T) {
		redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, jwksSrv.URL, http.StatusFound)
		}))
		defer redirSrv.Close()

		redirAuth := NewHomeOIDCAuthenticator(
			WithHomeID(homeID),
			WithHomeJWKSURL(redirSrv.URL),
			WithHomeHTTPClient(redirSrv.Client()),
			WithHomeNowFunc(func() time.Time { return now }),
		)
		tok := signTestHubJWT(t, priv, "sec-k1", baseClaims())
		require.Equal(t, AuthenticationFailed, send(redirAuth, tok).State)
	})

	t.Run("non-matching issuer never triggers JWKS fetch or consumes cooldown, and cold-start failure retries immediately", func(t *testing.T) {
		var jwksCalls atomic.Int32
		var healthy atomic.Bool
		coldSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			jwksCalls.Add(1)
			if !healthy.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{encodeRSAJWK("sec-k1", &priv.PublicKey)}})
		}))
		defer coldSrv.Close()

		coldAuth := NewHomeOIDCAuthenticator(
			WithHomeID(homeID),
			WithHomeJWKSURL(coldSrv.URL),
			WithHomeHTTPClient(coldSrv.Client()),
			WithHomeNowFunc(func() time.Time { return now }),
		)

		// Non-Home issuer must fail without calling JWKS.
		badIss := baseClaims()
		badIss["iss"] = "https://untrusted.example.com"
		resBadIss := send(coldAuth, signTestHubJWT(t, priv, "unknown-kid", badIss))
		require.Equal(t, AuthenticationFailed, resBadIss.State)
		require.ErrorIs(t, resBadIss.Err, ErrInvalidIssuer)
		require.Equal(t, int32(0), jwksCalls.Load())

		// Cold-start 503 fails, then immediate retry (same timestamp, no 60s advance) succeeds once JWKS recovers.
		tok := signTestHubJWT(t, priv, "sec-k1", baseClaims())
		require.Equal(t, AuthenticationFailed, send(coldAuth, tok).State)
		require.Equal(t, int32(1), jwksCalls.Load())

		healthy.Store(true)
		require.Equal(t, AuthenticationSucceeded, send(coldAuth, tok).State)
		require.Equal(t, int32(2), jwksCalls.Load())
	})
}

type testGraphSelector struct {
	addr     string
	protocol string
}

func (s *testGraphSelector) Init(...selector.Option) error { return nil }
func (s *testGraphSelector) Options() selector.Options     { return selector.Options{} }
func (s *testGraphSelector) Select(string, ...selector.SelectOption) (selector.Next, error) {
	return func() (*registry.Node, error) {
		return &registry.Node{Address: s.addr, Metadata: map[string]string{"protocol": s.protocol}}, nil
	}, nil
}
func (s *testGraphSelector) Mark(string, *registry.Node, error) {}
func (s *testGraphSelector) Reset(string)                       {}
func (s *testGraphSelector) Close() error                       { return nil }
func (s *testGraphSelector) String() string                     { return "test-graph-selector" }

type fakeGatewayPool struct {
	client gateway.GatewayAPIClient
}

func (f *fakeGatewayPool) Next(...pool.Option) (gateway.GatewayAPIClient, error) {
	return f.client, nil
}

func TestCS3CreateUserWithExplicitID(t *testing.T) {
	const explicitUUID = "33333333-3333-4333-8333-333333333333"
	var capturedBody map[string]any

	graphSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodPost, r.Method)
		require.Equal(t, "/graph/v1.0/users", r.URL.Path)
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(body, &capturedBody))

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":                       capturedBody["id"],
			"displayName":              capturedBody["displayName"],
			"onPremisesSamAccountName": capturedBody["onPremisesSamAccountName"],
			"mail":                     capturedBody["mail"],
		})
	}))
	defer graphSrv.Close()

	u, err := url.Parse(graphSrv.URL)
	require.NoError(t, err)

	gwClient := cs3mocks.NewGatewayAPIClient(t)
	gwClient.On("Authenticate", mock.Anything, mock.MatchedBy(func(r *gateway.AuthenticateRequest) bool {
		return r.Type == "serviceaccounts"
	})).Return(&gateway.AuthenticateResponse{
		Status: &rpcpb.Status{Code: rpcpb.Code_CODE_OK},
		Token:  "svc-token",
	}, nil)

	gwPool := &fakeGatewayPool{client: gwClient}

	ub := backend.NewCS3UserBackend(
		backend.WithLogger(log.NewLogger()),
		backend.WithRevaGatewaySelector(gwPool),
		backend.WithSelector(&testGraphSelector{addr: u.Host, protocol: u.Scheme}),
		backend.WithOIDCissuer("nomido-home:home-1"),
		backend.WithServiceAccount(config.ServiceAccount{ServiceAccountID: "svc", ServiceAccountSecret: "sec"}),
		backend.WithAutoProvisionClaims(config.AutoProvisionClaims{
			Username: "preferred_username", Email: "email", DisplayName: "name",
		}),
		backend.WithPreserveSubjectID(true),
	)

	user, err := ub.CreateUserFromClaims(context.Background(), map[string]any{
		oidc.Sub:               explicitUUID,
		oidc.Iss:               "nomido-home:home-1",
		oidc.PreferredUsername: "carol",
		oidc.Name:              "Carol",
		oidc.Email:             "carol@home.local",
	})
	require.NoError(t, err)
	require.Equal(t, explicitUUID, capturedBody["id"])
	require.Equal(t, explicitUUID, user.GetId().GetOpaqueId())
}

func TestNomidocloudEntitlementHomeMode(t *testing.T) {
	okNext := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	t.Run("allows Home OIDC session writes when HUB_INTEGRATION_ENABLED=true and NOMIDO_HOME_ID is set", func(t *testing.T) {
		cfg := config.NomidocloudHub{
			Enabled: true,
			HubURL:  "https://hub.example.com",
			Home:    nomidohome.HomeConfig{HomeID: "home-01"},
		}
		store := NewNomidocloudEntitlementStore(cfg, log.NewLogger())
		mw := NomidocloudEntitlementMiddleware(cfg, store)(okNext)

		req := httptest.NewRequest(http.MethodPut, "/dav/files/alice/test.txt", nil)
		req = req.WithContext(oidc.NewContext(req.Context(), map[string]any{
			oidc.Sub:           "11111111-1111-4111-8111-111111111111",
			"nomido_home_mode": true,
		}))
		rec := httptest.NewRecorder()
		mw.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)
	})

	t.Run("bypasses Hub write-lock in offline Home mode without HubURL or HubJWKSURL", func(t *testing.T) {
		cfg := config.NomidocloudHub{
			Enabled: true,
			Home:    nomidohome.HomeConfig{HomeID: "home-01"},
		}
		store := NewNomidocloudEntitlementStore(cfg, log.NewLogger())

		mw := NomidocloudEntitlementMiddleware(cfg, store)(okNext)
		req := httptest.NewRequest(http.MethodPut, "/dav/files/alice/test.txt", nil)
		rec := httptest.NewRecorder()
		mw.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)
	})

	t.Run("preserves Hub write-lock 402 enforcement for Hub SSO sessions", func(t *testing.T) {
		cfg := config.NomidocloudHub{
			Enabled: true,
			HubURL:  "https://hub.example.com",
			Home:    nomidohome.HomeConfig{HomeID: "home-01"},
		}
		store := NewNomidocloudEntitlementStore(cfg, log.NewLogger())
		mw := NomidocloudEntitlementMiddleware(cfg, store)(okNext)

		req := httptest.NewRequest(http.MethodPut, "/dav/files/alice/test.txt", nil)
		req = req.WithContext(oidc.NewContext(req.Context(), map[string]any{oidc.Sub: "hub-user-1"}))
		rec := httptest.NewRecorder()
		mw.ServeHTTP(rec, req)
		require.Equal(t, http.StatusPaymentRequired, rec.Code)
		require.Contains(t, rec.Body.String(), "ENTITLEMENT_REQUIRED")
	})
}
