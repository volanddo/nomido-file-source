package nomidohome

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"time"
)

const (
	// sharedStorageEndpoint is the C-2 unpublished Home endpoint for the shared workspaces root.
	sharedStorageEndpoint = "/internal/storage/shared"
	// sharedCacheKey is the singleflight/cache key for the shared workspaces root.
	sharedCacheKey = "\x00shared"
)

// ErrStorageNotReady indicates the Home internal API returned 503 STORAGE_NOT_READY (C-2).
var ErrStorageNotReady = errors.New("nomidohome: storage not ready")

// SharedStorage describes the default location's shared workspaces root (C-2).
type SharedStorage struct {
	LocationID     string `json:"location_id"`
	WorkspacesPath string `json:"workspaces_path"`
	Root           string `json:"-"`
	ReadOnly       bool   `json:"read_only"`
}

// SharedStorageResolver resolves and invalidates the shared workspaces root of the default location.
type SharedStorageResolver interface {
	ResolveShared(ctx context.Context) (*SharedStorage, error)
	InvalidateShared()
}

var _ SharedStorageResolver = (*StorageClient)(nil)

type sharedCacheEntry struct {
	storage   SharedStorage
	expiresAt time.Time
}

// ResolveShared fetches, validates and TTL-caches GET /internal/storage/shared (C-2) with singleflight
// coalescing; errors are never cached.
func (c *StorageClient) ResolveShared(ctx context.Context) (*SharedStorage, error) {
	if cached, ok := c.getCachedShared(); ok {
		return cached, nil
	}
	v, err, _ := c.sf.Do(sharedCacheKey, func() (any, error) {
		if cached, ok := c.getCachedShared(); ok {
			return cached, nil
		}
		c.mu.RLock()
		gen := c.sharedGen
		c.mu.RUnlock()
		resolved, err := c.fetchAndValidateShared(ctx)
		if err != nil {
			return nil, err
		}
		if c.cacheTTL > 0 {
			c.mu.Lock()
			if c.sharedGen == gen {
				c.shared = &sharedCacheEntry{storage: *resolved, expiresAt: c.now().Add(c.cacheTTL)}
			}
			c.mu.Unlock()
		}
		return resolved, nil
	})
	if err != nil {
		return nil, err
	}
	copyVal := *(v.(*SharedStorage))
	return &copyVal, nil
}

// InvalidateShared synchronously drops the cached shared root and prevents in-flight stale writes.
func (c *StorageClient) InvalidateShared() {
	c.mu.Lock()
	c.shared = nil
	c.sharedGen++
	c.mu.Unlock()
	c.sf.Forget(sharedCacheKey)
}

func (c *StorageClient) getCachedShared() (*SharedStorage, bool) {
	if c.cacheTTL <= 0 {
		return nil, false
	}
	now := c.now()
	c.mu.RLock()
	entry := c.shared
	c.mu.RUnlock()
	if entry == nil || !now.Before(entry.expiresAt) {
		return nil, false
	}
	copyVal := entry.storage
	return &copyVal, true
}

func (c *StorageClient) fetchAndValidateShared(ctx context.Context) (*SharedStorage, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+sharedStorageEndpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("nomidohome: build shared storage request: %w", err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("nomidohome: shared storage lookup failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, fmt.Errorf("nomidohome: shared storage lookup rejected redirect status %d", resp.StatusCode)
	}
	if resp.StatusCode == http.StatusForbidden {
		return nil, ErrInternalOnly
	}
	if resp.StatusCode == http.StatusServiceUnavailable {
		return nil, ErrStorageNotReady
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("nomidohome: shared storage lookup returned status %d", resp.StatusCode)
	}

	var payload SharedStorage
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxStorageResponseBytes)).Decode(&payload); err != nil {
		return nil, fmt.Errorf("nomidohome: decode shared storage response: %w", err)
	}
	if err := validateAndPopulateSharedStorage(&payload, c.allowedRootPrefix); err != nil {
		return nil, err
	}
	return &payload, nil
}

// validateAndPopulateSharedStorage enforces the C-2/C-3 layout
// `/storage/<default_location_id>/shared/workspaces` with a matching location_id.
func validateAndPopulateSharedStorage(st *SharedStorage, rootPrefix string) error {
	if !isValidLocationID(st.LocationID) {
		return fmt.Errorf("%w: invalid location_id %q", ErrInvalidStoragePath, st.LocationID)
	}
	rawPath := st.WorkspacesPath
	if rawPath == "" || rawPath != strings.TrimSpace(rawPath) || strings.ContainsAny(rawPath, "\\\x00") || strings.Contains(rawPath, "..") {
		return fmt.Errorf("%w: unsafe workspaces path %q", ErrInvalidStoragePath, rawPath)
	}
	if path.Clean(rawPath) != rawPath || !strings.HasPrefix(rawPath, rootPrefix+"/") {
		return fmt.Errorf("%w: workspaces path %q outside or uncleaned for %q", ErrInvalidStoragePath, rawPath, rootPrefix)
	}
	parts := strings.Split(strings.TrimPrefix(rawPath, rootPrefix+"/"), "/")
	if len(parts) != 3 || !isValidLocationID(parts[0]) || parts[1] != "shared" || parts[2] != "workspaces" {
		return fmt.Errorf("%w: invalid layout %q (want %s/<location_id>/shared/workspaces)", ErrInvalidStoragePath, rawPath, rootPrefix)
	}
	if parts[0] != st.LocationID {
		return fmt.Errorf("%w: workspaces path %q does not match location_id %q", ErrInvalidStoragePath, rawPath, st.LocationID)
	}
	st.Root = rootPrefix + "/" + parts[0]
	return nil
}
