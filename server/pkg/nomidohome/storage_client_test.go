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

func TestStorageClientResolveAndInvalidate(t *testing.T) {
	const userUUID = "11111111-1111-1111-1111-111111111111"

	t.Run("caches responses within TTL and invalidates synchronously", func(t *testing.T) {
		var calls atomic.Int32
		var location atomic.Value
		location.Store("loc-a")
		var readOnly atomic.Bool

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/internal/users/"+userUUID+"/storage" {
				http.NotFound(w, r)
				return
			}
			calls.Add(1)
			loc := location.Load().(string)
			ro := readOnly.Load()
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"path":"/storage/%s/homes/%s","read_only":%t}`, loc, userUUID, ro)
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

		res1, err := client.Resolve(context.Background(), userUUID)
		if err != nil {
			t.Fatalf("Resolve #1 failed: %v", err)
		}
		if res1.LocationID != "loc-a" || res1.Root != "/storage/loc-a" || res1.UserUUID != userUUID || res1.ReadOnly {
			t.Fatalf("unexpected storage response: %+v", res1)
		}
		if calls.Load() != 1 {
			t.Fatalf("expected 1 HTTP call, got %d", calls.Load())
		}

		// Mutate caller copy to verify cache isolation.
		res1.LocationID = "mutated"

		// Cached hit within TTL.
		res2, err := client.Resolve(context.Background(), userUUID)
		if err != nil {
			t.Fatalf("Resolve #2 failed: %v", err)
		}
		if res2.LocationID != "loc-a" {
			t.Fatalf("expected cached LocationID loc-a, got %q", res2.LocationID)
		}
		if calls.Load() != 1 {
			t.Fatalf("expected cached hit without HTTP call, got %d calls", calls.Load())
		}

		// Move user and invalidate synchronously.
		location.Store("loc-b")
		readOnly.Store(true)
		client.Invalidate(userUUID)

		res3, err := client.Resolve(context.Background(), userUUID)
		if err != nil {
			t.Fatalf("Resolve #3 after Invalidate failed: %v", err)
		}
		if res3.LocationID != "loc-b" || res3.Root != "/storage/loc-b" || !res3.ReadOnly {
			t.Fatalf("expected updated storage after Invalidate, got %+v", res3)
		}
		if calls.Load() != 2 {
			t.Fatalf("expected 2 HTTP calls after Invalidate, got %d", calls.Load())
		}

		// Advance past 5m TTL and verify refresh.
		location.Store("loc-c")
		readOnly.Store(false)
		nowMu.Lock()
		now = now.Add(5*time.Minute + time.Second)
		nowMu.Unlock()

		res4, err := client.Resolve(context.Background(), userUUID)
		if err != nil {
			t.Fatalf("Resolve #4 after TTL expiry failed: %v", err)
		}
		if res4.LocationID != "loc-c" || res4.ReadOnly {
			t.Fatalf("expected loc-c after TTL expiry, got %+v", res4)
		}
		if calls.Load() != 3 {
			t.Fatalf("expected 3 HTTP calls after TTL expiry, got %d", calls.Load())
		}
	})

	t.Run("coalesces concurrent misses with singleflight and avoids stale cache on concurrent invalidate", func(t *testing.T) {
		var calls atomic.Int32
		firstEntered := make(chan struct{})
		releaseFirst := make(chan struct{})

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			if n == 1 {
				close(firstEntered)
				<-releaseFirst
				_, _ = fmt.Fprintf(w, `{"path":"/storage/old-loc/homes/%s","read_only":true}`, userUUID)
				return
			}
			_, _ = fmt.Fprintf(w, `{"path":"/storage/new-loc/homes/%s","read_only":false}`, userUUID)
		}))
		defer srv.Close()

		client, err := NewStorageClient(srv.URL)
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
				_, err := client.Resolve(context.Background(), userUUID)
				errs <- err
			}()
		}

		<-firstEntered
		// Invalidate while the singleflight fetch is in flight.
		client.Invalidate(userUUID)
		close(releaseFirst)
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("concurrent Resolve returned error: %v", err)
			}
		}

		// Because Invalidate ran during the first fetch, stale "old-loc" must NOT be cached.
		after, err := client.Resolve(context.Background(), userUUID)
		if err != nil {
			t.Fatalf("Resolve after concurrent Invalidate failed: %v", err)
		}
		if after.LocationID != "new-loc" || after.ReadOnly {
			t.Fatalf("expected fresh new-loc after concurrent Invalidate, got %+v", after)
		}
		if calls.Load() != 2 {
			t.Fatalf("expected 2 total HTTP calls (1 coalesced + 1 post-invalidate), got %d", calls.Load())
		}
	})

	t.Run("maps 404 to ErrUnknownUser and rejects redirects", func(t *testing.T) {
		var mode atomic.Value
		mode.Store("notfound")

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch mode.Load().(string) {
			case "notfound":
				http.NotFound(w, r)
			case "redirect":
				http.Redirect(w, r, "/other", http.StatusFound)
			case "ok":
				_, _ = fmt.Fprintf(w, `{"path":"/storage/loc1/homes/%s","read_only":false}`, userUUID)
			}
		}))
		defer srv.Close()

		client, err := NewStorageClient(srv.URL)
		if err != nil {
			t.Fatalf("NewStorageClient failed: %v", err)
		}

		if _, err := client.Resolve(context.Background(), userUUID); !errors.Is(err, ErrUnknownUser) {
			t.Fatalf("expected ErrUnknownUser on 404, got %v", err)
		}

		mode.Store("redirect")
		if _, err := client.Resolve(context.Background(), userUUID); err == nil {
			t.Fatalf("expected redirect response to be rejected")
		}

		// Verify negative results were not cached.
		mode.Store("ok")
		got, err := client.Resolve(context.Background(), userUUID)
		if err != nil {
			t.Fatalf("expected success once user exists, got %v", err)
		}
		if got.LocationID != "loc1" {
			t.Fatalf("expected loc1, got %q", got.LocationID)
		}
	})

	t.Run("move handler registration and notification", func(t *testing.T) {
		var order []string
		unreg1 := RegisterMoveHandler(func(_ context.Context, id string) error {
			order = append(order, "h1:"+id)
			return nil
		})
		defer unreg1()

		unreg2 := RegisterMoveHandler(func(_ context.Context, id string) error {
			order = append(order, "h2:"+id)
			return nil
		})
		defer unreg2()

		if err := NotifyHomeMoved(context.Background(), userUUID); err != nil {
			t.Fatalf("NotifyHomeMoved failed: %v", err)
		}
		if len(order) != 2 || order[0] != "h1:"+userUUID || order[1] != "h2:"+userUUID {
			t.Fatalf("unexpected handler execution order: %v", order)
		}

		unreg1()
		unreg1() // idempotent
		order = nil
		if err := NotifyHomeMoved(context.Background(), userUUID); err != nil {
			t.Fatalf("NotifyHomeMoved after unregister failed: %v", err)
		}
		if len(order) != 1 || order[0] != "h2:"+userUUID {
			t.Fatalf("expected only h2 after unregistering h1, got %v", order)
		}

		if err := NotifyHomeMoved(context.Background(), "not-a-uuid"); !errors.Is(err, ErrInvalidUserUUID) {
			t.Fatalf("expected ErrInvalidUserUUID, got %v", err)
		}
	})
}

func TestStorageClientPathValidation(t *testing.T) {
	const userUUID = "22222222-2222-2222-2222-222222222222"
	const otherUUID = "33333333-3333-3333-3333-333333333333"

	t.Run("rejects unsafe storage paths from server", func(t *testing.T) {
		var returnedPath atomic.Value
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"path":%q,"read_only":false}`, returnedPath.Load().(string))
		}))
		defer srv.Close()

		client, err := NewStorageClient(srv.URL, WithCacheTTL(0))
		if err != nil {
			t.Fatalf("NewStorageClient failed: %v", err)
		}

		badPaths := []string{
			"",
			"/etc/passwd",
			"/storage/" + userUUID,
			"/storage/loc1/" + userUUID,                              // legacy 2-segment layout
			"/storage/loc1/other/" + userUUID,                        // missing literal "homes" segment
			"/storage/loc1/homes/" + userUUID + "/extra",             // 4 segments
			"/storage/loc1/homes/" + userUUID + "/",
			"/storage/loc1/../loc2/homes/" + userUUID,
			"/storage/../etc/homes/" + userUUID,
			"/storage//loc1/homes/" + userUUID,
			"/storage/./loc1/homes/" + userUUID,
			"/storage/loc1/homes/" + otherUUID, // uuid mismatch
			"/storage/loc\\1/homes/" + userUUID,
			"/storage/loc 1/homes/" + userUUID,
			"storage/loc1/homes/" + userUUID,
			"/storage/loc1/homes/not-a-uuid",
		}

		for _, p := range badPaths {
			returnedPath.Store(p)
			if _, err := client.Resolve(context.Background(), userUUID); !errors.Is(err, ErrInvalidStoragePath) {
				t.Fatalf("path %q: expected ErrInvalidStoragePath, got %v", p, err)
			}
		}

		returnedPath.Store("/storage/nvme-01/homes/" + userUUID)
		got, err := client.Resolve(context.Background(), userUUID)
		if err != nil {
			t.Fatalf("expected valid path to succeed, got %v", err)
		}
		if got.Root != "/storage/nvme-01" || got.LocationID != "nvme-01" || got.UserUUID != userUUID {
			t.Fatalf("unexpected parsed fields: %+v", got)
		}
	})

	t.Run("validates app_path and quota_bytes from C-1 responses", func(t *testing.T) {
		var payload atomic.Value
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(payload.Load().(string)))
		}))
		defer srv.Close()

		client, err := NewStorageClient(srv.URL, WithCacheTTL(0))
		if err != nil {
			t.Fatalf("NewStorageClient failed: %v", err)
		}

		quota := int64(1 << 30)
		payload.Store(fmt.Sprintf(`{"path":"/storage/loc1/homes/%s","app_path":"/storage/loc1/homes/%s/apps/notes","read_only":false,"quota_bytes":%d}`, userUUID, userUUID, quota))
		got, err := client.ResolveWithApp(context.Background(), userUUID, "note")
		if err != nil {
			t.Fatalf("expected app_path subdir to be accepted, got %v", err)
		}
		if got.AppPath != "/storage/loc1/homes/"+userUUID+"/apps/notes" || got.QuotaBytes == nil || *got.QuotaBytes != quota {
			t.Fatalf("unexpected app fields: %+v", got)
		}

		payload.Store(fmt.Sprintf(`{"path":"/storage/loc1/homes/%s","app_path":"/storage/loc1/homes/%s","read_only":true}`, userUUID, userUUID))
		got, err = client.ResolveWithApp(context.Background(), userUUID, "file")
		if err != nil || got.AppPath != got.Path || !got.ReadOnly {
			t.Fatalf("expected app_path == path for app=file, got %+v err=%v", got, err)
		}

		badPayloads := []string{
			fmt.Sprintf(`{"path":"/storage/loc1/homes/%s","app_path":"/storage/loc1/homes/%s/../../etc","read_only":false}`, userUUID, userUUID),
			fmt.Sprintf(`{"path":"/storage/loc1/homes/%s","app_path":"/storage/loc1/homes/%s/../other","read_only":false}`, userUUID, otherUUID),
			fmt.Sprintf(`{"path":"/storage/loc1/homes/%s","app_path":"/storage/other/homes/%s","read_only":false}`, userUUID, userUUID),
			fmt.Sprintf(`{"path":"/storage/loc1/homes/%s","app_path":"/storage/loc1/homes/%s\\x","read_only":false}`, userUUID, userUUID),
			fmt.Sprintf(`{"path":"/storage/loc1/homes/%s","read_only":false,"quota_bytes":-5}`, userUUID),
		}
		for _, p := range badPayloads {
			payload.Store(p)
			if _, err := client.Resolve(context.Background(), userUUID); !errors.Is(err, ErrInvalidStoragePath) {
				t.Fatalf("payload %q: expected ErrInvalidStoragePath, got %v", p, err)
			}
		}

		if _, err := client.ResolveWithApp(context.Background(), userUUID, "../evil"); !errors.Is(err, ErrInvalidStoragePath) {
			t.Fatalf("expected invalid app id to be rejected, got %v", err)
		}
	})

	t.Run("maps 403 to ErrInternalOnly and 400 to sentinel errors", func(t *testing.T) {
		var mode atomic.Value
		mode.Store("forbidden")
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch mode.Load().(string) {
			case "forbidden":
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":"INTERNAL_ONLY"}`))
			case "bad-uuid":
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"INVALID_UUID"}`))
			case "bad-app":
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"INVALID_APP"}`))
			}
		}))
		defer srv.Close()

		client, err := NewStorageClient(srv.URL, WithCacheTTL(0))
		if err != nil {
			t.Fatalf("NewStorageClient failed: %v", err)
		}

		mode.Store("forbidden")
		if _, err := client.Resolve(context.Background(), userUUID); !errors.Is(err, ErrInternalOnly) {
			t.Fatalf("expected ErrInternalOnly on 403, got %v", err)
		}
		mode.Store("bad-uuid")
		if _, err := client.Resolve(context.Background(), userUUID); !errors.Is(err, ErrInvalidUserUUID) {
			t.Fatalf("expected ErrInvalidUserUUID on 400 INVALID_UUID, got %v", err)
		}
		mode.Store("bad-app")
		if _, err := client.ResolveWithApp(context.Background(), userUUID, "ghost"); !errors.Is(err, ErrInvalidStoragePath) {
			t.Fatalf("expected ErrInvalidStoragePath on 400 INVALID_APP, got %v", err)
		}
	})

	t.Run("supports custom root prefix and validates inputs", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"path":"/tmp/custom-root/loc-1/homes/%s","read_only":false}`, userUUID)
		}))
		defer srv.Close()

		customClient, err := NewStorageClient(srv.URL, WithAllowedRootPrefix("/tmp/custom-root"))
		if err != nil {
			t.Fatalf("NewStorageClient with custom prefix failed: %v", err)
		}
		got, err := customClient.Resolve(context.Background(), userUUID)
		if err != nil {
			t.Fatalf("Resolve with custom prefix failed: %v", err)
		}
		if got.Root != "/tmp/custom-root/loc-1" || got.LocationID != "loc-1" {
			t.Fatalf("unexpected custom prefix result: %+v", got)
		}

		defaultClient, err := NewStorageClient(srv.URL)
		if err != nil {
			t.Fatalf("NewStorageClient failed: %v", err)
		}
		if _, err := defaultClient.Resolve(context.Background(), userUUID); !errors.Is(err, ErrInvalidStoragePath) {
			t.Fatalf("expected default client to reject /tmp/custom-root path, got %v", err)
		}

		// Reject invalid userUUID arguments before making network calls.
		for _, badUUID := range []string{"", "../etc", "not-a-uuid", "urn:uuid:" + userUUID} {
			if _, err := defaultClient.Resolve(context.Background(), badUUID); !errors.Is(err, ErrInvalidUserUUID) {
				t.Fatalf("uuid %q: expected ErrInvalidUserUUID, got %v", badUUID, err)
			}
		}

		// Reject invalid client constructor options.
		if _, err := NewStorageClient("http://user:pass@home:7781"); err == nil {
			t.Fatalf("expected userinfo baseURL to be rejected")
		}
		if _, err := NewStorageClient(srv.URL, WithAllowedRootPrefix("/")); err == nil {
			t.Fatalf("expected root '/' prefix to be rejected")
		}
		if _, err := NewStorageClient(srv.URL, WithAllowedRootPrefix("/storage/../etc")); err == nil {
			t.Fatalf("expected '..' in prefix to be rejected")
		}
	})
}
