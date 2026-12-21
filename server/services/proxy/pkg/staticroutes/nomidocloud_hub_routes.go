package staticroutes

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	pkgmiddleware "github.com/opencloud-eu/opencloud/pkg/middleware"
	"github.com/opencloud-eu/opencloud/services/proxy/pkg/middleware"
)

const (
	hubSSOMaxBodyBytes = 16 * 1024
	hubSSORateLimit    = 30
	hubSSORateWindow   = time.Minute
)

type hubSSORequest struct {
	Token string `json:"token"`
}

type hubSSOUserResponse struct {
	ID    string `json:"id"`
	Email string `json:"email"`
	Name  string `json:"name"`
	Role  string `json:"role"`
}

type hubSSOResponse struct {
	AccessToken string                                  `json:"access_token"`
	TokenType   string                                  `json:"token_type"`
	ExpiresIn   int                                     `json:"expires_in"`
	User        hubSSOUserResponse                      `json:"user"`
	Entitlement middleware.NomidocloudEntitlementStatus `json:"entitlement"`
}

type hubErrorResponse struct {
	Error string `json:"error"`
}

type hubSSORateLimiter struct {
	mu      sync.Mutex
	limit   int
	window  time.Duration
	buckets map[string][]time.Time
}

func newHubSSORateLimiter(limit int, window time.Duration) *hubSSORateLimiter {
	return &hubSSORateLimiter{limit: limit, window: window, buckets: make(map[string][]time.Time)}
}

func (l *hubSSORateLimiter) allow(ip string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	cutoff := now.Add(-l.window)
	if len(l.buckets) > 1024 {
		for k, times := range l.buckets {
			if len(times) == 0 || !times[len(times)-1].After(cutoff) {
				delete(l.buckets, k)
			}
		}
	}
	times := l.buckets[ip]
	kept := times[:0]
	for _, ts := range times {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= l.limit {
		l.buckets[ip] = kept
		return false
	}
	l.buckets[ip] = append(kept, now)
	return true
}

func (s *StaticRouteHandler) getHubLimiter() *hubSSORateLimiter {
	s.hubLimiterOnce.Do(func() { s.hubLimiter = newHubSSORateLimiter(hubSSORateLimit, hubSSORateWindow) })
	return s.hubLimiter
}

// HandleHubSSO exchanges a Hub RS256 SSO JWT for a local File HS256 session JWT.
func (s *StaticRouteHandler) HandleHubSSO(w http.ResponseWriter, r *http.Request) {
	if !s.getHubLimiter().allow(pkgmiddleware.ClientAddress(r), time.Now()) {
		writeJSON(w, http.StatusTooManyRequests, hubErrorResponse{Error: "TOO_MANY_REQUESTS"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, hubSSOMaxBodyBytes)
	defer r.Body.Close()

	var req hubSSORequest
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(&req); err != nil || strings.TrimSpace(req.Token) == "" {
		writeJSON(w, http.StatusBadRequest, hubErrorResponse{Error: "INVALID_REQUEST"})
		return
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		writeJSON(w, http.StatusBadRequest, hubErrorResponse{Error: "INVALID_REQUEST"})
		return
	}
	if !s.Config.NomidocloudHub.Enabled || s.HubVerifier == nil {
		writeJSON(w, http.StatusServiceUnavailable, hubErrorResponse{Error: "HUB_DISABLED"})
		return
	}
	claims, err := s.HubVerifier.VerifyHubToken(r.Context(), req.Token)
	if err != nil {
		writeHubAuthError(w, err)
		return
	}
	now := time.Now().UTC()
	entStatus := middleware.NomidocloudEntitlementStatus{Status: "pro", EntPro: claims.EntPro, WriteAllowed: true}
	if s.HubEntitlementStore != nil {
		s.HubEntitlementStore.Upsert(claims.Sub, claims.EntPro, claims.EntTrialEndsAt)
		entStatus = s.HubEntitlementStore.StatusFor(claims.Sub, now)
	}
	accessToken, expiresIn, err := s.HubVerifier.MintSessionToken(claims, now)
	if err != nil {
		s.Logger.Error().Err(err).Msg("failed to mint Hub SSO session token")
		writeJSON(w, http.StatusInternalServerError, hubErrorResponse{Error: "INTERNAL_ERROR"})
		return
	}
	writeJSON(w, http.StatusOK, hubSSOResponse{
		AccessToken: accessToken, TokenType: "Bearer", ExpiresIn: expiresIn,
		User:        hubSSOUserResponse{ID: claims.Sub, Email: claims.Email, Name: claims.Name, Role: claims.Role},
		Entitlement: entStatus,
	})
}

// HandleEntitlementStatus returns the authenticated user's current entitlement status.
func (s *StaticRouteHandler) HandleEntitlementStatus(w http.ResponseWriter, r *http.Request) {
	sub := middleware.ExtractSubjectFromContext(r.Context())
	if sub == "" {
		writeJSON(w, http.StatusUnauthorized, hubErrorResponse{Error: "UNAUTHORIZED"})
		return
	}
	if s.HubEntitlementStore == nil {
		if !s.Config.NomidocloudHub.Enabled {
			writeJSON(w, http.StatusOK, middleware.NomidocloudEntitlementStatus{Status: "pro", EntPro: true, WriteAllowed: true})
			return
		}
		writeJSON(w, http.StatusOK, middleware.NomidocloudEntitlementStatus{Status: "locked", EntPro: false, WriteAllowed: false})
		return
	}
	writeJSON(w, http.StatusOK, s.HubEntitlementStore.StatusFor(sub, time.Now().UTC()))
}

func writeHubAuthError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, middleware.ErrHubDisabled):
		writeJSON(w, http.StatusServiceUnavailable, hubErrorResponse{Error: "HUB_DISABLED"})
	case errors.Is(err, middleware.ErrAudienceMismatch):
		writeJSON(w, http.StatusUnauthorized, hubErrorResponse{Error: "SSO_AUDIENCE_MISMATCH"})
	case errors.Is(err, middleware.ErrInvalidProduct):
		writeJSON(w, http.StatusUnauthorized, hubErrorResponse{Error: "INVALID_PRODUCT"})
	case errors.Is(err, middleware.ErrInvalidIssuer):
		writeJSON(w, http.StatusUnauthorized, hubErrorResponse{Error: "INVALID_ISSUER"})
	default:
		writeJSON(w, http.StatusUnauthorized, hubErrorResponse{Error: "INVALID_TOKEN"})
	}
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
