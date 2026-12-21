package homefs

import (
	"context"
	"errors"
	"io"
	"net/url"
	"strings"

	userpb "github.com/cs3org/go-cs3apis/cs3/identity/user/v1beta1"
	rpcv1beta1 "github.com/cs3org/go-cs3apis/cs3/rpc/v1beta1"
	provider "github.com/cs3org/go-cs3apis/cs3/storage/provider/v1beta1"
	"github.com/opencloud-eu/reva/v3/pkg/errtypes"
	"github.com/opencloud-eu/reva/v3/pkg/storage"
)

// isNotFoundErr reports whether err is a Reva NotFound error.
func isNotFoundErr(err error) bool {
	var nf errtypes.NotFound
	return errors.As(err, &nf)
}

func withReadFS[T any](fs *HomePosixFS, ctx context.Context, ref *provider.Reference, fn func(storage.FS) (T, error)) (T, error) {
	var zero T
	target, err := fs.resolveForReference(ctx, ref)
	if err != nil {
		return zero, err
	}
	return fn(fs.delegateFS(target))
}

func withWriteFS[T any](fs *HomePosixFS, ctx context.Context, ref *provider.Reference, fn func(storage.FS) (T, error)) (T, error) {
	var zero T
	target, err := fs.resolveForWrite(ctx, ref)
	if err != nil {
		return zero, err
	}
	return fn(fs.delegateFS(target))
}

func (fs *HomePosixFS) writeOp(ctx context.Context, ref *provider.Reference, fn func(storage.FS) error) error {
	target, err := fs.resolveForWrite(ctx, ref)
	if err != nil {
		return err
	}
	return fn(fs.delegateFS(target))
}

// ListStorageSpaces resolves the target user's location, delegates space listing, merges shared
// workspaces from the default location when it differs, and records space routing mappings.
func (fs *HomePosixFS) ListStorageSpaces(ctx context.Context, filter []*provider.ListStorageSpacesRequest_Filter, unrestricted bool) ([]*provider.StorageSpace, error) {
	userUUID := fs.userUUIDForSpaceFilters(ctx, filter)
	if userUUID == "" {
		return nil, errtypes.UserRequired("homefs: user required to list storage spaces")
	}
	userTarget, err := fs.pool.ResolveLocation(ctx, userUUID)
	if err != nil {
		return nil, err
	}

	// A TYPE_ID filter that targets a shared workspace only queries the default location.
	idTargetsShared := false
	typePersonalOnly := false
	for _, f := range filter {
		if f == nil {
			continue
		}
		switch f.Type {
		case provider.ListStorageSpacesRequest_Filter_TYPE_ID:
			if f.GetId() != nil && fs.pool.IsSharedSpace(f.GetId().GetOpaqueId()) {
				idTargetsShared = true
			}
		case provider.ListStorageSpacesRequest_Filter_TYPE_SPACE_TYPE:
			if f.GetSpaceType() == "personal" {
				typePersonalOnly = true
			}
		}
	}

	if idTargetsShared {
		sharedTarget, err := fs.pool.ResolveSharedLocation(ctx)
		if err != nil {
			return nil, err
		}
		spaces, err := fs.delegateFS(sharedTarget).ListStorageSpaces(ctx, filter, unrestricted)
		if err != nil {
			return nil, err
		}
		for _, sp := range spaces {
			fs.recordSharedSpace(sp)
		}
		return spaces, nil
	}

	spaces, err := fs.delegateFS(userTarget).ListStorageSpaces(ctx, filter, unrestricted)
	if err != nil {
		return nil, err
	}
	for _, sp := range spaces {
		fs.recordSpaceByType(sp, userTarget.UserUUID)
	}

	// Merge shared workspaces from the default location when it differs from the user's location.
	if !typePersonalOnly && fs.pool.sharedResolver != nil {
		if sharedTarget, serr := fs.pool.ResolveSharedLocation(ctx); serr == nil && sharedTarget.LocationID != userTarget.LocationID {
			if sharedSpaces, serr := fs.delegateFS(sharedTarget).ListStorageSpaces(ctx, filter, unrestricted); serr == nil {
				seen := make(map[string]struct{}, len(spaces))
				for _, sp := range spaces {
					if sp.GetId() != nil {
						seen[sp.GetId().GetOpaqueId()] = struct{}{}
					}
				}
				for _, sp := range sharedSpaces {
					id := sp.GetId().GetOpaqueId()
					if _, dup := seen[id]; dup {
						continue
					}
					seen[id] = struct{}{}
					spaces = append(spaces, sp)
					fs.recordSpaceByType(sp, userTarget.UserUUID)
				}
			}
		}
	}
	return spaces, nil
}

// recordSpaceByType records personal spaces as space -> user and everything else as shared.
func (fs *HomePosixFS) recordSpaceByType(sp *provider.StorageSpace, userUUID string) {
	if sp == nil {
		return
	}
	if sp.GetSpaceType() == "personal" {
		fs.recordSpaceUser(sp, userUUID)
		return
	}
	fs.recordSharedSpace(sp)
}

func (fs *HomePosixFS) recordSharedSpace(sp *provider.StorageSpace) {
	if sp == nil {
		return
	}
	if sp.GetId() != nil {
		fs.pool.RecordSharedSpace(sp.GetId().GetOpaqueId())
	}
	if sp.GetRoot() != nil {
		fs.pool.RecordSharedSpace(sp.GetRoot().GetSpaceId())
	}
}

// GetQuota delegates quota lookup to the resolved location FS.
func (fs *HomePosixFS) GetQuota(ctx context.Context, ref *provider.Reference) (uint64, uint64, uint64, error) {
	target, err := fs.resolveForReference(ctx, ref)
	if err != nil {
		return 0, 0, 0, err
	}
	return fs.delegateFS(target).GetQuota(ctx, ref)
}

// GetMD delegates metadata lookup to the resolved location FS, falling back to the bridge for
// un-assimilated subtree entries (photos/, apps/, ...).
func (fs *HomePosixFS) GetMD(ctx context.Context, ref *provider.Reference, mdKeys, fieldMask []string) (*provider.ResourceInfo, error) {
	ri, err := withReadFS(fs, ctx, ref, func(d storage.FS) (*provider.ResourceInfo, error) { return d.GetMD(ctx, ref, mdKeys, fieldMask) })
	if err == nil || !isNotFoundErr(err) {
		return ri, err
	}
	if bp, berr := fs.bridgePathForRef(ctx, ref); berr != nil {
		return nil, berr
	} else if bp != nil {
		bri, serr := bridgeStatDisk(bp)
		if serr == nil {
			return bri, nil
		}
		if !isNotFoundErr(serr) {
			return nil, serr
		}
	}
	return nil, err
}

// ListFolder delegates directory listing to the resolved location FS and merges un-assimilated
// bridge entries (deduplicated by name) so Reva-invisible subtrees stay listable.
func (fs *HomePosixFS) ListFolder(ctx context.Context, ref *provider.Reference, mdKeys, fieldMask []string) ([]*provider.ResourceInfo, error) {
	entries, err := withReadFS(fs, ctx, ref, func(d storage.FS) ([]*provider.ResourceInfo, error) {
		return d.ListFolder(ctx, ref, mdKeys, fieldMask)
	})
	if err != nil {
		if !isNotFoundErr(err) {
			return nil, err
		}
		if bp, berr := fs.bridgePathForRef(ctx, ref); berr != nil {
			return nil, berr
		} else if bp != nil {
			list, serr := bridgeListDisk(bp, nil)
			if serr == nil {
				return list, nil
			}
			if !isNotFoundErr(serr) {
				return nil, serr
			}
		}
		return nil, err
	}
	if bp, berr := fs.bridgePathForRef(ctx, ref); berr == nil && bp != nil {
		seen := make(map[string]struct{}, len(entries))
		for _, e := range entries {
			if e != nil {
				seen[e.GetName()] = struct{}{}
			}
		}
		if more, serr := bridgeListDisk(bp, seen); serr == nil {
			entries = append(entries, more...)
		}
	}
	return entries, nil
}

// Download delegates file download to the resolved location FS, falling back to the bridge for
// un-assimilated files.
func (fs *HomePosixFS) Download(ctx context.Context, ref *provider.Reference, openReaderfunc func(*provider.ResourceInfo) bool) (*provider.ResourceInfo, io.ReadCloser, error) {
	target, err := fs.resolveForReference(ctx, ref)
	if err != nil {
		return nil, nil, err
	}
	ri, rc, err := fs.delegateFS(target).Download(ctx, ref, openReaderfunc)
	if err == nil || !isNotFoundErr(err) {
		return ri, rc, err
	}
	if bp, berr := fs.bridgePathForRef(ctx, ref); berr != nil {
		return nil, nil, berr
	} else if bp != nil {
		bri, f, serr := bridgeOpenDisk(bp)
		if serr == nil {
			return bri, f, nil
		}
		if !isNotFoundErr(serr) {
			return nil, nil, serr
		}
	}
	return nil, nil, err
}

// GetPathByID delegates path resolution to the location FS associated with id; bridge ids decode directly.
func (fs *HomePosixFS) GetPathByID(ctx context.Context, id *provider.ResourceId) (string, error) {
	if id != nil && strings.HasPrefix(id.GetOpaqueId(), bridgeIDPrefix) {
		if rel, derr := decodeBridgeID(id.GetOpaqueId()); derr == nil {
			return rel, nil
		} else {
			return "", derr
		}
	}
	return withReadFS(fs, ctx, &provider.Reference{ResourceId: id}, func(d storage.FS) (string, error) { return d.GetPathByID(ctx, id) })
}

// CreateReference rejects writes when read_only is set and otherwise delegates reference creation.
func (fs *HomePosixFS) CreateReference(ctx context.Context, path string, targetURI *url.URL) error {
	return fs.writeOp(ctx, &provider.Reference{Path: path}, func(d storage.FS) error { return d.CreateReference(ctx, path, targetURI) })
}

// CreateDir rejects writes when read_only is set, serves un-assimilated bridge dirs directly on disk,
// and otherwise creates the directory on the resolved location FS.
// TouchFile rejects writes when read_only is set, serves un-assimilated bridge files directly on disk,
// and otherwise touches the file on the resolved location FS.
// Delete rejects writes when read_only is set and otherwise deletes the resource on the resolved location FS.
// Move rejects writes when either reference is on a read_only location or spans distinct locations;
// bridge-to-bridge moves happen directly on disk.
// MarkProcessing rejects writes when read_only is set and otherwise toggles processing state.
// CommitUpload rejects writes when read_only is set and otherwise commits the staged upload;
// bridge uploads are written directly to disk.
// PrepareUpload rejects writes when read_only is set and otherwise prepares an upload on the resolved location FS.
// RollbackUpload rejects writes when read_only is set and otherwise rolls back an upload on the resolved location FS.
// ListRevisions delegates revision listing to the resolved location FS.
func (fs *HomePosixFS) ListRevisions(ctx context.Context, ref *provider.Reference) ([]*provider.FileVersion, error) {
	return withReadFS(fs, ctx, ref, func(d storage.FS) ([]*provider.FileVersion, error) { return d.ListRevisions(ctx, ref) })
}

// DownloadRevision delegates revision download to the resolved location FS.
func (fs *HomePosixFS) DownloadRevision(ctx context.Context, ref *provider.Reference, key string, openReaderFunc func(*provider.ResourceInfo) bool) (*provider.ResourceInfo, io.ReadCloser, error) {
	target, err := fs.resolveForReference(ctx, ref)
	if err != nil {
		return nil, nil, err
	}
	return fs.delegateFS(target).DownloadRevision(ctx, ref, key, openReaderFunc)
}

// RestoreRevision rejects writes when read_only is set and otherwise restores a revision.
func (fs *HomePosixFS) RestoreRevision(ctx context.Context, ref *provider.Reference, key string) (*storage.RestoreRevisionResult, error) {
	return withWriteFS(fs, ctx, ref, func(d storage.FS) (*storage.RestoreRevisionResult, error) { return d.RestoreRevision(ctx, ref, key) })
}

// ListRecycle delegates recycle bin listing to the resolved location FS.
func (fs *HomePosixFS) ListRecycle(ctx context.Context, ref *provider.Reference, key, relativePath string) ([]*provider.RecycleItem, error) {
	return withReadFS(fs, ctx, ref, func(d storage.FS) ([]*provider.RecycleItem, error) {
		return d.ListRecycle(ctx, ref, key, relativePath)
	})
}

// RestoreRecycleItem rejects writes when read_only is set and otherwise restores a recycled item.
func (fs *HomePosixFS) RestoreRecycleItem(ctx context.Context, ref *provider.Reference, key, relativePath string, restoreRef *provider.Reference) (*storage.RestoreRecycleItemResult, error) {
	if restoreRef != nil {
		if _, err := fs.resolveForWrite(ctx, restoreRef); err != nil {
			return nil, err
		}
	}
	return withWriteFS(fs, ctx, ref, func(d storage.FS) (*storage.RestoreRecycleItemResult, error) {
		return d.RestoreRecycleItem(ctx, ref, key, relativePath, restoreRef)
	})
}

// PurgeRecycleItem rejects writes when read_only is set and otherwise purges a recycled item.
func (fs *HomePosixFS) PurgeRecycleItem(ctx context.Context, ref *provider.Reference, key, relativePath string) error {
	return fs.writeOp(ctx, ref, func(d storage.FS) error { return d.PurgeRecycleItem(ctx, ref, key, relativePath) })
}

// EmptyRecycle rejects writes when read_only is set and otherwise empties the recycle bin.
func (fs *HomePosixFS) EmptyRecycle(ctx context.Context, ref *provider.Reference) error {
	return fs.writeOp(ctx, ref, func(d storage.FS) error { return d.EmptyRecycle(ctx, ref) })
}

// AddGrant rejects writes when read_only is set and otherwise adds a grant.
func (fs *HomePosixFS) AddGrant(ctx context.Context, ref *provider.Reference, g *provider.Grant) error {
	return fs.writeOp(ctx, ref, func(d storage.FS) error { return d.AddGrant(ctx, ref, g) })
}

// DenyGrant rejects writes when read_only is set and otherwise denies a grant.
func (fs *HomePosixFS) DenyGrant(ctx context.Context, ref *provider.Reference, g *provider.Grantee) error {
	return fs.writeOp(ctx, ref, func(d storage.FS) error { return d.DenyGrant(ctx, ref, g) })
}

// RemoveGrant rejects writes when read_only is set and otherwise removes a grant.
func (fs *HomePosixFS) RemoveGrant(ctx context.Context, ref *provider.Reference, g *provider.Grant) error {
	return fs.writeOp(ctx, ref, func(d storage.FS) error { return d.RemoveGrant(ctx, ref, g) })
}

// UpdateGrant rejects writes when read_only is set and otherwise updates a grant.
func (fs *HomePosixFS) UpdateGrant(ctx context.Context, ref *provider.Reference, g *provider.Grant) error {
	return fs.writeOp(ctx, ref, func(d storage.FS) error { return d.UpdateGrant(ctx, ref, g) })
}

// ListGrants delegates grant listing to the resolved location FS.
func (fs *HomePosixFS) ListGrants(ctx context.Context, ref *provider.Reference) ([]*provider.Grant, error) {
	return withReadFS(fs, ctx, ref, func(d storage.FS) ([]*provider.Grant, error) { return d.ListGrants(ctx, ref) })
}

// SetArbitraryMetadata rejects writes when read_only is set and otherwise sets metadata.
func (fs *HomePosixFS) SetArbitraryMetadata(ctx context.Context, ref *provider.Reference, md *provider.ArbitraryMetadata) error {
	return fs.writeOp(ctx, ref, func(d storage.FS) error { return d.SetArbitraryMetadata(ctx, ref, md) })
}

// UnsetArbitraryMetadata rejects writes when read_only is set and otherwise removes metadata keys.
func (fs *HomePosixFS) UnsetArbitraryMetadata(ctx context.Context, ref *provider.Reference, keys []string) error {
	return fs.writeOp(ctx, ref, func(d storage.FS) error { return d.UnsetArbitraryMetadata(ctx, ref, keys) })
}

// AddLabel rejects writes when read_only is set and otherwise adds a label.
func (fs *HomePosixFS) AddLabel(ctx context.Context, ref *provider.Reference, userID *userpb.UserId, label string) error {
	return fs.writeOp(ctx, ref, func(d storage.FS) error { return d.AddLabel(ctx, ref, userID, label) })
}

// RemoveLabel rejects writes when read_only is set and otherwise removes a label.
func (fs *HomePosixFS) RemoveLabel(ctx context.Context, ref *provider.Reference, userID *userpb.UserId, label string) error {
	return fs.writeOp(ctx, ref, func(d storage.FS) error { return d.RemoveLabel(ctx, ref, userID, label) })
}

// GetLock delegates lock inspection to the resolved location FS.
func (fs *HomePosixFS) GetLock(ctx context.Context, ref *provider.Reference) (*provider.Lock, error) {
	return withReadFS(fs, ctx, ref, func(d storage.FS) (*provider.Lock, error) { return d.GetLock(ctx, ref) })
}

// SetLock rejects writes when read_only is set and otherwise acquires a lock.
func (fs *HomePosixFS) SetLock(ctx context.Context, ref *provider.Reference, lock *provider.Lock) (*storage.SetLockResult, error) {
	return withWriteFS(fs, ctx, ref, func(d storage.FS) (*storage.SetLockResult, error) { return d.SetLock(ctx, ref, lock) })
}

// RefreshLock rejects writes when read_only is set and otherwise refreshes a lock.
func (fs *HomePosixFS) RefreshLock(ctx context.Context, ref *provider.Reference, lock *provider.Lock, existingLockID string) error {
	return fs.writeOp(ctx, ref, func(d storage.FS) error { return d.RefreshLock(ctx, ref, lock, existingLockID) })
}

// Unlock rejects writes when read_only is set and otherwise unlocks the reference.
func (fs *HomePosixFS) Unlock(ctx context.Context, ref *provider.Reference, lock *provider.Lock) (*storage.UnlockResult, error) {
	return withWriteFS(fs, ctx, ref, func(d storage.FS) (*storage.UnlockResult, error) { return d.Unlock(ctx, ref, lock) })
}

// CreateStorageSpace routes project/shared workspaces to the default location's shared workspaces root,
// adopts pre-created personal `homes/<user_uuid>/` directories, and records space routing mappings.
func (fs *HomePosixFS) CreateStorageSpace(ctx context.Context, req *provider.CreateStorageSpaceRequest) (*provider.CreateStorageSpaceResponse, error) {
	userUUID := strings.TrimSpace(req.GetOwner().GetId().GetOpaqueId())
	if userUUID == "" {
		userUUID = userUUIDFromContext(ctx)
	}
	if userUUID == "" {
		return nil, errtypes.UserRequired("homefs: owner or user required to create storage space")
	}

	// Shared workspaces (project, ...) always live on the default location (C-2/C-3).
	if req.GetType() != "personal" {
		// Honor read_only on both the owner's location (home move) and the shared target.
		userTarget, err := fs.pool.ResolveLocation(ctx, userUUID)
		if err != nil {
			return nil, err
		}
		if userTarget.ReadOnly {
			return nil, errtypes.PermissionDenied(DefaultReadOnlyMessage)
		}
		target, err := fs.pool.ResolveSharedLocation(ctx)
		if err != nil {
			return nil, err
		}
		if target.ReadOnly {
			return nil, errtypes.PermissionDenied(DefaultReadOnlyMessage)
		}
		resp, err := fs.delegateFS(target).CreateStorageSpace(ctx, req)
		if err != nil {
			return nil, err
		}
		fs.recordSharedSpace(resp.GetStorageSpace())
		return resp, nil
	}

	// Personal spaces: reject non-self owners unless the caller is a service user.
	if ctxUser := userUUIDFromContext(ctx); ctxUser != "" && !strings.EqualFold(ctxUser, userUUID) && !isServiceUser(ctx) {
		return nil, errtypes.PermissionDenied("homefs: cannot create a personal space for another user")
	}
	target, err := fs.pool.ResolveLocation(ctx, userUUID)
	if err != nil {
		return nil, err
	}
	if target.ReadOnly {
		return nil, errtypes.PermissionDenied(DefaultReadOnlyMessage)
	}
	resp, err := fs.delegateFS(target).CreateStorageSpace(ctx, req)
	if err != nil {
		// A Home-pre-created homes/<user_uuid>/ initialized by ensureUserSpace exists on disk:
		// look the personal space up by its space id (the user UUID) and return it.
		var alreadyExists errtypes.AlreadyExists
		if errors.As(err, &alreadyExists) {
			spaces, lerr := fs.delegateFS(target).ListStorageSpaces(ctx, []*provider.ListStorageSpacesRequest_Filter{{
				Type: provider.ListStorageSpacesRequest_Filter_TYPE_ID,
				Term: &provider.ListStorageSpacesRequest_Filter_Id{Id: &provider.StorageSpaceId{OpaqueId: userUUID + "!" + userUUID}},
			}}, false)
			if lerr == nil {
				norm := normalizeSpaceID(userUUID)
				for _, sp := range spaces {
					if sp.GetId() == nil {
						continue
					}
					if sp.GetId().GetOpaqueId() == userUUID || normalizeSpaceID(sp.GetId().GetOpaqueId()) == norm {
						fs.recordSpaceUser(sp, target.UserUUID)
						return &provider.CreateStorageSpaceResponse{
							Status:       &rpcv1beta1.Status{Code: rpcv1beta1.Code_CODE_OK},
							StorageSpace: sp,
						}, nil
					}
				}
			}
		}
		return nil, err
	}
	fs.recordSpaceUser(resp.GetStorageSpace(), target.UserUUID)
	return resp, nil
}

func (fs *HomePosixFS) recordSpaceUser(sp *provider.StorageSpace, userUUID string) {
	if sp == nil {
		return
	}
	if sp.GetId() != nil {
		fs.pool.RecordSpaceUser(sp.GetId().GetOpaqueId(), userUUID)
	}
	if sp.GetRoot() != nil {
		fs.pool.RecordSpaceUser(sp.GetRoot().GetSpaceId(), userUUID)
	}
}

// UpdateStorageSpace rejects writes when read_only is set, routes shared workspaces to the default
// location, and otherwise updates the storage space on the resolved location FS.
func (fs *HomePosixFS) UpdateStorageSpace(ctx context.Context, req *provider.UpdateStorageSpaceRequest) (*provider.UpdateStorageSpaceResponse, error) {
	spaceID := ""
	userUUID := ""
	if sp := req.GetStorageSpace(); sp != nil {
		if sp.GetId() != nil {
			spaceID = sp.GetId().GetOpaqueId()
			userUUID, _ = fs.pool.LookupUserBySpace(spaceID)
		}
		if userUUID == "" && sp.GetOwner() != nil && sp.GetOwner().GetId() != nil {
			userUUID = strings.TrimSpace(sp.GetOwner().GetId().GetOpaqueId())
		}
	}
	target, err := fs.resolveSpaceWrite(ctx, spaceID, userUUID, "homefs: user required to update storage space")
	if err != nil {
		return nil, err
	}
	return fs.delegateFS(target).UpdateStorageSpace(ctx, req)
}

// DeleteStorageSpace rejects writes when read_only is set, routes shared workspaces to the default
// location, and otherwise deletes the storage space on the resolved location FS.
// resolveSpaceWrite routes shared workspace ids to the default location (honoring its read_only)
// and personal spaces to the owning user's location.
func (fs *HomePosixFS) resolveSpaceWrite(ctx context.Context, spaceID, userUUID, missingMsg string) (*ResolvedTarget, error) {
	if spaceID != "" {
		if fs.pool.IsSharedSpace(spaceID) {
			target, err := fs.pool.ResolveSharedLocation(ctx)
			if err != nil {
				return nil, err
			}
			if target.ReadOnly {
				return nil, errtypes.PermissionDenied(DefaultReadOnlyMessage)
			}
			return target, nil
		}
		if target, ok := fs.pool.coldSharedSpaceTarget(ctx, spaceID); ok {
			if target.ReadOnly {
				return nil, errtypes.PermissionDenied(DefaultReadOnlyMessage)
			}
			return target, nil
		}
	}
	if userUUID == "" {
		userUUID = userUUIDFromContext(ctx)
	}
	if userUUID == "" {
		return nil, errtypes.UserRequired(missingMsg)
	}
	target, err := fs.pool.ResolveLocation(ctx, userUUID)
	if err != nil {
		return nil, err
	}
	if target.ReadOnly {
		return nil, errtypes.PermissionDenied(DefaultReadOnlyMessage)
	}
	return target, nil
}

// CreateHome rejects writes when read_only is set and otherwise creates the user's home space.
func (fs *HomePosixFS) CreateHome(ctx context.Context) error {
	return fs.writeOp(ctx, nil, func(d storage.FS) error { return d.CreateHome(ctx) })
}

// GetHome delegates home path resolution to the user's resolved location FS.
func (fs *HomePosixFS) GetHome(ctx context.Context) (string, error) {
	target, err := fs.resolveForContext(ctx)
	if err != nil {
		return "", err
	}
	return fs.delegateFS(target).GetHome(ctx)
}
