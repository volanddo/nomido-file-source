package staticroutes

import (
	"net/http"
	"sync"

	gateway "github.com/cs3org/go-cs3apis/cs3/gateway/v1beta1"
	"github.com/go-chi/chi/v5"
	"github.com/opencloud-eu/opencloud/pkg/log"
	"github.com/opencloud-eu/opencloud/pkg/nomidohome"
	"github.com/opencloud-eu/opencloud/pkg/oidc"
	settingssvc "github.com/opencloud-eu/opencloud/protogen/gen/opencloud/services/settings/v0"
	"github.com/opencloud-eu/opencloud/services/proxy/pkg/config"
	"github.com/opencloud-eu/opencloud/services/proxy/pkg/middleware"
	"github.com/opencloud-eu/opencloud/services/proxy/pkg/user/backend"
	"github.com/opencloud-eu/reva/v3/pkg/events"
	"github.com/opencloud-eu/reva/v3/pkg/rgrpc/todo/pool"
	"go-micro.dev/v4/selector"
	microstore "go-micro.dev/v4/store"
)

// StaticRouteHandler defines a Route Handler for static routes
type StaticRouteHandler struct {
	Prefix              string
	Proxy               http.Handler
	UserInfoCache       microstore.Store
	Logger              log.Logger
	Config              config.Config
	OidcClient          oidc.OIDCClient
	OidcHttpClient      *http.Client
	EventsPublisher     events.Publisher
	UserProvider        backend.UserBackend
	GatewaySelector     pool.Selectable[gateway.GatewayAPIClient]
	ServiceSelector     selector.Selector
	RoleService         settingssvc.RoleService
	HomeStorageClient   nomidohome.StorageResolver
	HomeHTTPClient      *http.Client
	HubVerifier         *middleware.NomidocloudHubVerifier
	HubEntitlementStore *middleware.NomidocloudEntitlementStore
	hubLimiterOnce      sync.Once
	hubLimiter          *hubSSORateLimiter
}

type jse struct {
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
}

func (s *StaticRouteHandler) Handler() http.Handler {
	m := chi.NewMux()
	m.Route(s.Prefix, func(r chi.Router) {

		// Wrapper for backchannel logout
		r.Post("/backchannel_logout", s.backchannelLogout)

		// Nomidocloud health, version, Hub SSO & entitlements
		r.Get("/health", s.HandleHealth)
		r.Get("/api/version", s.HandleVersion)
		r.Post("/api/auth/hub-sso", s.HandleHubSSO)
		r.Get("/api/v1/entitlements/status", s.HandleEntitlementStatus)

		// Nomidocloud Home C-6 internal user provisioning & move notifications
		r.Put("/internal/home/users/{user_uuid}", s.HandlePutHomeUser)
		r.Delete("/internal/home/users/{user_uuid}", s.HandleDeleteHomeUser)
		r.Post("/internal/home-moved", s.HandleHomeMoved)

		// openid .well-known
		if s.Config.OIDC.RewriteWellKnown {
			r.Get("/.well-known/openid-configuration", s.oIDCWellKnownRewrite(s.Config.OIDC.Issuer))
		}

		// Send all requests to the proxy handler
		r.HandleFunc("/*", s.Proxy.ServeHTTP)
	})

	// Also send requests for methods unknown to chi to the proxy handler as well
	m.MethodNotAllowed(s.Proxy.ServeHTTP)

	return m
}
