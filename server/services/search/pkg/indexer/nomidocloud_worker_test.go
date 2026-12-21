package indexer_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	provider "github.com/cs3org/go-cs3apis/cs3/storage/provider/v1beta1"
	"github.com/opencloud-eu/opencloud/pkg/log"
	"github.com/opencloud-eu/opencloud/services/search/pkg/aiclient"
	"github.com/opencloud-eu/opencloud/services/search/pkg/config"
	"github.com/opencloud-eu/opencloud/services/search/pkg/content"
	"github.com/opencloud-eu/opencloud/services/search/pkg/indexer"
	"github.com/opencloud-eu/opencloud/services/search/pkg/nomidostore"
	"github.com/opencloud-eu/opencloud/services/search/pkg/vecindex"
	"github.com/opencloud-eu/reva/v3/pkg/storagespace"
)

const (
	clip  = "openclip-xlmr-b32"
	space = "st$sp!sp"
)

type fakeRetriever struct {
	mu   sync.Mutex
	data []byte
	err  error
}

func (f *fakeRetriever) Retrieve(context.Context, *provider.ResourceId) (io.ReadCloser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	return io.NopCloser(bytes.NewReader(f.data)), nil
}

type fakeUpserter struct {
	mu   sync.Mutex
	refs []*provider.Reference
}

func (u *fakeUpserter) UpsertItem(ref *provider.Reference) {
	u.mu.Lock()
	u.refs = append(u.refs, ref)
	u.mu.Unlock()
}

func (u *fakeUpserter) count() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.refs)
}

type env struct {
	store *nomidostore.Store
	vec   *vecindex.Index
	ret   *fakeRetriever
	up    *fakeUpserter
	w     *indexer.Worker
	tmp   string
}

func newEnv(t *testing.T, h http.Handler) *env {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	store, err := nomidostore.Open(filepath.Join(dir, "db"))
	if err != nil {
		t.Fatal(err)
	}
	vec, err := vecindex.Open(filepath.Join(dir, "vec"), store.DB())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { vec.Close(); store.Close() })
	cfg := config.AI{URL: srv.URL, APIKey: "k", BackgroundTimeout: 20 * time.Second, InteractiveTimeout: 2 * time.Second}
	ai := aiclient.New(cfg, log.NopLogger())
	e := &env{store: store, vec: vec, ret: &fakeRetriever{}, up: &fakeUpserter{}}
	e.w = indexer.NewWorker(store, vec, ai, e.ret, e.up, func() (context.Context, error) { return context.Background(), nil }, cfg, log.NopLogger())
	e.tmp = filepath.Join(dir, "tmp")
	if err := indexer.PrepareTempDir(e.tmp); err != nil {
		t.Fatal(err)
	}
	e.w.SetTempDir(e.tmp)
	return e
}

func rid(n string) string {
	return storagespace.FormatResourceID(&provider.ResourceId{StorageId: "st", SpaceId: "sp", OpaqueId: n})
}

func (e *env) enqueue(t *testing.T, kind nomidostore.JobKind, name, mime string, size uint64, n string) nomidostore.Job {
	t.Helper()
	j := nomidostore.Job{ResourceID: rid(n), SpaceRootID: space, Version: "v1", MimeType: mime, Name: name, Size: size, Kind: kind}
	if err := e.store.Queue().Enqueue(j); err != nil {
		t.Fatal(err)
	}
	return j
}

// run starts the worker and waits until cond holds.
func (e *env) run(t *testing.T, cond func() bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- e.w.Run(ctx) }()
	deadline := time.Now().Add(30 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			cancel()
			<-done
			t.Fatal("timeout waiting for the worker")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func (e *env) empty() bool {
	n, _ := e.store.Queue().Len()
	return n == 0
}

func vec512(i int) []float32 {
	v := make([]float32, 512)
	v[i%512] = 1
	return v
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

type aiStub struct {
	ocr, textEmbed, image, video atomic.Int32
	rejected                     atomic.Int32
	batches                      []int
	mu                           sync.Mutex
	inflight, maxInflight        atomic.Int32
	delay                        time.Duration
	ocrBody                      any
	status                       int
	imageCheck                   func(cfg image.Config, format string)
}

func (a *aiStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	n := a.inflight.Add(1)
	defer a.inflight.Add(-1)
	for {
		m := a.maxInflight.Load()
		if n <= m || a.maxInflight.CompareAndSwap(m, n) {
			break
		}
	}
	if a.delay > 0 {
		time.Sleep(a.delay)
	}
	if r.URL.Path != "/health" && a.status != 0 && (strings.HasSuffix(r.URL.Path, "video") || a.status == 422) {
		a.rejected.Add(1)
		if a.status == http.StatusServiceUnavailable {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(a.status)
			writeJSON(w, map[string]string{"error": "busy"})
			return
		}
		w.WriteHeader(a.status)
		writeJSON(w, map[string]string{"error": "invalid_input"})
		return
	}
	switch r.URL.Path {
	case "/health":
		writeJSON(w, map[string]any{"status": "ok", "text_model": "m-text", "text_dim": 4, "clip_model": clip, "clip_dim": 512})
	case "/api/text-embed":
		a.textEmbed.Add(1)
		var req struct{ Texts []string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		a.mu.Lock()
		a.batches = append(a.batches, len(req.Texts))
		a.mu.Unlock()
		embs := make([][]float32, len(req.Texts))
		for i := range embs {
			embs[i] = []float32{1, float32(i % 3), 0, 1}
		}
		writeJSON(w, map[string]any{"model": "m-text", "dim": 4, "embeddings": embs})
	case "/api/ocr":
		a.ocr.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		if a.ocrBody != nil {
			writeJSON(w, a.ocrBody)
			return
		}
		writeJSON(w, map[string]any{"text": ""})
	case "/api/embed-image":
		a.image.Add(1)
		f, _, err := r.FormFile("file")
		if err != nil {
			http.Error(w, "no file", http.StatusBadRequest)
			return
		}
		if a.imageCheck != nil {
			cfg, format, err := image.DecodeConfig(f)
			if err != nil {
				http.Error(w, "bad image", http.StatusUnprocessableEntity)
				return
			}
			a.imageCheck(cfg, format)
		}
		writeJSON(w, map[string]any{"embedding": vec512(3)})
	case "/api/embed-video":
		a.video.Add(1)
		_ = r.ParseMultipartForm(1 << 20)
		writeJSON(w, map[string]any{"model": clip, "dim": 512, "frames": []map[string]any{
			{"t_ms": 0, "embedding": vec512(1)}, {"t_ms": 1000, "embedding": vec512(2)},
		}})
	default:
		http.NotFound(w, r)
	}
}

func TestWorkerOCR(t *testing.T) {
	stub := &aiStub{ocrBody: map[string]any{"text": "a\fb", "pages": []map[string]any{{"page": 1, "text": "page one"}, {"page": 2, "text": "page two"}}}}
	e := newEnv(t, stub)
	e.ret.data = []byte("%PDF-1.4 fake")
	j := e.enqueue(t, nomidostore.JobOCR, "scan.pdf", "application/pdf", 13, "pdf1")
	e.run(t, func() bool { return e.empty() && stub.textEmbed.Load() > 0 })

	entry, ok, err := e.store.Texts().Get(j.ResourceID)
	if err != nil || !ok || entry.Text != "page one\n\npage two" || entry.Source != "ocr" || entry.SpaceRootID != space {
		t.Fatalf("text entry = %+v ok=%v err=%v", entry, ok, err)
	}
	if e.up.count() != 1 || e.up.refs[0].Path != "." || storagespace.FormatResourceID(e.up.refs[0].ResourceId) != j.ResourceID {
		t.Fatalf("UpsertItem calls: %v", e.up.refs)
	}
	if v, ok, _ := e.vec.Version("m-text", j.ResourceID); !ok || v != "v1" {
		t.Fatalf("embed job did not run: %q %v", v, ok)
	}
}

func TestWorkerEmbed(t *testing.T) {
	stub := &aiStub{}
	e := newEnv(t, stub)
	text := strings.TrimSpace(strings.Repeat("word ", 6000))
	id := rid("doc1")
	if err := e.store.Texts().Put(id, nomidostore.TextEntry{Version: "v1", Text: text, Source: "local", SpaceRootID: space}); err != nil {
		t.Fatal(err)
	}
	e.enqueue(t, nomidostore.JobEmbed, "doc.txt", "text/plain", uint64(len(text)), "doc1")
	e.run(t, e.empty)

	if len(stub.batches) != 2 || stub.batches[0] != 32 || stub.batches[1] < 1 {
		t.Fatalf("batches = %v", stub.batches)
	}
	hits, err := e.vec.Search("m-text", []float32{1, 0, 0, 1}, map[string]bool{space: true}, 3)
	if err != nil || len(hits) != 1 {
		t.Fatalf("hits = %v err=%v", hits, err)
	}
	if hits[0].Start < 0 || hits[0].End <= hits[0].Start || hits[0].End > len(text) || hits[0].TMs != -1 {
		t.Fatalf("offsets = %+v", hits[0])
	}
}

func TestWorkerImage(t *testing.T) {
	var gotW, gotH int
	var gotFormat string
	stub := &aiStub{imageCheck: func(cfg image.Config, format string) { gotW, gotH, gotFormat = cfg.Width, cfg.Height, format }}
	e := newEnv(t, stub)

	img := image.NewRGBA(image.Rect(0, 0, 3300, 3300))
	rnd := rand.New(rand.NewSource(1))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = byte(rnd.Intn(256)), byte(rnd.Intn(256)), byte(rnd.Intn(256)), 255
	}
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	if buf.Len() < 26<<20 {
		t.Fatalf("fixture too small: %d", buf.Len())
	}
	e.ret.data = buf.Bytes()
	j := e.enqueue(t, nomidostore.JobImage, "big.png", "image/png", uint64(buf.Len()), "img1")
	e.run(t, e.empty)

	if gotFormat != "jpeg" || gotW > 2048 || gotH > 2048 || gotW == 0 {
		t.Fatalf("sent image: %s %dx%d", gotFormat, gotW, gotH)
	}
	if left, _ := filepath.Glob(filepath.Join(e.tmp, "*")); len(left) != 0 {
		t.Fatalf("temp files left in the configured dir: %v", left)
	}
	if v, ok, _ := e.vec.Version(clip, j.ResourceID); !ok || v != "v1" {
		t.Fatalf("clip vector missing: %q %v", v, ok)
	}
	if _, ok, _ := e.store.Texts().Get(j.ResourceID); !ok {
		t.Fatal("an empty OCR text entry must be stored")
	}
	hits, _ := e.vec.Search(clip, vec512(3), map[string]bool{space: true}, 1)
	if len(hits) != 1 || hits[0].TMs != -1 {
		t.Fatalf("hits = %+v", hits)
	}
}

func TestWorkerImageOverPixelCapSkipsCLIP(t *testing.T) {
	stub := &aiStub{}
	e := newEnv(t, stub)
	// a valid PNG header claiming 49M pixels, padded past 25 MB: the header check must skip CLIP
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, 7000, 7000))); err != nil {
		t.Fatal(err)
	}
	buf.Write(make([]byte, 26<<20))
	e.ret.data = buf.Bytes()
	j := e.enqueue(t, nomidostore.JobImage, "huge.png", "image/png", uint64(buf.Len()), "img2")
	e.run(t, e.empty)
	if stub.image.Load() != 0 {
		t.Fatal("CLIP was called for an image over the pixel cap")
	}
	if _, ok, _ := e.vec.Version(clip, j.ResourceID); ok {
		t.Fatal("no vector expected")
	}
}

func TestWorkerVideo(t *testing.T) {
	stub := &aiStub{}
	e := newEnv(t, stub)
	e.ret.data = []byte("video bytes")
	j := e.enqueue(t, nomidostore.JobVideo, "a.mp4", "video/mp4", 11, "vid1")
	e.run(t, e.empty)
	hits, err := e.vec.Search(clip, vec512(2), map[string]bool{space: true}, 1)
	if err != nil || len(hits) != 1 || hits[0].ResourceID != j.ResourceID || hits[0].TMs != 1000 {
		t.Fatalf("hits = %+v err=%v", hits, err)
	}
}

func TestWorkerSkip(t *testing.T) {
	stub := &aiStub{}
	e := newEnv(t, stub)
	j := e.enqueue(t, nomidostore.JobVideo, "a.mp4", "video/mp4", 11, "vid2")
	if err := e.vec.Put(clip, 512, j.ResourceID, space, "v1", []vecindex.Entry{{Vector: vec512(1), Start: -1, End: -1, TMs: 0}}); err != nil {
		t.Fatal(err)
	}
	e.ret.data = []byte("video bytes")
	e.run(t, e.empty)
	if stub.video.Load() != 0 {
		t.Fatal("video was sent although the vector is current")
	}
}

func TestWorkerSerial(t *testing.T) {
	stub := &aiStub{delay: 40 * time.Millisecond}
	e := newEnv(t, stub)
	e.ret.data = []byte("video bytes")
	for i := 0; i < 4; i++ {
		e.enqueue(t, nomidostore.JobVideo, "a.mp4", "video/mp4", 11, fmt.Sprintf("vs%d", i))
	}
	e.run(t, e.empty)
	if stub.video.Load() != 4 || stub.maxInflight.Load() != 1 {
		t.Fatalf("videos=%d max in flight=%d", stub.video.Load(), stub.maxInflight.Load())
	}
}

func TestWorkerRetry(t *testing.T) {
	stub := &aiStub{status: http.StatusServiceUnavailable}
	e := newEnv(t, stub)
	e.ret.data = []byte("video bytes")
	e.enqueue(t, nomidostore.JobVideo, "a.mp4", "video/mp4", 11, "vr1")
	var got nomidostore.Job
	e.run(t, func() bool {
		// only look at the queue once the worker has been rejected; a running job is skipped by Next
		if stub.rejected.Load() == 0 {
			return false
		}
		j, ok, _ := e.store.Queue().Next(time.Now().Add(time.Hour))
		got = j
		return ok
	})
	wait := time.Until(got.NextAttempt)
	if got.Attempts != 1 || wait < 5*time.Second || wait > 8*time.Second {
		t.Fatalf("attempts=%d wait=%s", got.Attempts, wait)
	}
}

func TestWorkerPermanent(t *testing.T) {
	stub := &aiStub{status: http.StatusUnprocessableEntity}
	e := newEnv(t, stub)
	e.ret.data = []byte("video bytes")
	e.enqueue(t, nomidostore.JobVideo, "a.mp4", "video/mp4", 11, "vp1")
	e.run(t, e.empty)
	if stub.video.Load() != 0 {
		t.Fatalf("stub counted %d", stub.video.Load())
	}
}

func TestWorkerNotFound(t *testing.T) {
	stub := &aiStub{}
	e := newEnv(t, stub)
	e.ret.err = content.ErrResourceNotFound
	j := e.enqueue(t, nomidostore.JobVideo, "a.mp4", "video/mp4", 11, "gone1")
	_ = e.store.Texts().Put(j.ResourceID, nomidostore.TextEntry{Version: "v0", Text: "old", Source: "local", SpaceRootID: space})
	_ = e.vec.Put(clip, 512, j.ResourceID, space, "v0", []vecindex.Entry{{Vector: vec512(1), Start: -1, End: -1, TMs: 0}})
	e.run(t, e.empty)
	if _, ok, _ := e.store.Texts().Get(j.ResourceID); ok {
		t.Fatal("text survived")
	}
	if _, ok, _ := e.vec.Version(clip, j.ResourceID); ok {
		t.Fatal("vectors survived")
	}
}

func TestPassages(t *testing.T) {
	text := "alpha beta  gamma\tdelta epsilon zeta eta theta"
	p := indexer.SplitPassages(text, 4, 1, 0)
	if len(p) != 3 {
		t.Fatalf("passages = %+v", p)
	}
	if p[0].Text != "alpha beta  gamma\tdelta" || p[1].Text != "delta epsilon zeta eta" || p[2].Text != "eta theta" {
		t.Fatalf("texts = %+v", p)
	}
	for _, x := range p {
		if text[x.Start:x.End] != x.Text {
			t.Fatalf("offsets of %q", x.Text)
		}
	}
	if got := indexer.SplitPassages(text, 4, 1, 2); len(got) != 2 {
		t.Fatalf("max not applied: %d", len(got))
	}
	if got := indexer.SplitPassages("   ", 4, 1, 0); len(got) != 0 {
		t.Fatalf("blank text: %+v", got)
	}
}
