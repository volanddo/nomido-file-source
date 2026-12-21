// SPDX-License-Identifier: Apache-2.0

package middleware

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/opencloud-eu/opencloud/services/proxy/pkg/config"
	"github.com/stretchr/testify/require"
	yamlv3 "gopkg.in/yaml.v3"
)

func TestNomidocloudVersionGuard(t *testing.T) {
	okHandler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})

	t.Run("does not enforce when webBuildID is empty", func(t *testing.T) {
		h := NomidocloudVersionGuard("")(okHandler)
		req := httptest.NewRequest(http.MethodGet, "/graph/v1.0/me", nil)
		req.Header.Set(NomidoWebVersionHeader, "stale-build")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)
	})

	t.Run("allows matching or missing header on protected routes", func(t *testing.T) {
		h := NomidocloudVersionGuard("build-100")(okHandler)

		for _, headerVal := range []string{"", "build-100", " build-100 "} {
			req := httptest.NewRequest(http.MethodGet, "/graph/v1.0/me", nil)
			if headerVal != "" {
				req.Header.Set(NomidoWebVersionHeader, headerVal)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			require.Equal(t, http.StatusOK, rec.Code, "header=%q", headerVal)
		}
	})

	t.Run("returns 426 CLIENT_OUTDATED with no-store on mismatched API routes including traversal", func(t *testing.T) {
		h := NomidocloudVersionGuard("build-100")(okHandler)

		for _, target := range []string{
			"/graph/v1.0/me",
			"/dav/files/alice",
			"/ocs/v2.php/cloud/capabilities",
			"/api/v1/entitlements/status",
			"/internal/../api/v1/entitlements/status",
			"/assets/../graph/v1.0/me",
			"//graph/v1.0/me",
		} {
			req := httptest.NewRequest(http.MethodGet, target, nil)
			req.Header.Set(NomidoWebVersionHeader, "build-099")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			require.Equal(t, http.StatusUpgradeRequired, rec.Code, "target=%s", target)
			require.Equal(t, "no-store", rec.Header().Get("Cache-Control"), "target=%s", target)
			require.Equal(t, "application/json", rec.Header().Get("Content-Type"), "target=%s", target)

			var body map[string]string
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
			require.Equal(t, "CLIENT_OUTDATED", body["error"])
			require.NotEmpty(t, body["message"])
		}
	})

	t.Run("exempts health, version, hub-sso, internal, config, themes, and static assets", func(t *testing.T) {
		h := NomidocloudVersionGuard("build-100")(okHandler)

		for _, target := range []string{
			"/health",
			"/api/version",
			"/api/version/",
			"//api/version",
			"/api/auth/hub-sso",
			"/internal/home/users/123",
			"/internal/home-moved",
			"/config.json",
			"/themes/opencloud/theme.json",
			"/assets/main-abc123.js",
			"/index.html",
			"/oidc-callback.html",
			"/oidc-silent-redirect.html",
			"/.build-id",
		} {
			req := httptest.NewRequest(http.MethodGet, target, nil)
			req.Header.Set(NomidoWebVersionHeader, "build-001")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			require.Equal(t, http.StatusOK, rec.Code, "target=%s", target)
		}
	})
}

func TestCSPFrameAncestors(t *testing.T) {
	// Parse the default CSP YAML directly: LoadCSPConfig mutates the global gookit config singleton,
	// which would make the upstream TestLoadCSPConfig panic when it runs afterwards.
	cspCfg := &config.CSP{}
	require.NoError(t, yamlv3.Unmarshal([]byte(config.DefaultCSPConfig), cspCfg))

	require.Contains(t, cspCfg.Directives["frame-ancestors"], "'self'")
	require.Contains(t, cspCfg.Directives["frame-ancestors"], "https://nomidocloud.com")
	require.Contains(t, cspCfg.Directives["frame-ancestors"], "https://*.nomidocloud.com")
	require.Contains(t, cspCfg.Directives["connect-src"], "https://*.nomidocloud.com")
	require.Contains(t, cspCfg.Directives["connect-src"], "wss://*.nomidocloud.com")

	h := Security(cspCfg)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	require.Equal(t, http.StatusOK, rec.Code)

	cspHeader := rec.Header().Get("Content-Security-Policy")
	require.Contains(t, cspHeader, "frame-ancestors 'self' https://nomidocloud.com https://*.nomidocloud.com")
	require.Contains(t, cspHeader, "https://*.nomidocloud.com")
	require.Contains(t, cspHeader, "wss://*.nomidocloud.com")
	require.Equal(t, "SAMEORIGIN", rec.Header().Get("X-Frame-Options"))
}
