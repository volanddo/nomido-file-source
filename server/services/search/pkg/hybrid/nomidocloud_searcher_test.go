package hybrid_test

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	sprovider "github.com/cs3org/go-cs3apis/cs3/storage/provider/v1beta1"
	"github.com/opencloud-eu/reva/v3/pkg/storagespace"
	"github.com/rs/zerolog"

	"github.com/opencloud-eu/opencloud/pkg/log"
	searchmsg "github.com/opencloud-eu/opencloud/protogen/gen/opencloud/messages/search/v0"
	searchsvc "github.com/opencloud-eu/opencloud/protogen/gen/opencloud/services/search/v0"
	"github.com/opencloud-eu/opencloud/services/search/pkg/aiclient"
	"github.com/opencloud-eu/opencloud/services/search/pkg/bleve"
	"github.com/opencloud-eu/opencloud/services/search/pkg/config"
	"github.com/opencloud-eu/opencloud/services/search/pkg/content"
	"github.com/opencloud-eu/opencloud/services/search/pkg/hybrid"
	"github.com/opencloud-eu/opencloud/services/search/pkg/nomidostore"
	bleveQuery "github.com/opencloud-eu/opencloud/services/search/pkg/query/bleve"
	"github.com/opencloud-eu/opencloud/services/search/pkg/search"
	"github.com/opencloud-eu/opencloud/services/search/pkg/vecindex"
)

type fakeEncoder struct {
	enabled bool
	health  aiclient.Health
	hErr    error
	te      aiclient.TextEmbedding
	teErr   error
	clip    []float32
	clipErr error
	delay   time.Duration

	lastKind     string
	lastTexts    []string
	lastClipText string
}

func (f *fakeEncoder) Enabled() bool { return f.enabled }

func (f *fakeEncoder) Health(ctx context.Context) (aiclient.Health, error) {
	if f.delay > 0 {
		select {
		case <-time.After(f.delay):
		case <-ctx.Done():
			return aiclient.Health{}, ctx.Err()
		}
	}
	return f.health, f.hErr
}

func (f *fakeEncoder) TextEmbed(ctx context.Context, kind string, texts []string, _ aiclient.Priority) (aiclient.TextEmbedding, error) {
	f.lastKind = kind
	f.lastTexts = append([]string(nil), texts...)
	if f.delay > 0 {
		select {
		case <-time.After(f.delay):
		case <-ctx.Done():
			return aiclient.TextEmbedding{}, ctx.Err()
		}
	}
	return f.te, f.teErr
}

func (f *fakeEncoder) EmbedText(ctx context.Context, text string, _ aiclient.Priority) ([]float32, error) {
	f.lastClipText = text
	if f.delay > 0 {
		select {
		case <-time.After(f.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return f.clip, f.clipErr
}

type fakeEngine struct {
	fn   func(ctx context.Context, req *searchsvc.SearchIndexRequest) (*searchsvc.SearchIndexResponse, error)
	reqs []*searchsvc.SearchIndexRequest
}

func (f *fakeEngine) Search(ctx context.Context, req *searchsvc.SearchIndexRequest) (*searchsvc.SearchIndexResponse, error) {
	f.reqs = append(f.reqs, req)
	return f.fn(ctx, req)
}

func newTestStores(t *testing.T) (*nomidostore.Store, *vecindex.Index) {
	t.Helper()
	dir := t.TempDir()
	store, err := nomidostore.Open(dir)
	if err != nil {
		t.Fatalf("nomidostore.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	vec, err := vecindex.Open(filepath.Join(dir, "vec"), store.DB())
	if err != nil {
		t.Fatalf("vecindex.Open: %v", err)
	}
	t.Cleanup(func() { _ = vec.Close() })
	return store, vec
}

func newRealBleve(t *testing.T) *bleve.Backend {
	t.Helper()
	idx, _, err := bleve.NewIndex(t.TempDir(), log.NopLogger())
	if err != nil {
		t.Fatalf("bleve.NewIndex: %v", err)
	}
	t.Cleanup(func() { _ = idx.Close() })
	return bleve.NewBackend(idx, bleveQuery.DefaultCreator, log.NopLogger())
}

func makeMatch(id, name string, score float32, count uint32, hl string) *searchmsg.Match {
	rid, err := storagespace.ParseID(id)
	if err != nil {
		panic(err)
	}
	return &searchmsg.Match{
		Score: score,
		Entity: &searchmsg.Entity{
			Id: &searchmsg.ResourceID{
				StorageId: rid.StorageId,
				SpaceId:   rid.SpaceId,
				OpaqueId:  rid.OpaqueId,
			},
			Name:             name,
			Highlights:       hl,
			NomidoMatchCount: count,
		},
	}
}

func matchResourceID(m *searchmsg.Match) string {
	id := m.GetEntity().GetId()
	return storagespace.FormatResourceID(&sprovider.ResourceId{
		StorageId: id.GetStorageId(),
		SpaceId:   id.GetSpaceId(),
		OpaqueId:  id.GetOpaqueId(),
	})
}

func TestKeywordAllWords(t *testing.T) {
	eng := newRealBleve(t)
	store, vec := newTestStores(t)
	h := hybrid.NewSearcher(nil, vec, store.Texts(), config.AI{}, log.NopLogger())

	docs := []search.Resource{
		{
			ID: "1$2!10", RootID: "1$2!2", Path: "./doc1.txt",
			Type:     uint64(sprovider.ResourceType_RESOURCE_TYPE_FILE),
			Document: content.Document{Name: "doc1.txt", Content: "Voici le rapport de cet été annuel"},
		},
		{
			ID: "1$2!11", RootID: "1$2!2", Path: "./doc2.txt",
			Type:     uint64(sprovider.ResourceType_RESOURCE_TYPE_FILE),
			Document: content.Document{Name: "doc2.txt", Content: "Rapport seulement sans saison"},
		},
		{
			ID: "1$2!12", RootID: "1$2!2", Path: "./doc3.txt",
			Type:     uint64(sprovider.ResourceType_RESOURCE_TYPE_FILE),
			Document: content.Document{Name: "doc3.txt", Content: "ÉTÉ chaud et budget rapport"},
		},
		{
			ID: "1$2!13", RootID: "1$2!2", Path: "./doc4.txt",
			Type:     uint64(sprovider.ResourceType_RESOURCE_TYPE_FILE),
			Document: content.Document{Name: "doc4.txt", Content: "rapport annuel ... rapport annuel"},
		},
	}
	for _, d := range docs {
		if err := eng.Upsert(d.ID, d); err != nil {
			t.Fatalf("Upsert(%s): %v", d.ID, err)
		}
	}

	q := `(name:"*ete Rapport*" OR content:"ete Rapport")`
	p := h.Prepare(context.Background(), q)
	res, err := h.Search(context.Background(), eng, &searchsvc.SearchIndexRequest{Query: q}, "1$2!2", p)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(res.Matches) != 2 {
		t.Fatalf("got %d matches, want 2", len(res.Matches))
	}
	got := map[string]bool{}
	for _, m := range res.Matches {
		got[matchResourceID(m)] = true
		if m.Entity.NomidoMatchKind != "keyword" {
			t.Fatalf("kind = %q, want keyword", m.Entity.NomidoMatchKind)
		}
	}
	if !got["1$2!10"] || !got["1$2!12"] || got["1$2!11"] {
		t.Fatalf("unexpected matches: %#v", got)
	}

	// Quoted phrase matches exact phrase only and divides raw occurrence count by len(Words).
	pq := `content:"""rapport annuel"""`
	pp := h.Prepare(context.Background(), pq)
	pres, err := h.Search(context.Background(), eng, &searchsvc.SearchIndexRequest{Query: pq}, "1$2!2", pp)
	if err != nil {
		t.Fatalf("phrase Search: %v", err)
	}
	if len(pres.Matches) != 1 || matchResourceID(pres.Matches[0]) != "1$2!13" {
		t.Fatalf("phrase matches = %#v, want only 1$2!13", pres.Matches)
	}
	if pres.Matches[0].Entity.NomidoMatchCount != 2 {
		t.Fatalf("phrase NomidoMatchCount = %d, want 2", pres.Matches[0].Entity.NomidoMatchCount)
	}
}

func TestOccurrenceRanking(t *testing.T) {
	store, vec := newTestStores(t)
	h := hybrid.NewSearcher(nil, vec, store.Texts(), config.AI{}, log.NopLogger())

	eng := &fakeEngine{
		fn: func(_ context.Context, _ *searchsvc.SearchIndexRequest) (*searchsvc.SearchIndexResponse, error) {
			return &searchsvc.SearchIndexResponse{
				Matches: []*searchmsg.Match{
					makeMatch("1$2!1", "a.txt", 10.0, 1, "<mark>x</mark>"),
					makeMatch("1$2!2", "b.txt", 2.0, 5, "<mark>x</mark>"),
					makeMatch("1$2!3", "c.txt", 4.0, 5, "<mark>x</mark>"),
				},
				TotalMatches: 3,
			}, nil
		},
	}

	q := `content:"budget"`
	p := h.Prepare(context.Background(), q)
	res, err := h.Search(context.Background(), eng, &searchsvc.SearchIndexRequest{Query: q}, "1$2!2", p)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	wantOrder := []string{"1$2!3", "1$2!2", "1$2!1"}
	for i, want := range wantOrder {
		if got := matchResourceID(res.Matches[i]); got != want {
			t.Fatalf("pos %d: got %s, want %s", i, got, want)
		}
	}
}

func TestMeaningBranch(t *testing.T) {
	store, vec := newTestStores(t)
	model := "multilingual-e5-small-int8"
	qVec := []float32{1, 0, 0, 0}

	// Put 55 vectors to verify kText=50 limit per space.
	for i := 1; i <= 55; i++ {
		id := fmt.Sprintf("1$2!%d", i)
		scoreVec := []float32{float32(i) / 100.0, 1, 0, 0}
		if err := vec.Put(model, 4, id, "1$2!2", "v1", []vecindex.Entry{
			{Vector: scoreVec, Start: 0, End: 12, TMs: -1},
		}); err != nil {
			t.Fatalf("vec.Put: %v", err)
		}
		if err := store.Texts().Put(id, nomidostore.TextEntry{Version: "v1", Text: "hello world!", SpaceRootID: "1$2!2"}); err != nil {
			t.Fatalf("Texts.Put: %v", err)
		}
	}

	enc := &fakeEncoder{
		enabled: true,
		health:  aiclient.Health{Status: "ok", TextModel: model, TextDim: 4},
		te:      aiclient.TextEmbedding{Model: model, Dim: 4, Embeddings: [][]float32{qVec}},
		clipErr: &aiclient.RetryableError{Code: "busy"},
	}
	h := hybrid.NewSearcher(enc, vec, store.Texts(), config.AI{InteractiveTimeout: time.Second}, log.NopLogger())

	eng := &fakeEngine{
		fn: func(_ context.Context, req *searchsvc.SearchIndexRequest) (*searchsvc.SearchIndexResponse, error) {
			if strings.Count(req.Query, `"1$2!`) != 50 {
				t.Fatalf("expected 50 vector ids in rewritten query, got query=%s", req.Query)
			}
			return &searchsvc.SearchIndexResponse{
				Matches:      []*searchmsg.Match{makeMatch("1$2!55", "f55.txt", 1.0, 0, "")},
				TotalMatches: 1,
			}, nil
		},
	}

	q := `content:"budget"`
	p := h.Prepare(context.Background(), q)
	if enc.lastKind != "query" || len(enc.lastTexts) != 1 || enc.lastTexts[0] != "budget" {
		t.Fatalf("unexpected TextEmbed call: kind=%q texts=%#v", enc.lastKind, enc.lastTexts)
	}
	res, err := h.Search(context.Background(), eng, &searchsvc.SearchIndexRequest{Query: q}, "1$2!2", p)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(res.Matches) != 1 {
		t.Fatalf("got %d matches, want 1", len(res.Matches))
	}
	if res.Matches[0].Entity.NomidoMatchKind != "meaning" || res.Matches[0].Entity.NomidoMatchCount != 0 {
		t.Fatalf("got kind=%q count=%d", res.Matches[0].Entity.NomidoMatchKind, res.Matches[0].Entity.NomidoMatchCount)
	}
}

func TestModelMismatchIgnored(t *testing.T) {
	store, vec := newTestStores(t)
	if err := vec.Put("multilingual-e5-small-int8", 2, "1$2!10", "1$2!2", "v1", []vecindex.Entry{
		{Vector: []float32{1, 0}, Start: 0, End: 5, TMs: -1},
	}); err != nil {
		t.Fatal(err)
	}
	if err := vec.Put("bge-m3-int8", 2, "1$2!20", "1$2!2", "v1", []vecindex.Entry{
		{Vector: []float32{1, 0}, Start: 0, End: 5, TMs: -1},
	}); err != nil {
		t.Fatal(err)
	}

	enc := &fakeEncoder{
		enabled: true,
		health:  aiclient.Health{Status: "ok", TextModel: "bge-m3-int8", TextDim: 2},
		te:      aiclient.TextEmbedding{Model: "bge-m3-int8", Dim: 2, Embeddings: [][]float32{{1, 0}}},
	}
	h := hybrid.NewSearcher(enc, vec, store.Texts(), config.AI{}, log.NopLogger())

	eng := &fakeEngine{
		fn: func(_ context.Context, req *searchsvc.SearchIndexRequest) (*searchsvc.SearchIndexResponse, error) {
			if strings.Contains(req.Query, "1$2!10") {
				t.Fatalf("old model vector leaked into query: %s", req.Query)
			}
			if !strings.Contains(req.Query, "1$2!20") {
				t.Fatalf("active model vector missing from query: %s", req.Query)
			}
			return &searchsvc.SearchIndexResponse{
				Matches:      []*searchmsg.Match{makeMatch("1$2!20", "new.txt", 1.0, 0, "")},
				TotalMatches: 1,
			}, nil
		},
	}

	q := `content:"budget"`
	p := h.Prepare(context.Background(), q)
	res, err := h.Search(context.Background(), eng, &searchsvc.SearchIndexRequest{Query: q}, "1$2!2", p)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Matches) != 1 || matchResourceID(res.Matches[0]) != "1$2!20" {
		t.Fatalf("unexpected matches: %#v", res.Matches)
	}
}

func TestClipBranch(t *testing.T) {
	store, vec := newTestStores(t)
	for i := 1; i <= 25; i++ {
		id := fmt.Sprintf("1$2!%d", i)
		if err := vec.Put("openclip-xlmr-b32", 2, id, "1$2!2", "v1", []vecindex.Entry{
			{Vector: []float32{float32(i) / 30.0, 1}, Start: -1, End: -1, TMs: -1},
		}); err != nil {
			t.Fatal(err)
		}
	}

	enc := &fakeEncoder{
		enabled: true,
		teErr:   &aiclient.RetryableError{Code: "busy"},
		clip:    []float32{1, 0},
	}
	h := hybrid.NewSearcher(enc, vec, store.Texts(), config.AI{}, log.NopLogger())

	eng := &fakeEngine{
		fn: func(_ context.Context, req *searchsvc.SearchIndexRequest) (*searchsvc.SearchIndexResponse, error) {
			if strings.Count(req.Query, `"1$2!`) != 20 {
				t.Fatalf("expected kClip=20 vector ids, got query=%s", req.Query)
			}
			return &searchsvc.SearchIndexResponse{
				Matches: []*searchmsg.Match{
					makeMatch("1$2!25", "beach_photo.jpg", 0.5, 0, ""),
				},
				TotalMatches: 1,
			}, nil
		},
	}

	q := `sunset`
	p := h.Prepare(context.Background(), q)
	if enc.lastClipText != "sunset" {
		t.Fatalf("EmbedText = %q, want sunset", enc.lastClipText)
	}
	res, err := h.Search(context.Background(), eng, &searchsvc.SearchIndexRequest{Query: q}, "1$2!2", p)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Matches) != 1 || res.Matches[0].Entity.NomidoMatchKind != "meaning" || res.Matches[0].Entity.Highlights != "" {
		t.Fatalf("unexpected CLIP match: %+v", res.Matches[0])
	}
}

func TestHybridSearchMerged(t *testing.T) {
	store, vec := newTestStores(t)
	textModel := "multilingual-e5-small-int8"
	// Doc2 (rank 2 in text), Doc3 (rank 1 in text)
	_ = vec.Put(textModel, 2, "1$2!3", "1$2!2", "v1", []vecindex.Entry{{Vector: []float32{1, 0}, Start: 0, End: 5, TMs: -1}})
	_ = vec.Put(textModel, 2, "1$2!2", "1$2!2", "v1", []vecindex.Entry{{Vector: []float32{0.6, 0.8}, Start: 0, End: 5, TMs: -1}})
	// Doc2 (rank 1 in clip)
	_ = vec.Put("openclip-xlmr-b32", 2, "1$2!2", "1$2!2", "v1", []vecindex.Entry{{Vector: []float32{1, 0}, Start: -1, End: -1, TMs: -1}})

	enc := &fakeEncoder{
		enabled: true,
		health:  aiclient.Health{Status: "ok", TextModel: textModel, TextDim: 2},
		te:      aiclient.TextEmbedding{Model: textModel, Dim: 2, Embeddings: [][]float32{{1, 0}}},
		clip:    []float32{1, 0},
	}
	h := hybrid.NewSearcher(enc, vec, store.Texts(), config.AI{}, log.NopLogger())

	eng := &fakeEngine{
		fn: func(_ context.Context, _ *searchsvc.SearchIndexRequest) (*searchsvc.SearchIndexResponse, error) {
			return &searchsvc.SearchIndexResponse{
				Matches: []*searchmsg.Match{
					makeMatch("1$2!1", "only-kw.txt", 3.0, 4, "<mark>budget</mark>"),
					makeMatch("1$2!2", "both.txt", 2.0, 2, "<mark>budget</mark>"),
					makeMatch("1$2!3", "meaning.txt", 1.0, 0, ""),
				},
				TotalMatches: 9,
			}, nil
		},
	}

	q := `content:"budget"`
	p := h.Prepare(context.Background(), q)
	ctx := hybrid.WithPrepared(context.Background(), p)
	gotP, ok := hybrid.PreparedFrom(ctx)
	if !ok || !gotP.HasFree {
		t.Fatalf("PreparedFrom roundtrip failed")
	}

	res, err := h.Search(ctx, eng, &searchsvc.SearchIndexRequest{Query: q, PageSize: 2}, "1$2!2", gotP)
	if err != nil {
		t.Fatal(err)
	}
	if len(eng.reqs) != 1 || eng.reqs[0].PageSize != 4 {
		t.Fatalf("first PageSize = %d, want 4", eng.reqs[0].PageSize)
	}
	if res.TotalMatches != 9 {
		t.Fatalf("TotalMatches = %d, want 9", res.TotalMatches)
	}
	if len(res.Matches) != 2 {
		t.Fatalf("len(Matches) = %d, want 2 (truncated to base)", len(res.Matches))
	}
	// 1$2!2 is rank 2 in kw (1/62), rank 2 in text (1/62), rank 1 in clip (1/61)
	if id := matchResourceID(res.Matches[0]); id != "1$2!2" {
		t.Fatalf("first match = %s, want 1$2!2", id)
	}
	wantTop := float32(1.0/62.0 + 1.0/62.0 + 1.0/61.0)
	if math.Abs(float64(res.Matches[0].Score-wantTop)) > 1e-6 {
		t.Fatalf("score[0] = %v, want %v", res.Matches[0].Score, wantTop)
	}
	if res.Matches[0].Entity.NomidoMatchKind != "both" || res.Matches[0].Entity.NomidoMatchCount != 2 {
		t.Fatalf("match[0] kind=%q count=%d", res.Matches[0].Entity.NomidoMatchKind, res.Matches[0].Entity.NomidoMatchCount)
	}

	// Check no truncation with PageSize = -1 and kind values for all 3.
	resAll, err := h.Search(ctx, eng, &searchsvc.SearchIndexRequest{Query: q, PageSize: -1}, "1$2!2", gotP)
	if err != nil {
		t.Fatal(err)
	}
	if len(eng.reqs) != 2 || eng.reqs[1].PageSize != -1 {
		t.Fatalf("second PageSize = %d, want -1", eng.reqs[1].PageSize)
	}
	if len(resAll.Matches) != 3 {
		t.Fatalf("PageSize=-1 got %d matches, want 3", len(resAll.Matches))
	}
	kinds := map[string]string{}
	for _, m := range resAll.Matches {
		kinds[matchResourceID(m)] = m.Entity.NomidoMatchKind
	}
	if kinds["1$2!1"] != "keyword" || kinds["1$2!2"] != "both" || kinds["1$2!3"] != "meaning" {
		t.Fatalf("unexpected kinds: %#v", kinds)
	}

	// No free text passes straight through unchanged.
	noFree := h.Prepare(context.Background(), `mediatype:pdf`)
	passthru := &searchsvc.SearchIndexRequest{Query: `mediatype:pdf`, PageSize: 10}
	if _, err := h.Search(context.Background(), eng, passthru, "1$2!2", noFree); err != nil {
		t.Fatal(err)
	}
	if eng.reqs[len(eng.reqs)-1] != passthru {
		t.Fatalf("expected passthrough request unchanged")
	}
}

func TestFiltersApplyToMeaning(t *testing.T) {
	store, vec := newTestStores(t)
	model := "multilingual-e5-small-int8"
	_ = vec.Put(model, 2, "1$2!10", "1$2!2", "v1", []vecindex.Entry{{Vector: []float32{1, 0}, Start: 0, End: 5, TMs: -1}})
	_ = vec.Put(model, 2, "1$2!11", "1$2!2", "v1", []vecindex.Entry{{Vector: []float32{0.9, 0.1}, Start: 0, End: 5, TMs: -1}})

	enc := &fakeEncoder{
		enabled: true,
		health:  aiclient.Health{Status: "ok", TextModel: model, TextDim: 2},
		te:      aiclient.TextEmbedding{Model: model, Dim: 2, Embeddings: [][]float32{{1, 0}}},
	}
	h := hybrid.NewSearcher(enc, vec, store.Texts(), config.AI{}, log.NopLogger())

	eng := &fakeEngine{
		fn: func(_ context.Context, req *searchsvc.SearchIndexRequest) (*searchsvc.SearchIndexResponse, error) {
			if !strings.Contains(req.Query, "AND mediatype:pdf AND mtime:today") {
				t.Fatalf("filters lost in rewritten query: %s", req.Query)
			}
			// Simulate bleve filtering out 1$2!11 because it's not a pdf.
			return &searchsvc.SearchIndexResponse{
				Matches:      []*searchmsg.Match{makeMatch("1$2!10", "a.pdf", 1.0, 0, "")},
				TotalMatches: 1,
			}, nil
		},
	}

	q := `content:"budget" AND mediatype:pdf AND mtime:today`
	p := h.Prepare(context.Background(), q)
	res, err := h.Search(context.Background(), eng, &searchsvc.SearchIndexRequest{Query: q}, "1$2!2", p)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Matches) != 1 || matchResourceID(res.Matches[0]) != "1$2!10" {
		t.Fatalf("expected only filtered match 1$2!10, got %#v", res.Matches)
	}
}

func TestKeywordOnlyFallback(t *testing.T) {
	store, vec := newTestStores(t)
	eng := &fakeEngine{
		fn: func(_ context.Context, req *searchsvc.SearchIndexRequest) (*searchsvc.SearchIndexResponse, error) {
			if strings.Contains(req.Query, "id:(") {
				t.Fatalf("unexpected id clause on fallback: %s", req.Query)
			}
			return &searchsvc.SearchIndexResponse{
				Matches:      []*searchmsg.Match{makeMatch("1$2!1", "kw.txt", 2.0, 3, "<mark>kw</mark>")},
				TotalMatches: 1,
			}, nil
		},
	}

	cases := []struct {
		name string
		enc  hybrid.Encoder
		cfg  config.AI
	}{
		{name: "nil encoder", enc: nil},
		{name: "disabled", enc: &fakeEncoder{enabled: false}},
		{name: "busy", enc: &fakeEncoder{enabled: true, teErr: &aiclient.RetryableError{Code: "busy"}, clipErr: &aiclient.RetryableError{Code: "busy"}}},
		{name: "model_loading", enc: &fakeEncoder{enabled: true, teErr: &aiclient.RetryableError{Code: "model_loading"}, clipErr: &aiclient.RetryableError{Code: "model_loading"}}},
		{name: "timeout", enc: &fakeEncoder{enabled: true, delay: 200 * time.Millisecond}, cfg: config.AI{InteractiveTimeout: 20 * time.Millisecond}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := hybrid.NewSearcher(tc.enc, vec, store.Texts(), tc.cfg, log.NopLogger())
			p := h.Prepare(context.Background(), `content:"kw"`)
			res, err := h.Search(context.Background(), eng, &searchsvc.SearchIndexRequest{Query: `content:"kw"`}, "1$2!2", p)
			if err != nil {
				t.Fatalf("Search error: %v", err)
			}
			if len(res.Matches) != 1 || res.Matches[0].Entity.NomidoMatchKind != "keyword" {
				t.Fatalf("unexpected result: %#v", res.Matches)
			}
		})
	}
}

func TestMeaningSnippet(t *testing.T) {
	store, vec := newTestStores(t)
	model := "multilingual-e5-small-int8"

	longPassage := "Budget <script>alert(1)</script> pour l'Été & Co. XYZ " + strings.Repeat("mot ", 80) + "fin"
	_ = store.Texts().Put("1$2!1", nomidostore.TextEntry{Version: "v1", Text: "prefix " + longPassage, SpaceRootID: "1$2!2"})
	_ = vec.Put(model, 2, "1$2!1", "1$2!2", "v1", []vecindex.Entry{
		{Vector: []float32{1, 0}, Start: len("prefix "), End: len("prefix ") + len(longPassage), TMs: -1},
	})

	_ = store.Texts().Put("1$2!2", nomidostore.TextEntry{Version: "v1", Text: "ignored text", SpaceRootID: "1$2!2"})
	_ = vec.Put(model, 2, "1$2!2", "1$2!2", "v1", []vecindex.Entry{
		{Vector: []float32{0.9, 0.1}, Start: 0, End: len("ignored text"), TMs: -1},
	})

	_ = store.Texts().Put("1$2!3", nomidostore.TextEntry{Version: "v1", Text: "both text", SpaceRootID: "1$2!2"})
	_ = vec.Put(model, 2, "1$2!3", "1$2!2", "v1", []vecindex.Entry{
		{Vector: []float32{0.8, 0.2}, Start: 0, End: len("both text"), TMs: -1},
	})

	enc := &fakeEncoder{
		enabled: true,
		health:  aiclient.Health{Status: "ok", TextModel: model, TextDim: 2},
		te:      aiclient.TextEmbedding{Model: model, Dim: 2, Embeddings: [][]float32{{1, 0}}},
	}
	h := hybrid.NewSearcher(enc, vec, store.Texts(), config.AI{}, log.NopLogger())

	eng := &fakeEngine{
		fn: func(_ context.Context, _ *searchsvc.SearchIndexRequest) (*searchsvc.SearchIndexResponse, error) {
			return &searchsvc.SearchIndexResponse{
				Matches: []*searchmsg.Match{
					makeMatch("1$2!1", "m1.txt", 1.0, 0, ""),
					makeMatch("1$2!2", "m2.txt", 1.0, 0, "existing <mark>hl</mark>"),
					makeMatch("1$2!3", "m3.txt", 1.0, 1, ""),
				},
				TotalMatches: 3,
			}, nil
		},
	}

	q := `content:"ete budget"`
	p := h.Prepare(context.Background(), q)
	res, err := h.Search(context.Background(), eng, &searchsvc.SearchIndexRequest{Query: q}, "1$2!2", p)
	if err != nil {
		t.Fatal(err)
	}

	byID := map[string]*searchmsg.Match{}
	for _, m := range res.Matches {
		byID[matchResourceID(m)] = m
	}

	hl1 := byID["1$2!1"].Entity.Highlights
	if hl1 == "" {
		t.Fatalf("expected meaning snippet for 1$2!1")
	}
	if strings.Contains(hl1, "<script>") {
		t.Fatalf("HTML not escaped in snippet: %q", hl1)
	}
	if !strings.Contains(hl1, "&lt;script&gt;") || !strings.Contains(hl1, "&amp;") {
		t.Fatalf("expected HTML entities in snippet: %q", hl1)
	}
	if !strings.Contains(hl1, "<mark>Budget</mark>") || !strings.Contains(hl1, "<mark>Été</mark>") {
		t.Fatalf("expected <mark> highlights for folded words in %q", hl1)
	}
	plain := strings.NewReplacer("<mark>", "", "</mark>", "", "&lt;", "<", "&gt;", ">", "&amp;", "&", "&#39;", "'").Replace(hl1)
	if utf8.RuneCountInString(plain) > 300 {
		t.Fatalf("snippet exceeds 300 runes (%d): %q", utf8.RuneCountInString(plain), plain)
	}
	if strings.HasSuffix(plain, "mo") || strings.HasSuffix(plain, "m") {
		t.Fatalf("snippet cut mid-word: %q", plain)
	}

	if got := byID["1$2!2"].Entity.Highlights; got != "existing <mark>hl</mark>" {
		t.Fatalf("existing highlight overwritten: %q", got)
	}
	if got := byID["1$2!3"].Entity.Highlights; got != "" {
		t.Fatalf("both-kind match should not get meaning snippet, got %q", got)
	}
}

func TestNoForeignSpace(t *testing.T) {
	store, vec := newTestStores(t)
	model := "multilingual-e5-small-int8"
	_ = vec.Put(model, 2, "1$2!10", "1$2!2", "v1", []vecindex.Entry{{Vector: []float32{1, 0}, Start: 0, End: 4, TMs: -1}})
	_ = vec.Put(model, 2, "1$3!20", "1$3!3", "v1", []vecindex.Entry{{Vector: []float32{1, 0}, Start: 0, End: 4, TMs: -1}})

	enc := &fakeEncoder{
		enabled: true,
		health:  aiclient.Health{Status: "ok", TextModel: model, TextDim: 2},
		te:      aiclient.TextEmbedding{Model: model, Dim: 2, Embeddings: [][]float32{{1, 0}}},
	}
	h := hybrid.NewSearcher(enc, vec, store.Texts(), config.AI{}, log.NopLogger())

	eng := &fakeEngine{
		fn: func(_ context.Context, req *searchsvc.SearchIndexRequest) (*searchsvc.SearchIndexResponse, error) {
			if strings.Contains(req.Query, "1$3!20") {
				t.Fatalf("foreign space id leaked into query: %s", req.Query)
			}
			return &searchsvc.SearchIndexResponse{
				Matches:      []*searchmsg.Match{makeMatch("1$2!10", "mine.txt", 1.0, 0, "")},
				TotalMatches: 1,
			}, nil
		},
	}

	p := h.Prepare(context.Background(), `content:"budget"`)
	res, err := h.Search(context.Background(), eng, &searchsvc.SearchIndexRequest{Query: `content:"budget"`}, "1$2!2", p)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Matches) != 1 || matchResourceID(res.Matches[0]) != "1$2!10" {
		t.Fatalf("unexpected matches: %#v", res.Matches)
	}
}

func TestNoTrashed(t *testing.T) {
	eng := newRealBleve(t)
	store, vec := newTestStores(t)
	model := "multilingual-e5-small-int8"

	doc := search.Resource{
		ID: "1$2!50", RootID: "1$2!2", Path: "./trashed.txt",
		Type:     uint64(sprovider.ResourceType_RESOURCE_TYPE_FILE),
		Document: content.Document{Name: "trashed.txt", Content: "annual financial summary"},
	}
	if err := eng.Upsert(doc.ID, doc); err != nil {
		t.Fatal(err)
	}
	if err := eng.Delete(doc.ID); err != nil {
		t.Fatal(err)
	}
	_ = store.Texts().Put(doc.ID, nomidostore.TextEntry{Version: "v1", Text: doc.Document.Content, SpaceRootID: "1$2!2"})
	_ = vec.Put(model, 2, doc.ID, "1$2!2", "v1", []vecindex.Entry{{Vector: []float32{1, 0}, Start: 0, End: len(doc.Document.Content), TMs: -1}})

	enc := &fakeEncoder{
		enabled: true,
		health:  aiclient.Health{Status: "ok", TextModel: model, TextDim: 2},
		te:      aiclient.TextEmbedding{Model: model, Dim: 2, Embeddings: [][]float32{{1, 0}}},
	}
	h := hybrid.NewSearcher(enc, vec, store.Texts(), config.AI{}, log.NopLogger())

	p := h.Prepare(context.Background(), `content:"budget"`)
	res, err := h.Search(context.Background(), eng, &searchsvc.SearchIndexRequest{Query: `content:"budget"`}, "1$2!2", p)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Matches) != 0 {
		t.Fatalf("trashed file appeared in results: %#v", res.Matches)
	}
}

func TestScopePath(t *testing.T) {
	eng := newRealBleve(t)
	store, vec := newTestStores(t)
	model := "multilingual-e5-small-int8"

	inside := search.Resource{
		ID: "1$2!60", RootID: "1$2!2", Path: "./docs/inside.txt",
		Type:     uint64(sprovider.ResourceType_RESOURCE_TYPE_FILE),
		Document: content.Document{Name: "inside.txt", Content: "quarterly projection"},
	}
	outside := search.Resource{
		ID: "1$2!61", RootID: "1$2!2", Path: "./other/outside.txt",
		Type:     uint64(sprovider.ResourceType_RESOURCE_TYPE_FILE),
		Document: content.Document{Name: "outside.txt", Content: "quarterly projection"},
	}
	for _, d := range []search.Resource{inside, outside} {
		if err := eng.Upsert(d.ID, d); err != nil {
			t.Fatal(err)
		}
		_ = store.Texts().Put(d.ID, nomidostore.TextEntry{Version: "v1", Text: d.Document.Content, SpaceRootID: "1$2!2"})
		_ = vec.Put(model, 2, d.ID, "1$2!2", "v1", []vecindex.Entry{{Vector: []float32{1, 0}, Start: 0, End: len(d.Document.Content), TMs: -1}})
	}

	enc := &fakeEncoder{
		enabled: true,
		health:  aiclient.Health{Status: "ok", TextModel: model, TextDim: 2},
		te:      aiclient.TextEmbedding{Model: model, Dim: 2, Embeddings: [][]float32{{1, 0}}},
	}
	h := hybrid.NewSearcher(enc, vec, store.Texts(), config.AI{}, log.NopLogger())

	p := h.Prepare(context.Background(), `content:"budget"`)
	req := &searchsvc.SearchIndexRequest{
		Query: `content:"budget"`,
		Ref: &searchmsg.Reference{
			ResourceId: &searchmsg.ResourceID{StorageId: "1", SpaceId: "2", OpaqueId: "2"},
			Path:       "/docs",
		},
	}
	res, err := h.Search(context.Background(), eng, req, "1$2!2", p)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Matches) != 1 || matchResourceID(res.Matches[0]) != "1$2!60" {
		t.Fatalf("expected only ./docs/inside.txt, got %#v", res.Matches)
	}
}

func TestQueryNotLogged(t *testing.T) {
	store, vec := newTestStores(t)
	// Store a 3-dim vector while encoder returns 2-dim to trigger a debug log on vec.Search error too.
	_ = vec.Put("m1", 3, "1$2!1", "1$2!2", "v1", []vecindex.Entry{{Vector: []float32{1, 0, 0}, Start: 0, End: 4, TMs: -1}})

	var buf bytes.Buffer
	logger := log.Logger{Logger: zerolog.New(&buf).Level(zerolog.DebugLevel)}

	secret := "supersecretqueryphrase"
	enc := &fakeEncoder{
		enabled: true,
		hErr:    fmt.Errorf("health down"),
		teErr:   fmt.Errorf("text embed failed"),
		clipErr: fmt.Errorf("clip failed"),
	}
	h := hybrid.NewSearcher(enc, vec, store.Texts(), config.AI{}, logger)
	eng := &fakeEngine{
		fn: func(_ context.Context, _ *searchsvc.SearchIndexRequest) (*searchsvc.SearchIndexResponse, error) {
			return &searchsvc.SearchIndexResponse{}, nil
		},
	}

	q := `content:"` + secret + `"`
	p := h.Prepare(context.Background(), q)
	if _, err := h.Search(context.Background(), eng, &searchsvc.SearchIndexRequest{Query: q}, "1$2!2", p); err != nil {
		t.Fatal(err)
	}

	// Also exercise dimension mismatch error path in Search.
	p2 := hybrid.Prepared{
		Free:      p.Free,
		HasFree:   true,
		TextModel: "m1",
		TextVec:   []float32{1, 0},
	}
	if _, err := h.Search(context.Background(), eng, &searchsvc.SearchIndexRequest{Query: q}, "1$2!2", p2); err != nil {
		t.Fatal(err)
	}

	if strings.Contains(buf.String(), secret) {
		t.Fatalf("secret query text appeared in logs: %s", buf.String())
	}
}
