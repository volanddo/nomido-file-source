package aiclient_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/opencloud-eu/opencloud/pkg/log"
	"github.com/opencloud-eu/opencloud/services/search/pkg/aiclient"
	"github.com/opencloud-eu/opencloud/services/search/pkg/config"
)

const testKey = "super-secret-key-123"

func newClient(t *testing.T, h http.HandlerFunc, logger log.Logger) *aiclient.Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return aiclient.New(config.AI{URL: srv.URL, APIKey: testKey, InteractiveTimeout: 2 * time.Second, BackgroundTimeout: 5 * time.Second}, logger)
}

func TestEnabled(t *testing.T) {
	if aiclient.New(config.AI{}, log.NopLogger()).Enabled() {
		t.Fatal("empty URL must be disabled")
	}
	if !aiclient.New(config.AI{URL: "http://ai:8000"}, log.NopLogger()).Enabled() {
		t.Fatal("URL set must be enabled")
	}
}

func TestHealthNoKeyCached(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		if r.Method != http.MethodGet || r.URL.Path != "/health" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("X-API-Key") != "" {
			t.Error("health must not send the key")
		}
		_, _ = w.Write([]byte(`{"status":"ok","profile":"LOW","text_model":"m","text_dim":384,"clip_model":"openclip-xlmr-b32","clip_dim":512}`))
	}, log.NopLogger())
	for i := 0; i < 2; i++ {
		h, err := c.Health(context.Background())
		if err != nil || h.Profile != "LOW" || h.TextDim != 384 || h.ClipDim != 512 {
			t.Fatalf("health: %+v %v", h, err)
		}
	}
	if calls != 1 {
		t.Fatalf("health must be cached, got %d calls", calls)
	}
}

func TestTextEmbedBatchingTruncationAlignment(t *testing.T) {
	var sizes []int
	var firstLens []int
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/text-embed" || r.Header.Get("X-API-Key") != testKey || r.Header.Get("X-AI-Priority") != "background" {
			t.Errorf("bad request %s key=%q prio=%q", r.URL.Path, r.Header.Get("X-API-Key"), r.Header.Get("X-AI-Priority"))
		}
		var req struct {
			Kind  string   `json:"kind"`
			Texts []string `json:"texts"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Kind != "passage" {
			t.Errorf("bad body %v kind=%q", err, req.Kind)
		}
		sizes = append(sizes, len(req.Texts))
		firstLens = append(firstLens, len([]rune(req.Texts[0])))
		embs := make([][]float32, len(req.Texts))
		for i := range embs {
			embs[i] = []float32{float32(len(req.Texts[i]))}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"model": "m", "dim": 1, "embeddings": embs})
	}, log.NopLogger())

	texts := make([]string, 0, 35)
	texts = append(texts, strings.Repeat("é", 5000)) // index 0, truncated to 4000 runes
	texts = append(texts, "")                        // index 1 dropped
	for i := 0; i < 32; i++ {
		texts = append(texts, "t")
	}
	texts = append(texts, "   ") // dropped
	res, err := c.TextEmbed(context.Background(), "passage", texts, aiclient.PriorityBackground)
	if err != nil {
		t.Fatal(err)
	}
	if len(sizes) != 2 || sizes[0] != 32 || sizes[1] != 1 {
		t.Fatalf("batches: %v", sizes)
	}
	if firstLens[0] != 4000 {
		t.Fatalf("truncation: %d", firstLens[0])
	}
	if len(res.Embeddings) != len(texts) || res.Model != "m" || res.Dim != 1 {
		t.Fatalf("result: %+v", res)
	}
	if res.Embeddings[1] != nil || res.Embeddings[len(texts)-1] != nil || res.Embeddings[0] == nil || res.Embeddings[2] == nil {
		t.Fatal("index alignment broken")
	}
}

func TestTextEmbedAllEmptyNoRequest(t *testing.T) {
	c := newClient(t, func(http.ResponseWriter, *http.Request) { t.Error("no request expected") }, log.NopLogger())
	res, err := c.TextEmbed(context.Background(), "query", []string{"", " "}, aiclient.PriorityInteractive)
	if err != nil || len(res.Embeddings) != 2 {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestEmbedTextTruncatesAndPriority(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Text string `json:"text"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if r.URL.Path != "/api/embed-text" || len([]rune(req.Text)) != 1000 || r.Header.Get("X-AI-Priority") != "interactive" {
			t.Errorf("bad request %s len=%d prio=%q", r.URL.Path, len([]rune(req.Text)), r.Header.Get("X-AI-Priority"))
		}
		_, _ = w.Write([]byte(`{"embedding":[0.5,0.25]}`))
	}, log.NopLogger())
	e, err := c.EmbedText(context.Background(), strings.Repeat("ü", 1500), aiclient.PriorityInteractive)
	if err != nil || len(e) != 2 || e[0] != 0.5 {
		t.Fatalf("%v %v", e, err)
	}
}

func TestEmbedImageMultipart(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("multipart: %v", err)
			return
		}
		f, fh, err := r.FormFile("file")
		if err != nil {
			t.Errorf("file: %v", err)
			return
		}
		b, _ := io.ReadAll(f)
		if string(b) != "imgbytes" || fh.Filename != "a.jpg" || r.Header.Get("X-API-Key") != testKey || r.Header.Get("X-AI-Priority") != "background" {
			t.Errorf("bad upload %q %q", b, fh.Filename)
		}
		_, _ = w.Write([]byte(`{"embedding":[1,2,3]}`))
	}, log.NopLogger())
	e, err := c.EmbedImage(context.Background(), "a.jpg", strings.NewReader("imgbytes"))
	if err != nil || len(e) != 3 {
		t.Fatalf("%v %v", e, err)
	}
}

func TestEmbedVideo(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseMultipartForm(1 << 20)
		if r.URL.Path != "/api/embed-video" || r.FormValue("max_frames") != "8" {
			t.Errorf("bad request %s max_frames=%q", r.URL.Path, r.FormValue("max_frames"))
		}
		_, _ = w.Write([]byte(`{"model":"openclip-xlmr-b32","dim":512,"frames":[{"t_ms":0,"embedding":[1]},{"t_ms":1000,"embedding":[2]}]}`))
	}, log.NopLogger())
	v, err := c.EmbedVideo(context.Background(), "v.mp4", strings.NewReader("vid"), 8)
	if err != nil || len(v.Frames) != 2 || v.Frames[1].TMs != 1000 || v.Dim != 512 {
		t.Fatalf("%+v %v", v, err)
	}
}

func TestOCRPlainAndPDFPages(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseMultipartForm(1 << 20)
		_, fh, err := r.FormFile("file")
		if err != nil {
			t.Errorf("file: %v", err)
			return
		}
		if fh.Header.Get("Content-Type") == "application/pdf" {
			_, _ = w.Write([]byte(`{"text":"one\ftwo","pages":[{"page":1,"text":"one"},{"page":2,"text":"two"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"text":"plain"}`))
	}, log.NopLogger())
	res, err := c.OCR(context.Background(), "a.png", "image/png", strings.NewReader("x"))
	if err != nil || res.Text != "plain" || res.Pages != nil {
		t.Fatalf("plain: %+v %v", res, err)
	}
	res, err = c.OCR(context.Background(), "a.pdf", "application/pdf", strings.NewReader("%PDF-1.7"))
	if err != nil || res.Text != "one\ftwo" || len(res.Pages) != 2 || res.Pages[1].Page != 2 || res.Pages[1].Text != "two" {
		t.Fatalf("pdf: %+v %v", res, err)
	}
}

func TestStatusMapping(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		body       string
		retryAfter string
		wantRetry  *aiclient.RetryableError
		wantPerm   *aiclient.PermanentError
	}{
		{"busy", 503, `{"error":"busy"}`, "7", &aiclient.RetryableError{Code: "busy", RetryAfter: 7 * time.Second}, nil},
		{"model_loading", 503, `{"error":"model_loading"}`, "7", &aiclient.RetryableError{Code: "model_loading", RetryAfter: 7 * time.Second}, nil},
		{"unauthorized", 401, `{"error":"unauthorized"}`, "", &aiclient.RetryableError{Code: "unauthorized", RetryAfter: 5 * time.Minute}, nil},
		{"too_large", 413, `{"error":"too_large"}`, "", nil, &aiclient.PermanentError{Status: 413, Code: "too_large"}},
		{"invalid_input", 422, `{"error":"invalid_input"}`, "", nil, &aiclient.PermanentError{Status: 422, Code: "invalid_input"}},
		{"other 4xx", 404, `{}`, "", nil, &aiclient.PermanentError{Status: 404, Code: "http_404"}},
		{"5xx", 500, `boom`, "", &aiclient.RetryableError{Code: "http_5xx"}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.retryAfter != "" {
					w.Header().Set("Retry-After", tc.retryAfter)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}, log.NopLogger())
			_, err := c.OCR(context.Background(), "a.pdf", "application/pdf", strings.NewReader("%PDF-"))
			var re *aiclient.RetryableError
			var pe *aiclient.PermanentError
			switch {
			case tc.wantRetry != nil:
				if !errors.As(err, &re) || *re != *tc.wantRetry {
					t.Fatalf("got %v, want %+v", err, tc.wantRetry)
				}
			default:
				if !errors.As(err, &pe) || *pe != *tc.wantPerm {
					t.Fatalf("got %v, want %+v", err, tc.wantPerm)
				}
			}
			if strings.Contains(err.Error(), tc.body) && tc.body != "" {
				t.Fatal("error must not echo the response body")
			}
		})
	}
}

func TestNetworkError(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	c := aiclient.New(config.AI{URL: url, APIKey: testKey}, log.NopLogger())
	_, err := c.EmbedText(context.Background(), "x", aiclient.PriorityInteractive)
	var re *aiclient.RetryableError
	if !errors.As(err, &re) || re.Code != "network" {
		t.Fatalf("got %v", err)
	}
}

func TestResponseLimit(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"embedding":[`))
		_, _ = w.Write(bytes.Repeat([]byte("0,"), 33<<20)) // ~66 MiB
		_, _ = w.Write([]byte(`0]}`))
	}, log.NopLogger())
	if _, err := c.EmbedText(context.Background(), "x", aiclient.PriorityInteractive); err == nil {
		t.Fatal("expected an error for a response over 64 MiB")
	}
}

func TestKeyNotLogged(t *testing.T) {
	// the global zerolog level is process wide and other tests may raise it
	prev := zerolog.GlobalLevel()
	zerolog.SetGlobalLevel(zerolog.TraceLevel)
	t.Cleanup(func() { zerolog.SetGlobalLevel(prev) })
	var buf bytes.Buffer
	logger := log.Logger{Logger: zerolog.New(&buf).Level(zerolog.DebugLevel)}
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"busy"}`))
	}, logger)
	_, _ = c.EmbedText(context.Background(), "x", aiclient.PriorityInteractive)
	_, _ = c.OCR(context.Background(), "a.png", "image/png", strings.NewReader("x"))
	if buf.Len() == 0 {
		t.Fatal("expected debug log output")
	}
	if strings.Contains(buf.String(), testKey) {
		t.Fatalf("key leaked into logs: %s", buf.String())
	}
}

func TestNoRedirectKeyStaysOnConfiguredHost(t *testing.T) {
	var leaked int
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked++
	}))
	t.Cleanup(other.Close)
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/steal", http.StatusFound)
	}, log.NopLogger())
	_, err := c.EmbedText(context.Background(), "x", aiclient.PriorityInteractive)
	var pe *aiclient.PermanentError
	if !errors.As(err, &pe) {
		t.Fatalf("redirect must be a PermanentError, got %v", err)
	}
	if leaked != 0 {
		t.Fatal("the redirect target received a request")
	}
}

func TestContextCanceledNotRetryable(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		once.Do(func() { close(started) })
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}, log.NopLogger())
	// registered after newClient, so it runs before the server is closed
	t.Cleanup(func() { close(release) })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go func() {
		select {
		case <-started:
			cancel()
		case <-ctx.Done():
		}
	}()
	_, err := c.EmbedText(ctx, "x", aiclient.PriorityBackground)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	var re *aiclient.RetryableError
	if errors.As(err, &re) {
		t.Fatal("cancellation must not be retryable")
	}
}
