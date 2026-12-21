package staticroutes

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/opencloud-eu/opencloud/pkg/log"
	"github.com/opencloud-eu/opencloud/pkg/nomidohome"
	"github.com/opencloud-eu/opencloud/pkg/oidc"
	"github.com/opencloud-eu/opencloud/services/proxy/pkg/config"
	"github.com/opencloud-eu/opencloud/services/proxy/pkg/middleware"
	"github.com/stretchr/testify/require"
)

func newTestHubStaticHandler(t *testing.T, enabled bool) (*StaticRouteHandler, *rsa.PrivateKey) {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	cfg := config.Config{
		HTTP: config.HTTP{Root: "/"},
		NomidocloudHub: config.NomidocloudHub{
			Enabled:              enabled,
			HubURL:               "https://hub.example.com",
			Home:                 nomidohome.HomeConfig{HomeID: "home-01"},
			AuthMode:             "hub_and_local",
			SessionSigningSecret: "test-session-secret-32-bytes-min",
		},
	}

	verifier, err := middleware.NewNomidocloudHubVerifier(
		cfg.NomidocloudHub,
		log.NewLogger(),
		middleware.WithHubKeyfunc(func(token *jwt.Token) (any, error) {
			return &priv.PublicKey, nil
		}),
	)
	require.NoError(t, err)

	store := middleware.NewNomidocloudEntitlementStore(cfg.NomidocloudHub, log.NewLogger())
	return &StaticRouteHandler{
		Prefix:              "/",
		Proxy:               http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTeapot) }),
		Logger:              log.NewLogger(),
		Config:              cfg,
		HubVerifier:         verifier,
		HubEntitlementStore: store,
	}, priv
}

func signRouteTestHubJWT(t *testing.T, priv *rsa.PrivateKey, claims jwt.MapClaims) string {
	t.Helper()
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	signed, err := tok.SignedString(priv)
	require.NoError(t, err)
	return signed
}

func TestHandleHubSSO(t *testing.T) {
	now := time.Now().UTC()
	baseClaims := func() jwt.MapClaims {
		return jwt.MapClaims{
			"iss":     middleware.HubJWTIssuer,
			"sub":     "hub-user-1",
			"aud":     []string{"file:home-01"},
			"product": "file",
			"email":   "alice@example.com",
			"name":    "Alice",
			"role":    "owner",
			"ent_pro": true,
			"exp":     now.Add(5 * time.Minute).Unix(),
		}
	}

	t.Run("returns 200 with session JWT, user, and entitlement", func(t *testing.T) {
		h, priv := newTestHubStaticHandler(t, true)
		router := h.Handler()
		token := signRouteTestHubJWT(t, priv, baseClaims())

		req := httptest.NewRequest(http.MethodPost, "/api/auth/hub-sso", strings.NewReader(`{"token":"`+token+`"}`))
		req.RemoteAddr = "192.0.2.10:1234"
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		var resp hubSSOResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		require.NotEmpty(t, resp.AccessToken)
		require.Equal(t, "Bearer", resp.TokenType)
		require.Equal(t, 3600, resp.ExpiresIn)
		require.Equal(t, "hub-user-1", resp.User.ID)
		require.Equal(t, "super_admin", resp.User.Role)
		require.Equal(t, "pro", resp.Entitlement.Status)
		require.True(t, resp.Entitlement.WriteAllowed)
	})

	t.Run("returns 400 INVALID_REQUEST on missing body or empty token", func(t *testing.T) {
		h, _ := newTestHubStaticHandler(t, true)
		router := h.Handler()

		for _, body := range []string{"", "{}", `{"token":""}`, `{bad`} {
			req := httptest.NewRequest(http.MethodPost, "/api/auth/hub-sso", strings.NewReader(body))
			req.RemoteAddr = "192.0.2.11:1234"
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			require.Equal(t, http.StatusBadRequest, rec.Code)
			var errResp hubErrorResponse
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &errResp))
			require.Equal(t, "INVALID_REQUEST", errResp.Error)
		}
	})

	t.Run("returns 503 HUB_DISABLED when hub integration is disabled", func(t *testing.T) {
		h, _ := newTestHubStaticHandler(t, false)
		router := h.Handler()

		req := httptest.NewRequest(http.MethodPost, "/api/auth/hub-sso", strings.NewReader(`{"token":"abc"}`))
		req.RemoteAddr = "192.0.2.12:1234"
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusServiceUnavailable, rec.Code)
		var errResp hubErrorResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &errResp))
		require.Equal(t, "HUB_DISABLED", errResp.Error)
	})

	t.Run("returns 401 specific codes for issuer, audience, product, and invalid token", func(t *testing.T) {
		h, priv := newTestHubStaticHandler(t, true)
		router := h.Handler()

		cases := []struct {
			name     string
			mutate   func(jwt.MapClaims)
			wantCode string
		}{
			{"wrong iss", func(c jwt.MapClaims) { c["iss"] = "other" }, "INVALID_ISSUER"},
			{"wrong aud", func(c jwt.MapClaims) { c["aud"] = []string{"file:other"} }, "SSO_AUDIENCE_MISMATCH"},
			{"wrong product", func(c jwt.MapClaims) { c["product"] = "password" }, "INVALID_PRODUCT"},
			{"expired", func(c jwt.MapClaims) { c["exp"] = now.Add(-time.Minute).Unix() }, "INVALID_TOKEN"},
		}
		for i, tc := range cases {
			c := baseClaims()
			tc.mutate(c)
			tok := signRouteTestHubJWT(t, priv, c)
			req := httptest.NewRequest(http.MethodPost, "/api/auth/hub-sso", bytes.NewBufferString(`{"token":"`+tok+`"}`))
			req.RemoteAddr = "192.0.2." + string(rune('1'+i)) + ":1234"
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			require.Equal(t, http.StatusUnauthorized, rec.Code, tc.name)
			var errResp hubErrorResponse
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &errResp))
			require.Equal(t, tc.wantCode, errResp.Error, tc.name)
		}
	})

	t.Run("enforces 30 req/min per IP rate limit with 429 TOO_MANY_REQUESTS", func(t *testing.T) {
		h, _ := newTestHubStaticHandler(t, true)
		router := h.Handler()

		for i := 0; i < 30; i++ {
			req := httptest.NewRequest(http.MethodPost, "/api/auth/hub-sso", strings.NewReader(`{"token":"bad"}`))
			req.RemoteAddr = "198.51.100.77:5000"
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			require.NotEqual(t, http.StatusTooManyRequests, rec.Code)
		}

		req := httptest.NewRequest(http.MethodPost, "/api/auth/hub-sso", strings.NewReader(`{"token":"bad"}`))
		req.RemoteAddr = "198.51.100.77:5000"
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusTooManyRequests, rec.Code)
		var errResp hubErrorResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &errResp))
		require.Equal(t, "TOO_MANY_REQUESTS", errResp.Error)
	})
}

func TestHandleEntitlementStatus(t *testing.T) {
	h, _ := newTestHubStaticHandler(t, true)
	h.HubEntitlementStore.Upsert("hub-user-1", true, nil)
	router := h.Handler()

	t.Run("returns 401 when unauthenticated", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/entitlements/status", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusUnauthorized, rec.Code)
	})

	t.Run("returns 200 entitlement status when authenticated", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/entitlements/status", nil)
		req = req.WithContext(oidc.NewContext(req.Context(), map[string]any{oidc.Sub: "hub-user-1"}))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)
		var st middleware.NomidocloudEntitlementStatus
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &st))
		require.Equal(t, "pro", st.Status)
		require.True(t, st.WriteAllowed)
	})
}

func TestHandleHealth(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		h, _ := newTestHubStaticHandler(t, enabled)
		router := h.Handler()

		req := httptest.NewRequest(http.MethodGet, "/health", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)

		var resp healthResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		require.Equal(t, "ok", resp.Status)
		require.Equal(t, enabled, resp.Features.HubIntegration)
		require.False(t, resp.Features.WebRTCTunnel)
	}
}
