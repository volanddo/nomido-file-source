package middleware

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/opencloud-eu/opencloud/pkg/log"
	"github.com/opencloud-eu/opencloud/pkg/nomidohome"
	"github.com/opencloud-eu/opencloud/pkg/oidc"
	"github.com/opencloud-eu/opencloud/services/proxy/pkg/config"
	"github.com/stretchr/testify/require"
)

func generateTestRSAKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	return priv
}

func serveTestJWKS(t *testing.T, kid string, pub *rsa.PublicKey) *httptest.Server {
	t.Helper()
	nEnc := base64.RawURLEncoding.EncodeToString(pub.N.Bytes())
	eEnc := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes())
	payload, err := json.Marshal(map[string]any{
		"keys": []map[string]any{
			{
				"kty": "RSA",
				"kid": kid,
				"use": "sig",
				"alg": "RS256",
				"n":   nEnc,
				"e":   eEnc,
			},
		},
	})
	require.NoError(t, err)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/.well-known/jwks.json", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(payload)
	}))
}

func signTestHubJWT(t *testing.T, priv *rsa.PrivateKey, kid string, claims jwt.MapClaims) string {
	t.Helper()
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	tok.Header["kid"] = kid
	signed, err := tok.SignedString(priv)
	require.NoError(t, err)
	return signed
}

func TestNomidocloudHubVerifierVerifyAndMint(t *testing.T) {
	priv := generateTestRSAKey(t)
	jwksSrv := serveTestJWKS(t, "hub-key-1", &priv.PublicKey)
	defer jwksSrv.Close()

	cfg := config.NomidocloudHub{
		Enabled:              true,
		HubURL:               jwksSrv.URL,
		Home:                 nomidohome.HomeConfig{HomeID: "home-alpha"},
		AuthMode:             "hub_and_local",
		SessionSigningSecret: "test-session-secret-32-bytes-min",
	}
	verifier, err := NewNomidocloudHubVerifier(cfg, log.NewLogger(), WithHubHTTPClient(jwksSrv.Client()))
	require.NoError(t, err)

	now := time.Now().UTC()
	validClaims := func() jwt.MapClaims {
		return jwt.MapClaims{
			"iss":               HubJWTIssuer,
			"sub":               "hub-user-42",
			"aud":               []string{"file:home-alpha"},
			"product":           "file",
			"email":             "alice@example.com",
			"name":              "Alice",
			"role":              "owner",
			"jti":               "jti-123",
			"ent_pro":           true,
			"ent_trial_ends_at": now.Add(24 * time.Hour).Format(time.RFC3339),
			"exp":               now.Add(5 * time.Minute).Unix(),
		}
	}

	t.Run("valid RS256 token verifies, maps owner to super_admin, and mints HS256 session", func(t *testing.T) {
		raw := signTestHubJWT(t, priv, "hub-key-1", validClaims())
		claims, err := verifier.VerifyHubToken(context.Background(), raw)
		require.NoError(t, err)
		require.Equal(t, "hub-user-42", claims.Sub)
		require.Equal(t, "super_admin", claims.Role)
		require.True(t, claims.EntPro)

		sessionTok, ttl, err := verifier.MintSessionToken(claims, now)
		require.NoError(t, err)
		require.Equal(t, 3600, ttl)

		verifiedSession, err := verifier.VerifySessionToken(sessionTok)
		require.NoError(t, err)
		require.Equal(t, "hub-user-42", verifiedSession.Sub)
		require.Equal(t, "super_admin", verifiedSession.Role)
	})

	t.Run("role mapping admin->admin and viewer->member", func(t *testing.T) {
		cAdmin := validClaims()
		cAdmin["role"] = "admin"
		resAdmin, err := verifier.VerifyHubToken(context.Background(), signTestHubJWT(t, priv, "hub-key-1", cAdmin))
		require.NoError(t, err)
		require.Equal(t, "admin", resAdmin.Role)

		cMember := validClaims()
		cMember["role"] = "viewer"
		resMember, err := verifier.VerifyHubToken(context.Background(), signTestHubJWT(t, priv, "hub-key-1", cMember))
		require.NoError(t, err)
		require.Equal(t, "member", resMember.Role)
	})

	t.Run("rejects alg=none and HS256 tokens", func(t *testing.T) {
		noneTok := jwt.NewWithClaims(jwt.SigningMethodNone, validClaims())
		noneStr, err := noneTok.SignedString(jwt.UnsafeAllowNoneSignatureType)
		require.NoError(t, err)
		_, err = verifier.VerifyHubToken(context.Background(), noneStr)
		require.ErrorIs(t, err, ErrInvalidToken)

		hsTok := jwt.NewWithClaims(jwt.SigningMethodHS256, validClaims())
		hsStr, err := hsTok.SignedString([]byte("any-hmac-secret"))
		require.NoError(t, err)
		_, err = verifier.VerifyHubToken(context.Background(), hsStr)
		require.ErrorIs(t, err, ErrInvalidToken)
	})

	t.Run("rejects wrong issuer, wrong audience, wrong product, and expired token", func(t *testing.T) {
		badIss := validClaims()
		badIss["iss"] = "evil-issuer"
		_, err := verifier.VerifyHubToken(context.Background(), signTestHubJWT(t, priv, "hub-key-1", badIss))
		require.ErrorIs(t, err, ErrInvalidIssuer)

		badAud := validClaims()
		badAud["aud"] = []string{"file:other-home"}
		_, err = verifier.VerifyHubToken(context.Background(), signTestHubJWT(t, priv, "hub-key-1", badAud))
		require.ErrorIs(t, err, ErrAudienceMismatch)

		badProd := validClaims()
		badProd["product"] = "photo"
		_, err = verifier.VerifyHubToken(context.Background(), signTestHubJWT(t, priv, "hub-key-1", badProd))
		require.ErrorIs(t, err, ErrInvalidProduct)

		expired := validClaims()
		expired["exp"] = now.Add(-1 * time.Minute).Unix()
		_, err = verifier.VerifyHubToken(context.Background(), signTestHubJWT(t, priv, "hub-key-1", expired))
		require.ErrorIs(t, err, ErrInvalidToken)
	})
	t.Run("rejects token when home_id is empty", func(t *testing.T) {
		noHomeVerifier, err := NewNomidocloudHubVerifier(config.NomidocloudHub{
			Enabled:              true,
			HubURL:               jwksSrv.URL,
			AuthMode:             "hub_and_local",
			SessionSigningSecret: "test-session-secret-32-bytes-min",
		}, log.NewLogger(), WithHubHTTPClient(jwksSrv.Client()))
		require.NoError(t, err)
		emptyAudClaims := validClaims()
		emptyAudClaims["aud"] = []string{"file:"}
		_, err = noHomeVerifier.VerifyHubToken(context.Background(), signTestHubJWT(t, priv, "hub-key-1", emptyAudClaims))
		require.ErrorIs(t, err, ErrAudienceMismatch)
	})
}

func TestNomidocloudHubAuthenticator(t *testing.T) {
	cfg := config.NomidocloudHub{
		Enabled:              true,
		HubURL:               "https://hub.example.com",
		Home:                 nomidohome.HomeConfig{HomeID: "home-1"},
		AuthMode:             "hub_and_local",
		SessionSigningSecret: "test-session-secret-32-bytes-min",
	}
	verifier, err := NewNomidocloudHubVerifier(cfg, log.NewLogger())
	require.NoError(t, err)

	store := NewNomidocloudEntitlementStore(cfg, log.NewLogger())
	sessionToken, _, err := verifier.MintSessionToken(&NomidocloudHubClaims{
		Sub:    "hub-u-99",
		Email:  "bob@example.com",
		Name:   "Bob",
		Role:   "member",
		EntPro: true,
	}, time.Now().UTC())
	require.NoError(t, err)

	nonHubToken, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"iss": "https://local-idp.example.com",
		"sub": "local-user",
		"exp": time.Now().Add(time.Hour).Unix(),
	}).SignedString([]byte("local-secret"))
	require.NoError(t, err)

	t.Run("hub_and_local accepts hub session token and delegates non-hub issuer", func(t *testing.T) {
		auth := &NomidocloudHubAuthenticator{
			Logger:           log.NewLogger(),
			Config:           cfg,
			Verifier:         verifier,
			EntitlementStore: store,
		}

		req := httptest.NewRequest(http.MethodGet, "/dav/files/bob", nil)
		req.Header.Set("Authorization", "Bearer "+sessionToken)
		res := auth.Authenticate(req)
		require.Equal(t, AuthenticationSucceeded, res.State)
		require.True(t, oidc.NewSessionFlagFromContext(res.Request.Context()))
		require.Equal(t, "hub-u-99", oidc.FromContext(res.Request.Context())[oidc.Sub])
		require.True(t, store.StatusFor("hub-u-99", time.Now()).WriteAllowed)

		nonHubReq := httptest.NewRequest(http.MethodGet, "/dav/files/local", nil)
		nonHubReq.Header.Set("Authorization", "Bearer "+nonHubToken)
		require.Equal(t, AuthenticationNotApplicable, auth.Authenticate(nonHubReq).State)
	})

	t.Run("hub_only rejects non-hub issuer and basic auth terminally", func(t *testing.T) {
		hubOnlyCfg := cfg
		hubOnlyCfg.AuthMode = "hub_only"
		auth := &NomidocloudHubAuthenticator{
			Logger:           log.NewLogger(),
			Config:           hubOnlyCfg,
			Verifier:         verifier,
			EntitlementStore: store,
		}

		nonHubReq := httptest.NewRequest(http.MethodGet, "/dav/files/local", nil)
		nonHubReq.Header.Set("Authorization", "Bearer "+nonHubToken)
		res := auth.Authenticate(nonHubReq)
		require.Equal(t, AuthenticationFailed, res.State)
		require.True(t, res.Terminal)

		basicReq := httptest.NewRequest(http.MethodGet, "/dav/files/local", nil)
		basicReq.Header.Set("Authorization", "Basic dXNlcjpwYXNz")
		basicRes := auth.Authenticate(basicReq)
		require.Equal(t, AuthenticationFailed, basicRes.State)
		require.True(t, basicRes.Terminal)
	})
}

func TestNomidocloudHubVerifierHomeAudience(t *testing.T) {
	priv := generateTestRSAKey(t)
	nEnc := base64.RawURLEncoding.EncodeToString(priv.PublicKey.N.Bytes())
	eEnc := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(priv.PublicKey.E)).Bytes())
	jwksPayload, err := json.Marshal(map[string]any{
		"keys": []map[string]any{
			{"kty": "RSA", "kid": "hub-home-k1", "use": "sig", "alg": "RS256", "n": nEnc, "e": eEnc},
		},
	})
	require.NoError(t, err)

	var available atomic.Bool
	jwksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/custom/hub/jwks.json", r.URL.Path)
		if !available.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(jwksPayload)
	}))
	defer jwksSrv.Close()

	cfg := config.NomidocloudHub{
		Enabled:              true,
		AuthMode:             "hub_and_local",
		SessionSigningSecret: "test-session-secret-32-bytes-min",
		Home: nomidohome.HomeConfig{
			HomeID:     "home-abc-123",
			HubJWKSURL: jwksSrv.URL + "/custom/hub/jwks.json",
		},
	}

	// Constructor must succeed even when HUB_JWKS_URL is unreachable at startup.
	verifier, err := NewNomidocloudHubVerifier(cfg, log.NewLogger(), WithHubHTTPClient(jwksSrv.Client()))
	require.NoError(t, err)

	now := time.Now().UTC()
	token := signTestHubJWT(t, priv, "hub-home-k1", jwt.MapClaims{
		"iss":     HubJWTIssuer,
		"sub":     "11111111-1111-4111-8111-111111111111",
		"aud":     []string{"file:home-abc-123"},
		"product": "file",
		"email":   "home@example.com",
		"name":    "Home Owner",
		"role":    "owner",
		"exp":     now.Add(5 * time.Minute).Unix(),
	})

	// While JWKS is unavailable, verification fails without poisoning future attempts.
	_, err = verifier.VerifyHubToken(context.Background(), token)
	require.ErrorIs(t, err, ErrInvalidToken)

	// Once HUB_JWKS_URL recovers, verification succeeds with derived file:<NOMIDO_HOME_ID> audience.
	available.Store(true)
	claims, err := verifier.VerifyHubToken(context.Background(), token)
	require.NoError(t, err)
	require.Equal(t, "11111111-1111-4111-8111-111111111111", claims.Sub)
	require.Equal(t, "super_admin", claims.Role)

	// Audience for a different home ID is rejected.
	wrongAudToken := signTestHubJWT(t, priv, "hub-home-k1", jwt.MapClaims{
		"iss":     HubJWTIssuer,
		"sub":     "11111111-1111-4111-8111-111111111111",
		"aud":     []string{"file:other-home"},
		"product": "file",
		"exp":     now.Add(5 * time.Minute).Unix(),
	})
	_, err = verifier.VerifyHubToken(context.Background(), wrongAudToken)
	require.ErrorIs(t, err, ErrAudienceMismatch)
}
