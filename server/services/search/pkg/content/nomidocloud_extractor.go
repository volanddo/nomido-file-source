package content

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	gateway "github.com/cs3org/go-cs3apis/cs3/gateway/v1beta1"
	provider "github.com/cs3org/go-cs3apis/cs3/storage/provider/v1beta1"
	"github.com/opencloud-eu/opencloud/pkg/log"
	"github.com/opencloud-eu/opencloud/services/search/pkg/aiclient"
	"github.com/opencloud-eu/opencloud/services/search/pkg/config"
	"github.com/opencloud-eu/opencloud/services/search/pkg/nomidostore"
	"github.com/opencloud-eu/reva/v3/pkg/rgrpc/todo/pool"
	"github.com/opencloud-eu/reva/v3/pkg/storagespace"
	"github.com/opencloud-eu/reva/v3/pkg/utils"
)

const (
	defaultMaxDocumentBytes = 200 << 20
	defaultMaxVideoBytes    = 2048 << 20
	defaultMaxTextBytes     = 10 << 20
	scannedRunesPerPage     = 16
)

// Family is the extraction family of a resource.
type Family int

// Extraction families.
const (
	FamilyOther Family = iota
	FamilyText
	FamilyPDF
	FamilyOOXML
	FamilyODF
	FamilyImage
	FamilyVideo
)

var textExtensions = map[string]bool{}

func init() {
	for _, e := range strings.Fields("txt md markdown csv tsv json xml yaml yml ini toml log go rs py js ts tsx jsx java kt swift c h cpp hpp cs rb php sh sql html css vue") {
		textExtensions[e] = true
	}
}

// Classify returns the extraction family of a file from its name and mime type.
func Classify(name, mimeType string) Family {
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(name)), ".")
	mt := strings.ToLower(strings.TrimSpace(strings.SplitN(mimeType, ";", 2)[0]))
	switch {
	case ext == "pdf" || mt == "application/pdf":
		return FamilyPDF
	case ext == "docx" || ext == "xlsx" || ext == "pptx":
		return FamilyOOXML
	case ext == "odt" || ext == "ods" || ext == "odp":
		return FamilyODF
	case strings.HasPrefix(mt, "image/"):
		return FamilyImage
	case strings.HasPrefix(mt, "video/"):
		return FamilyVideo
	case textExtensions[ext] || strings.HasPrefix(mt, "text/"):
		return FamilyText
	}
	return FamilyOther
}

// ResourceVersion identifies a version of a resource: its etag, else mtime and size.
func ResourceVersion(ri *provider.ResourceInfo) string {
	if ri.Etag != "" {
		return ri.Etag
	}
	var nanos int64
	if ri.Mtime != nil {
		nanos = utils.TSToTime(ri.Mtime).UnixNano()
	}
	return strconv.FormatInt(nanos, 10) + "-" + strconv.FormatUint(ri.Size, 10)
}

// SpaceRootID returns the id of the root of the space of id, as stored in the search index.
func SpaceRootID(id *provider.ResourceId) string {
	return storagespace.FormatResourceID(&provider.ResourceId{StorageId: id.StorageId, SpaceId: id.SpaceId, OpaqueId: id.SpaceId})
}

// Nomido extracts text locally and queues the AI work (OCR, embeddings).
type Nomido struct {
	*Basic
	Retriever
	store     *nomidostore.Store
	ai        *aiclient.Client
	sizeLimit uint64
	maxDoc    uint64
	maxVideo  uint64
	maxText   int
	tmpDir    string
	logger    log.Logger
}

// NewNomidoExtractor creates the extractor of the "nomido" extractor type.
func NewNomidoExtractor(gatewaySelector pool.Selectable[gateway.GatewayAPIClient], logger log.Logger, cfg *config.Config, store *nomidostore.Store, ai *aiclient.Client) (*Nomido, error) {
	basic, err := NewBasicExtractor(logger)
	if err != nil {
		return nil, err
	}
	tmp := nomidostore.TempDir(cfg.Engine.Bleve.Datapath)
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return nil, fmt.Errorf("create extraction directory: %w", err)
	}
	n := &Nomido{
		Basic:     basic,
		Retriever: newCS3Retriever(gatewaySelector, logger, cfg.Extractor.CS3AllowInsecure),
		store:     store,
		ai:        ai,
		sizeLimit: cfg.ContentExtractionSizeLimit,
		maxDoc:    cfg.AI.MaxDocumentBytes,
		maxVideo:  cfg.AI.MaxVideoBytes,
		maxText:   cfg.AI.MaxTextBytes,
		tmpDir:    tmp,
		logger:    logger,
	}
	if n.maxDoc == 0 {
		n.maxDoc = defaultMaxDocumentBytes
	}
	if n.maxVideo == 0 {
		n.maxVideo = defaultMaxVideoBytes
	}
	if n.maxText <= 0 {
		n.maxText = defaultMaxTextBytes
	}
	return n, nil
}

func (n Nomido) aiEnabled() bool { return n.ai != nil && n.ai.Enabled() }

func (n Nomido) enqueue(ri *provider.ResourceInfo, id, version string, kind nomidostore.JobKind) {
	if !n.aiEnabled() || n.store == nil {
		return
	}
	err := n.store.Queue().Enqueue(nomidostore.Job{
		ResourceID:  id,
		SpaceRootID: SpaceRootID(ri.Id),
		Version:     version,
		MimeType:    ri.MimeType,
		Name:        ri.Name,
		Size:        ri.Size,
		Kind:        kind,
	})
	if err != nil {
		n.logger.Error().Err(err).Str("resource", id).Str("kind", string(kind)).Msg("could not enqueue ai job")
	}
}

// Extract extracts the content of a resource and queues the AI jobs it needs.
func (n Nomido) Extract(ctx context.Context, ri *provider.ResourceInfo) (Document, error) {
	doc, err := n.Basic.Extract(ctx, ri)
	if err != nil {
		return doc, err
	}
	if ri.Type != provider.ResourceType_RESOURCE_TYPE_FILE || ri.Size == 0 || ri.Id == nil {
		return doc, nil
	}
	fam := Classify(ri.Name, ri.MimeType)
	if fam == FamilyOther {
		return doc, nil
	}
	id := storagespace.FormatResourceID(ri.Id)
	version := ResourceVersion(ri)

	if n.store != nil {
		cached, ok, err := n.store.Texts().Get(id)
		if err != nil {
			n.logger.Error().Err(err).Str("resource", id).Msg("could not read the text cache")
		} else if ok && cached.Version == version {
			doc.Content = cached.Text
			if cached.Text != "" {
				n.enqueue(ri, id, version, nomidostore.JobEmbed)
			}
			return doc, nil
		}
	}

	switch fam {
	case FamilyImage:
		n.enqueue(ri, id, version, nomidostore.JobImage)
	case FamilyVideo:
		if ri.Size <= n.maxVideo {
			n.enqueue(ri, id, version, nomidostore.JobVideo)
		}
	default:
		n.extractLocal(ctx, ri, &doc, fam, id, version)
	}
	return doc, nil
}

func (n Nomido) extractLocal(ctx context.Context, ri *provider.ResourceInfo, doc *Document, fam Family, id, version string) {
	limit := n.maxDoc
	if fam == FamilyText {
		limit = n.sizeLimit
	}
	if limit > 0 && ri.Size > limit {
		return
	}

	text, scanned, err := n.extractText(ctx, ri, fam)
	if err != nil {
		n.logger.Warn().Err(err).Str("resource", id).Msg("local content extraction failed")
		return
	}
	text = TruncateUTF8(text, n.maxText)
	doc.Content = text
	if n.store != nil {
		err := n.store.Texts().Put(id, nomidostore.TextEntry{Version: version, Text: text, Source: "local", SpaceRootID: SpaceRootID(ri.Id)})
		if err != nil {
			n.logger.Error().Err(err).Str("resource", id).Msg("could not store extracted text")
		}
	}
	if scanned {
		// the text layer stays cached, so a failed OCR is not retried on every extraction
		n.enqueue(ri, id, version, nomidostore.JobOCR)
		return
	}
	if text != "" {
		n.enqueue(ri, id, version, nomidostore.JobEmbed)
	}
}

func (n Nomido) extractText(ctx context.Context, ri *provider.ResourceInfo, fam Family) (string, bool, error) {
	rc, err := n.Retrieve(ctx, ri.Id)
	if err != nil {
		return "", false, err
	}
	defer rc.Close()

	if fam == FamilyText {
		limit := int64(n.sizeLimit)
		if limit <= 0 {
			limit = int64(n.maxText)
		}
		t, err := ExtractPlainText(rc, limit)
		return t, false, err
	}

	f, err := os.CreateTemp(n.tmpDir, "extract-*")
	if err != nil {
		return "", false, err
	}
	name := f.Name()
	defer os.Remove(name)
	if _, err := io.Copy(f, io.LimitReader(rc, int64(n.maxDoc)+1)); err != nil {
		f.Close()
		return "", false, err
	}
	if err := f.Close(); err != nil {
		return "", false, err
	}

	switch fam {
	case FamilyPDF:
		text, pages, err := ExtractPDFText(name, n.maxDoc)
		if err != nil {
			return "", false, err
		}
		return text, n.aiEnabled() && isScanned(text, pages), nil
	case FamilyOOXML:
		t, err := ExtractOOXML(name)
		return t, false, err
	case FamilyODF:
		t, err := ExtractODF(name)
		return t, false, err
	}
	return "", false, nil
}

// isScanned reports a PDF whose text layer has fewer than 16 non-space runes per page on average.
func isScanned(text string, pages int) bool {
	if pages <= 0 {
		return true
	}
	runes := 0
	for _, r := range text {
		if !unicode.IsSpace(r) {
			runes++
		}
	}
	return runes/pages < scannedRunesPerPage
}

// TruncateUTF8 cuts s to at most maxBytes bytes at a rune boundary.
func TruncateUTF8(s string, maxBytes int) string {
	if maxBytes < 0 {
		maxBytes = 0
	}
	if len(s) <= maxBytes {
		return s
	}
	for maxBytes > 0 && !utf8.RuneStart(s[maxBytes]) {
		maxBytes--
	}
	return s[:maxBytes]
}
