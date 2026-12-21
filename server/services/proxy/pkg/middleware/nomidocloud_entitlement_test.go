package middleware

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/opencloud-eu/opencloud/pkg/log"
	"github.com/opencloud-eu/opencloud/pkg/oidc"
	"github.com/opencloud-eu/opencloud/services/proxy/pkg/config"
	"github.com/stretchr/testify/require"
)

func TestNomidocloudEntitlementStoreStatus(t *testing.T) {
	now := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)

	t.Run("unknown user fails closed when enabled and open when disabled", func(t *testing.T) {
		enabledStore := NewNomidocloudEntitlementStore(config.NomidocloudHub{Enabled: true}, log.NewLogger())
		st := enabledStore.StatusFor("unknown-user", now)
		require.Equal(t, "locked", st.Status)
		require.False(t, st.EntPro)
		require.False(t, st.WriteAllowed)

		disabledStore := NewNomidocloudEntitlementStore(config.NomidocloudHub{Enabled: false}, log.NewLogger())
		stDisabled := disabledStore.StatusFor("unknown-user", now)
		require.Equal(t, "pro", stDisabled.Status)
		require.True(t, stDisabled.WriteAllowed)
	})

	t.Run("pro, active trial, and expired trial transitions", func(t *testing.T) {
		store := NewNomidocloudEntitlementStore(config.NomidocloudHub{Enabled: true}, log.NewLogger())

		futureTrial := now.Add(48 * time.Hour)
		pastTrial := now.Add(-1 * time.Hour)

		store.Upsert("user-pro", true, &pastTrial)
		stPro := store.StatusFor("user-pro", now)
		require.Equal(t, "pro", stPro.Status)
		require.True(t, stPro.EntPro)
		require.True(t, stPro.WriteAllowed)

		store.Upsert("user-trial", false, &futureTrial)
		stTrial := store.StatusFor("user-trial", now)
		require.Equal(t, "trial", stTrial.Status)
		require.False(t, stTrial.EntPro)
		require.True(t, stTrial.WriteAllowed)
		require.NotNil(t, stTrial.EntTrialEndsAt)

		store.Upsert("user-expired", false, &pastTrial)
		stExpired := store.StatusFor("user-expired", now)
		require.Equal(t, "locked", stExpired.Status)
		require.False(t, stExpired.WriteAllowed)
	})
}

func TestNomidocloudEntitlementMiddleware(t *testing.T) {
	cfg := config.NomidocloudHub{Enabled: true}
	store := NewNomidocloudEntitlementStore(cfg, log.NewLogger())
	store.Upsert("pro-user", true, nil)
	store.Upsert("locked-user", false, nil)

	nextOK := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	handler := NomidocloudEntitlementMiddleware(cfg, store)(nextOK)

	withUser := func(method, target, sub string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, nil)
		if sub != "" {
			req = req.WithContext(oidc.NewContext(req.Context(), map[string]any{oidc.Sub: sub}))
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	t.Run("locked user receives 402 ENTITLEMENT_REQUIRED on write methods", func(t *testing.T) {
		for _, tc := range []struct {
			method string
			path   string
		}{
			{http.MethodPut, "/dav/files/alice/doc.txt"},
			{"MKCOL", "/remote.php/dav/files/alice/folder"},
			{http.MethodPost, "/data/upload-1"},
			{http.MethodDelete, "/webdav/test.txt"},
			{http.MethodPatch, "/graph/v1.0/drives/123"},
			{http.MethodPost, "/ocs/v2.php/apps/files_sharing/api/v1/shares"},
			{http.MethodPut, "//dav/../dav/files/alice/bypass.txt"},
		} {
			rec := withUser(tc.method, tc.path, "locked-user")
			require.Equal(t, http.StatusPaymentRequired, rec.Code, "%s %s", tc.method, tc.path)
			var body map[string]string
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
			require.Equal(t, "ENTITLEMENT_REQUIRED", body["error"])
		}
	})

	t.Run("locked user allowed on read methods and exempt endpoints", func(t *testing.T) {
		for _, tc := range []struct {
			method string
			path   string
		}{
			{http.MethodGet, "/dav/files/alice/doc.txt"},
			{http.MethodHead, "/remote.php/dav/files/alice/doc.txt"},
			{"PROPFIND", "/dav/files/alice/"},
			{"REPORT", "/remote.php/webdav/"},
			{http.MethodOptions, "/dav/"},
			{http.MethodPost, "/api/auth/hub-sso"},
			{http.MethodGet, "/api/v1/entitlements/status"},
		} {
			rec := withUser(tc.method, tc.path, "locked-user")
			require.Equal(t, http.StatusOK, rec.Code, "%s %s", tc.method, tc.path)
		}
	})

	t.Run("pro user allowed on write methods", func(t *testing.T) {
		rec := withUser(http.MethodPut, "/dav/files/alice/doc.txt", "pro-user")
		require.Equal(t, http.StatusOK, rec.Code)
	})
}
