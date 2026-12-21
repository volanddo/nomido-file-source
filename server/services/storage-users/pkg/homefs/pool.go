package homefs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/opencloud-eu/reva/v3/pkg/events"
	"github.com/opencloud-eu/reva/v3/pkg/storage"
	"github.com/opencloud-eu/reva/v3/pkg/storage/fs/posix/idcache"
	"github.com/opencloud-eu/reva/v3/pkg/storage/fs/registry"
	"github.com/opencloud-eu/reva/v3/pkg/storage/pkg/decomposedfs/metadata/prefixes"
	"github.com/opencloud-eu/reva/v3/pkg/storagespace"
	"github.com/pkg/xattr"
	"github.com/rs/zerolog"
	"golang.org/x/sync/singleflight"

	"github.com/opencloud-eu/opencloud/pkg/nomidohome"
)

const (
	// DriverName is the Reva storage driver name registered for multi-location Home POSIX storage.
	DriverName = "homeposix"
	// DefaultPersonalSpacePathTemplate lays out each user's personal space under /storage/<loc>/homes/<user_uuid> (C-3).
	DefaultPersonalSpacePathTemplate = "homes/{{.User.Id.OpaqueId}}"
	// GeneralSpacePathTemplate lays out shared/project workspaces under /storage/<default_loc>/shared/workspaces/<space_id> (C-3).
	GeneralSpacePathTemplate = "shared/workspaces/{{.SpaceId}}"
	// DefaultReadOnlyMessage is returned for mutating operations while a location is read-only during migration.
	DefaultReadOnlyMessage = "storage location read-only during migration"
)

func init() { registry.Register(DriverName, NewDefault) }

// DriverFactory constructs a Reva storage.FS for a single location configuration map. The returned
// id cache (when non-nil) lets the pool prime space-root entries that Reva scans skip under homes/.
type DriverFactory func(cfg map[string]any, stream events.Stream, log *zerolog.Logger) (storage.FS, *idcache.IDCache, error)

// PoolOption configures a Pool.
type PoolOption func(*Pool)

// WithDriverFactory overrides the underlying per-location POSIX driver constructor.
func WithDriverFactory(fn DriverFactory) PoolOption {
	return func(p *Pool) {
		if fn != nil {
			p.driverFactory = fn
		}
	}
}

// ResolvedTarget holds the resolved per-location storage.FS and metadata for a user or the shared workspaces root.
type ResolvedTarget struct {
	FS         storage.FS
	LocationID string
	Root       string
	UserUUID   string
	ReadOnly   bool
	Shared     bool
}

type warmupCapableFS interface {
	WarmupIDCache(root string, assimilate, onlyDirty bool) error
}

// Pool lazily manages per-location Reva posix storage.FS instances and user/space routing state.
type Pool struct {
	resolver        nomidohome.StorageResolver
	sharedResolver  nomidohome.SharedStorageResolver
	baseCfg         map[string]any
	stream          events.Stream
	log             *zerolog.Logger
	driverFactory   DriverFactory
	locSF, warmSF   singleflight.Group
	sharedSF        singleflight.Group
	unregisterMove  func()
	mu              sync.RWMutex
	locations       map[string]storage.FS
	locIDCaches     map[string]*idcache.IDCache
	spaceToUser     map[string]string
	userToSpaces    map[string]map[string]struct{}
	warmedUserLoc   map[string]bool
	needsAssimilate map[string]bool
	sharedSpaces    map[string]struct{}
	warmedShared    bool
	sharedTarget    *ResolvedTarget
}

// NewPool creates a location pool backed by resolver and registers a synchronous move handler.
func NewPool(resolver nomidohome.StorageResolver, baseCfg map[string]any, stream events.Stream, log *zerolog.Logger, opts ...PoolOption) (*Pool, error) {
	if resolver == nil {
		return nil, errors.New("homefs: storage resolver must not be nil")
	}
	if log == nil {
		l := zerolog.Nop()
		log = &l
	}
	p := &Pool{
		resolver: resolver, baseCfg: cloneConfigMap(baseCfg), stream: stream, log: log,
		driverFactory: PosixDriverFactory, locations: make(map[string]storage.FS),
		locIDCaches: make(map[string]*idcache.IDCache),
		spaceToUser: make(map[string]string), userToSpaces: make(map[string]map[string]struct{}),
		warmedUserLoc: make(map[string]bool), needsAssimilate: make(map[string]bool),
		sharedSpaces: make(map[string]struct{}),
	}
	if sr, ok := resolver.(nomidohome.SharedStorageResolver); ok {
		p.sharedResolver = sr
	}
	for _, opt := range opts {
		if opt != nil {
			opt(p)
		}
	}
	p.unregisterMove = nomidohome.RegisterMoveHandler(p.OnHomeMoved)
	return p, nil
}

// ResolveLocation resolves userUUID via :7781, initializes the location FS, and ensures/assimilates the user directory.
func (p *Pool) ResolveLocation(ctx context.Context, userUUID string) (*ResolvedTarget, error) {
	st, err := p.resolver.Resolve(ctx, userUUID)
	if err != nil {
		return nil, err
	}
	locFS, err := p.getOrCreateLocationFS(st.LocationID, st.Root)
	if err != nil {
		return nil, err
	}
	if err := p.ensureUserSpace(ctx, locFS, st); err != nil {
		return nil, err
	}
	return &ResolvedTarget{FS: locFS, LocationID: st.LocationID, Root: st.Root, UserUUID: st.UserUUID, ReadOnly: st.ReadOnly}, nil
}

// OnHomeMoved invalidates cached resolution and space mappings for userUUID and flags the user for assimilation.
func (p *Pool) OnHomeMoved(_ context.Context, userUUID string) error {
	key := strings.ToLower(strings.TrimSpace(userUUID))
	if key == "" {
		return nomidohome.ErrInvalidUserUUID
	}
	p.resolver.Invalidate(userUUID)
	if p.sharedResolver != nil {
		p.sharedResolver.InvalidateShared()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for sid := range p.userToSpaces[key] {
		delete(p.spaceToUser, sid)
	}
	delete(p.userToSpaces, key)
	for k := range p.warmedUserLoc {
		if strings.HasSuffix(k, "\x00"+key) {
			delete(p.warmedUserLoc, k)
		}
	}
	p.needsAssimilate[key] = true
	p.sharedTarget = nil
	p.warmedShared = false
	return nil
}

// ResolveSharedLocation resolves the default location's shared workspaces root via C-2 and caches the target.
func (p *Pool) RecordSpaceUser(spaceID, userUUID string) {
	key, raw, norm := strings.ToLower(strings.TrimSpace(userUUID)), strings.TrimSpace(spaceID), normalizeSpaceID(spaceID)
	if key == "" || (raw == "" && norm == "") {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.userToSpaces[key] == nil {
		p.userToSpaces[key] = make(map[string]struct{})
	}
	for _, id := range []string{raw, norm} {
		if id != "" {
			p.spaceToUser[id] = key
			p.userToSpaces[key][id] = struct{}{}
		}
	}
}

// LookupUserBySpace returns the owning userUUID previously observed for spaceID.
func (p *Pool) LookupUserBySpace(spaceID string) (string, bool) {
	raw, norm := strings.TrimSpace(spaceID), normalizeSpaceID(spaceID)
	p.mu.RLock()
	defer p.mu.RUnlock()
	if u, ok := p.spaceToUser[raw]; ok {
		return u, true
	}
	if norm != "" && norm != raw {
		if u, ok := p.spaceToUser[norm]; ok {
			return u, true
		}
	}
	return "", false
}

// Shutdown unregisters move handlers and shuts down every initialized location FS.
func (p *Pool) Shutdown(ctx context.Context) error {
	if p.unregisterMove != nil {
		p.unregisterMove()
	}
	p.mu.Lock()
	instances := make([]storage.FS, 0, len(p.locations))
	for _, fs := range p.locations {
		instances = append(instances, fs)
	}
	p.locations = make(map[string]storage.FS)
	p.locIDCaches = make(map[string]*idcache.IDCache)
	p.mu.Unlock()
	var errs []error
	for _, fs := range instances {
		if err := fs.Shutdown(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (p *Pool) getOrCreateLocationFS(locID, root string) (storage.FS, error) {
	p.mu.RLock()
	if fs, ok := p.locations[locID]; ok {
		p.mu.RUnlock()
		return fs, nil
	}
	p.mu.RUnlock()
	v, err, _ := p.locSF.Do(locID, func() (any, error) {
		p.mu.RLock()
		if fs, ok := p.locations[locID]; ok {
			p.mu.RUnlock()
			return fs, nil
		}
		p.mu.RUnlock()
		fs, idc, err := p.driverFactory(p.locationConfig(locID, root), p.stream, p.log)
		if err != nil {
			return nil, fmt.Errorf("homefs: init location %q (%s): %w", locID, root, err)
		}
		p.mu.Lock()
		p.locations[locID] = fs
		if idc != nil {
			p.locIDCaches[locID] = idc
		}
		p.mu.Unlock()
		return fs, nil
	})
	if err != nil {
		return nil, err
	}
	return v.(storage.FS), nil
}

// primeSpaceRoot writes the space-root entry into the location's id cache. Reva scans skip space
// roots that sit directly under the personal/shared base dir, so moved or pre-created roots under
// homes/<user_uuid>/ must be primed explicitly.
func (p *Pool) ensureUserSpace(ctx context.Context, locFS storage.FS, st *nomidohome.UserStorage) error {
	key, locKey := strings.ToLower(st.UserUUID), st.LocationID+"\x00"+strings.ToLower(st.UserUUID)
	p.mu.RLock()
	warmed := p.warmedUserLoc[locKey] && !p.needsAssimilate[key]
	p.mu.RUnlock()
	if warmed {
		return nil
	}
	_, err, _ := p.warmSF.Do(locKey, func() (any, error) {
		// C-3 unified layout: the personal space root is <loc>/homes/<user_uuid>.
		userSpacePath := filepath.Join(st.Root, "homes", st.UserUUID)
		if !st.ReadOnly {
			if err := os.MkdirAll(filepath.Dir(userSpacePath), 0o751); err != nil {
				return nil, fmt.Errorf("homefs: create homes dir %s: %w", filepath.Dir(userSpacePath), err)
			}
		}
		if info, statErr := os.Stat(userSpacePath); statErr == nil && info.IsDir() {
			if !st.ReadOnly {
				if _, xerr := xattr.Get(userSpacePath, prefixes.SpaceIDAttr); xerr != nil {
					if err := p.initPrecreatedPersonalSpace(ctx, st, userSpacePath); err != nil {
						return nil, err
					}
				}
			}
			p.syncMovedSpaceIndex(ctx, st.LocationID, st.Root, userSpacePath, st.UserUUID, st.ReadOnly)
			if w, ok := locFS.(warmupCapableFS); ok {
				if hasNonWritableSubdir(userSpacePath) {
					// Reva's walk sets the dirty xattr on every directory, which fails with EACCES
					// on un-assimilated 02750/0751 subtrees (photos/, apps/, apps/vault/) — E5.
					// Skip the warmup: the space root is primed above and the read-only subtree
					// bridge serves those entries without xattr.Set.
					p.log.Warn().Str("path", userSpacePath).Msg("homefs: skipping id-cache warmup, read-only subtrees present (served by ro-subtree bridge)")
				} else if err := w.WarmupIDCache(userSpacePath, !st.ReadOnly, false); err != nil {
					return nil, fmt.Errorf("homefs: warmup id cache %s: %w", userSpacePath, err)
				}
			}
		}
		if !st.ReadOnly {
			p.mu.Lock()
			p.warmedUserLoc[locKey] = true
			delete(p.needsAssimilate, key)
			p.mu.Unlock()
		}
		return nil, nil
	})
	return err
}

// initPrecreatedPersonalSpace adopts a Home-pre-created `homes/<user_uuid>/` directory as the user's
// personal space root by writing the decomposedfs space xattrs and updating the space indexes.
// The personal space id is the user UUID, so CreateStorageSpace can look it up on AlreadyExists.
func (p *Pool) locationConfig(locID, root string) map[string]any {
	cfg := cloneConfigMap(p.baseCfg)
	cfg["root"] = root
	cfg["personalspacepath_template"] = DefaultPersonalSpacePathTemplate
	cfg["generalspacepath_template"] = GeneralSpacePathTemplate
	if idc, ok := cfg["idcache"].(map[string]any); ok {
		cloned := maps.Clone(idc)
		baseDB, _ := cloned["cache_database"].(string)
		if baseDB == "" {
			baseDB = "homefs"
		}
		cloned["cache_database"] = baseDB + "_" + sanitizeBucketPart(locID)
		cfg["idcache"] = cloned
	}
	return cfg
}

func cloneConfigMap(src map[string]any) map[string]any {
	dst := make(map[string]any, len(src))
	for k, v := range src {
		if sub, ok := v.(map[string]any); ok {
			dst[k] = cloneConfigMap(sub)
			continue
		}
		dst[k] = v
	}
	return dst
}

func sanitizeBucketPart(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if ch := s[i]; (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_' || ch == '-' {
			b.WriteByte(ch)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

func normalizeSpaceID(raw string) string {
	if trimmed := strings.TrimSpace(raw); trimmed != "" {
		if _, spaceID, _, err := storagespace.SplitID(trimmed); err == nil && spaceID != "" {
			return spaceID
		}
		return trimmed
	}
	return ""
}

// isValidSpaceIDSegment validates a single shared-workspaces path segment (no traversal, no separators).
func isValidSpaceIDSegment(s string) bool {
	if s == "" || s == "." || s == ".." || len(s) > 255 {
		return false
	}
	if strings.ContainsAny(s, "/\\\x00") || strings.Contains(s, "..") {
		return false
	}
	return true
}

// hasNonWritableSubdir reports whether any directory below root is not writable by this process,
// meaning Reva's xattr-setting walk cannot traverse it (E5).
