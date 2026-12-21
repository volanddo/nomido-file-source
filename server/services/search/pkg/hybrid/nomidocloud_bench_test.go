//go:build nomidobench

package hybrid_test

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	sprovider "github.com/cs3org/go-cs3apis/cs3/storage/provider/v1beta1"

	"github.com/opencloud-eu/opencloud/pkg/log"
	searchsvc "github.com/opencloud-eu/opencloud/protogen/gen/opencloud/services/search/v0"
	"github.com/opencloud-eu/opencloud/services/search/pkg/aiclient"
	"github.com/opencloud-eu/opencloud/services/search/pkg/config"
	"github.com/opencloud-eu/opencloud/services/search/pkg/content"
	"github.com/opencloud-eu/opencloud/services/search/pkg/hybrid"
	"github.com/opencloud-eu/opencloud/services/search/pkg/nomidostore"
	"github.com/opencloud-eu/opencloud/services/search/pkg/search"
	"github.com/opencloud-eu/opencloud/services/search/pkg/vecindex"
)

// benchInt lets a smoke run override a size via env; the gate uses the defaults.
func benchInt(name string, def int) int {
	if v := os.Getenv(name); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return def
}

const (
	benchVocab     = 5000
	benchDocWords  = 400
	benchTextDim   = 384
	benchPassages  = 8 // vectors per document
	benchClipDim   = 512
	benchP95Limit  = 75 * time.Millisecond
	benchSpaceRoot = "1$2!2"
	benchTextModel = "bench-text"
	benchClipModel = "openclip-xlmr-b32"
)

// benchEncoder is a zero-latency encoder returning fixed unit vectors.
type benchEncoder struct{}

func (benchEncoder) Enabled() bool { return true }

func (benchEncoder) Health(context.Context) (aiclient.Health, error) {
	return aiclient.Health{
		Status:    "ok",
		Profile:   "LOW",
		TextModel: benchTextModel,
		TextDim:   benchTextDim,
		ClipModel: benchClipModel,
		ClipDim:   benchClipDim,
	}, nil
}

func (benchEncoder) TextEmbed(_ context.Context, _ string, texts []string, _ aiclient.Priority) (aiclient.TextEmbedding, error) {
	vec := make([]float32, benchTextDim)
	vec[0] = 1
	embs := make([][]float32, len(texts))
	for i := range texts {
		embs[i] = vec
	}
	return aiclient.TextEmbedding{Model: benchTextModel, Dim: benchTextDim, Embeddings: embs}, nil
}

func (benchEncoder) EmbedText(context.Context, string, aiclient.Priority) ([]float32, error) {
	vec := make([]float32, benchClipDim)
	vec[0] = 1
	return vec, nil
}

func TestHybridBenchmark(t *testing.T) {
	ctx := context.Background()
	benchDocs := benchInt("NOMIDO_BENCH_DOCS", 50000)
	benchClipVecs := benchInt("NOMIDO_BENCH_CLIP", 5000)
	benchQueries := benchInt("NOMIDO_BENCH_QUERIES", 300)
	eng := newRealBleve(t)
	store, vec := newTestStores(t)

	rng := rand.New(rand.NewSource(42))
	vocab := make([]string, benchVocab)
	for i := range vocab {
		vocab[i] = fmt.Sprintf("w%05d", i)
	}

	// seed the bleve corpus: documents of 400 words, batched by 500, with the
	// passage vectors bulk-loaded through PutMany and a text cache entry every
	// 100th document (the snippet path only needs some entries)
	seedStart := time.Now()
	batch, err := eng.NewBatch(500)
	if err != nil {
		t.Fatalf("NewBatch: %v", err)
	}
	vecRecs := make([]vecindex.BatchRec, 0, benchDocs)
	clipRecs := make([]vecindex.BatchRec, 0, benchClipVecs)
	for i := 0; i < benchDocs; i++ {
		id := fmt.Sprintf("1$2!%d", 10+i)
		words := make([]string, benchDocWords)
		for w := range words {
			words[w] = vocab[rng.Intn(benchVocab)]
		}
		text := strings.Join(words, " ")
		doc := search.Resource{
			ID:     id,
			RootID: benchSpaceRoot,
			Path:   fmt.Sprintf("./doc%05d.txt", i),
			Type:   uint64(sprovider.ResourceType_RESOURCE_TYPE_FILE),
			Document: content.Document{
				Name:    fmt.Sprintf("doc%05d.txt", i),
				Content: text,
			},
		}
		if err := batch.Upsert(id, doc); err != nil {
			t.Fatalf("batch.Upsert: %v", err)
		}
		if i%100 == 0 {
			if err := store.Texts().Put(id, nomidostore.TextEntry{Version: "v1", Text: text, Source: "local", SpaceRootID: benchSpaceRoot}); err != nil {
				t.Fatalf("Texts().Put: %v", err)
			}
		}
		entries := make([]vecindex.Entry, benchPassages)
		for e := range entries {
			v := make([]float32, benchTextDim)
			for d := range v {
				v[d] = rng.Float32()*2 - 1
			}
			entries[e] = vecindex.Entry{Vector: v, Start: e * 100, End: e*100 + 100, TMs: -1}
		}
		vecRecs = append(vecRecs, vecindex.BatchRec{ResourceID: id, SpaceRootID: benchSpaceRoot, Version: "v1", Entries: entries})
	}
	if err := batch.Push(); err != nil {
		t.Fatalf("batch.Push: %v", err)
	}
	for i := 0; i < benchClipVecs; i++ {
		v := make([]float32, benchClipDim)
		for d := range v {
			v[d] = rng.Float32()*2 - 1
		}
		clipRecs = append(clipRecs, vecindex.BatchRec{
			ResourceID:  fmt.Sprintf("1$2!c%d", i),
			SpaceRootID: benchSpaceRoot,
			Version:     "v1",
			Entries:     []vecindex.Entry{{Vector: v, Start: -1, End: -1, TMs: -1}},
		})
	}
	const chunk = 5000
	for i := 0; i < len(vecRecs); i += chunk {
		end := i + chunk
		if end > len(vecRecs) {
			end = len(vecRecs)
		}
		if err := vec.PutMany(benchTextModel, benchTextDim, vecRecs[i:end]); err != nil {
			t.Fatalf("vec.PutMany: %v", err)
		}
	}
	for i := 0; i < len(clipRecs); i += chunk {
		end := i + chunk
		if end > len(clipRecs) {
			end = len(clipRecs)
		}
		if err := vec.PutMany(benchClipModel, benchClipDim, clipRecs[i:end]); err != nil {
			t.Fatalf("vec.PutMany clip: %v", err)
		}
	}
	t.Logf("corpus seeded in %v: %d docs, %d text vectors, %d clip vectors", time.Since(seedStart), benchDocs, benchDocs*benchPassages, benchClipVecs)

	// raw component timings: vector scan vs bleve keyword query
	{
		qvec := make([]float32, benchTextDim)
		qvec[1] = 1
		spaces := map[string]bool{benchSpaceRoot: true}
		start := time.Now()
		for i := 0; i < 20; i++ {
			if _, err := vec.Search(benchTextModel, qvec, spaces, 50); err != nil {
				t.Fatalf("vec.Search: %v", err)
			}
		}
		t.Logf("raw vec scan (text, %d vectors): %v per call", benchDocs*benchPassages, time.Since(start)/20)
		start = time.Now()
		for i := 0; i < 20; i++ {
			if _, err := eng.Search(ctx, &searchsvc.SearchIndexRequest{Query: `content:"rapport"`}); err != nil {
				t.Fatalf("eng.Search: %v", err)
			}
		}
		t.Logf("raw bleve query (%d docs): %v per call", benchDocs, time.Since(start)/20)
	}

	h := hybrid.NewSearcher(benchEncoder{}, vec, store.Texts(), config.AI{InteractiveTimeout: 5 * time.Second}, log.NopLogger())

	// warm up (page cache, mmap faults) and disable GC during the measured
	// phase: the gate measures steady-state query latency, not GC pauses
	oldGC := debug.SetGCPercent(-1)
	defer debug.SetGCPercent(oldGC)
	warmup := func(q string) {
		p := h.Prepare(ctx, q)
		if _, err := h.Search(ctx, eng, &searchsvc.SearchIndexRequest{Query: q}, benchSpaceRoot, p); err != nil {
			t.Fatalf("warmup Search: %v", err)
		}
	}
	for i := 0; i < 10; i++ {
		warmup(fmt.Sprintf(`content:"%s"`, vocab[rng.Intn(benchVocab)]))
	}

	durations := make([]time.Duration, 0, benchQueries)
	for q := 0; q < benchQueries; q++ {
		n := 1 + rng.Intn(3)
		words := make([]string, n)
		for w := range words {
			words[w] = vocab[rng.Intn(benchVocab)]
		}
		query := fmt.Sprintf(`content:"%s"`, strings.Join(words, " "))
		p := h.Prepare(ctx, query)
		start := time.Now()
		res, err := h.Search(ctx, eng, &searchsvc.SearchIndexRequest{Query: query}, benchSpaceRoot, p)
		d := time.Since(start)
		if err != nil {
			t.Fatalf("query %d Search: %v", q, err)
		}
		if res == nil {
			t.Fatalf("query %d: nil response", q)
		}
		durations = append(durations, d)
		if (q+1)%50 == 0 {
			t.Logf("query %d/%d done (%v elapsed)", q+1, benchQueries, time.Since(seedStart))
		}
	}
	sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
	p50 := durations[len(durations)/2]
	p95 := durations[(len(durations)*95)/100]
	t.Logf("hybrid benchmark: %d queries over %d docs/%d vectors: p50=%v p95=%v (limit %v)", benchQueries, benchDocs, benchDocs*benchPassages, p50, p95, benchP95Limit)
	if p95 > benchP95Limit {
		t.Fatalf("p95 %v exceeds the %v budget", p95, benchP95Limit)
	}
}
