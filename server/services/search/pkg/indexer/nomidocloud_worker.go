package indexer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/draw"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
	"os"
	"strings"
	"time"

	provider "github.com/cs3org/go-cs3apis/cs3/storage/provider/v1beta1"
	"github.com/opencloud-eu/opencloud/pkg/log"
	"github.com/opencloud-eu/opencloud/services/search/pkg/aiclient"
	"github.com/opencloud-eu/opencloud/services/search/pkg/config"
	"github.com/opencloud-eu/opencloud/services/search/pkg/content"
	"github.com/opencloud-eu/opencloud/services/search/pkg/nomidostore"
	"github.com/opencloud-eu/opencloud/services/search/pkg/vecindex"
	"github.com/opencloud-eu/reva/v3/pkg/storagespace"
	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // registers the WebP decoder
)

const (
	clipModel       = "openclip-xlmr-b32"
	clipDim         = 512
	maxImageBytes   = 25 << 20
	maxImageSide    = 2048
	maxImagePixels  = 40_000_000
	videoFrames     = 8
	passageWords    = 200
	passageOverlap  = 40
	maxAttempts     = 8
	defaultMaxDoc   = 200 << 20
	defaultMaxVideo = 2048 << 20
	defaultMaxText  = 10 << 20
	defaultPassages = 2000
	idleSleep       = 2 * time.Second
)

// Upserter re-indexes one resource.
type Upserter interface {
	UpsertItem(ref *provider.Reference)
}

// AuthContext returns a context that carries the service account token.
type AuthContext func() (context.Context, error)

// Worker processes the persistent AI job queue, one job at a time.
type Worker struct {
	store     *nomidostore.Store
	vec       *vecindex.Index
	ai        *aiclient.Client
	retriever content.Retriever
	up        Upserter
	auth      AuthContext
	cfg       config.AI
	logger    log.Logger
	idle      time.Duration
	tmpDir    string
}

// NewWorker creates the indexing worker.
func NewWorker(store *nomidostore.Store, vec *vecindex.Index, ai *aiclient.Client, retriever content.Retriever, up Upserter, auth AuthContext, cfg config.AI, logger log.Logger) *Worker {
	if cfg.MaxDocumentBytes == 0 {
		cfg.MaxDocumentBytes = defaultMaxDoc
	}
	if cfg.MaxVideoBytes == 0 {
		cfg.MaxVideoBytes = defaultMaxVideo
	}
	if cfg.MaxTextBytes <= 0 {
		cfg.MaxTextBytes = defaultMaxText
	}
	if cfg.MaxPassages <= 0 {
		cfg.MaxPassages = defaultPassages
	}
	return &Worker{store: store, vec: vec, ai: ai, retriever: retriever, up: up, auth: auth, cfg: cfg, logger: logger, idle: idleSleep}
}

// PrepareTempDir creates the worker/extractor temp directory (0700) and removes leftovers of a previous run.
func PrepareTempDir(dir string) error {
	if dir == "" {
		return errors.New("temp directory is not configured")
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	return os.MkdirAll(dir, 0o700)
}

// SetTempDir sets the directory for temporary copies of resources. It must be set before Run.
func (w *Worker) SetTempDir(dir string) { w.tmpDir = dir }

// Run processes jobs until ctx is done.
func (w *Worker) Run(ctx context.Context) error {
	q := w.store.Queue()
	n, err := q.RecoverRunning()
	if err != nil {
		return fmt.Errorf("recover running jobs: %w", err)
	}
	if n > 0 {
		w.logger.Info().Int("jobs", n).Msg("recovered interrupted ai jobs")
	}
	for ctx.Err() == nil {
		job, ok, err := q.Next(time.Now())
		if err != nil {
			w.logger.Error().Err(err).Msg("could not read the ai job queue")
		}
		if err != nil || !ok {
			select {
			case <-ctx.Done():
			case <-time.After(w.idle):
			}
			continue
		}
		w.finish(job, w.process(ctx, job))
	}
	return nil
}

func (w *Worker) finish(job nomidostore.Job, err error) {
	q := w.store.Queue()
	var perm *aiclient.PermanentError
	var re *aiclient.RetryableError
	var qerr error
	switch {
	case err == nil:
		qerr = q.Done(job.ResourceID, job.Kind, job.Version)
	case errors.Is(err, content.ErrResourceNotFound):
		w.logger.Info().Str("resource", job.ResourceID).Msg("resource is gone, removing its ai data")
		qerr = errors.Join(w.store.Texts().Delete(job.ResourceID), w.vec.Delete(job.ResourceID), q.DropResource(job.ResourceID))
	case errors.As(err, &perm):
		w.logger.Warn().Str("resource", job.ResourceID).Str("kind", string(job.Kind)).Int("status", perm.Status).Str("code", perm.Code).Msg("ai job dropped")
		qerr = q.DropVersion(job.ResourceID, job.Kind, job.Version)
	case errors.As(err, &re):
		qerr = q.RetryVersion(job.ResourceID, job.Kind, job.Version, nomidostore.Backoff(job.Attempts, re.RetryAfter))
	case errors.Is(err, context.Canceled):
		qerr = q.RetryVersion(job.ResourceID, job.Kind, job.Version, 0)
	case job.Attempts+1 >= maxAttempts:
		w.logger.Error().Err(err).Str("resource", job.ResourceID).Str("kind", string(job.Kind)).Msg("ai job dropped after repeated failures")
		qerr = q.DropVersion(job.ResourceID, job.Kind, job.Version)
	default:
		w.logger.Warn().Err(err).Str("resource", job.ResourceID).Str("kind", string(job.Kind)).Msg("ai job failed, will retry")
		qerr = q.RetryVersion(job.ResourceID, job.Kind, job.Version, nomidostore.Backoff(job.Attempts, 0))
	}
	if qerr != nil {
		w.logger.Error().Err(qerr).Str("resource", job.ResourceID).Msg("could not update the ai job queue")
	}
}

func (w *Worker) process(ctx context.Context, job nomidostore.Job) error {
	switch job.Kind {
	case nomidostore.JobEmbed:
		return w.embed(ctx, job)
	case nomidostore.JobOCR:
		return w.ocr(ctx, job, "application/pdf", w.cfg.MaxDocumentBytes)
	case nomidostore.JobImage:
		return w.image(ctx, job)
	case nomidostore.JobVideo:
		return w.video(ctx, job)
	}
	return &aiclient.PermanentError{Code: "unknown_job_kind"}
}

// spool downloads the resource to a temporary file of at most limit bytes.
func (w *Worker) spool(ctx context.Context, job nomidostore.Job, limit uint64) (*os.File, func(), error) {
	if w.tmpDir == "" {
		return nil, nil, &aiclient.PermanentError{Code: "temp_dir_not_configured"}
	}
	id, err := storagespace.ParseID(job.ResourceID)
	if err != nil {
		return nil, nil, &aiclient.PermanentError{Code: "invalid_resource_id"}
	}
	authCtx, err := w.auth()
	if err != nil {
		return nil, nil, fmt.Errorf("service account login: %w", err)
	}
	rc, err := w.retriever.Retrieve(authCtx, &id)
	if err != nil {
		return nil, nil, err
	}
	defer rc.Close()
	f, err := os.CreateTemp(w.tmpDir, "nomido-worker-*")
	if err != nil {
		return nil, nil, err
	}
	cleanup := func() { f.Close(); os.Remove(f.Name()) }
	n, err := io.Copy(f, io.LimitReader(rc, int64(limit)+1))
	if err == nil && uint64(n) > limit {
		err = &aiclient.PermanentError{Status: 413, Code: "too_large"}
	}
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	return f, cleanup, nil
}

func ocrText(res aiclient.OCRResult, maxBytes int) string {
	text := res.Text
	if res.Pages != nil {
		parts := make([]string, 0, len(res.Pages))
		for _, p := range res.Pages {
			parts = append(parts, strings.TrimSpace(p.Text))
		}
		text = strings.Join(parts, "\n\n")
	} else {
		text = strings.ReplaceAll(text, "\f", "\n\n")
	}
	text = strings.ToValidUTF8(strings.TrimSpace(text), "�")
	return content.TruncateUTF8(text, maxBytes)
}

// storeOCR stores the OCR text (even an empty one), re-indexes the resource and queues the embedding.
func (w *Worker) storeOCR(job nomidostore.Job, text string) error {
	err := w.store.Texts().Put(job.ResourceID, nomidostore.TextEntry{Version: job.Version, Text: text, Source: "ocr", SpaceRootID: job.SpaceRootID})
	if err != nil {
		return err
	}
	id, err := storagespace.ParseID(job.ResourceID)
	if err != nil {
		return err
	}
	w.up.UpsertItem(&provider.Reference{ResourceId: &id, Path: "."})
	if text == "" {
		return nil
	}
	// the previous (text layer) embedding must not make the embed job skip
	if err := w.vec.Delete(job.ResourceID); err != nil {
		return err
	}
	emb := job
	emb.Kind = nomidostore.JobEmbed
	emb.Attempts, emb.Running = 0, false
	return w.store.Queue().Enqueue(emb)
}

func (w *Worker) ocr(ctx context.Context, job nomidostore.Job, contentType string, limit uint64) error {
	f, cleanup, err := w.spool(ctx, job, limit)
	if err != nil {
		return err
	}
	defer cleanup()
	res, err := w.ai.OCR(ctx, job.Name, contentType, f)
	if err != nil {
		return err
	}
	return w.storeOCR(job, ocrText(res, w.cfg.MaxTextBytes))
}

func (w *Worker) image(ctx context.Context, job nomidostore.Job) error {
	if v, ok, err := w.vec.Version(clipModel, job.ResourceID); err == nil && ok && v == job.Version {
		return nil
	}
	f, cleanup, err := w.spool(ctx, job, w.cfg.MaxDocumentBytes)
	if err != nil {
		return err
	}
	defer cleanup()

	if e, ok, err := w.store.Texts().Get(job.ResourceID); err != nil || !ok || e.Version != job.Version {
		res, err := w.ai.OCR(ctx, job.Name, job.MimeType, f)
		var perm *aiclient.PermanentError
		switch {
		case err == nil:
		case errors.As(err, &perm): // unsupported or unreadable image: no text, CLIP still applies
			res = aiclient.OCRResult{}
		default:
			return err
		}
		if err := w.storeOCR(job, ocrText(res, w.cfg.MaxTextBytes)); err != nil {
			return err
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return err
		}
	}

	r, ok, err := prepareImage(f, job.Size)
	if err != nil || !ok {
		return err
	}
	vector, err := w.ai.EmbedImage(ctx, job.Name, r)
	if err != nil {
		return err
	}
	return w.vec.Put(clipModel, clipDim, job.ResourceID, job.SpaceRootID, job.Version, []vecindex.Entry{{Vector: vector, Start: -1, End: -1, TMs: -1}})
}

// prepareImage returns the reader to send to CLIP: the file itself, or a
// downscaled JPEG for images over 25 MB. ok is false when CLIP is skipped.
func prepareImage(f *os.File, size uint64) (io.Reader, bool, error) {
	if st, err := f.Stat(); err == nil {
		size = uint64(st.Size())
	}
	if size <= maxImageBytes {
		return f, true, nil
	}
	cfg, format, err := image.DecodeConfig(f)
	if err != nil || (format != "jpeg" && format != "png" && format != "gif" && format != "webp") {
		return nil, false, nil
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > maxImagePixels {
		return nil, false, nil
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, false, err
	}
	img, _, err := image.Decode(f)
	if err != nil {
		return nil, false, nil
	}
	b := img.Bounds()
	nw, nh := b.Dx(), b.Dy()
	if nw > maxImageSide || nh > maxImageSide {
		if nw >= nh {
			nh, nw = nh*maxImageSide/nw, maxImageSide
		} else {
			nw, nh = nw*maxImageSide/nh, maxImageSide
		}
	}
	if nw < 1 {
		nw = 1
	}
	if nh < 1 {
		nh = 1
	}
	dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
	draw.Draw(dst, dst.Bounds(), image.White, image.Point{}, draw.Src)
	xdraw.ApproxBiLinear.Scale(dst, dst.Bounds(), img, b, xdraw.Over, nil)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 85}); err != nil {
		return nil, false, err
	}
	return &buf, true, nil
}

func (w *Worker) video(ctx context.Context, job nomidostore.Job) error {
	if v, ok, err := w.vec.Version(clipModel, job.ResourceID); err == nil && ok && v == job.Version {
		return nil
	}
	f, cleanup, err := w.spool(ctx, job, w.cfg.MaxVideoBytes)
	if err != nil {
		return err
	}
	defer cleanup()
	res, err := w.ai.EmbedVideo(ctx, job.Name, f, videoFrames)
	if err != nil {
		return err
	}
	entries := make([]vecindex.Entry, 0, len(res.Frames))
	for _, fr := range res.Frames {
		entries = append(entries, vecindex.Entry{Vector: fr.Embedding, Start: -1, End: -1, TMs: fr.TMs})
	}
	return w.vec.Put(clipModel, clipDim, job.ResourceID, job.SpaceRootID, job.Version, entries)
}

func (w *Worker) embed(ctx context.Context, job nomidostore.Job) error {
	entry, ok, err := w.store.Texts().Get(job.ResourceID)
	if err != nil {
		return err
	}
	if !ok || entry.Version != job.Version || entry.Text == "" {
		return nil
	}
	h, err := w.ai.Health(ctx)
	if err != nil {
		return err
	}
	if h.TextModel == "" || h.TextDim <= 0 {
		return &aiclient.RetryableError{Code: "model_loading"}
	}
	if v, ok, err := w.vec.Version(h.TextModel, job.ResourceID); err == nil && ok && v == job.Version {
		return nil
	}
	passages := SplitPassages(entry.Text, passageWords, passageOverlap, w.cfg.MaxPassages)
	texts := make([]string, len(passages))
	for i, p := range passages {
		texts[i] = p.Text
	}
	res, err := w.ai.TextEmbed(ctx, "passage", texts, aiclient.PriorityBackground)
	if err != nil {
		return err
	}
	model, dim := h.TextModel, h.TextDim
	if res.Model != "" {
		model = res.Model
	}
	if res.Dim > 0 {
		dim = res.Dim
	}
	entries := make([]vecindex.Entry, 0, len(passages))
	for i, p := range passages {
		if len(res.Embeddings[i]) == 0 {
			continue
		}
		entries = append(entries, vecindex.Entry{Vector: res.Embeddings[i], Start: p.Start, End: p.End, TMs: -1})
	}
	return w.vec.Put(model, dim, job.ResourceID, job.SpaceRootID, job.Version, entries)
}
