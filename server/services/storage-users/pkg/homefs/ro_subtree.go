package homefs

import (
	"context"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"

	provider "github.com/cs3org/go-cs3apis/cs3/storage/provider/v1beta1"
	typesv1beta1 "github.com/cs3org/go-cs3apis/cs3/types/v1beta1"
	"github.com/opencloud-eu/reva/v3/pkg/errtypes"
	"github.com/opencloud-eu/reva/v3/pkg/storage"
	"github.com/opencloud-eu/reva/v3/pkg/storage/pkg/decomposedfs/metadata/prefixes"
	"github.com/pkg/xattr"
)

// bridgeIDPrefix marks deterministic ResourceId.OpaqueId values served by the read-only subtree bridge.
const bridgeIDPrefix = "nb:"

// internalBridgeNames are Reva-internal entry names never exposed through the bridge.
var internalBridgeNames = map[string]struct{}{
	".oc-nodes": {},
	".Trash":    {},
	".oc-tmp":   {},
}

func isInternalBridgeName(name string) bool {
	if _, ok := internalBridgeNames[name]; ok {
		return true
	}
	return strings.HasSuffix(name, ".flock") || strings.HasSuffix(name, ".mlock")
}

// encodeBridgeID builds the deterministic bridge ResourceId for a space-relative path.
func encodeBridgeID(relPath string) string {
	return bridgeIDPrefix + relPath
}

// decodeBridgeID validates and decodes a bridge ResourceId.OpaqueId back to a space-relative path.
func decodeBridgeID(opaqueID string) (string, error) {
	if !strings.HasPrefix(opaqueID, bridgeIDPrefix) {
		return "", errtypes.NotFound(opaqueID)
	}
	rel := strings.TrimPrefix(opaqueID, bridgeIDPrefix)
	if !isValidBridgeRel(rel) {
		return "", errtypes.PermissionDenied("homefs: unsafe bridge id")
	}
	return rel, nil
}

// isValidBridgeRel validates a space-relative bridge path (clean, no traversal, no internal names).
func isValidBridgeRel(rel string) bool {
	if rel == "" || rel == "." || rel == ".." || strings.HasPrefix(rel, "/") {
		return false
	}
	if strings.ContainsAny(rel, "\\\x00") || strings.Contains(rel, "..") {
		return false
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." || seg == ".." || isInternalBridgeName(seg) {
			return false
		}
	}
	return true
}

// bridgePath is a resolved reference mapped onto the on-disk space root for the subtree bridge.
type bridgePath struct {
	target   *ResolvedTarget
	spaceID  string
	diskRoot string
	relPath  string
}

// spaceRootOnDisk maps a reference to its on-disk space root following the C-3 layout.
// The returned spaceID prefers the reference's resource id (the real space id), falling back
// to the path-derived or owner uuid for pre-created personal spaces.
func (fs *HomePosixFS) spaceRootOnDisk(target *ResolvedTarget, ref *provider.Reference) (diskRoot, spaceID string) {
	sid := ""
	if ref != nil && ref.GetResourceId() != nil {
		sid = ref.GetResourceId().GetSpaceId()
		if sid == "" {
			sid = ref.GetResourceId().GetOpaqueId()
		}
	}
	if ref != nil {
		if p := ref.GetPath(); p != "" {
			if s := sharedSpaceIDFromPath(p); s != "" {
				n := normalizeSpaceID(s)
				return filepath.Join(target.Root, "shared", "workspaces", n), n
			}
			if u := userUUIDFromPath(p); u != "" {
				if sid == "" {
					sid = u
				}
				return filepath.Join(target.Root, "homes", u), sid
			}
		}
		if sid != "" && fs.pool.IsSharedSpace(sid) {
			n := normalizeSpaceID(sid)
			return filepath.Join(target.Root, "shared", "workspaces", n), n
		}
	}
	if target.Shared || target.UserUUID == "" {
		return "", ""
	}
	if sid == "" {
		sid = target.UserUUID
	}
	return filepath.Join(target.Root, "homes", target.UserUUID), sid
}

// authorizeSpaceRoot fetches the space root through the delegate FS so OpenCloud ACLs
// (AssemblePermissions/SpaceRoot grants) are enforced; it fails closed on any error.
func (fs *HomePosixFS) authorizeSpaceRoot(ctx context.Context, target *ResolvedTarget, spaceID string) (*provider.ResourceInfo, error) {
	rootRef := &provider.Reference{ResourceId: &provider.ResourceId{SpaceId: spaceID, OpaqueId: spaceID}}
	return fs.delegateFS(target).GetMD(ctx, rootRef, nil, nil)
}

// bridgePathForRef resolves and authorizes ref, returning its bridge mapping (nil when not bridge-able).
func (fs *HomePosixFS) bridgePathForRef(ctx context.Context, ref *provider.Reference) (*bridgePath, error) {
	target, err := fs.resolveForReference(ctx, ref)
	if err != nil {
		return nil, err
	}
	diskRoot, spaceID := fs.spaceRootOnDisk(target, ref)
	if diskRoot == "" {
		return nil, nil
	}
	if _, err := fs.authorizeSpaceRoot(ctx, target, spaceID); err != nil {
		return nil, err
	}
	relPath := ""
	if p := ref.GetPath(); p != "" {
		relPath = strings.TrimPrefix(path.Clean("/"+p), "/")
		if !isValidBridgeRel(relPath) && relPath != "" {
			return nil, errtypes.PermissionDenied("homefs: unsafe bridge path")
		}
	}
	return &bridgePath{target: target, spaceID: spaceID, diskRoot: diskRoot, relPath: relPath}, nil
}

// resolveSafeDiskPath walks relPath below spaceRoot segment by segment with os.Lstat,
// rejecting symlinks, traversal, internal names and non-regular/non-dir entries.
func resolveSafeDiskPath(spaceRoot, relPath string) (string, os.FileInfo, error) {
	cur := spaceRoot
	if relPath == "" || relPath == "." {
		info, err := os.Lstat(cur)
		if err != nil {
			return cur, nil, err
		}
		return cur, info, nil
	}
	for _, seg := range strings.Split(relPath, "/") {
		if seg == "" || seg == "." || seg == ".." || isInternalBridgeName(seg) {
			return "", nil, errtypes.PermissionDenied("homefs: unsafe bridge path segment")
		}
		cur = filepath.Join(cur, seg)
		info, err := os.Lstat(cur)
		if err != nil {
			return cur, nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", nil, errtypes.PermissionDenied("homefs: symlink in bridge path")
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return "", nil, errtypes.PermissionDenied("homefs: non-regular bridge path")
		}
	}
	info, err := os.Lstat(cur)
	if err != nil {
		return cur, nil, err
	}
	return cur, info, nil
}

// isUnassimilated reports whether a disk path has no Reva node id xattr (bridge-served subtree).
func isUnassimilated(diskPath string) bool {
	_, err := xattr.Get(diskPath, prefixes.IDAttr)
	return err != nil
}

// isProcessWritable checks the real effective UID/GID and supplementary groups against the
// on-disk write bits; it always returns false for read-only targets.
func isProcessWritable(target *ResolvedTarget, info os.FileInfo) bool {
	if target == nil || target.ReadOnly {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	mode := info.Mode().Perm()
	if st.Uid == uint32(os.Geteuid()) {
		return mode&0o200 != 0
	}
	if st.Gid == uint32(os.Getegid()) {
		return mode&0o020 != 0
	}
	if groups, gerr := os.Getgroups(); gerr == nil {
		for _, g := range groups {
			if st.Gid == uint32(g) {
				return mode&0o020 != 0
			}
		}
	}
	return mode&0o002 != 0
}

func bridgeTimestamp(info os.FileInfo) *typesv1beta1.Timestamp {
	mt := info.ModTime()
	return &typesv1beta1.Timestamp{Seconds: uint64(mt.Unix()), Nanos: uint32(mt.Nanosecond())}
}

// bridgeResourceInfo builds a ResourceInfo for an un-assimilated on-disk entry.
func bridgeResourceInfo(bp *bridgePath, name string, info os.FileInfo, rel string) *provider.ResourceInfo {
	typ := provider.ResourceType_RESOURCE_TYPE_FILE
	if info.IsDir() {
		typ = provider.ResourceType_RESOURCE_TYPE_CONTAINER
	}
	return &provider.ResourceInfo{
		Type:  typ,
		Id:    &provider.ResourceId{SpaceId: bp.spaceID, OpaqueId: encodeBridgeID(rel)},
		Name:  name,
		Path:  "/" + rel,
		Size:  uint64(info.Size()),
		Mtime: bridgeTimestamp(info),
	}
}

// bridgeListDisk lists un-assimilated on-disk children of bp.relPath, skipping seen names.
func bridgeListDisk(bp *bridgePath, seen map[string]struct{}) ([]*provider.ResourceInfo, error) {
	dirPath, info, err := resolveSafeDiskPath(bp.diskRoot, bp.relPath)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errtypes.NotSupported("homefs: bridge path is not a folder")
	}
	entries, err := os.ReadDir(dirPath)
	if err != nil {
		return nil, err
	}
	var out []*provider.ResourceInfo
	for _, e := range entries {
		name := e.Name()
		if isInternalBridgeName(name) {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		childInfo, ierr := e.Info()
		if ierr != nil || childInfo.Mode()&os.ModeSymlink != 0 {
			continue
		}
		childPath := filepath.Join(dirPath, name)
		if !isUnassimilated(childPath) {
			continue // assimilated entries are served by the posix driver
		}
		rel := name
		if bp.relPath != "" {
			rel = bp.relPath + "/" + name
		}
		out = append(out, bridgeResourceInfo(bp, name, childInfo, rel))
	}
	return out, nil
}

// bridgeStatDisk stats a single un-assimilated bridge path.
func bridgeStatDisk(bp *bridgePath) (*provider.ResourceInfo, error) {
	diskPath, info, err := resolveSafeDiskPath(bp.diskRoot, bp.relPath)
	if err != nil {
		return nil, err
	}
	if bp.relPath == "" || !isUnassimilated(diskPath) {
		return nil, errtypes.NotFound(bp.relPath)
	}
	name := path.Base(bp.relPath)
	return bridgeResourceInfo(bp, name, info, bp.relPath), nil
}

// bridgeOpenDisk opens an un-assimilated regular file for download.
func bridgeOpenDisk(bp *bridgePath) (*provider.ResourceInfo, *os.File, error) {
	diskPath, info, err := resolveSafeDiskPath(bp.diskRoot, bp.relPath)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, errtypes.NotSupported("homefs: bridge download target is not a file")
	}
	if bp.relPath == "" || !isUnassimilated(diskPath) {
		return nil, nil, errtypes.NotFound(bp.relPath)
	}
	f, err := os.Open(diskPath)
	if err != nil {
		return nil, nil, err
	}
	name := path.Base(bp.relPath)
	return bridgeResourceInfo(bp, name, info, bp.relPath), f, nil
}

// bridgeWriteTarget resolves mutating-op references that target un-assimilated bridge paths.
// It returns the on-disk path and ok=true when the bridge owns the write; non-writable bridge
// paths yield PermissionDenied. Assimilated paths return ok=false so the posix driver handles them.
func (fs *HomePosixFS) bridgeWriteTarget(ctx context.Context, ref *provider.Reference) (string, bool, error) {
	bp, err := fs.bridgePathForRef(ctx, ref)
	if err != nil {
		return "", false, err
	}
	if bp == nil {
		return "", false, nil
	}
	diskPath, info, statErr := resolveSafeDiskPath(bp.diskRoot, bp.relPath)
	if statErr == nil {
		if !isUnassimilated(diskPath) {
			return "", false, nil
		}
		// Mutating an existing bridge entry needs write permission on the entry and its
		// parent directory (unlink/rename semantics).
		if !isProcessWritable(bp.target, info) {
			return "", true, errtypes.PermissionDenied("homefs: read-only subtree bridge")
		}
		parentPath, parentInfo, perr := resolveSafeDiskPath(bp.diskRoot, path.Dir(bp.relPath))
		if perr != nil || !isProcessWritable(bp.target, parentInfo) {
			return "", true, errtypes.PermissionDenied("homefs: read-only subtree bridge")
		}
		_ = parentPath
		return diskPath, true, nil
	}
	if !os.IsNotExist(statErr) {
		return "", false, statErr
	}
	// Creating a new child: the parent must exist on disk and be an un-assimilated bridge dir.
	parentRel := path.Dir(bp.relPath)
	parentPath, parentInfo, perr := resolveSafeDiskPath(bp.diskRoot, parentRel)
	if perr != nil || !isUnassimilated(parentPath) {
		return "", false, nil
	}
	if !isProcessWritable(bp.target, parentInfo) {
		return "", true, errtypes.PermissionDenied("homefs: read-only subtree bridge")
	}
	return diskPath, true, nil
}

func (fs *HomePosixFS) CreateDir(ctx context.Context, ref *provider.Reference) (*storage.CreateDirResult, error) {
	if diskPath, ok, err := fs.bridgeWriteTarget(ctx, ref); err != nil {
		return nil, err
	} else if ok {
		if err := os.Mkdir(diskPath, 0o770); err != nil {
			return nil, err
		}
		return &storage.CreateDirResult{}, nil
	}
	return withWriteFS(fs, ctx, ref, func(d storage.FS) (*storage.CreateDirResult, error) { return d.CreateDir(ctx, ref) })
}

func (fs *HomePosixFS) TouchFile(ctx context.Context, ref *provider.Reference, markprocessing bool, mtime string) (*storage.TouchFileResult, error) {
	if diskPath, ok, err := fs.bridgeWriteTarget(ctx, ref); err != nil {
		return nil, err
	} else if ok {
		f, err := os.OpenFile(diskPath, os.O_CREATE|os.O_WRONLY, 0o660)
		if err != nil {
			return nil, err
		}
		_ = f.Close()
		return &storage.TouchFileResult{}, nil
	}
	return withWriteFS(fs, ctx, ref, func(d storage.FS) (*storage.TouchFileResult, error) {
		return d.TouchFile(ctx, ref, markprocessing, mtime)
	})
}

func (fs *HomePosixFS) Delete(ctx context.Context, ref *provider.Reference) (*storage.DeleteResult, error) {
	if diskPath, ok, err := fs.bridgeWriteTarget(ctx, ref); err != nil {
		return nil, err
	} else if ok {
		if err := os.RemoveAll(diskPath); err != nil {
			return nil, err
		}
		return &storage.DeleteResult{}, nil
	}
	return withWriteFS(fs, ctx, ref, func(d storage.FS) (*storage.DeleteResult, error) { return d.Delete(ctx, ref) })
}

func (fs *HomePosixFS) Move(ctx context.Context, oldRef, newRef *provider.Reference) (*storage.MoveResult, error) {
	oldTarget, err := fs.resolveForWrite(ctx, oldRef)
	if err != nil {
		return nil, err
	}
	newTarget, err := fs.resolveForWrite(ctx, newRef)
	if err != nil {
		return nil, err
	}
	if oldTarget.LocationID != newTarget.LocationID {
		return nil, errtypes.NotSupported("homefs: cross-location move is not supported")
	}
	oldDisk, oldBridge, err := fs.bridgeWriteTarget(ctx, oldRef)
	if err != nil {
		return nil, err
	}
	newDisk, newBridge, err := fs.bridgeWriteTarget(ctx, newRef)
	if err != nil {
		return nil, err
	}
	if oldBridge || newBridge {
		if !oldBridge || !newBridge {
			return nil, errtypes.NotSupported("homefs: cannot move between bridge and assimilated paths")
		}
		if err := os.Rename(oldDisk, newDisk); err != nil {
			return nil, err
		}
		return &storage.MoveResult{}, nil
	}
	return fs.delegateFS(oldTarget).Move(ctx, oldRef, newRef)
}

func (fs *HomePosixFS) MarkProcessing(ctx context.Context, ref *provider.Reference, processing bool, sessionID string) error {
	if _, ok, err := fs.bridgeWriteTarget(ctx, ref); err != nil {
		return err
	} else if ok {
		return nil
	}
	return fs.writeOp(ctx, ref, func(d storage.FS) error { return d.MarkProcessing(ctx, ref, processing, sessionID) })
}

func (fs *HomePosixFS) CommitUpload(ctx context.Context, ref *provider.Reference, sessionID string, source storage.UploadSource) error {
	if diskPath, ok, err := fs.bridgeWriteTarget(ctx, ref); err != nil {
		return err
	} else if ok {
		f, err := os.OpenFile(diskPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o660)
		if err != nil {
			return err
		}
		if _, err := io.Copy(f, source.Body); err != nil {
			_ = f.Close()
			return err
		}
		return f.Close()
	}
	return fs.writeOp(ctx, ref, func(d storage.FS) error { return d.CommitUpload(ctx, ref, sessionID, source) })
}

func (fs *HomePosixFS) PrepareUpload(ctx context.Context, ref *provider.Reference, sessionID string, info storage.UploadInfo) (*storage.PrepareUploadResult, error) {
	if _, ok, err := fs.bridgeWriteTarget(ctx, ref); err != nil {
		return nil, err
	} else if ok {
		return &storage.PrepareUploadResult{}, nil
	}
	return withWriteFS(fs, ctx, ref, func(d storage.FS) (*storage.PrepareUploadResult, error) {
		return d.PrepareUpload(ctx, ref, sessionID, info)
	})
}

func (fs *HomePosixFS) RollbackUpload(ctx context.Context, ref *provider.Reference, sessionID string, info storage.RollbackInfo) error {
	if diskPath, ok, err := fs.bridgeWriteTarget(ctx, ref); err != nil {
		return err
	} else if ok {
		if !info.NodeExisted {
			_ = os.Remove(diskPath)
		}
		return nil
	}
	return fs.writeOp(ctx, ref, func(d storage.FS) error { return d.RollbackUpload(ctx, ref, sessionID, info) })
}

func (fs *HomePosixFS) DeleteStorageSpace(ctx context.Context, req *provider.DeleteStorageSpaceRequest) (*storage.DeleteStorageSpaceResult, error) {
	spaceID := ""
	userUUID := ""
	if req.GetId() != nil {
		spaceID = req.GetId().GetOpaqueId()
		userUUID, _ = fs.pool.LookupUserBySpace(spaceID)
	}
	target, err := fs.resolveSpaceWrite(ctx, spaceID, userUUID, "homefs: user required to delete storage space")
	if err != nil {
		return nil, err
	}
	return fs.delegateFS(target).DeleteStorageSpace(ctx, req)
}
