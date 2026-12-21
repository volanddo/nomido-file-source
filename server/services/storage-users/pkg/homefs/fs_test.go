package homefs_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	userpb "github.com/cs3org/go-cs3apis/cs3/identity/user/v1beta1"
	cs3permissions "github.com/cs3org/go-cs3apis/cs3/permissions/v1beta1"
	rpcv1beta1 "github.com/cs3org/go-cs3apis/cs3/rpc/v1beta1"
	provider "github.com/cs3org/go-cs3apis/cs3/storage/provider/v1beta1"
	"github.com/nats-io/nats.go/jetstream"
	ctxpkg "github.com/opencloud-eu/reva/v3/pkg/ctx"
	"github.com/opencloud-eu/reva/v3/pkg/errtypes"
	"github.com/opencloud-eu/reva/v3/pkg/events"
	"github.com/opencloud-eu/reva/v3/pkg/rgrpc/todo/pool"
	"github.com/opencloud-eu/reva/v3/pkg/storage"
	"github.com/opencloud-eu/reva/v3/pkg/storage/fs/posix"
	"github.com/opencloud-eu/reva/v3/pkg/storage/fs/posix/idcache"
	"github.com/opencloud-eu/reva/v3/pkg/storage/fs/posix/options"
	posixhelpers "github.com/opencloud-eu/reva/v3/pkg/storage/fs/posix/testhelpers"
	"github.com/opencloud-eu/reva/v3/pkg/storage/pkg/decomposedfs/metadata/prefixes"
	"github.com/opencloud-eu/reva/v3/pkg/storagespace"
	"github.com/pkg/xattr"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	"github.com/opencloud-eu/opencloud/pkg/nomidohome"
	"github.com/opencloud-eu/opencloud/pkg/shared"
	"github.com/opencloud-eu/opencloud/services/storage-users/pkg/config/defaults"
	"github.com/opencloud-eu/opencloud/services/storage-users/pkg/homefs"
	"github.com/opencloud-eu/opencloud/services/storage-users/pkg/revaconfig"
	"github.com/opencloud-eu/reva/v3/pkg/storage/fs/registry"
)

type allowAllPermsClient struct {
	cs3permissions.PermissionsAPIClient
}

func (allowAllPermsClient) CheckPermission(_ context.Context, _ *cs3permissions.CheckPermissionRequest, _ ...grpc.CallOption) (*cs3permissions.CheckPermissionResponse, error) {
	return &cs3permissions.CheckPermissionResponse{Status: &rpcv1beta1.Status{Code: rpcv1beta1.Code_CODE_OK}}, nil
}

type mockLocationState struct {
	loc      string
	readOnly bool
}

func TestHomePosixFSRoutingReadOnlyAndMove(t *testing.T) {
	tmpRoot := t.TempDir()
	locA := filepath.Join(tmpRoot, "locA")
	locB := filepath.Join(tmpRoot, "locB")
	require.NoError(t, os.MkdirAll(locA, 0o755))
	require.NoError(t, os.MkdirAll(locB, 0o755))

	userAID := "11111111-1111-4111-8111-111111111111"
	userBID := "22222222-2222-4222-8222-222222222222"
	userA := &userpb.User{Id: &userpb.UserId{Idp: "nomido-home:h1", OpaqueId: userAID, Type: userpb.UserType_USER_TYPE_PRIMARY}, Username: "alice"}
	userB := &userpb.User{Id: &userpb.UserId{Idp: "nomido-home:h1", OpaqueId: userBID, Type: userpb.UserType_USER_TYPE_PRIMARY}, Username: "bob"}
	ctxA := ctxpkg.ContextSetUser(context.Background(), userA)
	ctxB := ctxpkg.ContextSetUser(context.Background(), userB)

	var stateMu sync.RWMutex
	states := map[string]mockLocationState{
		userAID: {loc: "locA", readOnly: false},
		userBID: {loc: "locB", readOnly: false},
	}
	sharedState := mockLocationState{loc: "locA", readOnly: false}
	var lookupsA atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/internal/storage/shared" {
			if r.Method != http.MethodGet {
				http.NotFound(w, r)
				return
			}
			stateMu.RLock()
			st := sharedState
			stateMu.RUnlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"location_id":     st.loc,
				"workspaces_path": filepath.Join(tmpRoot, st.loc, "shared", "workspaces"),
				"read_only":       st.readOnly,
			})
			return
		}
		uid := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/internal/users/"), "/storage")
		if r.Method != http.MethodGet || uid == "" || uid == r.URL.Path {
			http.NotFound(w, r)
			return
		}
		if uid == userAID {
			lookupsA.Add(1)
		}
		stateMu.RLock()
		st, ok := states[uid]
		stateMu.RUnlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"path":      filepath.Join(tmpRoot, st.loc, "homes", uid),
			"read_only": st.readOnly,
		})
	}))
	defer srv.Close()

	_, js, natsCleanup, err := posixhelpers.NewInProcessNATSServer()
	require.NoError(t, err)
	defer natsCleanup()

	pool.RemoveSelector("PermissionsSelector" + "any")
	pool.GetSelector("PermissionsSelector", "any", func(grpc.ClientConnInterface) cs3permissions.PermissionsAPIClient {
		return allowAllPermsClient{}
	})
	defer pool.RemoveSelector("PermissionsSelector" + "any")

	driverFactory := func(cfg map[string]any, stream events.Stream, log *zerolog.Logger) (storage.FS, *idcache.IDCache, error) {
		o, err := options.New(cfg)
		if err != nil {
			return nil, nil, err
		}
		db := o.IDCache.Database
		if db == "" {
			db = "homefs"
		}
		kv, err := js.CreateKeyValue(context.Background(), jetstream.KeyValueConfig{Bucket: db + "_v2"})
		if err != nil {
			return nil, nil, err
		}
		idCache, err := idcache.NewStoreIDCache(kv)
		if err != nil {
			return nil, nil, err
		}
		hkv, err := js.CreateKeyValue(context.Background(), jetstream.KeyValueConfig{Bucket: db + "_history", TTL: time.Hour})
		if err != nil {
			return nil, nil, err
		}
		historyCache, err := idcache.NewStoreIDCache(hkv)
		if err != nil {
			return nil, nil, err
		}
		fs, err := posix.New(o, stream, idCache, historyCache, log)
		if err != nil {
			return nil, nil, err
		}
		return fs, idCache, nil
	}

	client, err := nomidohome.NewStorageClient(srv.URL, nomidohome.WithAllowedRootPrefix(tmpRoot))
	require.NoError(t, err)
	baseCfg := map[string]any{
		"share_folder":   "/Shares",
		"permissionssvc": "any",
		"idcache":        map[string]any{"cache_store": "nats-js-kv", "cache_database": "test_homefs"},
		"filemetadatacache": map[string]any{
			"cache_store": "memory",
		},
	}
	l := zerolog.Nop()
	fsPool, err := homefs.NewPool(client, baseCfg, nil, &l, homefs.WithDriverFactory(driverFactory))
	require.NoError(t, err)
	hfs := homefs.New(fsPool)
	defer func() { _ = hfs.Shutdown(context.Background()) }()

	// 1. Provision personal spaces and write files: userA -> locA, userB -> locB.
	spA, err := hfs.CreateStorageSpace(ctxA, &provider.CreateStorageSpaceRequest{Name: "alice", Type: "personal", Owner: userA})
	require.NoError(t, err)
	spB, err := hfs.CreateStorageSpace(ctxB, &provider.CreateStorageSpaceRequest{Name: "bob", Type: "personal", Owner: userB})
	require.NoError(t, err)

	spaceRefA := &provider.Reference{ResourceId: spA.StorageSpace.Root}
	spaceRefB := &provider.Reference{ResourceId: spB.StorageSpace.Root}
	_, err = hfs.CreateDir(ctxA, &provider.Reference{ResourceId: spA.StorageSpace.Root, Path: "docs"})
	require.NoError(t, err)
	_, err = hfs.CreateDir(ctxA, &provider.Reference{ResourceId: spA.StorageSpace.Root, Path: "rocheck"})
	require.NoError(t, err)
	fileRefA := &provider.Reference{ResourceId: spA.StorageSpace.Root, Path: "docs/hello.txt"}
	require.NoError(t, writeTestFile(ctxA, hfs, fileRefA, "hello-from-locA"))

	fileRefB := &provider.Reference{ResourceId: spB.StorageSpace.Root, Path: "b.txt"}
	require.NoError(t, writeTestFile(ctxB, hfs, fileRefB, "hello-from-locB"))

	require.FileExists(t, filepath.Join(locA, "homes", userAID, "docs", "hello.txt"))
	require.NoFileExists(t, filepath.Join(locB, "homes", userAID, "docs", "hello.txt"))
	require.FileExists(t, filepath.Join(locB, "homes", userBID, "b.txt"))
	require.NoFileExists(t, filepath.Join(locA, "homes", userBID, "b.txt"))
	require.Equal(t, "hello-from-locA", readTestFile(t, ctxA, hfs, fileRefA))
	require.Equal(t, "hello-from-locB", readTestFile(t, ctxB, hfs, fileRefB))
	require.True(t, hfs.PrepareCreatesNode())
	require.NotNil(t, hfs.WithDisabledSpaces())

	// 2. Flip userA to read_only: true -> writes fail with PermissionDenied, reads still succeed, no assimilation occurs.
	roUnassimilatedPath := filepath.Join(locA, "homes", userAID, "rocheck", "ro-unassimilated.txt")
	require.NoError(t, os.WriteFile(roUnassimilatedPath, []byte("deferred-assimilate"), 0o644))
	stateMu.Lock()
	states[userAID] = mockLocationState{loc: "locA", readOnly: true}
	stateMu.Unlock()
	require.NoError(t, nomidohome.NotifyHomeMoved(context.Background(), userAID))

	require.False(t, hfs.Capabilities(ctxA).Upload)
	require.True(t, hfs.Capabilities(ctxB).Upload)

	_, err = hfs.CreateDir(ctxA, &provider.Reference{ResourceId: spA.StorageSpace.Root, Path: "blocked"})
	assertPermissionDenied(t, err)
	_, err = hfs.TouchFile(ctxA, &provider.Reference{ResourceId: spA.StorageSpace.Root, Path: "docs/blocked.txt"}, false, "")
	assertPermissionDenied(t, err)
	_, err = hfs.Delete(ctxA, fileRefA)
	assertPermissionDenied(t, err)
	_, err = hfs.Move(ctxA, fileRefA, &provider.Reference{ResourceId: spA.StorageSpace.Root, Path: "docs/moved.txt"})
	assertPermissionDenied(t, err)
	_, err = hfs.PrepareUpload(ctxA, fileRefA, "s1", storage.UploadInfo{Size: 1})
	assertPermissionDenied(t, err)
	assertPermissionDenied(t, hfs.CommitUpload(ctxA, fileRefA, "s1", storage.UploadSource{Body: io.NopCloser(strings.NewReader("x")), Length: 1}))
	_, err = hfs.CreateStorageSpace(ctxA, &provider.CreateStorageSpaceRequest{Name: "blocked", Type: "project", Owner: userA})
	assertPermissionDenied(t, err)
	_, err = hfs.DeleteStorageSpace(ctxA, &provider.DeleteStorageSpaceRequest{Id: spA.StorageSpace.Id})
	assertPermissionDenied(t, err)

	spacesA, err := hfs.ListStorageSpaces(ctxA, nil, false)
	require.NoError(t, err)
	require.Len(t, spacesA, 1)
	mdA, err := hfs.GetMD(ctxA, fileRefA, nil, nil)
	require.NoError(t, err)
	require.Equal(t, "hello.txt", mdA.Name)
	entriesA, err := hfs.ListFolder(ctxA, &provider.Reference{ResourceId: spA.StorageSpace.Root, Path: "docs"}, nil, nil)
	require.NoError(t, err)
	require.Len(t, entriesA, 1)
	require.Equal(t, "hello-from-locA", readTestFile(t, ctxA, hfs, fileRefA))
	lookupsBeforeMove := lookupsA.Load()
	_ = readTestFile(t, ctxA, hfs, fileRefA)
	require.Equal(t, lookupsBeforeMove, lookupsA.Load(), "cached :7781 lookup must be reused before NotifyHomeMoved")
	_, xattrErr := xattr.Get(roUnassimilatedPath, prefixes.IDAttr)
	require.Error(t, xattrErr, "read_only: true must not assimilate/write xattrs")

	// Flipping back to writable (without NotifyHomeMoved) must still assimilate because read_only did not mark warmed.
	stateMu.Lock()
	states[userAID] = mockLocationState{loc: "locA", readOnly: false}
	stateMu.Unlock()
	client.Invalidate(userAID)
	require.Equal(t, "deferred-assimilate", readTestFile(t, ctxA, hfs, &provider.Reference{ResourceId: spaceRefA.ResourceId, Path: "rocheck/ro-unassimilated.txt"}))
	idAttr, xattrErr := xattr.Get(roUnassimilatedPath, prefixes.IDAttr)
	require.NoError(t, xattrErr)
	require.NotEmpty(t, idAttr)
	lookupsBeforeMove = lookupsA.Load()

	// 3. Move userA directory from locA to locB, add a migrated file, switch :7781 and notify move.
	require.NoError(t, os.MkdirAll(filepath.Join(locB, "homes"), 0o755))
	require.NoError(t, os.Rename(filepath.Join(locA, "homes", userAID), filepath.Join(locB, "homes", userAID)))
	require.NoError(t, os.WriteFile(filepath.Join(locB, "homes", userAID, "docs", "migrated.txt"), []byte("moved-payload"), 0o644))
	stateMu.Lock()
	states[userAID] = mockLocationState{loc: "locB", readOnly: false}
	stateMu.Unlock()
	require.NoError(t, nomidohome.NotifyHomeMoved(context.Background(), userAID))

	require.True(t, hfs.Capabilities(ctxA).Upload)
	spacesAfter, err := hfs.ListStorageSpaces(ctxA, nil, false)
	require.NoError(t, err)
	require.Len(t, spacesAfter, 1)
	require.Greater(t, lookupsA.Load(), lookupsBeforeMove)

	require.Equal(t, "hello-from-locA", readTestFile(t, ctxA, hfs, fileRefA))
	require.Equal(t, "moved-payload", readTestFile(t, ctxA, hfs, &provider.Reference{ResourceId: spaceRefA.ResourceId, Path: "docs/migrated.txt"}))

	afterMoveRef := &provider.Reference{ResourceId: spaceRefA.ResourceId, Path: "docs/after-move.txt"}
	require.NoError(t, writeTestFile(ctxA, hfs, afterMoveRef, "written-in-locB"))
	require.FileExists(t, filepath.Join(locB, "homes", userAID, "docs", "after-move.txt"))
	require.NoFileExists(t, filepath.Join(locA, "homes", userAID, "docs", "after-move.txt"))
	_ = spaceRefB
}

func writeTestFile(ctx context.Context, fs storage.FS, ref *provider.Reference, content string) error {
	if _, err := fs.TouchFile(ctx, ref, false, ""); err != nil {
		return err
	}
	sid := "sess-" + filepath.Base(ref.Path)
	if _, err := fs.PrepareUpload(ctx, ref, sid, storage.UploadInfo{Size: int64(len(content))}); err != nil {
		return err
	}
	if err := fs.CommitUpload(ctx, ref, sid, storage.UploadSource{
		Body:   io.NopCloser(strings.NewReader(content)),
		Length: int64(len(content)),
	}); err != nil {
		return err
	}
	return fs.MarkProcessing(ctx, ref, false, sid)
}

func readTestFile(t *testing.T, ctx context.Context, fs storage.FS, ref *provider.Reference) string {
	t.Helper()
	_, rc, err := fs.Download(ctx, ref, func(*provider.ResourceInfo) bool { return true })
	require.NoError(t, err)
	defer rc.Close()
	data, err := io.ReadAll(rc)
	require.NoError(t, err)
	return string(data)
}

func assertPermissionDenied(t *testing.T, err error) {
	t.Helper()
	require.Error(t, err)
	var pd errtypes.PermissionDenied
	require.ErrorAs(t, err, &pd)
}

func TestHomePosixRevaconfigAndRegistry(t *testing.T) {
	_, ok := registry.NewFuncs[homefs.DriverName]
	require.True(t, ok, "homeposix driver must be registered in Reva registry")

	cfg := defaults.FullDefaultConfig()
	cfg.Commons = &shared.Commons{GRPCClientTLS: &shared.GRPCClientTLS{}}
	cfg.GRPC.TLS = &shared.GRPCServiceTLS{}
	cfg.Driver = "posix"

	t.Setenv("NOMIDO_HOME_ID", "")
	rcfgPlain := revaconfig.StorageUsersConfigFromStruct(cfg)
	require.Equal(t, "posix", rcfgPlain["grpc"].(map[string]any)["services"].(map[string]any)["storageprovider"].(map[string]any)["driver"])

	t.Setenv("NOMIDO_HOME_ID", "home-1")
	t.Setenv("HOME_INTERNAL_URL", "http://home:7781")
	rcfgHome := revaconfig.StorageUsersConfigFromStruct(cfg)
	for _, svc := range []struct{ proto, name string }{{"grpc", "storageprovider"}, {"http", "dataprovider"}} {
		c := rcfgHome[svc.proto].(map[string]any)["services"].(map[string]any)[svc.name].(map[string]any)
		require.Equal(t, homefs.DriverName, c["driver"])
		d := c["drivers"].(map[string]any)[homefs.DriverName].(map[string]any)
		require.Equal(t, homefs.DefaultPersonalSpacePathTemplate, d["personalspacepath_template"])
		require.Equal(t, homefs.GeneralSpacePathTemplate, d["generalspacepath_template"])
		require.Equal(t, "homes/{{.User.Id.OpaqueId}}", d["personalspacepath_template"])
		require.Equal(t, "shared/workspaces/{{.SpaceId}}", d["generalspacepath_template"])
		require.Equal(t, "http://home:7781", d["home_internal_url"])
	}
}

// homeFSFixture bundles a mocked :7781 Home API, a NATS-backed pool and the HomePosixFS under test.
type homeFSFixture struct {
	hfs     *homefs.HomePosixFS
	client  *nomidohome.StorageClient
	srv     *httptest.Server
	tmpRoot string
	stateMu sync.RWMutex
	states  map[string]mockLocationState
	shared  mockLocationState
}

func newHomeFSFixture(t *testing.T, tmpRoot, locA, locB string, states map[string]mockLocationState, shared mockLocationState) *homeFSFixture {
	t.Helper()
	for _, l := range []string{locA, locB} {
		require.NoError(t, os.MkdirAll(l, 0o755))
	}
	f := &homeFSFixture{tmpRoot: tmpRoot, states: states, shared: shared}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/internal/storage/shared" {
			if r.Method != http.MethodGet {
				http.NotFound(w, r)
				return
			}
			f.stateMu.RLock()
			st := f.shared
			f.stateMu.RUnlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"location_id":     st.loc,
				"workspaces_path": filepath.Join(tmpRoot, st.loc, "shared", "workspaces"),
				"read_only":       st.readOnly,
			})
			return
		}
		uid := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/internal/users/"), "/storage")
		if r.Method != http.MethodGet || uid == "" || uid == r.URL.Path {
			http.NotFound(w, r)
			return
		}
		f.stateMu.RLock()
		st, ok := f.states[uid]
		f.stateMu.RUnlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"path":      filepath.Join(tmpRoot, st.loc, "homes", uid),
			"read_only": st.readOnly,
		})
	}))
	t.Cleanup(f.srv.Close)

	_, js, natsCleanup, err := posixhelpers.NewInProcessNATSServer()
	require.NoError(t, err)
	t.Cleanup(natsCleanup)

	pool.RemoveSelector("PermissionsSelector" + "any")
	pool.GetSelector("PermissionsSelector", "any", func(grpc.ClientConnInterface) cs3permissions.PermissionsAPIClient {
		return allowAllPermsClient{}
	})
	t.Cleanup(func() { pool.RemoveSelector("PermissionsSelector" + "any") })

	driverFactory := func(cfg map[string]any, stream events.Stream, log *zerolog.Logger) (storage.FS, *idcache.IDCache, error) {
		o, err := options.New(cfg)
		if err != nil {
			return nil, nil, err
		}
		db := o.IDCache.Database
		if db == "" {
			db = "homefs"
		}
		kv, err := js.CreateKeyValue(context.Background(), jetstream.KeyValueConfig{Bucket: db + "_v2"})
		if err != nil {
			return nil, nil, err
		}
		idCache, err := idcache.NewStoreIDCache(kv)
		if err != nil {
			return nil, nil, err
		}
		hkv, err := js.CreateKeyValue(context.Background(), jetstream.KeyValueConfig{Bucket: db + "_history", TTL: time.Hour})
		if err != nil {
			return nil, nil, err
		}
		historyCache, err := idcache.NewStoreIDCache(hkv)
		if err != nil {
			return nil, nil, err
		}
		fs, err := posix.New(o, stream, idCache, historyCache, log)
		if err != nil {
			return nil, nil, err
		}
		return fs, idCache, nil
	}

	client, err := nomidohome.NewStorageClient(f.srv.URL, nomidohome.WithAllowedRootPrefix(tmpRoot))
	require.NoError(t, err)
	baseCfg := map[string]any{
		"share_folder":   "/Shares",
		"permissionssvc": "any",
		"idcache":        map[string]any{"cache_store": "nats-js-kv", "cache_database": "test_homefs_fixture"},
		"filemetadatacache": map[string]any{
			"cache_store": "memory",
		},
	}
	l := zerolog.Nop()
	fsPool, err := homefs.NewPool(client, baseCfg, nil, &l, homefs.WithDriverFactory(driverFactory))
	require.NoError(t, err)
	f.client = client
	f.hfs = homefs.New(fsPool)
	t.Cleanup(func() { _ = f.hfs.Shutdown(context.Background()) })
	return f
}

func TestHomePosixSharedWorkspacesMultiLocation(t *testing.T) {
	tmpRoot := t.TempDir()
	locA := filepath.Join(tmpRoot, "locA") // default location hosting shared workspaces
	locB := filepath.Join(tmpRoot, "locB") // user location

	userAID := "11111111-1111-4111-8111-111111111111"
	userA := &userpb.User{Id: &userpb.UserId{Idp: "nomido-home:h1", OpaqueId: userAID, Type: userpb.UserType_USER_TYPE_PRIMARY}, Username: "alice"}
	ctxA := ctxpkg.ContextSetUser(context.Background(), userA)

	f := newHomeFSFixture(t, tmpRoot, locA, locB,
		map[string]mockLocationState{userAID: {loc: "locB", readOnly: false}},
		mockLocationState{loc: "locA", readOnly: false})

	// Personal space lives on the user's location locB under homes/<uuid>.
	spA, err := f.hfs.CreateStorageSpace(ctxA, &provider.CreateStorageSpaceRequest{Name: "alice", Type: "personal", Owner: userA})
	require.NoError(t, err)
	_, err = f.hfs.CreateDir(ctxA, &provider.Reference{ResourceId: spA.StorageSpace.Root, Path: "docs"})
	require.NoError(t, err)
	require.DirExists(t, filepath.Join(locB, "homes", userAID, "docs"))
	require.NoDirExists(t, filepath.Join(locA, "homes", userAID))

	// Project/shared workspaces route to the default location's shared/workspaces/<space_id>.
	spP, err := f.hfs.CreateStorageSpace(ctxA, &provider.CreateStorageSpaceRequest{Name: "team", Type: "project", Owner: userA})
	require.NoError(t, err)
	_, projID, _, _ := storagespace.SplitID(spP.StorageSpace.Id.GetOpaqueId())
	require.DirExists(t, filepath.Join(locA, "shared", "workspaces", projID))
	require.NoDirExists(t, filepath.Join(locB, "shared", "workspaces", projID))

	// Writes into the project space land on locA.
	projFile := &provider.Reference{ResourceId: spP.StorageSpace.Root, Path: "readme.txt"}
	require.NoError(t, writeTestFile(ctxA, f.hfs, projFile, "team-doc"))
	require.FileExists(t, filepath.Join(locA, "shared", "workspaces", projID, "readme.txt"))
	require.Equal(t, "team-doc", readTestFile(t, ctxA, f.hfs, projFile))

	// ListStorageSpaces merges the personal space (locB) and shared workspaces (locA), deduped by id.
	spaces, err := f.hfs.ListStorageSpaces(ctxA, nil, false)
	require.NoError(t, err)
	require.Len(t, spaces, 2)

	// A TYPE_ID filter targeting the shared space only queries the default location.
	onlyShared, err := f.hfs.ListStorageSpaces(ctxA, []*provider.ListStorageSpacesRequest_Filter{{
		Type: provider.ListStorageSpacesRequest_Filter_TYPE_ID,
		Term: &provider.ListStorageSpacesRequest_Filter_Id{Id: &provider.StorageSpaceId{OpaqueId: spP.StorageSpace.Id.GetOpaqueId()}},
	}}, false)
	require.NoError(t, err)
	require.Len(t, onlyShared, 1)
	require.Equal(t, spP.StorageSpace.Id.GetOpaqueId(), onlyShared[0].GetId().GetOpaqueId())

	// A personal-only space-type filter skips the shared location.
	onlyPersonal, err := f.hfs.ListStorageSpaces(ctxA, []*provider.ListStorageSpacesRequest_Filter{{
		Type: provider.ListStorageSpacesRequest_Filter_TYPE_SPACE_TYPE,
		Term: &provider.ListStorageSpacesRequest_Filter_SpaceType{SpaceType: "personal"},
	}}, false)
	require.NoError(t, err)
	require.Len(t, onlyPersonal, 1)
	require.Equal(t, "personal", onlyPersonal[0].GetSpaceType())

	// Update/Delete of the shared space route to the default location; read_only there blocks writes.
	f.stateMu.Lock()
	f.shared = mockLocationState{loc: "locA", readOnly: true}
	f.stateMu.Unlock()
	require.NoError(t, nomidohome.NotifyHomeMoved(context.Background(), userAID))

	_, err = f.hfs.CreateStorageSpace(ctxA, &provider.CreateStorageSpaceRequest{Name: "blocked", Type: "project", Owner: userA})
	assertPermissionDenied(t, err)
	_, err = f.hfs.TouchFile(ctxA, projFile, false, "")
	assertPermissionDenied(t, err)
	_, err = f.hfs.Delete(ctxA, projFile)
	assertPermissionDenied(t, err)
	_, err = f.hfs.UpdateStorageSpace(ctxA, &provider.UpdateStorageSpaceRequest{StorageSpace: spP.StorageSpace})
	assertPermissionDenied(t, err)
	_, err = f.hfs.DeleteStorageSpace(ctxA, &provider.DeleteStorageSpaceRequest{Id: spP.StorageSpace.Id})
	assertPermissionDenied(t, err)

	// Reads from the read-only shared target still work; the personal space on locB stays writable.
	require.Equal(t, "team-doc", readTestFile(t, ctxA, f.hfs, projFile))
	_, err = f.hfs.CreateDir(ctxA, &provider.Reference{ResourceId: spA.StorageSpace.Root, Path: "docs2"})
	require.NoError(t, err)
	require.DirExists(t, filepath.Join(locB, "homes", userAID, "docs2"))
}
