// Package aiclient is the search service client of the nomido-ai service.
package aiclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/opencloud-eu/opencloud/pkg/log"
	"github.com/opencloud-eu/opencloud/services/search/pkg/config"
)

const (
	maxResponseBytes  = 64 << 20
	textBatchSize     = 32
	maxTextRunes      = 4000
	maxClipTextRunes  = 1000
	healthCacheTTL    = 60 * time.Second
	unauthorizedRetry = 5 * time.Minute
)

// Priority tells nomido-ai how to schedule a request.
type Priority string

const (
	PriorityInteractive Priority = "interactive"
	PriorityBackground  Priority = "background"
)

// Health is the reply of GET /health.
type Health struct {
	Status    string `json:"status"`
	Profile   string `json:"profile"`
	TextModel string `json:"text_model"`
	TextDim   int    `json:"text_dim"`
	ClipModel string `json:"clip_model"`
	ClipDim   int    `json:"clip_dim"`
}

// TextEmbedding holds text embeddings aligned with the input texts (nil for dropped empty texts).
type TextEmbedding struct {
	Model      string      `json:"model"`
	Dim        int         `json:"dim"`
	Embeddings [][]float32 `json:"embeddings"`
}

// VideoFrame is the embedding of one sampled video frame.
type VideoFrame struct {
	TMs       int       `json:"t_ms"`
	Embedding []float32 `json:"embedding"`
}

// VideoEmbedding is the reply of POST /api/embed-video.
type VideoEmbedding struct {
	Model  string       `json:"model"`
	Dim    int          `json:"dim"`
	Frames []VideoFrame `json:"frames"`
}

// OCRPage is the text of one page.
type OCRPage struct {
	Page int    `json:"page"`
	Text string `json:"text"`
}

// OCRResult is the reply of POST /api/ocr; Pages is nil for non-PDF input.
type OCRResult struct {
	Text  string    `json:"text"`
	Pages []OCRPage `json:"pages"`
}

// RetryableError marks a failure that may succeed later.
type RetryableError struct {
	Code       string
	RetryAfter time.Duration
}

func (e *RetryableError) Error() string { return "ai service retryable error: " + e.Code }

// PermanentError marks a failure that will not succeed on retry.
type PermanentError struct {
	Status int
	Code   string
}

func (e *PermanentError) Error() string {
	return fmt.Sprintf("ai service permanent error: %d %s", e.Status, e.Code)
}

// Client talks to the nomido-ai service.
type Client struct {
	url    string
	key    string
	log    log.Logger
	httpIx *http.Client
	httpBg *http.Client

	mu        sync.Mutex
	health    Health
	healthExp time.Time
}

// noRedirect stops redirects so the API key only ever goes to AI_SERVICE_URL.
func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// New creates a client from the AI configuration.
func New(cfg config.AI, logger log.Logger) *Client {
	it, bt := cfg.InteractiveTimeout, cfg.BackgroundTimeout
	if it <= 0 {
		it = 1500 * time.Millisecond
	}
	if bt <= 0 {
		bt = 30 * time.Minute
	}
	return &Client{
		url:    strings.TrimRight(cfg.URL, "/"),
		key:    cfg.APIKey,
		log:    logger,
		httpIx: &http.Client{Timeout: it, CheckRedirect: noRedirect},
		httpBg: &http.Client{Timeout: bt, CheckRedirect: noRedirect},
	}
}

// Enabled reports whether an AI service URL is configured.
func (c *Client) Enabled() bool { return c.url != "" }

// Health returns the service health, cached for 60 seconds. No API key is sent.
func (c *Client) Health(ctx context.Context) (Health, error) {
	c.mu.Lock()
	if time.Now().Before(c.healthExp) {
		h := c.health
		c.mu.Unlock()
		return h, nil
	}
	c.mu.Unlock()

	var h Health
	if err := c.do(ctx, http.MethodGet, "/health", PriorityInteractive, false, "", nil, &h); err != nil {
		return Health{}, err
	}
	c.mu.Lock()
	c.health, c.healthExp = h, time.Now().Add(healthCacheTTL)
	c.mu.Unlock()
	return h, nil
}

// TextEmbed embeds texts in batches of 32. Empty texts are dropped and yield a nil embedding at their index.
func (c *Client) TextEmbed(ctx context.Context, kind string, texts []string, p Priority) (TextEmbedding, error) {
	out := TextEmbedding{Embeddings: make([][]float32, len(texts))}
	var idx []int
	var batch []string
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		body, err := json.Marshal(map[string]any{"kind": kind, "texts": batch})
		if err != nil {
			return err
		}
		var res TextEmbedding
		if err := c.do(ctx, http.MethodPost, "/api/text-embed", p, true, "application/json", bytes.NewReader(body), &res); err != nil {
			return err
		}
		if len(res.Embeddings) != len(batch) {
			return &PermanentError{Status: http.StatusOK, Code: "invalid_response"}
		}
		out.Model, out.Dim = res.Model, res.Dim
		for i, e := range res.Embeddings {
			out.Embeddings[idx[i]] = e
		}
		idx, batch = idx[:0], batch[:0]
		return nil
	}
	for i, t := range texts {
		if strings.TrimSpace(t) == "" {
			continue
		}
		idx = append(idx, i)
		batch = append(batch, truncateRunes(t, maxTextRunes))
		if len(batch) == textBatchSize {
			if err := flush(); err != nil {
				return TextEmbedding{}, err
			}
		}
	}
	if err := flush(); err != nil {
		return TextEmbedding{}, err
	}
	return out, nil
}

// EmbedText returns the CLIP embedding of a text.
func (c *Client) EmbedText(ctx context.Context, text string, p Priority) ([]float32, error) {
	body, err := json.Marshal(map[string]string{"text": truncateRunes(text, maxClipTextRunes)})
	if err != nil {
		return nil, err
	}
	var res struct {
		Embedding []float32 `json:"embedding"`
	}
	if err := c.do(ctx, http.MethodPost, "/api/embed-text", p, true, "application/json", bytes.NewReader(body), &res); err != nil {
		return nil, err
	}
	return res.Embedding, nil
}

// EmbedImage returns the CLIP embedding of an image.
func (c *Client) EmbedImage(ctx context.Context, name string, r io.Reader) ([]float32, error) {
	var res struct {
		Embedding []float32 `json:"embedding"`
	}
	if err := c.multipart(ctx, "/api/embed-image", name, "application/octet-stream", r, nil, &res); err != nil {
		return nil, err
	}
	return res.Embedding, nil
}

// EmbedVideo returns CLIP embeddings of up to maxFrames sampled frames.
func (c *Client) EmbedVideo(ctx context.Context, name string, r io.Reader, maxFrames int) (VideoEmbedding, error) {
	var res VideoEmbedding
	fields := map[string]string{"max_frames": strconv.Itoa(maxFrames)}
	if err := c.multipart(ctx, "/api/embed-video", name, "application/octet-stream", r, fields, &res); err != nil {
		return VideoEmbedding{}, err
	}
	return res, nil
}

// OCR extracts text from an image or PDF.
func (c *Client) OCR(ctx context.Context, name, contentType string, r io.Reader) (OCRResult, error) {
	var res OCRResult
	if err := c.multipart(ctx, "/api/ocr", name, contentType, r, nil, &res); err != nil {
		return OCRResult{}, err
	}
	return res, nil
}

// multipart streams a multipart/form-data upload through an io.Pipe; always background priority.
func (c *Client) multipart(ctx context.Context, path, name, contentType string, r io.Reader, fields map[string]string, out any) error {
	pr, pw := io.Pipe()
	defer pr.Close()
	mw := multipart.NewWriter(pw)
	go func() {
		pw.CloseWithError(writeMultipart(mw, name, contentType, r, fields))
	}()
	return c.do(ctx, http.MethodPost, path, PriorityBackground, true, mw.FormDataContentType(), pr, out)
}

func writeMultipart(mw *multipart.Writer, name, contentType string, r io.Reader, fields map[string]string) error {
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			return err
		}
	}
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", mime.FormatMediaType("form-data", map[string]string{"name": "file", "filename": name}))
	h.Set("Content-Type", contentType)
	part, err := mw.CreatePart(h)
	if err != nil {
		return err
	}
	if _, err := io.Copy(part, r); err != nil {
		return err
	}
	return mw.Close()
}

func (c *Client) do(ctx context.Context, method, path string, p Priority, auth bool, contentType string, body io.Reader, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.url+path, body)
	if err != nil {
		return err
	}
	if auth {
		req.Header.Set("X-API-Key", c.key)
		req.Header.Set("X-AI-Priority", string(p))
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	hc := c.httpBg
	if p == PriorityInteractive {
		hc = c.httpIx
	}
	resp, err := hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		c.log.Debug().Str("path", path).Msg("ai service request failed")
		return &RetryableError{Code: "network"}
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &RetryableError{Code: "network"}
	}
	if len(data) > maxResponseBytes {
		return &PermanentError{Status: resp.StatusCode, Code: "response_too_large"}
	}
	if resp.StatusCode != http.StatusOK {
		c.log.Debug().Str("path", path).Int("status", resp.StatusCode).Msg("ai service returned an error")
		return mapStatus(resp, data)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return &PermanentError{Status: resp.StatusCode, Code: "invalid_response"}
	}
	return nil
}

func mapStatus(resp *http.Response, data []byte) error {
	var e struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(data, &e)
	switch {
	case resp.StatusCode == http.StatusServiceUnavailable:
		code := e.Error
		if code != "busy" && code != "model_loading" {
			code = "http_5xx"
		}
		return &RetryableError{Code: code, RetryAfter: retryAfter(resp)}
	case resp.StatusCode == http.StatusUnauthorized:
		return &RetryableError{Code: "unauthorized", RetryAfter: unauthorizedRetry}
	case resp.StatusCode == http.StatusRequestEntityTooLarge:
		return &PermanentError{Status: resp.StatusCode, Code: "too_large"}
	case resp.StatusCode == http.StatusUnprocessableEntity:
		return &PermanentError{Status: resp.StatusCode, Code: "invalid_input"}
	case resp.StatusCode >= 500:
		return &RetryableError{Code: "http_5xx", RetryAfter: retryAfter(resp)}
	default:
		return &PermanentError{Status: resp.StatusCode, Code: "http_" + strconv.Itoa(resp.StatusCode)}
	}
}

func retryAfter(resp *http.Response) time.Duration {
	s, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After")))
	if err != nil || s < 0 {
		return 0
	}
	return time.Duration(s) * time.Second
}

func truncateRunes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
