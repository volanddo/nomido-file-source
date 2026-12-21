package homefs_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	userpb "github.com/cs3org/go-cs3apis/cs3/identity/user/v1beta1"
	cs3permissions "github.com/cs3org/go-cs3apis/cs3/permissions/v1beta1"
	rpcv1beta1 "github.com/cs3org/go-cs3apis/cs3/rpc/v1beta1"
	provider "github.com/cs3org/go-cs3apis/cs3/storage/provider/v1beta1"
	ctxpkg "github.com/opencloud-eu/reva/v3/pkg/ctx"
	"github.com/opencloud-eu/reva/v3/pkg/errtypes"
	"github.com/opencloud-eu/reva/v3/pkg/rgrpc/todo/pool"
	"github.com/opencloud-eu/reva/v3/pkg/storage"
	"github.com/opencloud-eu/reva/v3/pkg/storagespace"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
)

// precreatedHome builds a Home-pre-created homes/<uuid>/ tree with un-assimilated 02750/0751
// subtrees (photos/, apps/, apps/vault/) and a writable 02770 subdir (apps/notes/).
func precreatedHome(t *testing.T, locRoot, userID string) string {
	t.Helper()
	home := filepath.Join(locRoot, "homes", userID)
	modes := map[string]os.FileMode{
		"photos":     0o550, // 02750 in production: the file process is not the owner -> read-only
		"apps":       0o551, // 0751 in production: traverse-only
		"apps/vault": 0o550,
		"apps/notes": 0o2770, // group-writable in production
		"apps/other": 0o550,
	}
	for dir := range modes {
		require.NoError(t, os.MkdirAll(filepath.Join(home, filepath.FromSlash(dir)), 0o755))
	}
	require.NoError(t, os.WriteFile(filepath.Join(home, "photos", "pic.jpg"), []byte("photo-bytes"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(home, "apps", "vault", "secret.txt"), []byte("vault-bytes"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(home, "apps", "notes", "note.md"), []byte("note-bytes"), 0o644))
	for dir, mode := range modes {
		require.NoError(t, os.Chmod(filepath.Join(home, filepath.FromSlash(dir)), mode))
	}
	for f := range map[string]bool{filepath.Join(home, "photos", "pic.jpg"): true, filepath.Join(home, "apps", "vault", "secret.txt"): true} {
		require.NoError(t, os.Chmod(f, 0o440)) // read-only files, like 0640 for a foreign uid/gid
	}
	t.Cleanup(func() {
		for dir := range modes {
			_ = os.Chmod(filepath.Join(home, filepath.FromSlash(dir)), 0o755)
		}
	})
	return home
}

func TestBridgeSubtree(t *testing.T) {
	tmpRoot := t.TempDir()
	locA := filepath.Join(tmpRoot, "locA")
	locB := filepath.Join(tmpRoot, "locB")

	userCID := "44444444-4444-4444-8444-444444444444"
	userC := &userpb.User{Id: &userpb.UserId{Idp: "nomido-home:h1", OpaqueId: userCID, Type: userpb.UserType_USER_TYPE_PRIMARY}, Username: "carol"}
	ctxC := ctxpkg.ContextSetUser(context.Background(), userC)

	f := newHomeFSFixture(t, tmpRoot, locA, locB,
		map[string]mockLocationState{userCID: {loc: "locA", readOnly: false}},
		mockLocationState{loc: "locA", readOnly: false})
	home := precreatedHome(t, locA, userCID)

	// The pre-created homes/<uuid>/ is adopted idempotently as the personal space (space id = user uuid).
	spC, err := f.hfs.CreateStorageSpace(ctxC, &provider.CreateStorageSpaceRequest{Name: "carol", Type: "personal", Owner: userC})
	require.NoError(t, err)
	_, adoptedSpaceID, _, _ := storagespace.SplitID(spC.StorageSpace.GetId().GetOpaqueId())
	require.Equal(t, userCID, adoptedSpaceID)
	rootRef := &provider.Reference{ResourceId: spC.StorageSpace.Root}

	// Assimilated children are served by the posix driver.
	_, err = f.hfs.CreateDir(ctxC, &provider.Reference{ResourceId: spC.StorageSpace.Root, Path: "documents"})
	require.NoError(t, err)
	require.NoError(t, writeTestFile(ctxC, f.hfs, &provider.Reference{ResourceId: spC.StorageSpace.Root, Path: "documents/readme.txt"}, "doc-bytes"))

	// ListFolder merges assimilated entries with bridge entries (photos/, apps/).
	entries, err := f.hfs.ListFolder(ctxC, rootRef, nil, nil)
	require.NoError(t, err)
	names := map[string]bool{}
	for _, e := range entries {
		names[e.GetName()] = true
	}
	for _, want := range []string{"documents", "photos", "apps"} {
		require.True(t, names[want], "ListFolder must contain %q, got %v", want, names)
	}

	// GetMD stats bridge entries; the id is the deterministic bridge id.
	mdPhotos, err := f.hfs.GetMD(ctxC, &provider.Reference{ResourceId: spC.StorageSpace.Root, Path: "photos"}, nil, nil)
	require.NoError(t, err)
	require.Equal(t, provider.ResourceType_RESOURCE_TYPE_CONTAINER, mdPhotos.GetType())
	require.Equal(t, "nb:photos", mdPhotos.GetId().GetOpaqueId())

	mdVault, err := f.hfs.GetMD(ctxC, &provider.Reference{ResourceId: spC.StorageSpace.Root, Path: "apps/vault"}, nil, nil)
	require.NoError(t, err)
	require.Equal(t, "nb:apps/vault", mdVault.GetId().GetOpaqueId())

	mdPic, err := f.hfs.GetMD(ctxC, &provider.Reference{ResourceId: spC.StorageSpace.Root, Path: "photos/pic.jpg"}, nil, nil)
	require.NoError(t, err)
	require.Equal(t, provider.ResourceType_RESOURCE_TYPE_FILE, mdPic.GetType())
	require.Equal(t, "nb:photos/pic.jpg", mdPic.GetId().GetOpaqueId())

	// GetPathByID resolves bridge ids back to space-relative paths.
	p, err := f.hfs.GetPathByID(ctxC, &provider.ResourceId{SpaceId: userCID, OpaqueId: "nb:photos/pic.jpg"})
	require.NoError(t, err)
	require.Equal(t, "photos/pic.jpg", p)

	// Download serves un-assimilated files.
	require.Equal(t, "photo-bytes", readTestFile(t, ctxC, f.hfs, &provider.Reference{ResourceId: spC.StorageSpace.Root, Path: "photos/pic.jpg"}))
	require.Equal(t, "vault-bytes", readTestFile(t, ctxC, f.hfs, &provider.Reference{ResourceId: spC.StorageSpace.Root, Path: "apps/vault/secret.txt"}))
	// ... and assimilated files keep flowing through posix.
	require.Equal(t, "doc-bytes", readTestFile(t, ctxC, f.hfs, &provider.Reference{ResourceId: spC.StorageSpace.Root, Path: "documents/readme.txt"}))

	// Listing a bridge dir lists its un-assimilated children.
	appEntries, err := f.hfs.ListFolder(ctxC, &provider.Reference{ResourceId: spC.StorageSpace.Root, Path: "apps"}, nil, nil)
	require.NoError(t, err)
	appNames := map[string]bool{}
	for _, e := range appEntries {
		appNames[e.GetName()] = true
	}
	require.True(t, appNames["vault"] && appNames["notes"], "apps/ bridge listing: %v", appNames)

	// Mutations on non-writable bridge paths (photos/, apps/, apps/vault/) are denied.
	roRef := func(p string) *provider.Reference {
		return &provider.Reference{ResourceId: spC.StorageSpace.Root, Path: p}
	}
	_, err = f.hfs.CreateDir(ctxC, roRef("photos/newdir"))
	assertPermissionDenied(t, err)
	_, err = f.hfs.TouchFile(ctxC, roRef("photos/new.txt"), false, "")
	assertPermissionDenied(t, err)
	_, err = f.hfs.Delete(ctxC, roRef("photos/pic.jpg"))
	assertPermissionDenied(t, err)
	_, err = f.hfs.Move(ctxC, roRef("photos/pic.jpg"), roRef("photos/moved.jpg"))
	assertPermissionDenied(t, err)
	_, err = f.hfs.PrepareUpload(ctxC, roRef("apps/vault/new.txt"), "s1", storage.UploadInfo{Size: 1})
	assertPermissionDenied(t, err)
	_, err = f.hfs.CreateDir(ctxC, roRef("apps/newapp"))
	assertPermissionDenied(t, err)
	require.FileExists(t, filepath.Join(home, "photos", "pic.jpg"), "denied Delete must not remove the file")

	// Group-writable 02770 subdirs (apps/notes/) allow bridge writes.
	_, err = f.hfs.CreateDir(ctxC, roRef("apps/notes/sub"))
	require.NoError(t, err)
	require.DirExists(t, filepath.Join(home, "apps", "notes", "sub"))
	require.NoError(t, writeTestFile(ctxC, f.hfs, roRef("apps/notes/new.txt"), "written-via-bridge"))
	require.FileExists(t, filepath.Join(home, "apps", "notes", "new.txt"))
	require.Equal(t, "written-via-bridge", readTestFile(t, ctxC, f.hfs, roRef("apps/notes/new.txt")))
	_, err = f.hfs.Move(ctxC, roRef("apps/notes/new.txt"), roRef("apps/notes/moved.txt"))
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(home, "apps", "notes", "moved.txt"))
	_, err = f.hfs.Delete(ctxC, roRef("apps/notes/moved.txt"))
	require.NoError(t, err)
	require.NoFileExists(t, filepath.Join(home, "apps", "notes", "moved.txt"))
}

func TestBridgeSecurityTraversal(t *testing.T) {
	tmpRoot := t.TempDir()
	locA := filepath.Join(tmpRoot, "locA")
	locB := filepath.Join(tmpRoot, "locB")

	userCID := "44444444-4444-4444-8444-444444444444"
	userC := &userpb.User{Id: &userpb.UserId{Idp: "nomido-home:h1", OpaqueId: userCID, Type: userpb.UserType_USER_TYPE_PRIMARY}, Username: "carol"}
	ctxC := ctxpkg.ContextSetUser(context.Background(), userC)

	f := newHomeFSFixture(t, tmpRoot, locA, locB,
		map[string]mockLocationState{userCID: {loc: "locA", readOnly: false}},
		mockLocationState{loc: "locA", readOnly: false})
	home := precreatedHome(t, locA, userCID)

	spC, err := f.hfs.CreateStorageSpace(ctxC, &provider.CreateStorageSpaceRequest{Name: "carol", Type: "personal", Owner: userC})
	require.NoError(t, err)
	rootRef := &provider.Reference{ResourceId: spC.StorageSpace.Root}
	ref := func(p string) *provider.Reference {
		return &provider.Reference{ResourceId: spC.StorageSpace.Root, Path: p}
	}

	// Symlinks escaping the space root are rejected by the Lstat segment walk.
	require.NoError(t, os.Symlink("/etc", filepath.Join(home, "evil-link")))
	_, err = f.hfs.GetMD(ctxC, ref("evil-link"), nil, nil)
	assertPermissionDenied(t, err)
	_, _, err = f.hfs.Download(ctxC, ref("evil-link/passwd"), func(*provider.ResourceInfo) bool { return true })
	assertPermissionDenied(t, err)

	// Traversal and internal names are rejected.
	for _, p := range []string{"photos/../../etc/passwd", ".oc-nodes/x", ".Trash/x"} {
		_, err = f.hfs.GetMD(ctxC, ref(p), nil, nil)
		require.Error(t, err, "path %q", p)
	}
	_, err = f.hfs.GetPathByID(ctxC, &provider.ResourceId{SpaceId: userCID, OpaqueId: "nb:../escape"})
	require.Error(t, err)
	_, err = f.hfs.GetPathByID(ctxC, &provider.ResourceId{SpaceId: userCID, OpaqueId: "nb:.Trash/x"})
	require.Error(t, err)

	// Bridge listing skips internal names and symlinks.
	require.NoError(t, os.MkdirAll(filepath.Join(home, ".oc-nodes"), 0o755))
	entries, err := f.hfs.ListFolder(ctxC, rootRef, nil, nil)
	require.NoError(t, err)
	for _, e := range entries {
		require.NotEqual(t, ".oc-nodes", e.GetName())
		require.NotEqual(t, "evil-link", e.GetName())
	}

	// Mutating ops through traversal stay confined to the space root (path cleaning).
	_, err = f.hfs.CreateDir(ctxC, ref("photos/../../escape"))
	require.Error(t, err)
	require.NoDirExists(t, filepath.Join(home, "escape"))
	require.NoDirExists(t, filepath.Join(filepath.Dir(home), "escape"))
	// "apps/notes/../../x.txt" cleans to "x.txt" inside the (writable, assimilated) space root.
	_, err = f.hfs.TouchFile(ctxC, ref("apps/notes/../../x.txt"), false, "")
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(home, "x.txt"))
	require.NoFileExists(t, filepath.Join(filepath.Dir(home), "x.txt"))
}

type denyPermsClient struct {
	cs3permissions.PermissionsAPIClient
}

func (denyPermsClient) CheckPermission(_ context.Context, _ *cs3permissions.CheckPermissionRequest, _ ...grpc.CallOption) (*cs3permissions.CheckPermissionResponse, error) {
	return &cs3permissions.CheckPermissionResponse{Status: &rpcv1beta1.Status{Code: rpcv1beta1.Code_CODE_PERMISSION_DENIED}}, nil
}

func assertDenied(t *testing.T, err error) {
	t.Helper()
	require.Error(t, err)
	var pd errtypes.PermissionDenied
	var nf errtypes.NotFound
	require.True(t, errors.As(err, &pd) || errors.As(err, &nf), "expected PermissionDenied or NotFound, got %v", err)
}

func TestSpaceACLIsolation(t *testing.T) {
	tmpRoot := t.TempDir()
	locA := filepath.Join(tmpRoot, "locA")
	locB := filepath.Join(tmpRoot, "locB")

	userAID := "11111111-1111-4111-8111-111111111111"
	userBID := "22222222-2222-4222-8222-222222222222"
	userA := &userpb.User{Id: &userpb.UserId{Idp: "nomido-home:h1", OpaqueId: userAID, Type: userpb.UserType_USER_TYPE_PRIMARY}, Username: "alice"}
	userB := &userpb.User{Id: &userpb.UserId{Idp: "nomido-home:h1", OpaqueId: userBID, Type: userpb.UserType_USER_TYPE_PRIMARY}, Username: "bob"}
	ctxA := ctxpkg.ContextSetUser(context.Background(), userA)
	ctxB := ctxpkg.ContextSetUser(context.Background(), userB)

	f := newHomeFSFixture(t, tmpRoot, locA, locB,
		map[string]mockLocationState{userAID: {loc: "locA", readOnly: false}, userBID: {loc: "locA", readOnly: false}},
		mockLocationState{loc: "locA", readOnly: false})
	precreatedHome(t, locA, userAID)

	spA, err := f.hfs.CreateStorageSpace(ctxA, &provider.CreateStorageSpaceRequest{Name: "alice", Type: "personal", Owner: userA})
	require.NoError(t, err)
	rootRefA := &provider.Reference{ResourceId: spA.StorageSpace.Root}

	// Owner access works with allow-all permissions.
	_, err = f.hfs.GetMD(ctxA, &provider.Reference{ResourceId: spA.StorageSpace.Root, Path: "photos"}, nil, nil)
	require.NoError(t, err)

	// With a denying permissions service, cross-user access fails closed (AssemblePermissions/SpaceRoot ACLs).
	pool.RemoveSelector("PermissionsSelector" + "any")
	pool.GetSelector("PermissionsSelector", "any", func(grpc.ClientConnInterface) cs3permissions.PermissionsAPIClient {
		return denyPermsClient{}
	})
	defer pool.RemoveSelector("PermissionsSelector" + "any")

	_, err = f.hfs.GetMD(ctxB, rootRefA, nil, nil)
	assertDenied(t, err)
	_, err = f.hfs.ListFolder(ctxB, rootRefA, nil, nil)
	assertDenied(t, err)
	// The bridge must not bypass the ACL: stat/download of alice's photos/ as bob fails closed.
	_, err = f.hfs.GetMD(ctxB, &provider.Reference{ResourceId: spA.StorageSpace.Root, Path: "photos"}, nil, nil)
	assertDenied(t, err)
	_, _, err = f.hfs.Download(ctxB, &provider.Reference{ResourceId: spA.StorageSpace.Root, Path: "photos/pic.jpg"}, func(*provider.ResourceInfo) bool { return true })
	assertDenied(t, err)
	// Cross-user homes/<other_uuid>/ path references fail closed as well (NotFound or PermissionDenied).
	_, err = f.hfs.GetMD(ctxB, &provider.Reference{ResourceId: spA.StorageSpace.Root, Path: "../../homes/" + userAID + "/photos"}, nil, nil)
	assertDenied(t, err)
}
