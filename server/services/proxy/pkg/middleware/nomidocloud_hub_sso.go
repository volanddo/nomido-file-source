package middleware

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MicahParks/keyfunc/v2"
	"github.com/golang-jwt/jwt/v5"
	"github.com/opencloud-eu/opencloud/pkg/log"
	"github.com/opencloud-eu/opencloud/pkg/oidc"
	"github.com/opencloud-eu/opencloud/services/proxy/pkg/config"
)

const (
	HubJWTIssuer         = "nomidocloud-hub"
	HubSessionJWTIssuer  = "nomidocloud-file-session"
	HubExpectedProduct   = "file"
	HubSessionTTLSeconds = 3600
)

var (
	ErrHubDisabled      = errors.New("HUB_DISABLED")
	ErrInvalidIssuer    = errors.New("INVALID_ISSUER")
	ErrAudienceMismatch = errors.New("SSO_AUDIENCE_MISMATCH")
	ErrInvalidProduct   = errors.New("INVALID_PRODUCT")
	ErrInvalidToken     = errors.New("INVALID_TOKEN")
)

// NomidocloudHubClaims holds verified claims from a Hub SSO JWT or minted session JWT.
type NomidocloudHubClaims struct {
	Sub            string     `json:"sub"`
	Email          string     `json:"email"`
	Name           string     `json:"name"`
	Role           string     `json:"role"`
	Product        string     `json:"product"`
	JTI            string     `json:"jti"`
	EntPro         bool       `json:"ent_pro"`
	EntTrialEndsAt *time.Time `json:"ent_trial_ends_at,omitempty"`
}

// HubVerifierOption configures optional dependencies on NomidocloudHubVerifier.
type HubVerifierOption func(*NomidocloudHubVerifier)

// WithHubHTTPClient sets a custom HTTP client for fetching Hub JWKS.
func WithHubHTTPClient(c *http.Client) HubVerifierOption {
	return func(v *NomidocloudHubVerifier) { v.httpClient = c }
}

// WithHubKeyfunc injects a custom jwt.Keyfunc (intended for unit tests).
func WithHubKeyfunc(kf jwt.Keyfunc) HubVerifierOption {
	return func(v *NomidocloudHubVerifier) { v.customKeyFunc = kf }
}

// WithHubJWKS injects a pre-built keyfunc.JWKS instance (intended for unit tests).
func WithHubJWKS(jwks *keyfunc.JWKS) HubVerifierOption {
	return func(v *NomidocloudHubVerifier) { v.jwks = jwks }
}

// WithHubNowFunc injects a clock function for deterministic tests.
func WithHubNowFunc(fn func() time.Time) HubVerifierOption {
	return func(v *NomidocloudHubVerifier) { v.nowFunc = fn }
}

// NomidocloudHubVerifier verifies Hub RS256 SSO JWTs via JWKS and mints/verifies HS256 session JWTs.
type NomidocloudHubVerifier struct {
	mu            sync.RWMutex
	enabled       bool
	hubURL        string
	hubJWKSURL    string
	homeID        string
	authMode      string
	configUpdated bool
	sessionSecret []byte
	httpClient    *http.Client
	logger        log.Logger
	jwksMu        sync.Mutex
	jwks          *keyfunc.JWKS
	customKeyFunc jwt.Keyfunc
	nowFunc       func() time.Time
}

// NewNomidocloudHubVerifier constructs a verifier for Hub SSO and local session tokens.
func NewNomidocloudHubVerifier(cfg config.NomidocloudHub, logger log.Logger, opts ...HubVerifierOption) (*NomidocloudHubVerifier, error) {
	secret := []byte(cfg.SessionSigningSecret)
	if len(secret) == 0 {
		secret = make([]byte, 32)
		if _, err := rand.Read(secret); err != nil {
			return nil, fmt.Errorf("generate session signing secret: %w", err)
		}
	}
	v := &NomidocloudHubVerifier{
		enabled:       cfg.Enabled,
		hubURL:        strings.TrimRight(strings.TrimSpace(cfg.HubURL), "/"),
		hubJWKSURL:    strings.TrimSpace(cfg.Home.HubJWKSURL),
		homeID:        strings.TrimSpace(cfg.Home.HomeID),
		authMode:      strings.TrimSpace(cfg.AuthMode),
		sessionSecret: secret,
		httpClient:    &http.Client{Timeout: 10 * time.Second},
		logger:        logger,
		nowFunc:       time.Now,
	}
	for _, opt := range opts {
		opt(v)
	}
	return v, nil
}

// UpdateConfig updates the Hub verifier settings at runtime and resets cached JWKS.
func (v *NomidocloudHubVerifier) UpdateConfig(cfg config.NomidocloudHub) {
	v.mu.Lock()
	v.enabled = cfg.Enabled
	v.hubURL = strings.TrimRight(strings.TrimSpace(cfg.HubURL), "/")
	v.hubJWKSURL = strings.TrimSpace(cfg.Home.HubJWKSURL)
	v.homeID = strings.TrimSpace(cfg.Home.HomeID)
	v.authMode = strings.TrimSpace(cfg.AuthMode)
	v.configUpdated = true
	if cfg.SessionSigningSecret != "" {
		v.sessionSecret = []byte(cfg.SessionSigningSecret)
	}
	v.mu.Unlock()

	v.jwksMu.Lock()
	if v.jwks != nil {
		v.jwks.EndBackground()
		v.jwks = nil
	}
	v.jwksMu.Unlock()
}

// EffectiveAuthConfig returns the active enabled flag and auth mode, preferring runtime updates over static config.
func (v *NomidocloudHubVerifier) EffectiveAuthConfig(fallback config.NomidocloudHub) (bool, string) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.configUpdated {
		return v.enabled, v.authMode
	}
	return fallback.Enabled, fallback.AuthMode
}

func (v *NomidocloudHubVerifier) now() time.Time {
	if v.nowFunc != nil {
		return v.nowFunc()
	}
	return time.Now()
}

func (v *NomidocloudHubVerifier) getKeyfunc(hubURL, hubJWKSURL string) (jwt.Keyfunc, error) {
	if v.customKeyFunc != nil {
		return v.customKeyFunc, nil
	}
	v.jwksMu.Lock()
	defer v.jwksMu.Unlock()
	if v.jwks != nil {
		return v.jwks.Keyfunc, nil
	}
	jwksURL := strings.TrimSpace(hubJWKSURL)
	if jwksURL == "" && hubURL != "" {
		jwksURL = hubURL + "/.well-known/jwks.json"
	}
	if jwksURL == "" {
		return nil, ErrHubDisabled
	}
	jwks, err := keyfunc.Get(jwksURL, keyfunc.Options{
		Client:            v.httpClient,
		RefreshInterval:   time.Hour,
		RefreshRateLimit:  time.Minute,
		RefreshTimeout:    10 * time.Second,
		RefreshUnknownKID: true,
		RefreshErrorHandler: func(err error) {
			v.logger.Warn().Err(err).Msg("failed to refresh Hub JWKS")
		},
	})
	if err != nil {
		return nil, fmt.Errorf("%w: jwks fetch failed: %v", ErrInvalidToken, err)
	}
	v.jwks = jwks
	return v.jwks.Keyfunc, nil
}

// VerifyHubToken validates an RS256 Hub SSO JWT against JWKS, issuer, audience, product, and expiration.
func (v *NomidocloudHubVerifier) VerifyHubToken(_ context.Context, rawToken string) (*NomidocloudHubClaims, error) {
	v.mu.RLock()
	enabled := v.enabled
	hubURL := v.hubURL
	hubJWKSURL := v.hubJWKSURL
	homeID := v.homeID
	v.mu.RUnlock()

	if !enabled {
		return nil, ErrHubDisabled
	}
	if strings.TrimSpace(rawToken) == "" {
		return nil, ErrInvalidToken
	}
	kf, err := v.getKeyfunc(hubURL, hubJWKSURL)
	if err != nil {
		return nil, err
	}
	mapClaims := jwt.MapClaims{}
	_, err = jwt.ParseWithClaims(rawToken, mapClaims, kf,
		jwt.WithValidMethods([]string{"RS256"}), jwt.WithExpirationRequired(), jwt.WithTimeFunc(v.now))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidToken, err)
	}
	if iss, _ := mapClaims.GetIssuer(); iss != HubJWTIssuer {
		return nil, ErrInvalidIssuer
	}
	auds, err := mapClaims.GetAudience()
	if err != nil || homeID == "" || !slices.Contains(auds, "file:"+homeID) {
		return nil, ErrAudienceMismatch
	}
	product, _ := mapClaims["product"].(string)
	if product != HubExpectedProduct {
		return nil, ErrInvalidProduct
	}
	claims, err := extractClaimsFromMap(mapClaims, product)
	if err != nil {
		return nil, err
	}
	claims.Role = mapHubRole(claims.Role)
	return claims, nil
}

// MintSessionToken creates a 3600s HS256 session JWT for the verified Hub user.
func (v *NomidocloudHubVerifier) MintSessionToken(claims *NomidocloudHubClaims, now time.Time) (string, int, error) {
	if claims == nil || strings.TrimSpace(claims.Sub) == "" {
		return "", 0, ErrInvalidToken
	}
	v.mu.RLock()
	homeID := v.homeID
	secret := append([]byte(nil), v.sessionSecret...)
	v.mu.RUnlock()

	jti := claims.JTI
	if jti == "" {
		jti = randomHex(16)
	}
	sessionClaims := jwt.MapClaims{
		"iss": HubSessionJWTIssuer, "sub": claims.Sub,
		"aud": []string{"file:" + homeID},
		"iat": now.Unix(), "exp": now.Add(HubSessionTTLSeconds * time.Second).Unix(),
		"jti": jti, "email": claims.Email, "name": claims.Name,
		"role": claims.Role, "product": HubExpectedProduct, "ent_pro": claims.EntPro,
		"ent_trial_ends_at": nil,
	}
	if claims.EntTrialEndsAt != nil {
		sessionClaims["ent_trial_ends_at"] = claims.EntTrialEndsAt.UTC().Format(time.RFC3339)
	}
	signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, sessionClaims).SignedString(secret)
	if err != nil {
		return "", 0, fmt.Errorf("sign session token: %w", err)
	}
	return signed, HubSessionTTLSeconds, nil
}

// VerifySessionToken validates a local HS256 session JWT minted by MintSessionToken.
func (v *NomidocloudHubVerifier) VerifySessionToken(rawToken string) (*NomidocloudHubClaims, error) {
	v.mu.RLock()
	enabled := v.enabled
	secret := append([]byte(nil), v.sessionSecret...)
	v.mu.RUnlock()

	if !enabled {
		return nil, ErrHubDisabled
	}
	if strings.TrimSpace(rawToken) == "" {
		return nil, ErrInvalidToken
	}
	mapClaims := jwt.MapClaims{}
	_, err := jwt.ParseWithClaims(rawToken, mapClaims,
		func(t *jwt.Token) (any, error) { return secret, nil },
		jwt.WithValidMethods([]string{"HS256"}), jwt.WithExpirationRequired(), jwt.WithTimeFunc(v.now))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidToken, err)
	}
	if iss, _ := mapClaims.GetIssuer(); iss != HubSessionJWTIssuer {
		return nil, ErrInvalidIssuer
	}
	return extractClaimsFromMap(mapClaims, HubExpectedProduct)
}

// NomidocloudHubAuthenticator authenticates Bearer Hub session/SSO JWTs and enforces hub_only mode.
type NomidocloudHubAuthenticator struct {
	Logger           log.Logger
	Config           config.NomidocloudHub
	Verifier         *NomidocloudHubVerifier
	EntitlementStore *NomidocloudEntitlementStore
}

// Authenticate implements middleware.Authenticator for Hub session and SSO JWTs.
func (a *NomidocloudHubAuthenticator) Authenticate(r *http.Request) AuthenticationResult {
	if a.Verifier == nil {
		return NotApplicable()
	}
	enabled, authMode := a.Verifier.EffectiveAuthConfig(a.Config)
	if !enabled || authMode == "local_only" {
		return NotApplicable()
	}
	hubOnly := authMode == "hub_only"
	authHeader := r.Header.Get(_headerAuthorization)
	if authHeader == "" {
		return NotApplicable()
	}
	if !strings.HasPrefix(authHeader, _bearerPrefix) {
		return failIfHubOnly(hubOnly, errors.New("non-hub authorization rejected in hub_only mode"))
	}
	rawToken := strings.TrimSpace(strings.TrimPrefix(authHeader, _bearerPrefix))
	unverified := jwt.MapClaims{}
	if rawToken == "" {
		return failIfHubOnly(hubOnly, ErrInvalidToken)
	}
	if _, _, err := jwt.NewParser().ParseUnverified(rawToken, unverified); err != nil {
		return failIfHubOnly(hubOnly, ErrInvalidToken)
	}

	iss, _ := unverified["iss"].(string)
	var (
		claims *NomidocloudHubClaims
		err    error
	)
	switch iss {
	case HubSessionJWTIssuer:
		claims, err = a.Verifier.VerifySessionToken(rawToken)
	case HubJWTIssuer:
		claims, err = a.Verifier.VerifyHubToken(r.Context(), rawToken)
	default:
		return failIfHubOnly(hubOnly, ErrInvalidIssuer)
	}
	if err != nil {
		return TerminalFailedWithErr(err)
	}
	if a.EntitlementStore != nil {
		a.EntitlementStore.Upsert(claims.Sub, claims.EntPro, claims.EntTrialEndsAt)
	}
	ctx := oidc.NewContext(r.Context(), buildHubOIDCClaimsMap(claims, iss))
	ctx = oidc.NewContextSessionFlag(ctx, true)
	return Succeeded(r.WithContext(ctx))
}

func failIfHubOnly(hubOnly bool, err error) AuthenticationResult {
	if hubOnly {
		return TerminalFailedWithErr(err)
	}
	return NotApplicable()
}

func extractClaimsFromMap(mapClaims jwt.MapClaims, product string) (*NomidocloudHubClaims, error) {
	sub, _ := mapClaims.GetSubject()
	if strings.TrimSpace(sub) == "" {
		return nil, ErrInvalidToken
	}
	email, _ := mapClaims["email"].(string)
	name, _ := mapClaims["name"].(string)
	role, _ := mapClaims["role"].(string)
	jti, _ := mapClaims["jti"].(string)
	entPro, _ := mapClaims["ent_pro"].(bool)
	var trialEndsAt *time.Time
	if rawTrial, ok := mapClaims["ent_trial_ends_at"].(string); ok && strings.TrimSpace(rawTrial) != "" {
		parsed, err := parseRFC3339Flexible(rawTrial)
		if err != nil {
			return nil, fmt.Errorf("%w: invalid ent_trial_ends_at", ErrInvalidToken)
		}
		trialEndsAt = &parsed
	}
	return &NomidocloudHubClaims{
		Sub: sub, Email: email, Name: name, Role: role,
		Product: product, JTI: jti, EntPro: entPro, EntTrialEndsAt: trialEndsAt,
	}, nil
}

func buildHubOIDCClaimsMap(claims *NomidocloudHubClaims, iss string) map[string]any {
	m := map[string]any{
		oidc.Sub: claims.Sub, oidc.Iss: iss, oidc.Email: claims.Email,
		oidc.Name:              firstNonEmpty(claims.Name, claims.Email, claims.Sub),
		oidc.PreferredUsername: firstNonEmpty(claims.Email, claims.Sub),
		"role": claims.Role, "hub_user_id": claims.Sub, "ent_pro": claims.EntPro,
	}
	if claims.EntTrialEndsAt != nil {
		m["ent_trial_ends_at"] = claims.EntTrialEndsAt.UTC().Format(time.RFC3339)
	}
	return m
}

func mapHubRole(role string) string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "owner":
		return "super_admin"
	case "admin":
		return "admin"
	default:
		return "member"
	}
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}
