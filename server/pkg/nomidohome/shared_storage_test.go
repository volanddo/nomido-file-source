package nomidohome

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSharedStorage(t *testing.T) {
	t.Run("caches within TTL, coalesces with singleflight, and InvalidateShared refreshes", func(t *testing.T) {
		var calls atomic.Int32
		var location atomic.Value
		location.Store("default")
		var readOnly atomic.Bool

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/internal/storage/shared" || r.Method != http.MethodGet {
				http.NotFound(w, r)
				return
			}
			calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"location_id":%q,"workspaces_path":"/storage/%s/shared/workspaces","read_only":%t}`,
				location.Load().(string), location.Load().(string), readOnly.Load())
		}))
		defer srv.Close()

		now := time.Unix(1_700_000_000, 0)
		var nowMu sync.Mutex
		clock := func() time.Time {
			nowMu.Lock()
			defer nowMu.Unlock()
			return now
		}

		client, err := NewStorageClient(srv.URL, WithCacheTTL(5*time.Minute), WithNow(clock))
		if err != nil {
			t.Fatalf("NewStorageClient failed: %v", err)
		}

		res1, err := client.ResolveShared(context.Background())
		if err != nil {
			t.Fatalf("ResolveShared #1 failed: %v", err)
		}
		if res1.LocationID != "default" || res1.Root != "/storage/default" || res1.WorkspacesPath != "/storage/default/shared/workspaces" {
			t.Fatalf("unexpected shared storage: %+v", res1)
		}
		if calls.Load() != 1 {
			t.Fatalf("expected 1 HTTP call, got %d", calls.Load())
		}

		res1.LocationID = "mutated"
		res2, err := client.ResolveShared(context.Background())
		if err != nil || res2.LocationID != "default" || calls.Load() != 1 {
			t.Fatalf("expected cached hit, got %+v err=%v calls=%d", res2, err, calls.Load())
		}

		readOnly.Store(true)
		client.InvalidateShared()
		res3, err := client.ResolveShared(context.Background())
		if err != nil || !res3.ReadOnly || calls.Load() != 2 {
			t.Fatalf("expected refresh after InvalidateShared, got %+v err=%v calls=%d", res3, err, calls.Load())
		}

		nowMu.Lock()
		now = now.Add(5*time.Minute + time.Second)
		nowMu.Unlock()
		readOnly.Store(false)
		if _, err := client.ResolveShared(context.Background()); err != nil || calls.Load() != 3 {
			t.Fatalf("expected refresh after TTL expiry, err=%v calls=%d", err, calls.Load())
		}
	})

	t.Run("coalesces concurrent misses and never caches errors", func(t *testing.T) {
		var calls atomic.Int32
		var mode atomic.Value
		mode.Store("notready")
		firstEntered := make(chan struct{})
		releaseFirst := make(chan struct{})
		var once sync.Once

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := calls.Add(1)
			if n == 1 {
				once.Do(func() { close(firstEntered) })
				<-releaseFirst
			}
			switch mode.Load().(string) {
			case "notready":
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":"STORAGE_NOT_READY"}`))
			case "forbidden":
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":"INTERNAL_ONLY"}`))
			case "redirect":
				http.Redirect(w, r, "/elsewhere", http.StatusFound)
			default:
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"location_id":"default","workspaces_path":"/storage/default/shared/workspaces","read_only":false}`))
			}
		}))
		defer srv.Close()

		client, err := NewStorageClient(srv.URL, WithCacheTTL(time.Minute))
		if err != nil {
			t.Fatalf("NewStorageClient failed: %v", err)
		}

		const workers = 6
		var wg sync.WaitGroup
		wg.Add(workers)
		errs := make(chan error, workers)
		for i := 0; i < workers; i++ {
			go func() {
				defer wg.Done()
				_, err := client.ResolveShared(context.Background())
				errs <- err
			}()
		}
		<-firstEntered
		client.InvalidateShared()
		close(releaseFirst)
		wg.Wait()
		close(errs)
		for err := range errs {
			if !errors.Is(err, ErrStorageNotReady) {
				t.Fatalf("expected ErrStorageNotReady from coalesced fetch, got %v", err)
			}
		}
		if calls.Load() != 1 {
			t.Fatalf("expected 1 coalesced HTTP call, got %d", calls.Load())
		}

		// Errors must not be cached: a subsequent call must hit the server again.
		mode.Store("ok")
		got, err := client.ResolveShared(context.Background())
		if err != nil || got.LocationID != "default" {
			t.Fatalf("expected success after error, got %+v err=%v", got, err)
		}
		if calls.Load() != 2 {
			t.Fatalf("expected a fresh HTTP call after an error, got %d", calls.Load())
		}

		client.InvalidateShared()
		mode.Store("forbidden")
		if _, err := client.ResolveShared(context.Background()); !errors.Is(err, ErrInternalOnly) {
			t.Fatalf("expected ErrInternalOnly on 403, got %v", err)
		}
		client.InvalidateShared()
		mode.Store("redirect")
		if _, err := client.ResolveShared(context.Background()); err == nil {
			t.Fatalf("expected redirect to be rejected")
		}
	})
}

func TestSharedStorageValidation(t *testing.T) {
	t.Run("rejects unsafe or mismatched shared payloads", func(t *testing.T) {
		bad := []SharedStorage{
			{LocationID: "default", WorkspacesPath: ""},
			{LocationID: "default", WorkspacesPath: "/etc/shared/workspaces"},
			{LocationID: "default", WorkspacesPath: "/storage/default/shared"},
			{LocationID: "default", WorkspacesPath: "/storage/default/shared/workspaces/extra"},
			{LocationID: "default", WorkspacesPath: "/storage/default/workspaces/shared"},
			{LocationID: "default", WorkspacesPath: "/storage/other/shared/workspaces"},
			{LocationID: "default", WorkspacesPath: "/storage/default/shared/../workspaces"},
			{LocationID: "default", WorkspacesPath: "/storage//default/shared/workspaces"},
			{LocationID: "default", WorkspacesPath: "/storage/default/shared/workspaces/"},
			{LocationID: "de fault", WorkspacesPath: "/storage/de fault/shared/workspaces"},
			{LocationID: "", WorkspacesPath: "/storage/default/shared/workspaces"},
			{LocationID: "default", WorkspacesPath: "/storage/default/shared/workspaces\\x"},
		}
		for _, st := range bad {
			st := st
			if err := validateAndPopulateSharedStorage(&st, "/storage"); !errors.Is(err, ErrInvalidStoragePath) {
				t.Fatalf("payload %+v: expected ErrInvalidStoragePath, got %v", st, err)
			}
		}
	})

	t.Run("accepts the C-2 default-location layout", func(t *testing.T) {
		st := SharedStorage{LocationID: "default", WorkspacesPath: "/storage/default/shared/workspaces", ReadOnly: true}
		if err := validateAndPopulateSharedStorage(&st, "/storage"); err != nil {
			t.Fatalf("expected valid payload, got %v", err)
		}
		if st.Root != "/storage/default" {
			t.Fatalf("unexpected root %q", st.Root)
		}

		custom := SharedStorage{LocationID: "nvme-01", WorkspacesPath: "/data/nvme-01/shared/workspaces"}
		if err := validateAndPopulateSharedStorage(&custom, "/data"); err != nil || custom.Root != "/data/nvme-01" {
			t.Fatalf("custom prefix: err=%v root=%q", err, custom.Root)
		}
	})
}
