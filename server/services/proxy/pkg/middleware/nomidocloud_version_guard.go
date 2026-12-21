// SPDX-License-Identifier: Apache-2.0

package middleware

import (
	"net/http"
	"path"
	"strings"
)

const (
	// NomidoWebVersionHeader is the request header carrying the client's web build ID.
	NomidoWebVersionHeader = "X-Nomido-Web-Version"
	clientOutdatedBody     = `{"error":"CLIENT_OUTDATED","message":"Client web build is outdated. Reload to continue."}`
)

// NomidocloudVersionGuard rejects API requests from outdated web builds with HTTP 426 CLIENT_OUTDATED.
func NomidocloudVersionGuard(webBuildID string) func(http.Handler) http.Handler {
	expected := strings.TrimSpace(webBuildID)
	return func(next http.Handler) http.Handler {
		if expected == "" {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if isVersionGuardExemptPath(r.URL.Path) {
				next.ServeHTTP(w, r)
				return
			}
			clientVersion := strings.TrimSpace(r.Header.Get(NomidoWebVersionHeader))
			if clientVersion != "" && clientVersion != expected {
				w.Header().Set("Cache-Control", "no-store")
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUpgradeRequired)
				_, _ = w.Write([]byte(clientOutdatedBody))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func isVersionGuardExemptPath(rawPath string) bool {
	cleaned := path.Clean("/" + strings.TrimLeft(rawPath, "/"))
	switch cleaned {
	case "/", "/health", "/api/version", "/api/auth/hub-sso", "/config.json",
		"/index.html", "/oidc-callback.html", "/oidc-silent-redirect.html",
		"/.build-id", "/favicon.ico", "/manifest.json", "/robots.txt":
		return true
	}
	for _, prefix := range []string{"/internal/", "/themes/", "/assets/"} {
		if cleaned == strings.TrimSuffix(prefix, "/") || strings.HasPrefix(cleaned, prefix) {
			return true
		}
	}
	return false
}
