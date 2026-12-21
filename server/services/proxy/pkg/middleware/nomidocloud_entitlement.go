package middleware

import (
	"context"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/opencloud-eu/opencloud/pkg/log"
	"github.com/opencloud-eu/opencloud/pkg/oidc"
	"github.com/opencloud-eu/opencloud/services/proxy/pkg/config"
	revactx "github.com/opencloud-eu/reva/v3/pkg/ctx"
)

const entitlementRequiredBody = `{"error":"ENTITLEMENT_REQUIRED","message":"Active Nomidocloud Pro or trial required for uploads and writes"}`

var (
	entitlementReadMethods = map[string]bool{
		http.MethodGet: true, http.MethodHead: true, http.MethodOptions: true,
		"PROPFIND": true, "REPORT": true,
	}
	entitlementWriteMethods = map[string]bool{
		http.MethodPut: true, "MKCOL": true, http.MethodPost: true, http.MethodPatch: true,
		"MOVE": true, "COPY": true, "PROPPATCH": true, http.MethodDelete: true, "LOCK": true, "UNLOCK": true,
	}
	entitlementWritePrefixes = []string{
		"/dav", "/remote.php/dav", "/remote.php/webdav", "/webdav", "/data", "/graph/v1.0/drives", "/ocs",
	}
)

// NomidocloudEntitlementStatus represents the entitlement response payload.
type NomidocloudEntitlementStatus struct {
	Status         string  `json:"status"`
	EntPro         bool    `json:"ent_pro"`
	EntTrialEndsAt *string `json:"ent_trial_ends_at"`
	WriteAllowed   bool    `json:"write_allowed"`
}

type entitlementRecord struct {
	entPro         bool
	entTrialEndsAt *time.Time
	updatedAt      time.Time
}

// NomidocloudEntitlementStore maintains thread-safe per-user entitlement state populated from verified Hub tokens.
type NomidocloudEntitlementStore struct {
	mu      sync.RWMutex
	enabled bool
	records map[string]entitlementRecord
}

// NewNomidocloudEntitlementStore creates a new in-memory entitlement cache store.
func NewNomidocloudEntitlementStore(cfg config.NomidocloudHub, _ log.Logger) *NomidocloudEntitlementStore {
	return &NomidocloudEntitlementStore{
		enabled: cfg.Enabled,
		records: make(map[string]entitlementRecord),
	}
}

// UpdateConfig updates the Hub entitlement store configuration at runtime.
func (s *NomidocloudEntitlementStore) UpdateConfig(cfg config.NomidocloudHub) {
	s.mu.Lock()
	s.enabled = cfg.Enabled
	s.mu.Unlock()
}

// IsEnabled returns whether Hub entitlement enforcement is currently active.
func (s *NomidocloudEntitlementStore) IsEnabled() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.enabled
}

// Upsert stores or updates entitlement claims for a Hub user ID.
func (s *NomidocloudEntitlementStore) Upsert(hubUserID string, entPro bool, entTrialEndsAt *time.Time) {
	if hubUserID == "" {
		return
	}
	var trialCopy *time.Time
	if entTrialEndsAt != nil {
		t := entTrialEndsAt.UTC()
		trialCopy = &t
	}
	s.mu.Lock()
	s.records[hubUserID] = entitlementRecord{entPro: entPro, entTrialEndsAt: trialCopy, updatedAt: time.Now().UTC()}
	s.mu.Unlock()
}

// StatusFor evaluates the entitlement status for hubUserID at the given timestamp (fail-closed when enabled).
func (s *NomidocloudEntitlementStore) StatusFor(hubUserID string, now time.Time) NomidocloudEntitlementStatus {
	s.mu.RLock()
	enabled := s.enabled
	rec, ok := s.records[hubUserID]
	s.mu.RUnlock()

	if !ok {
		if !enabled {
			return NomidocloudEntitlementStatus{Status: "pro", EntPro: true, WriteAllowed: true}
		}
		return NomidocloudEntitlementStatus{Status: "locked", EntPro: false, WriteAllowed: false}
	}
	var trialStr *string
	if rec.entTrialEndsAt != nil {
		formatted := rec.entTrialEndsAt.UTC().Format(time.RFC3339)
		trialStr = &formatted
	}
	if rec.entPro {
		return NomidocloudEntitlementStatus{Status: "pro", EntPro: true, EntTrialEndsAt: trialStr, WriteAllowed: true}
	}
	if rec.entTrialEndsAt != nil && rec.entTrialEndsAt.After(now) {
		return NomidocloudEntitlementStatus{Status: "trial", EntPro: false, EntTrialEndsAt: trialStr, WriteAllowed: true}
	}
	return NomidocloudEntitlementStatus{Status: "locked", EntPro: false, EntTrialEndsAt: trialStr, WriteAllowed: false}
}

// NomidocloudEntitlementMiddleware blocks write requests on storage/upload/graph/ocs routes with 402 when locked.
func NomidocloudEntitlementMiddleware(cfg config.NomidocloudHub, store *NomidocloudEntitlementStore) func(http.Handler) http.Handler {
	cfgHomeOffline := cfg.Home.Enabled() && strings.TrimSpace(cfg.HubURL) == "" && strings.TrimSpace(cfg.Home.HubJWKSURL) == ""
	return func(next http.Handler) http.Handler {
		if store == nil {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !store.IsEnabled() || cfgHomeOffline ||
				isVerifiedHomeSession(r.Context()) || isEntitlementExemptPath(r.URL.Path) ||
				entitlementReadMethods[strings.ToUpper(r.Method)] {
				next.ServeHTTP(w, r)
				return
			}
			if isProtectedWriteRequest(r.Method, r.URL.Path) {
				if !store.StatusFor(ExtractSubjectFromContext(r.Context()), time.Now()).WriteAllowed {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusPaymentRequired)
					_, _ = w.Write([]byte(entitlementRequiredBody))
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

func isVerifiedHomeSession(ctx context.Context) bool {
	claims := oidc.FromContext(ctx)
	if claims == nil {
		return false
	}
	isHome, _ := claims["nomido_home_mode"].(bool)
	return isHome
}

func isEntitlementExemptPath(rawPath string) bool {
	cleaned := path.Clean("/" + strings.TrimPrefix(rawPath, "/"))
	if cleaned == "/internal/home-moved" || strings.HasPrefix(cleaned, "/internal/home/") {
		return true
	}
	switch cleaned {
	case "/api/auth/hub-sso",
		"/api/v1/entitlements/status",
		"/health",
		"/api/version":
		return true
	default:
		return false
	}
}

func isProtectedWriteRequest(method, rawPath string) bool {
	if !entitlementWriteMethods[strings.ToUpper(method)] {
		return false
	}
	cleaned := path.Clean("/" + strings.TrimPrefix(rawPath, "/"))
	for _, prefix := range entitlementWritePrefixes {
		if cleaned == prefix || strings.HasPrefix(cleaned, prefix+"/") {
			return true
		}
	}
	return false
}

// ExtractSubjectFromContext returns the authenticated user's subject or ID from OIDC or Reva context.
func ExtractSubjectFromContext(ctx context.Context) string {
	if claims := oidc.FromContext(ctx); claims != nil {
		if sub, ok := claims[oidc.Sub].(string); ok && sub != "" {
			return sub
		}
		if hubSub, ok := claims["hub_user_id"].(string); ok && hubSub != "" {
			return hubSub
		}
	}
	if user, ok := revactx.ContextGetUser(ctx); ok && user != nil {
		if user.GetId() != nil && user.GetId().GetOpaqueId() != "" {
			return user.GetId().GetOpaqueId()
		}
		if user.GetUsername() != "" {
			return user.GetUsername()
		}
	}
	return ""
}

func parseRFC3339Flexible(raw string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UTC(), nil
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, err
	}
	return t.UTC(), nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
