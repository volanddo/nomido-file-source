package indexer_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	sprovider "github.com/cs3org/go-cs3apis/cs3/storage/provider/v1beta1"

	"github.com/opencloud-eu/opencloud/pkg/log"
	"github.com/opencloud-eu/opencloud/services/search/pkg/aiclient"
	"github.com/opencloud-eu/opencloud/services/search/pkg/config"
	"github.com/opencloud-eu/opencloud/services/search/pkg/indexer"
	"github.com/opencloud-eu/opencloud/services/search/pkg/nomidostore"
	"github.com/opencloud-eu/opencloud/services/search/pkg/vecindex"
)

type fakeIndexer struct {
	mu    sync.Mutex
	calls []string
	force []bool
	err   error
}

func (f *fakeIndexer) IndexSpace(id *sprovider.StorageSpaceId, forceRescan bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, id.GetOpaqueId())
	f.force = append(f.force, forceRescan)
	return f.err
}

func (f *fakeIndexer) callsSnapshot() ([]string, []bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...), append([]bool(nil), f.force...)
}

func testSpace(id, typ string) *sprovider.StorageSpace {
	return &sprovider.StorageSpace{
		Id:        &sprovider.StorageSpaceId{OpaqueId: id},
		Root:      &sprovider.ResourceId{StorageId: "st", SpaceId: id, OpaqueId: id},
		SpaceType: typ,
	}
}

func newTestStore(t *testing.T) (*nomidostore.Store, *vecindex.Index) {
	t.Helper()
	dir := t.TempDir()
	store, err := nomidostore.Open(dir)
	if err != nil {
		t.Fatalf("nomidostore.Open: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	vec, err := vecindex.Open(filepath.Join(dir, "vectors"), store.DB())
	if err != nil {
		t.Fatalf("vecindex.Open: %v", err)
	}
	t.Cleanup(func() { vec.Close() })
	return store, vec
}

func newHealthServer(t *testing.T, model string) (*httptest.Server, *aiclient.Client) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":     "ok",
			"profile":    "LOW",
			"text_model": model,
			"text_dim":   4,
			"clip_model": "openclip-xlmr-b32",
			"clip_dim":   8,
		})
	}))
	t.Cleanup(srv.Close)
	return srv, aiclient.New(config.AI{URL: srv.URL, APIKey: "test"}, log.NopLogger())
}

func TestBackfillAllSpaces(t *testing.T) {
	store, vec := newTestStore(t)
	idx := &fakeIndexer{}
	spaces := []*sprovider.StorageSpace{testSpace("s1", "personal"), testSpace("mp", "mountpoint"), testSpace("s2", "project")}
	m := indexer.NewMaintenance(store, vec, nil, idx, func(context.Context) ([]*sprovider.StorageSpace, error) {
		return spaces, nil
	}, func(ids []string) (map[string]bool, error) {
		return map[string]bool{}, nil
	}, 6, log.NopLogger())

	if err := m.Backfill(context.Background()); err != nil {
		t.Fatalf("Backfill: %v", err)
	}
	calls, force := idx.callsSnapshot()
	if len(calls) != 2 || calls[0] != "s1" || calls[1] != "s2" {
		t.Fatalf("IndexSpace calls = %v, want [s1 s2] (mountpoint skipped)", calls)
	}
	for i, f := range force {
		if !f {
			t.Errorf("call %d forceRescan = false, want true", i)
		}
	}
	state, ok, err := store.GetState("nomidocloud.backfill")
	if err != nil || !ok || state != "6" {
		t.Fatalf("backfill state = %q ok=%v err=%v, want 6", state, ok, err)
	}
	var done []string
	raw, ok, _ := store.GetState("nomidocloud.backfill.done")
	if !ok || json.Unmarshal([]byte(raw), &done) != nil || len(done) != 2 {
		t.Fatalf("backfill.done = %q, want 2 entries", raw)
	}
}

func TestBackfillResume(t *testing.T) {
	store, vec := newTestStore(t)
	if err := store.PutState("nomidocloud.backfill", "5"); err != nil {
		t.Fatal(err)
	}
	if err := store.PutState("nomidocloud.backfill.done", `["s1"]`); err != nil {
		t.Fatal(err)
	}
	idx := &fakeIndexer{}
	spaces := []*sprovider.StorageSpace{testSpace("s1", "personal"), testSpace("s2", "personal")}
	m := indexer.NewMaintenance(store, vec, nil, idx, func(context.Context) ([]*sprovider.StorageSpace, error) {
		return spaces, nil
	}, nil, 6, log.NopLogger())

	if err := m.Backfill(context.Background()); err != nil {
		t.Fatalf("Backfill: %v", err)
	}
	calls, _ := idx.callsSnapshot()
	if len(calls) != 1 || calls[0] != "s2" {
		t.Fatalf("IndexSpace calls = %v, want [s2] (s1 already done)", calls)
	}
}

func TestBackfillSkippedWhenCurrent(t *testing.T) {
	store, vec := newTestStore(t)
	if err := store.PutState("nomidocloud.backfill", "6"); err != nil {
		t.Fatal(err)
	}
	idx := &fakeIndexer{}
	listed := false
	m := indexer.NewMaintenance(store, vec, nil, idx, func(context.Context) ([]*sprovider.StorageSpace, error) {
		listed = true
		return nil, nil
	}, nil, 6, log.NopLogger())

	if err := m.Backfill(context.Background()); err != nil {
		t.Fatalf("Backfill: %v", err)
	}
	calls, _ := idx.callsSnapshot()
	if len(calls) != 0 || listed {
		t.Fatalf("calls = %v listed = %v, want no calls and no listing when the schema is current", calls, listed)
	}
}

func TestBackfillWaitsForQueue(t *testing.T) {
	store, vec := newTestStore(t)
	for i := 0; i < 64; i++ {
		if err := store.Queue().Enqueue(nomidostore.Job{ResourceID: fmt.Sprintf("r%d", i), Kind: nomidostore.JobOCR}); err != nil {
			t.Fatal(err)
		}
	}
	idx := &fakeIndexer{}
	spaces := []*sprovider.StorageSpace{testSpace("s1", "personal")}
	m := indexer.NewMaintenance(store, vec, nil, idx, func(context.Context) ([]*sprovider.StorageSpace, error) {
		return spaces, nil
	}, nil, 6, log.NopLogger())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- m.Backfill(ctx) }()

	// the queue is full: no space may be indexed yet
	time.Sleep(300 * time.Millisecond)
	if calls, _ := idx.callsSnapshot(); len(calls) != 0 {
		t.Fatalf("IndexSpace called while the queue was full: %v", calls)
	}
	// free one queue slot: the backfill proceeds
	if err := store.Queue().DropResource("r0"); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(5 * time.Second)
	for {
		if calls, _ := idx.callsSnapshot(); len(calls) == 1 {
			break
		}
		select {
		case <-deadline:
			t.Fatal("backfill did not proceed after a queue slot was freed")
		case <-time.After(50 * time.Millisecond):
		}
	}
	cancel()
	<-done
}

func TestBackfillServiceContext(t *testing.T) {
	store, vec := newTestStore(t)
	idx := &fakeIndexer{}
	type ctxKey struct{}
	ctx := context.WithValue(context.Background(), ctxKey{}, "service")
	m := indexer.NewMaintenance(store, vec, nil, idx, func(got context.Context) ([]*sprovider.StorageSpace, error) {
		if got.Value(ctxKey{}) != "service" {
			t.Errorf("lister did not receive the runner context")
		}
		return []*sprovider.StorageSpace{testSpace("s1", "personal")}, nil
	}, nil, 6, log.NopLogger())

	if err := m.Backfill(ctx); err != nil {
		t.Fatalf("Backfill: %v", err)
	}
	if calls, _ := idx.callsSnapshot(); len(calls) != 1 {
		t.Fatalf("calls = %v, want 1", calls)
	}
}

func TestModelChange(t *testing.T) {
	store, vec := newTestStore(t)
	for _, id := range []string{"r1", "r2"} {
		if err := store.Texts().Put(id, nomidostore.TextEntry{Version: "v1", Text: "hello", Source: "local", SpaceRootID: "sp1"}); err != nil {
			t.Fatal(err)
		}
	}
	entries := []vecindex.Entry{{Vector: []float32{1, 0, 0, 0}, Start: 0, End: 5, TMs: -1}}
	if err := vec.Put("old-model", 4, "r1", "sp1", "v1", entries); err != nil {
		t.Fatal(err)
	}
	_, ai := newHealthServer(t, "new-model")
	m := indexer.NewMaintenance(store, vec, ai, &fakeIndexer{}, nil, nil, 6, log.NopLogger())

	if err := m.CheckModel(context.Background()); err != nil {
		t.Fatalf("CheckModel: %v", err)
	}
	// one embed job per cached text
	if n, err := store.Queue().Len(); err != nil || n != 2 {
		t.Fatalf("queue len = %d err=%v, want 2", n, err)
	}
	job, ok, err := store.Queue().Next(time.Now())
	if err != nil || !ok || job.Kind != nomidostore.JobEmbed || (job.ResourceID != "r1" && job.ResourceID != "r2") {
		t.Fatalf("next job = %+v ok=%v err=%v, want an embed job", job, ok, err)
	}
	// the old model's vectors are dropped
	models, err := vec.Models()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range models {
		if name == "old-model" {
			t.Fatalf("old model still present: %v", models)
		}
	}
	// the state is updated; a second run is a no-op
	state, _, _ := store.GetState("nomidocloud.text_model")
	if state != "new-model" {
		t.Fatalf("text_model state = %q, want new-model", state)
	}
	if err := m.CheckModel(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n, _ := store.Queue().Len(); n != 2 {
		t.Fatalf("queue len after second check = %d, want 2 (unchanged)", n)
	}
}

func TestModelChangeHealthErrorIsNoOp(t *testing.T) {
	store, vec := newTestStore(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	ai := aiclient.New(config.AI{URL: srv.URL, APIKey: "test"}, log.NopLogger())
	m := indexer.NewMaintenance(store, vec, ai, &fakeIndexer{}, nil, nil, 6, log.NopLogger())

	if err := m.CheckModel(context.Background()); err != nil {
		t.Fatalf("CheckModel with failing health must be a no-op, got %v", err)
	}
	if _, ok, _ := store.GetState("nomidocloud.text_model"); ok {
		t.Fatal("state must not be written when the health call fails")
	}
}

func TestSweep(t *testing.T) {
	store, vec := newTestStore(t)
	if err := store.Texts().Put("r1", nomidostore.TextEntry{Version: "v1", Text: "a", Source: "local", SpaceRootID: "sp1"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Texts().Put("r2", nomidostore.TextEntry{Version: "v1", Text: "b", Source: "local", SpaceRootID: "sp1"}); err != nil {
		t.Fatal(err)
	}
	entries := []vecindex.Entry{{Vector: []float32{1, 0, 0, 0}, Start: 0, End: 1, TMs: -1}}
	if err := vec.Put("m", 4, "r3", "sp1", "v1", entries); err != nil {
		t.Fatal(err)
	}
	if err := store.Queue().Enqueue(nomidostore.Job{ResourceID: "r2", Kind: nomidostore.JobEmbed}); err != nil {
		t.Fatal(err)
	}
	known := func(ids []string) (map[string]bool, error) {
		return map[string]bool{"r1": true}, nil // r2 and r3 are gone from the index
	}
	m := indexer.NewMaintenance(store, vec, nil, &fakeIndexer{}, nil, known, 6, log.NopLogger())

	if err := m.Sweep(context.Background()); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if _, ok, _ := store.Texts().Get("r1"); !ok {
		t.Fatal("known id r1 must be kept")
	}
	if _, ok, _ := store.Texts().Get("r2"); ok {
		t.Fatal("unknown id r2 must be removed from the text cache")
	}
	ids, err := vec.ResourceIDs("m")
	if err != nil || len(ids) != 0 {
		t.Fatalf("vectors of unknown id r3 must be removed, got %v err=%v", ids, err)
	}
	if n, _ := store.Queue().Len(); n != 0 {
		t.Fatalf("queue len = %d, want 0 (job of r2 dropped)", n)
	}
}
