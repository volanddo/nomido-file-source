package homefs

import (
	"context"
	"fmt"
	"strings"
	"time"

	userpb "github.com/cs3org/go-cs3apis/cs3/identity/user/v1beta1"
	provider "github.com/cs3org/go-cs3apis/cs3/storage/provider/v1beta1"
	"github.com/google/uuid"
	ctxpkg "github.com/opencloud-eu/reva/v3/pkg/ctx"
	"github.com/opencloud-eu/reva/v3/pkg/errtypes"
	"github.com/opencloud-eu/reva/v3/pkg/events"
	"github.com/opencloud-eu/reva/v3/pkg/storage"
	"github.com/opencloud-eu/reva/v3/pkg/storage/cache"
	"github.com/opencloud-eu/reva/v3/pkg/storage/fs/posix"
	"github.com/opencloud-eu/reva/v3/pkg/storage/fs/posix/idcache"
	"github.com/opencloud-eu/reva/v3/pkg/storage/fs/posix/options"
	"github.com/rs/zerolog"

	"github.com/opencloud-eu/opencloud/pkg/nomidohome"
)

var (
	_ storage.FS                      = (*HomePosixFS)(nil)
	_ storage.SpaceDisabledListableFS = (*HomePosixFS)(nil)
	_ storage.CapabilityProvider      = (*HomePosixFS)(nil)
	_ storage.NodeCreator             = (*HomePosixFS)(nil)
	_ storage.OrphanChecker           = (*HomePosixFS)(nil)
)

// HomePosixFS wraps per-location Reva posix storage.FS instances routed by Nomidocloud Home user locations.
type HomePosixFS struct {
	pool           *Pool
	disabledSpaces bool
}

// PosixDriverFactory builds a per-location Reva posix driver exactly like posix.NewDefault but also
// returns the id cache so the pool can prime space-root entries under homes/ that Reva scans skip.
func PosixDriverFactory(cfg map[string]any, stream events.Stream, log *zerolog.Logger) (storage.FS, *idcache.IDCache, error) {
	o, err := options.New(cfg)
	if err != nil {
		return nil, nil, err
	}
	if o.IDCache.Store != "nats-js-kv" {
		return nil, nil, fmt.Errorf("homefs: the posix driver requires a nats-js-kv id cache, got %q", o.IDCache.Store)
	}
	o.IDCache.Database += "_v2"
	o.IDCache.TTL = 0
	kv, err := cache.NewNatsKeyValue(o.IDCache, log)
	if err != nil {
		return nil, nil, fmt.Errorf("homefs: could not create nats key value store: %w", err)
	}
	idc, err := idcache.NewStoreIDCache(kv)
	if err != nil {
		return nil, nil, err
	}
	o.IDCache.Database += "_history"
	o.IDCache.TTL = 24 * time.Hour
	historyKv, err := cache.NewNatsKeyValue(o.IDCache, log)
	if err != nil {
		return nil, nil, fmt.Errorf("homefs: could not create nats history key value store: %w", err)
	}
	historyCache, err := idcache.NewStoreIDCache(historyKv)
	if err != nil {
		return nil, nil, err
	}
	fs, err := posix.New(o, stream, idc, historyCache, log)
	if err != nil {
		return nil, nil, err
	}
	return fs, idc, nil
}

// NewDefault constructs a HomePosixFS from Reva driver configuration, registering with the global Home move notifier.
func NewDefault(m map[string]any, stream events.Stream, log *zerolog.Logger) (storage.FS, error) {
	homeCfg := nomidohome.LoadFromEnv()
	internalURL, _ := m["home_internal_url"].(string)
	if strings.TrimSpace(internalURL) == "" {
		internalURL = homeCfg.InternalURL
	}

	var opts []nomidohome.ClientOption
	if prefix, ok := m["home_allowed_root_prefix"].(string); ok && strings.TrimSpace(prefix) != "" {
		opts = append(opts, nomidohome.WithAllowedRootPrefix(prefix))
	}

	client, err := nomidohome.NewStorageClient(internalURL, opts...)
	if err != nil {
		return nil, err
	}
	pool, err := NewPool(client, m, stream, log)
	if err != nil {
		return nil, err
	}
	return New(pool), nil
}

// New constructs a HomePosixFS backed by pool.
func New(pool *Pool) *HomePosixFS {
	return &HomePosixFS{pool: pool}
}

// WithDisabledSpaces returns a view of HomePosixFS that lists disabled spaces on each delegated location FS.
func (fs *HomePosixFS) WithDisabledSpaces() storage.FS {
	return &HomePosixFS{pool: fs.pool, disabledSpaces: true}
}

// Capabilities returns read-only capabilities when the user's current storage location is read_only.
func (fs *HomePosixFS) Capabilities(ctx context.Context) storage.Capabilities {
	userUUID := userUUIDFromContext(ctx)
	if userUUID == "" {
		return storage.FullCapabilities()
	}
	target, err := fs.pool.ResolveLocation(ctx, userUUID)
	if err != nil {
		return storage.FullCapabilities()
	}
	if target.ReadOnly {
		return storage.Capabilities{}
	}
	return storage.FullCapabilities()
}

// PrepareCreatesNode reports that the underlying posix driver creates missing nodes during PrepareUpload.
func (fs *HomePosixFS) PrepareCreatesNode() bool {
	return true
}

// IsOrphaned delegates orphan checks to the resolved location FS when supported.
func (fs *HomePosixFS) IsOrphaned(ctx context.Context, ref *provider.Reference) bool {
	target, err := fs.resolveForReference(ctx, ref)
	if err != nil {
		return false
	}
	if oc, ok := fs.delegateFS(target).(storage.OrphanChecker); ok {
		return oc.IsOrphaned(ctx, ref)
	}
	return false
}

// Shutdown flushes and closes all initialized location drivers and unregisters move handlers.
func (fs *HomePosixFS) Shutdown(ctx context.Context) error {
	return fs.pool.Shutdown(ctx)
}

func (fs *HomePosixFS) delegateFS(target *ResolvedTarget) storage.FS {
	if fs.disabledSpaces {
		if ds, ok := target.FS.(storage.SpaceDisabledListableFS); ok {
			return ds.WithDisabledSpaces()
		}
	}
	return target.FS
}

func (fs *HomePosixFS) resolveForContext(ctx context.Context) (*ResolvedTarget, error) {
	userUUID := userUUIDFromContext(ctx)
	if userUUID == "" {
		return nil, errtypes.UserRequired("homefs: user required in context")
	}
	return fs.pool.ResolveLocation(ctx, userUUID)
}

func (fs *HomePosixFS) resolveForReference(ctx context.Context, ref *provider.Reference) (*ResolvedTarget, error) {
	if ref != nil {
		if rid := ref.GetResourceId(); rid != nil {
			sid := rid.GetSpaceId()
			if sid == "" {
				sid = rid.GetOpaqueId()
			}
			if sid != "" {
				// (1) known shared workspaces route to the default location.
				if fs.pool.IsSharedSpace(sid) {
					return fs.pool.ResolveSharedLocation(ctx)
				}
				// (2) known space -> owning user location.
				if u, ok := fs.pool.LookupUserBySpace(sid); ok {
					return fs.pool.ResolveLocation(ctx, u)
				}
				// (3) cold start: the space directory exists under shared/workspaces on disk.
				if target, ok := fs.pool.coldSharedSpaceTarget(ctx, sid); ok {
					return target, nil
				}
			}
		}
		// (4) path-based routing: homes/<user_uuid> or shared/workspaces/<space_id>.
		if p := ref.GetPath(); p != "" {
			if sid := sharedSpaceIDFromPath(p); sid != "" {
				target, err := fs.pool.ResolveSharedLocation(ctx)
				if err != nil {
					return nil, err
				}
				fs.pool.RecordSharedSpace(sid)
				return target, nil
			}
			if u := userUUIDFromPath(p); u != "" {
				return fs.pool.ResolveLocation(ctx, u)
			}
		}
	}
	// (5) fall back to the context user.
	userUUID := userUUIDFromContext(ctx)
	if userUUID == "" {
		return nil, errtypes.UserRequired("homefs: user required to resolve storage location")
	}
	return fs.pool.ResolveLocation(ctx, userUUID)
}

func (fs *HomePosixFS) resolveForWrite(ctx context.Context, ref *provider.Reference) (*ResolvedTarget, error) {
	target, err := fs.resolveForReference(ctx, ref)
	if err != nil {
		return nil, err
	}
	if target.ReadOnly {
		return nil, errtypes.PermissionDenied(DefaultReadOnlyMessage)
	}
	return target, nil
}

func (fs *HomePosixFS) userUUIDForSpaceFilters(ctx context.Context, filters []*provider.ListStorageSpacesRequest_Filter) string {
	for _, f := range filters {
		if f == nil {
			continue
		}
		switch f.Type {
		case provider.ListStorageSpacesRequest_Filter_TYPE_USER:
			if id := strings.TrimSpace(f.GetUser().GetOpaqueId()); id != "" {
				return id
			}
		case provider.ListStorageSpacesRequest_Filter_TYPE_OWNER:
			if id := strings.TrimSpace(f.GetOwner().GetOpaqueId()); id != "" {
				return id
			}
		case provider.ListStorageSpacesRequest_Filter_TYPE_ID:
			if sid := strings.TrimSpace(f.GetId().GetOpaqueId()); sid != "" {
				if u, ok := fs.pool.LookupUserBySpace(sid); ok {
					return u
				}
			}
		}
	}
	return userUUIDFromContext(ctx)
}

func userUUIDFromContext(ctx context.Context) string {
	if u, ok := ctxpkg.ContextGetUser(ctx); ok && u.GetId() != nil {
		return strings.TrimSpace(u.GetId().GetOpaqueId())
	}
	return ""
}

// isServiceUser reports whether the context user is a service (machine) account.
func isServiceUser(ctx context.Context) bool {
	u, ok := ctxpkg.ContextGetUser(ctx)
	return ok && u.GetId() != nil && u.GetId().GetType() == userpb.UserType_USER_TYPE_SERVICE
}

// userUUIDFromPath matches the C-3 personal layout `homes/<canonical_uuid>(/...)?`.
func userUUIDFromPath(rawPath string) string {
	trimmed := strings.TrimPrefix(strings.TrimSpace(rawPath), "/")
	parts := strings.Split(trimmed, "/")
	if len(parts) >= 2 && parts[0] == "homes" && len(parts[1]) == 36 {
		if parsed, err := uuid.Parse(parts[1]); err == nil && strings.EqualFold(parts[1], parsed.String()) {
			return parsed.String()
		}
	}
	return ""
}

// sharedSpaceIDFromPath matches the C-3 shared layout `shared/workspaces/<space_id>(/...)?`.
func sharedSpaceIDFromPath(rawPath string) string {
	trimmed := strings.TrimPrefix(strings.TrimSpace(rawPath), "/")
	parts := strings.Split(trimmed, "/")
	if len(parts) >= 3 && parts[0] == "shared" && parts[1] == "workspaces" && isValidSpaceIDSegment(parts[2]) {
		return parts[2]
	}
	return ""
}
