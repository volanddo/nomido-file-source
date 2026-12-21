// SPDX-License-Identifier: Apache-2.0

package middleware

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	gateway "github.com/cs3org/go-cs3apis/cs3/gateway/v1beta1"
	cs3 "github.com/cs3org/go-cs3apis/cs3/identity/user/v1beta1"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/opencloud-eu/opencloud/pkg/log"
	pkgmiddleware "github.com/opencloud-eu/opencloud/pkg/middleware"
	"github.com/opencloud-eu/opencloud/pkg/nomidohome"
	"github.com/opencloud-eu/opencloud/pkg/oidc"
	settingssvc "github.com/opencloud-eu/opencloud/protogen/gen/opencloud/services/settings/v0"
	"github.com/opencloud-eu/opencloud/services/proxy/pkg/config"
	"github.com/opencloud-eu/opencloud/services/proxy/pkg/user/backend"
	settingsdefaults "github.com/opencloud-eu/opencloud/services/settings/pkg/store/defaults"
	revactx "github.com/opencloud-eu/reva/v3/pkg/ctx"
	"github.com/opencloud-eu/reva/v3/pkg/rgrpc/todo/pool"
	"github.com/opencloud-eu/reva/v3/pkg/utils"
	"go-micro.dev/v4/metadata"
	"golang.org/x/sync/singleflight"
)

const (
	defaultHomeJWKSCooldown = 60 * time.Second
	maxHomeJWKSBytes        = 512 * 1024
)

// HomeOIDCOption configures a HomeOIDCAuthenticator.
type HomeOIDCOption func(*homeOIDCAuthenticator)

// WithHomeConfig applies HomeID and OIDCJWKSURL from nomidohome.HomeConfig.
func WithHomeConfig(cfg nomidohome.HomeConfig) HomeOIDCOption {
	return func(a *homeOIDCAuthenticator) {
		a.homeID = strings.TrimSpace(cfg.HomeID)
		a.jwksURL = strings.TrimSpace(cfg.OIDCJWKSURL)
	}
}

// WithHomeID sets the expected Nomidocloud Home ID.
func WithHomeID(homeID string) HomeOIDCOption {
	return func(a *homeOIDCAuthenticator) { a.homeID = strings.TrimSpace(homeID) }
}

// WithHomeJWKSURL sets the JWKS endpoint URL used to verify Home OIDC RS256 tokens.
func WithHomeJWKSURL(jwksURL string) HomeOIDCOption {
	return func(a *homeOIDCAuthenticator) { a.jwksURL = strings.TrimSpace(jwksURL) }
}

// WithHomeHTTPClient sets the HTTP transport/timeout while enforcing no-redirect JWKS fetches.
func WithHomeHTTPClient(client *http.Client) HomeOIDCOption {
	return func(a *homeOIDCAuthenticator) { a.httpClient = buildNoRedirectHomeClient(client) }
}

// WithHomeLogger sets the logger for the Home OIDC authenticator.
func WithHomeLogger(logger log.Logger) HomeOIDCOption {
	return func(a *homeOIDCAuthenticator) { a.logger = logger }
}

// WithHomeUserBackend sets the user backend used to resolve and auto-provision Home users.
func WithHomeUserBackend(ub backend.UserBackend) HomeOIDCOption {
	return func(a *homeOIDCAuthenticator) { a.userBackend = ub }
}

// WithHomeRoleService sets the settings RoleService used to assign mapped OpenCloud roles.
func WithHomeRoleService(rs settingssvc.RoleService) HomeOIDCOption {
	return func(a *homeOIDCAuthenticator) { a.roleService = rs }
}

// WithHomeGatewaySelector sets the Reva gateway selector used for elevated role assignment.
func WithHomeGatewaySelector(sel pool.Selectable[gateway.GatewayAPIClient]) HomeOIDCOption {
	return func(a *homeOIDCAuthenticator) { a.gatewaySelector = sel }
}

// WithHomeServiceAccount sets the service account credentials used for role assignment.
func WithHomeServiceAccount(sa config.ServiceAccount) HomeOIDCOption {
	return func(a *homeOIDCAuthenticator) { a.serviceAccount = sa }
}

// WithHomeNowFunc overrides the clock used for JWT time validation and JWKS refresh throttling.
func WithHomeNowFunc(fn func() time.Time) HomeOIDCOption {
	return func(a *homeOIDCAuthenticator) { a.nowFunc = fn }
}

// WithHomeRefreshCooldown overrides the unknown-kid JWKS refetch cooldown (defaults to 60s).
func WithHomeRefreshCooldown(d time.Duration) HomeOIDCOption {
	return func(a *homeOIDCAuthenticator) { a.refreshCooldown = d }
}

type homeOIDCAuthenticator struct {
	homeID, jwksURL string
	httpClient      *http.Client
	logger          log.Logger
	userBackend     backend.UserBackend
	roleService     settingssvc.RoleService
	gatewaySelector pool.Selectable[gateway.GatewayAPIClient]
	serviceAccount  config.ServiceAccount
	nowFunc         func() time.Time
	refreshCooldown time.Duration
	jwksMu          sync.RWMutex
	refreshSF       singleflight.Group
	keys            map[string]*rsa.PublicKey
	lastFetch       time.Time
}

// NewHomeOIDCAuthenticator constructs an Authenticator for Nomidocloud Home OIDC Bearer tokens.
func NewHomeOIDCAuthenticator(opts ...HomeOIDCOption) Authenticator {
	a := &homeOIDCAuthenticator{
		httpClient: buildNoRedirectHomeClient(nil), nowFunc: time.Now,
		refreshCooldown: defaultHomeJWKSCooldown, keys: make(map[string]*rsa.PublicKey),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(a)
		}
	}
	if a.jwksURL == "" {
		a.jwksURL = nomidohome.DefaultOIDCJWKSURL
	}
	return a
}

func buildNoRedirectHomeClient(base *http.Client) *http.Client {
	c := &http.Client{Timeout: 10 * time.Second}
	if base != nil {
		c.Transport = base.Transport
		if base.Timeout > 0 {
			c.Timeout = base.Timeout
		}
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return c
}

func (a *homeOIDCAuthenticator) now() time.Time {
	if a.nowFunc != nil {
		return a.nowFunc()
	}
	return time.Now()
}

func (a *homeOIDCAuthenticator) expectedIssuer() string {
	return "nomido-home:" + a.homeID
}

// Authenticate validates Home OIDC Bearer JWTs and resolves or provisions the matching OpenCloud user.
func (a *homeOIDCAuthenticator) Authenticate(r *http.Request) AuthenticationResult {
	if a.homeID == "" || r == nil {
		return NotApplicable()
	}
	authHeader := r.Header.Get(_headerAuthorization)
	if !strings.HasPrefix(authHeader, _bearerPrefix) {
		return NotApplicable()
	}
	rawToken := strings.TrimSpace(strings.TrimPrefix(authHeader, _bearerPrefix))
	if rawToken == "" {
		return NotApplicable()
	}
	unverified := jwt.MapClaims{}
	if _, _, err := jwt.NewParser().ParseUnverified(rawToken, unverified); err != nil {
		return FailedWithErr(ErrInvalidToken)
	}
	iss, _ := unverified["iss"].(string)
	if iss == HubJWTIssuer || iss == HubSessionJWTIssuer {
		return NotApplicable()
	}
	if iss != a.expectedIssuer() {
		return FailedWithErr(ErrInvalidIssuer)
	}
	claims, err := a.verifyToken(r.Context(), rawToken)
	if err != nil {
		a.logger.Debug().Err(err).Msg("Home OIDC token validation failed")
		return FailedWithErr(err)
	}
	ctx, err := a.resolveUserContext(r.Context(), claims)
	if err != nil {
		a.logger.Error().Err(err).Str("sub", claims.sub).Msg("failed to resolve Home OIDC user")
		return AuthenticationErrorResult(err)
	}
	return Succeeded(r.WithContext(ctx))
}

type homeValidatedClaims struct {
	sub, iss, email, name, username, role string
}

func (a *homeOIDCAuthenticator) verifyToken(ctx context.Context, rawToken string) (*homeValidatedClaims, error) {
	mapClaims := jwt.MapClaims{}
	_, err := jwt.ParseWithClaims(rawToken, mapClaims, func(tok *jwt.Token) (any, error) {
		if tok.Method == nil || tok.Method.Alg() != jwt.SigningMethodRS256.Alg() {
			return nil, fmt.Errorf("%w: unexpected signing method", ErrInvalidToken)
		}
		kid, _ := tok.Header["kid"].(string)
		if strings.TrimSpace(kid) == "" {
			return nil, fmt.Errorf("%w: missing kid header", ErrInvalidToken)
		}
		return a.getPublicKey(ctx, strings.TrimSpace(kid))
	}, jwt.WithValidMethods([]string{jwt.SigningMethodRS256.Alg()}), jwt.WithExpirationRequired(), jwt.WithTimeFunc(a.now))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidToken, err)
	}
	if iss, _ := mapClaims.GetIssuer(); iss != "nomido-home:"+a.homeID {
		return nil, ErrInvalidIssuer
	}
	if auds, err := mapClaims.GetAudience(); err != nil || !slices.Contains(auds, "file:"+a.homeID) {
		return nil, ErrAudienceMismatch
	}
	sub, _ := mapClaims.GetSubject()
	sub = strings.TrimSpace(sub)
	parsedSub, err := uuid.Parse(sub)
	if err != nil || len(sub) != 36 || !strings.EqualFold(sub, parsedSub.String()) {
		return nil, fmt.Errorf("%w: invalid uuid sub", ErrInvalidToken)
	}
	email, _ := mapClaims["email"].(string)
	name, _ := mapClaims["name"].(string)
	username, _ := mapClaims["preferred_username"].(string)
	role, _ := mapClaims["role"].(string)
	return &homeValidatedClaims{
		sub: parsedSub.String(), iss: "nomido-home:" + a.homeID, email: strings.TrimSpace(email),
		name: strings.TrimSpace(name), username: strings.TrimSpace(username), role: strings.TrimSpace(role),
	}, nil
}

func (a *homeOIDCAuthenticator) getPublicKey(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	a.jwksMu.RLock()
	key := a.keys[kid]
	lastFetch := a.lastFetch
	hasKeys := len(a.keys) > 0
	a.jwksMu.RUnlock()
	if key != nil {
		return key, nil
	}
	if hasKeys && !lastFetch.IsZero() && a.now().Before(lastFetch.Add(a.refreshCooldown)) {
		return nil, fmt.Errorf("%w: unknown jwk kid %q", ErrInvalidToken, kid)
	}

	_, err, _ := a.refreshSF.Do("jwks", func() (any, error) {
		a.jwksMu.RLock()
		k := a.keys[kid]
		lf := a.lastFetch
		hk := len(a.keys) > 0
		a.jwksMu.RUnlock()
		if k != nil {
			return nil, nil
		}
		if hk && !lf.IsZero() && a.now().Before(lf.Add(a.refreshCooldown)) {
			return nil, fmt.Errorf("%w: unknown jwk kid %q", ErrInvalidToken, kid)
		}
		fetched, fetchErr := a.fetchJWKS(ctx)
		a.jwksMu.Lock()
		if fetchErr == nil {
			a.keys = fetched
			a.lastFetch = a.now()
		} else if len(a.keys) > 0 {
			a.lastFetch = a.now()
		}
		a.jwksMu.Unlock()
		return nil, fetchErr
	})
	if err != nil {
		return nil, err
	}

	a.jwksMu.RLock()
	key = a.keys[kid]
	a.jwksMu.RUnlock()
	if key == nil {
		return nil, fmt.Errorf("%w: unknown jwk kid %q", ErrInvalidToken, kid)
	}
	return key, nil
}

type jwkEntry struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Use string `json:"use"`
	Alg string `json:"alg"`
	N   string `json:"n"`
	E   string `json:"e"`
}

func (a *homeOIDCAuthenticator) fetchJWKS(ctx context.Context) (map[string]*rsa.PublicKey, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.jwksURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build home jwks request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := a.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch home jwks: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, fmt.Errorf("home jwks rejected redirect status %d", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("home jwks returned status %d", resp.StatusCode)
	}
	var doc struct {
		Keys []jwkEntry `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxHomeJWKSBytes)).Decode(&doc); err != nil {
		return nil, fmt.Errorf("decode home jwks: %w", err)
	}
	parsed := make(map[string]*rsa.PublicKey, len(doc.Keys))
	for _, entry := range doc.Keys {
		if entry.Kty == "RSA" && strings.TrimSpace(entry.Kid) != "" &&
			(entry.Use == "" || entry.Use == "sig") && (entry.Alg == "" || entry.Alg == jwt.SigningMethodRS256.Alg()) {
			nBytes, errN := base64.RawURLEncoding.DecodeString(entry.N)
			eBytes, errE := base64.RawURLEncoding.DecodeString(entry.E)
			if errN == nil && errE == nil && len(nBytes) > 0 && len(eBytes) > 0 {
				n := new(big.Int).SetBytes(nBytes)
				e := int(new(big.Int).SetBytes(eBytes).Int64())
				if n.Sign() > 0 && e > 1 {
					parsed[entry.Kid] = &rsa.PublicKey{N: n, E: e}
				}
			}
		}
	}
	return parsed, nil
}

func (a *homeOIDCAuthenticator) resolveUserContext(ctx context.Context, claims *homeValidatedClaims) (context.Context, error) {
	displayName := firstNonEmpty(claims.name, claims.email, claims.sub)
	username := firstNonEmpty(claims.username, claims.email, claims.sub)
	claimsMap := map[string]any{
		oidc.Sub: claims.sub, oidc.Iss: claims.iss, oidc.Email: claims.email,
		oidc.Name: displayName, oidc.PreferredUsername: username,
		"role": claims.role, "nomido_home_mode": true,
	}
	var (
		user     *cs3.User
		cs3Token string
		err      error
	)
	if a.userBackend != nil {
		user, cs3Token, err = a.userBackend.GetUserByClaims(ctx, "userid", claims.sub)
		if errors.Is(err, backend.ErrAccountNotFound) {
			created, createErr := a.userBackend.CreateUserFromClaims(ctx, claimsMap)
			if createErr != nil {
				return nil, createErr
			}
			lookupID := claims.sub
			if created != nil && created.GetId().GetOpaqueId() != "" {
				lookupID = created.GetId().GetOpaqueId()
			}
			user, cs3Token, err = a.userBackend.GetUserByClaims(ctx, "userid", lookupID)
			if errors.Is(err, backend.ErrAccountNotFound) && created != nil {
				user, err = created, nil
			}
		}
		if err != nil {
			return nil, err
		}
	} else {
		user = &cs3.User{
			Id:       &cs3.UserId{OpaqueId: claims.sub, Type: cs3.UserType_USER_TYPE_PRIMARY},
			Username: username, DisplayName: displayName, Mail: claims.email,
		}
	}
	if user == nil {
		return nil, backend.ErrAccountNotFound
	}
	if user.GetId() == nil {
		user.Id = &cs3.UserId{OpaqueId: claims.sub, Type: cs3.UserType_USER_TYPE_PRIMARY}
	}
	targetRoleID := mapHomeRoleToBundleUUID(claims.role)
	if err := a.ensureRoleAssignment(ctx, user.GetId().GetOpaqueId(), targetRoleID); err != nil {
		return nil, err
	}
	user.Opaque = utils.AppendJSONToOpaque(user.Opaque, "roles", []string{targetRoleID})

	outCtx := revactx.ContextSetUser(oidc.NewContextSessionFlag(oidc.NewContext(ctx, claimsMap), true), user)
	if cs3Token != "" {
		outCtx = revactx.ContextSetToken(outCtx, cs3Token)
	}
	return outCtx, nil
}

func (a *homeOIDCAuthenticator) ensureRoleAssignment(ctx context.Context, userID, targetRoleID string) error {
	if a.roleService == nil {
		return nil
	}
	roleCtx := metadata.Set(ctx, pkgmiddleware.AccountID, userID)
	if a.gatewaySelector != nil && a.serviceAccount.ServiceAccountID != "" {
		gw, err := a.gatewaySelector.Next()
		if err != nil {
			return err
		}
		adminCtx, err := utils.GetServiceUserContext(a.serviceAccount.ServiceAccountID, gw, a.serviceAccount.ServiceAccountSecret)
		if err != nil {
			return err
		}
		roleCtx = metadata.Set(adminCtx, pkgmiddleware.AccountID, a.serviceAccount.ServiceAccountID)
	}
	existing, err := a.roleService.ListRoleAssignments(roleCtx, &settingssvc.ListRoleAssignmentsRequest{AccountUuid: userID})
	if err == nil && len(existing.GetAssignments()) == 1 && existing.GetAssignments()[0].GetRoleId() == targetRoleID {
		return nil
	}
	_, err = a.roleService.AssignRoleToUser(roleCtx, &settingssvc.AssignRoleToUserRequest{AccountUuid: userID, RoleId: targetRoleID})
	return err
}

func mapHomeRoleToBundleUUID(role string) string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "super_admin", "admin", "owner":
		return settingsdefaults.BundleUUIDRoleAdmin
	default:
		return settingsdefaults.BundleUUIDRoleUser
	}
}
