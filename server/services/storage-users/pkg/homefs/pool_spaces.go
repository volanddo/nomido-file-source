package homefs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	userpb "github.com/cs3org/go-cs3apis/cs3/identity/user/v1beta1"
	ctxpkg "github.com/opencloud-eu/reva/v3/pkg/ctx"
	"github.com/opencloud-eu/reva/v3/pkg/storage"
	"github.com/opencloud-eu/reva/v3/pkg/storage/fs/posix/lookup"
	"github.com/opencloud-eu/reva/v3/pkg/storage/pkg/decomposedfs/metadata/prefixes"
	"github.com/opencloud-eu/reva/v3/pkg/storage/pkg/decomposedfs/spaceidindex"
	"github.com/opencloud-eu/reva/v3/pkg/utils"
	"github.com/pkg/xattr"

	"github.com/opencloud-eu/opencloud/pkg/nomidohome"
)

func (p *Pool) ResolveSharedLocation(ctx context.Context) (*ResolvedTarget, error) {
	if p.sharedResolver == nil {
		return nil, errors.New("homefs: shared storage resolver unavailable")
	}
	p.mu.RLock()
	if p.sharedTarget != nil {
		t := p.sharedTarget
		p.mu.RUnlock()
		return t, nil
	}
	p.mu.RUnlock()
	v, err, _ := p.sharedSF.Do("shared", func() (any, error) {
		p.mu.RLock()
		if p.sharedTarget != nil {
			t := p.sharedTarget
			p.mu.RUnlock()
			return t, nil
		}
		p.mu.RUnlock()
		st, err := p.sharedResolver.ResolveShared(ctx)
		if err != nil {
			return nil, err
		}
		locFS, err := p.getOrCreateLocationFS(st.LocationID, st.Root)
		if err != nil {
			return nil, err
		}
		if err := p.warmSharedLocation(locFS, st); err != nil {
			return nil, err
		}
		t := &ResolvedTarget{FS: locFS, LocationID: st.LocationID, Root: st.Root, ReadOnly: st.ReadOnly, Shared: true}
		p.mu.Lock()
		p.sharedTarget = t
		p.warmedShared = true
		p.mu.Unlock()
		return t, nil
	})
	if err != nil {
		return nil, err
	}
	return v.(*ResolvedTarget), nil
}

// warmSharedLocation makes sure the C-3 `shared/workspaces` skeleton exists on the default location.
func (p *Pool) warmSharedLocation(locFS storage.FS, st *nomidohome.SharedStorage) error {
	workspacesPath := filepath.Join(st.Root, "shared", "workspaces")
	if _, err := os.Stat(workspacesPath); err == nil {
		return nil
	}
	if st.ReadOnly {
		return nil
	}
	if err := os.MkdirAll(filepath.Join(st.Root, "shared"), 0o751); err != nil {
		return fmt.Errorf("homefs: create shared dir %s: %w", filepath.Join(st.Root, "shared"), err)
	}
	if err := os.Mkdir(workspacesPath, 0o2770); err != nil && !os.IsExist(err) {
		return fmt.Errorf("homefs: create workspaces dir %s: %w", workspacesPath, err)
	}
	return nil
}

// RecordSharedSpace caches a spaceID as living on the default location's shared workspaces root.
func (p *Pool) RecordSharedSpace(spaceID string) {
	raw, norm := strings.TrimSpace(spaceID), normalizeSpaceID(spaceID)
	if raw == "" && norm == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, id := range []string{raw, norm} {
		if id != "" && isValidSpaceIDSegment(id) {
			p.sharedSpaces[id] = struct{}{}
		}
	}
}

// IsSharedSpace reports whether spaceID is known to live on the shared workspaces root.
func (p *Pool) IsSharedSpace(spaceID string) bool {
	raw, norm := strings.TrimSpace(spaceID), normalizeSpaceID(spaceID)
	p.mu.RLock()
	defer p.mu.RUnlock()
	if _, ok := p.sharedSpaces[raw]; ok {
		return true
	}
	if norm != "" && norm != raw {
		if _, ok := p.sharedSpaces[norm]; ok {
			return true
		}
	}
	return false
}

// coldSharedSpaceTarget returns the shared target when spaceID exists on disk under shared/workspaces (cold start).
func (p *Pool) coldSharedSpaceTarget(ctx context.Context, spaceID string) (*ResolvedTarget, bool) {
	norm := normalizeSpaceID(spaceID)
	if !isValidSpaceIDSegment(norm) {
		return nil, false
	}
	target, err := p.ResolveSharedLocation(ctx)
	if err != nil {
		return nil, false
	}
	diskPath := filepath.Join(target.Root, "shared", "workspaces", norm)
	if info, err := os.Lstat(diskPath); err == nil && info.IsDir() {
		p.RecordSharedSpace(norm)
		return target, true
	}
	return nil, false
}

// RecordSpaceUser caches the spaceID -> userUUID mapping for reference-only operations.
func (p *Pool) primeSpaceRoot(ctx context.Context, locID, spaceID, rootPath string) {
	if spaceID == "" || rootPath == "" {
		return
	}
	p.mu.RLock()
	idc := p.locIDCaches[locID]
	p.mu.RUnlock()
	if idc == nil {
		return
	}
	if err := idc.Set(ctx, spaceID, spaceID, rootPath); err != nil {
		p.log.Warn().Err(err).Str("location", locID).Str("spaceID", spaceID).Msg("homefs: could not prime space root id cache")
	}
}

func (p *Pool) initPrecreatedPersonalSpace(ctx context.Context, st *nomidohome.UserStorage, userSpacePath string) error {
	spaceID := st.UserUUID
	ownerID, ownerIDP := st.UserUUID, ""
	ownerType := userpb.UserType_USER_TYPE_PRIMARY
	if u, ok := ctxpkg.ContextGetUser(ctx); ok && u.GetId() != nil && strings.EqualFold(u.GetId().GetOpaqueId(), st.UserUUID) {
		ownerID = u.GetId().GetOpaqueId()
		ownerIDP = u.GetId().GetIdp()
		ownerType = u.GetId().GetType()
	}
	attrs := map[string]string{
		prefixes.IDAttr:          spaceID,
		prefixes.SpaceIDAttr:     spaceID,
		prefixes.OwnerIDAttr:     ownerID,
		prefixes.OwnerIDPAttr:    ownerIDP,
		prefixes.OwnerTypeAttr:   utils.UserTypeToString(ownerType),
		prefixes.PropagationAttr: "1",
		prefixes.NameAttr:        st.UserUUID,
		prefixes.SpaceNameAttr:   st.UserUUID,
		prefixes.TreesizeAttr:    "0",
		prefixes.SpaceTypeAttr:   "personal",
	}
	for attr, val := range attrs {
		if err := xattr.Set(userSpacePath, attr, []byte(val)); err != nil {
			return fmt.Errorf("homefs: init pre-created personal space %s: set %s: %w", userSpacePath, attr, err)
		}
	}
	// Prime the location id cache for the adopted space root (scans skip it under homes/).
	p.primeSpaceRoot(ctx, st.LocationID, spaceID, userSpacePath)
	// Update the space indexes (by-type/personal and by-user-id/<owner>) and record space -> user.
	idxRoot := filepath.Join(st.Root, lookup.IndexesDir)
	for _, spec := range []struct{ dir, key string }{
		{"by-type", "personal"},
		{"by-user-id", ownerSafeKey(ctx, userSpacePath, st.UserUUID)},
	} {
		idx := spaceidindex.New(idxRoot, spec.dir)
		if err := idx.Init(); err == nil {
			_ = idx.Add(spec.key, spaceID, spaceID)
		}
	}
	p.RecordSpaceUser(spaceID, st.UserUUID)
	return nil
}

func (p *Pool) syncMovedSpaceIndex(ctx context.Context, locID, locRoot, userSpacePath, userUUID string, readOnly bool) {
	spaceIDBytes, err := xattr.Get(userSpacePath, prefixes.SpaceIDAttr)
	if err != nil || len(spaceIDBytes) == 0 {
		return
	}
	spaceID := string(spaceIDBytes)
	p.RecordSpaceUser(spaceID, userUUID)
	// Reva scans skip space roots directly under homes/, so prime the location id cache explicitly.
	p.primeSpaceRoot(ctx, locID, spaceID, userSpacePath)
	if readOnly {
		return
	}
	idxRoot := filepath.Join(locRoot, lookup.IndexesDir)
	for _, spec := range []struct{ dir, key string }{{"by-type", "personal"}, {"by-user-id", ownerSafeKey(ctx, userSpacePath, userUUID)}} {
		idx := spaceidindex.New(idxRoot, spec.dir)
		if err := idx.Init(); err == nil {
			_ = idx.Add(spec.key, spaceID, spaceID)
		}
	}
}

func ownerSafeKey(ctx context.Context, userSpacePath, userUUID string) string {
	if u, ok := ctxpkg.ContextGetUser(ctx); ok && u.GetId() != nil && strings.EqualFold(u.GetId().GetOpaqueId(), userUUID) {
		return utils.NewFSSafeUserID(u.GetId()).SafeFilename()
	}
	idpBytes, _ := xattr.Get(userSpacePath, prefixes.OwnerIDPAttr)
	typeBytes, _ := xattr.Get(userSpacePath, prefixes.OwnerTypeAttr)
	ut := utils.UserTypeMap(string(typeBytes))
	if ut == userpb.UserType_USER_TYPE_INVALID {
		ut = userpb.UserType_USER_TYPE_PRIMARY
	}
	return utils.NewFSSafeUserID(&userpb.UserId{Idp: string(idpBytes), OpaqueId: userUUID, Type: ut}).SafeFilename()
}

func hasNonWritableSubdir(root string) bool {
	found := false
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			found = true
			return nil
		}
		if path == root {
			return nil
		}
		if !d.IsDir() {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return nil
		}
		if !isProcessWritable(&ResolvedTarget{}, info) {
			found = true
			return filepath.SkipDir
		}
		return nil
	})
	return found
}
