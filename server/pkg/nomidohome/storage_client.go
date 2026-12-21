package nomidohome

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/singleflight"
)

const (
	defaultStorageRootPrefix = "/storage"
	defaultStorageCacheTTL   = 5 * time.Minute
	defaultHTTPTimeout       = 5 * time.Second
	maxStorageResponseBytes  = 64 * 1024
)

var (
	// ErrUnknownUser indicates the Home internal API returned 404 for the requested user.
	ErrUnknownUser = errors.New("nomidohome: unknown user")
	// ErrInvalidUserUUID indicates a malformed or non-canonical user UUID.
	ErrInvalidUserUUID = errors.New("nomidohome: invalid user uuid")
	// ErrInvalidStoragePath indicates an unsafe or unexpected storage path from Home.
	ErrInvalidStoragePath = errors.New("nomidohome: invalid storage path")
	// ErrInternalOnly indicates the Home internal API rejected a non-internal caller (C-1/C-2 403 INTERNAL_ONLY).
	ErrInternalOnly = errors.New("nomidohome: internal endpoint forbidden")
)

// UserStorage describes a user's active storage location resolved from Nomidocloud Home (C-1).
type UserStorage struct {
	Path       string `json:"path"`
	AppPath    string `json:"app_path,omitempty"`
	LocationID string `json:"-"`
	Root       string `json:"-"`
	UserUUID   string `json:"-"`
	ReadOnly   bool   `json:"read_only"`
	QuotaBytes *int64 `json:"quota_bytes,omitempty"`
}

// StorageResolver resolves and invalidates per-user Home storage locations.
type StorageResolver interface {
	Resolve(ctx context.Context, userUUID string) (*UserStorage, error)
	Invalidate(userUUID string)
}

// ClientOption configures a StorageClient.
type ClientOption func(*StorageClient) error

// WithHTTPClient sets the underlying HTTP client transport/timeout while preserving no-redirect enforcement.
func WithHTTPClient(client *http.Client) ClientOption {
	return func(c *StorageClient) error { c.httpClient = buildNoRedirectHTTPClient(client); return nil }
}

// WithCacheTTL overrides the storage resolution cache TTL (0 disables caching).
func WithCacheTTL(ttl time.Duration) ClientOption {
	return func(c *StorageClient) error {
		if ttl < 0 {
			return fmt.Errorf("cache TTL must be non-negative: %v", ttl)
		}
		c.cacheTTL = ttl
		return nil
	}
}

// WithAllowedRootPrefix overrides the allowed storage root prefix (defaults to "/storage").
func WithAllowedRootPrefix(prefix string) ClientOption {
	return func(c *StorageClient) error {
		cleaned, err := normalizeRootPrefix(prefix)
		if err != nil {
			return err
		}
		c.allowedRootPrefix = cleaned
		return nil
	}
}

// WithNow overrides the clock function used for cache expiration.
func WithNow(now func() time.Time) ClientOption {
	return func(c *StorageClient) error {
		if now == nil {
			return errors.New("clock function must not be nil")
		}
		c.now = now
		return nil
	}
}

type cacheEntry struct {
	storage   UserStorage
	expiresAt time.Time
}

// StorageClient resolves user storage locations from the Home internal API with caching and singleflight.
type StorageClient struct {
	baseURL, allowedRootPrefix string
	cacheTTL                   time.Duration
	httpClient                 *http.Client
	now                        func() time.Time

	mu          sync.RWMutex
	cache       map[string]cacheEntry
	generations map[string]uint64
	shared      *sharedCacheEntry
	sharedGen   uint64
	sf          singleflight.Group
}

// NewStorageClient constructs a validated StorageClient targeting baseURL (e.g. "http://home:7781").
func NewStorageClient(baseURL string, opts ...ClientOption) (*StorageClient, error) {
	normalizedURL, err := validateHTTPURL("HOME_INTERNAL_URL", baseURL)
	if err != nil {
		return nil, err
	}
	c := &StorageClient{
		baseURL:           normalizedURL,
		allowedRootPrefix: defaultStorageRootPrefix,
		cacheTTL:          defaultStorageCacheTTL,
		httpClient:        buildNoRedirectHTTPClient(nil),
		now:               time.Now,
		cache:             make(map[string]cacheEntry),
		generations:       make(map[string]uint64),
	}
	for _, opt := range opts {
		if opt != nil {
			if err := opt(c); err != nil {
				return nil, err
			}
		}
	}
	return c, nil
}

// Resolve returns the user's storage path and read-only status, using a short TTL cache and singleflight.
func (c *StorageClient) Resolve(ctx context.Context, userUUID string) (*UserStorage, error) {
	return c.resolve(ctx, userUUID, "")
}

// ResolveWithApp resolves the user's storage including the app-specific sub path (C-1 `?app=<app_id>`).
func (c *StorageClient) ResolveWithApp(ctx context.Context, userUUID, appID string) (*UserStorage, error) {
	if !isValidAppID(appID) {
		return nil, fmt.Errorf("%w: invalid app id %q", ErrInvalidStoragePath, appID)
	}
	return c.resolve(ctx, userUUID, appID)
}

func (c *StorageClient) resolve(ctx context.Context, userUUID, appID string) (*UserStorage, error) {
	if err := validateCanonicalUUID(userUUID); err != nil {
		return nil, err
	}
	key := strings.ToLower(userUUID)
	if appID != "" {
		key += "\x00app:" + appID
	}
	if cached, ok := c.getCached(key); ok {
		return cached, nil
	}
	v, err, _ := c.sf.Do(key, func() (any, error) {
		if cached, ok := c.getCached(key); ok {
			return cached, nil
		}
		c.mu.RLock()
		gen := c.generations[key]
		c.mu.RUnlock()
		resolved, err := c.fetchAndValidate(ctx, userUUID, appID)
		if err != nil {
			return nil, err
		}
		if c.cacheTTL > 0 {
			c.mu.Lock()
			if c.generations[key] == gen {
				c.cache[key] = cacheEntry{storage: *resolved, expiresAt: c.now().Add(c.cacheTTL)}
			}
			c.mu.Unlock()
		}
		return resolved, nil
	})
	if err != nil {
		return nil, err
	}
	copyVal := *(v.(*UserStorage))
	return &copyVal, nil
}

// Invalidate synchronously removes userUUID from the cache and prevents in-flight stale writes.
func (c *StorageClient) Invalidate(userUUID string) {
	key := strings.ToLower(strings.TrimSpace(userUUID))
	if key == "" {
		return
	}
	c.mu.Lock()
	for k := range c.cache {
		if k == key || strings.HasPrefix(k, key+"\x00") {
			delete(c.cache, k)
			c.generations[k]++
		}
	}
	delete(c.cache, key)
	c.generations[key]++
	c.mu.Unlock()
	c.sf.Forget(key)
}

func (c *StorageClient) getCached(key string) (*UserStorage, bool) {
	if c.cacheTTL <= 0 {
		return nil, false
	}
	now := c.now()
	c.mu.RLock()
	entry, ok := c.cache[key]
	c.mu.RUnlock()
	if !ok || !now.Before(entry.expiresAt) {
		return nil, false
	}
	copyVal := entry.storage
	return &copyVal, true
}

func (c *StorageClient) fetchAndValidate(ctx context.Context, userUUID, appID string) (*UserStorage, error) {
	endpoint := fmt.Sprintf("%s/internal/users/%s/storage", c.baseURL, url.PathEscape(userUUID))
	if appID != "" {
		endpoint += "?app=" + url.QueryEscape(appID)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("nomidohome: build storage request: %w", err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("nomidohome: storage lookup failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, fmt.Errorf("nomidohome: storage lookup rejected redirect status %d", resp.StatusCode)
	}
	if resp.StatusCode == http.StatusForbidden {
		return nil, ErrInternalOnly
	}
	if resp.StatusCode == http.StatusBadRequest {
		return nil, mapBadRequestError(resp)
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrUnknownUser
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("nomidohome: storage lookup returned status %d", resp.StatusCode)
	}

	var payload UserStorage
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxStorageResponseBytes)).Decode(&payload); err != nil {
		return nil, fmt.Errorf("nomidohome: decode storage response: %w", err)
	}
	if err := validateAndPopulateStoragePath(&payload, c.allowedRootPrefix, userUUID); err != nil {
		return nil, err
	}
	return &payload, nil
}

// mapBadRequestError maps C-1 `400 INVALID_UUID | INVALID_APP` to the matching sentinel error.
func mapBadRequestError(resp *http.Response) error {
	var body struct {
		Error string `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, maxStorageResponseBytes)).Decode(&body)
	if body.Error == "INVALID_UUID" {
		return fmt.Errorf("%w: %s", ErrInvalidUserUUID, body.Error)
	}
	return fmt.Errorf("%w: bad request %q", ErrInvalidStoragePath, body.Error)
}

// validateAndPopulateStoragePath enforces the C-1 unified layout `/storage/<location_id>/homes/<user_uuid>`
// (3 segments after the root prefix) and rejects legacy 2-segment `<location_id>/<user_uuid>` paths.
func validateAndPopulateStoragePath(st *UserStorage, rootPrefix, expectedUUID string) error {
	rawPath := st.Path
	if rawPath == "" || rawPath != strings.TrimSpace(rawPath) || strings.ContainsAny(rawPath, "\\\x00") || strings.Contains(rawPath, "..") {
		return fmt.Errorf("%w: unsafe path %q", ErrInvalidStoragePath, rawPath)
	}
	if path.Clean(rawPath) != rawPath || !strings.HasPrefix(rawPath, rootPrefix+"/") {
		return fmt.Errorf("%w: path %q outside or uncleaned for %q", ErrInvalidStoragePath, rawPath, rootPrefix)
	}
	parts := strings.Split(strings.TrimPrefix(rawPath, rootPrefix+"/"), "/")
	if len(parts) != 3 || !isValidLocationID(parts[0]) || parts[1] != "homes" {
		return fmt.Errorf("%w: invalid layout %q (want %s/<location_id>/homes/<user_uuid>)", ErrInvalidStoragePath, rawPath, rootPrefix)
	}
	if err := validateCanonicalUUID(parts[2]); err != nil || !strings.EqualFold(parts[2], expectedUUID) {
		return fmt.Errorf("%w: user uuid mismatch in %q", ErrInvalidStoragePath, rawPath)
	}
	if st.QuotaBytes != nil && *st.QuotaBytes < 0 {
		return fmt.Errorf("%w: negative quota_bytes %d", ErrInvalidStoragePath, *st.QuotaBytes)
	}
	if st.AppPath != "" {
		appPath := st.AppPath
		if appPath != strings.TrimSpace(appPath) || strings.ContainsAny(appPath, "\\\x00") || strings.Contains(appPath, "..") || path.Clean(appPath) != appPath {
			return fmt.Errorf("%w: unsafe app_path %q", ErrInvalidStoragePath, appPath)
		}
		if appPath != rawPath && !strings.HasPrefix(appPath, rawPath+"/") {
			return fmt.Errorf("%w: app_path %q outside home root %q", ErrInvalidStoragePath, appPath, rawPath)
		}
	}
	st.LocationID, st.Root, st.UserUUID = parts[0], rootPrefix+"/"+parts[0], parts[2]
	return nil
}

// isValidAppID validates a C-1 `?app=` query parameter value.
func isValidAppID(id string) bool {
	if id == "" || len(id) > 32 {
		return false
	}
	for i := 0; i < len(id); i++ {
		ch := id[i]
		if !((ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '-') {
			return false
		}
	}
	return id[0] >= 'a' && id[0] <= 'z'
}

func normalizeRootPrefix(prefix string) (string, error) {
	trimmed := strings.TrimSpace(prefix)
	if trimmed == "" || strings.ContainsAny(trimmed, "\\\x00") || strings.Contains(trimmed, "..") {
		return "", fmt.Errorf("%w: invalid root prefix %q", ErrInvalidStoragePath, prefix)
	}
	cleaned := strings.TrimRight(path.Clean(trimmed), "/")
	if !strings.HasPrefix(cleaned, "/") || cleaned == "" {
		return "", fmt.Errorf("%w: root prefix %q must be an absolute non-root path", ErrInvalidStoragePath, prefix)
	}
	return cleaned, nil
}

func isValidLocationID(id string) bool {
	if id == "" || id == "." || id == ".." || strings.Contains(id, "..") {
		return false
	}
	for i := 0; i < len(id); i++ {
		ch := id[i]
		if !((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '.' || ch == '_' || ch == '-') {
			return false
		}
	}
	return true
}

func validateCanonicalUUID(raw string) error {
	if len(raw) == 36 {
		if parsed, err := uuid.Parse(raw); err == nil && strings.EqualFold(raw, parsed.String()) {
			return nil
		}
	}
	return fmt.Errorf("%w: %q", ErrInvalidUserUUID, raw)
}

func buildNoRedirectHTTPClient(base *http.Client) *http.Client {
	c := &http.Client{Timeout: defaultHTTPTimeout}
	if base != nil {
		c.Transport = base.Transport
		if base.Timeout > 0 {
			c.Timeout = base.Timeout
		}
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return c
}

type registeredMoveHandler struct {
	id uint64
	fn func(ctx context.Context, userUUID string) error
}

var (
	moveHandlersMu     sync.RWMutex
	moveHandlersNextID uint64
	moveHandlers       []registeredMoveHandler
)

// RegisterMoveHandler registers a callback invoked synchronously when Home notifies of a user move.
func RegisterMoveHandler(fn func(ctx context.Context, userUUID string) error) (unregister func()) {
	if fn == nil {
		return func() {}
	}
	moveHandlersMu.Lock()
	moveHandlersNextID++
	id := moveHandlersNextID
	moveHandlers = append(moveHandlers, registeredMoveHandler{id: id, fn: fn})
	moveHandlersMu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			moveHandlersMu.Lock()
			for i, h := range moveHandlers {
				if h.id == id {
					moveHandlers = append(moveHandlers[:i], moveHandlers[i+1:]...)
					break
				}
			}
			moveHandlersMu.Unlock()
		})
	}
}

// NotifyHomeMoved validates userUUID and synchronously invokes all registered move handlers.
func NotifyHomeMoved(ctx context.Context, userUUID string) error {
	if err := validateCanonicalUUID(userUUID); err != nil {
		return err
	}
	moveHandlersMu.RLock()
	snapshot := make([]func(context.Context, string) error, len(moveHandlers))
	for i, h := range moveHandlers {
		snapshot[i] = h.fn
	}
	moveHandlersMu.RUnlock()

	var errs []error
	for _, fn := range snapshot {
		if err := fn(ctx, userUUID); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
