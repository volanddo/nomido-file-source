package hybrid

import (
	"context"
	"html"
	"math"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	storageProvider "github.com/cs3org/go-cs3apis/cs3/storage/provider/v1beta1"
	"github.com/opencloud-eu/reva/v3/pkg/storagespace"
	"golang.org/x/text/unicode/norm"

	"github.com/opencloud-eu/opencloud/pkg/log"
	searchmsg "github.com/opencloud-eu/opencloud/protogen/gen/opencloud/messages/search/v0"
	searchsvc "github.com/opencloud-eu/opencloud/protogen/gen/opencloud/services/search/v0"
	"github.com/opencloud-eu/opencloud/services/search/pkg/aiclient"
	"github.com/opencloud-eu/opencloud/services/search/pkg/config"
	"github.com/opencloud-eu/opencloud/services/search/pkg/nomidostore"
	"github.com/opencloud-eu/opencloud/services/search/pkg/vecindex"
)

const (
	clipModel        = "openclip-xlmr-b32"
	defaultKText     = 50
	defaultKClip     = 20
	defaultPageSize  = 200
	defaultIxTimeout = 1500 * time.Millisecond
	maxSnippetRunes  = 300
)

// IndexSearcher executes a single-space index search.
type IndexSearcher interface {
	Search(ctx context.Context, req *searchsvc.SearchIndexRequest) (*searchsvc.SearchIndexResponse, error)
}

// Encoder embeds queries for text and CLIP semantic search.
type Encoder interface {
	Enabled() bool
	Health(ctx context.Context) (aiclient.Health, error)
	TextEmbed(ctx context.Context, kind string, texts []string, p aiclient.Priority) (aiclient.TextEmbedding, error)
	EmbedText(ctx context.Context, text string, p aiclient.Priority) ([]float32, error)
}

// Prepared holds the extracted free text and query embeddings for a search request.
type Prepared struct {
	Free      FreeText
	HasFree   bool
	TextModel string
	TextVec   []float32
	ClipVec   []float32
}

type preparedKey struct{}

// WithPrepared attaches prepared query state to ctx.
func WithPrepared(ctx context.Context, p Prepared) context.Context {
	return context.WithValue(ctx, preparedKey{}, p)
}

// PreparedFrom retrieves prepared query state from ctx.
func PreparedFrom(ctx context.Context) (Prepared, bool) {
	p, ok := ctx.Value(preparedKey{}).(Prepared)
	return p, ok
}

// Searcher coordinates query embedding, vector lookup, KQL rewriting and RRF fusion.
type Searcher struct {
	ai      Encoder
	vec     *vecindex.Index
	texts   *nomidostore.Texts
	timeout time.Duration
	kText   int
	kClip   int
	logger  log.Logger
}

// NewSearcher constructs a hybrid Searcher.
func NewSearcher(ai Encoder, vec *vecindex.Index, texts *nomidostore.Texts, cfg config.AI, logger log.Logger) *Searcher {
	timeout := cfg.InteractiveTimeout
	if timeout <= 0 {
		timeout = defaultIxTimeout
	}
	return &Searcher{
		ai:      ai,
		vec:     vec,
		texts:   texts,
		timeout: timeout,
		kText:   defaultKText,
		kClip:   defaultKClip,
		logger:  logger,
	}
}

// Prepare extracts the free-text term and concurrently fetches its text and CLIP embeddings.
// Any AI failure only drops the affected vector and is logged at debug level without the query text.
func (h *Searcher) Prepare(ctx context.Context, query string) Prepared {
	ft, ok := ExtractFreeText(query)
	if !ok {
		return Prepared{}
	}
	p := Prepared{Free: ft, HasFree: true}
	if h.ai == nil || !h.ai.Enabled() {
		return p
	}

	embedQuery := ft.plainText()
	tctx, cancel := context.WithTimeout(ctx, h.timeout)
	defer cancel()

	var (
		wg     sync.WaitGroup
		health aiclient.Health
		hErr   error
		te     aiclient.TextEmbedding
		teErr  error
		ce     []float32
		ceErr  error
	)

	wg.Add(3)
	go func() {
		defer wg.Done()
		health, hErr = h.ai.Health(tctx)
	}()
	go func() {
		defer wg.Done()
		te, teErr = h.ai.TextEmbed(tctx, "query", []string{embedQuery}, aiclient.PriorityInteractive)
	}()
	go func() {
		defer wg.Done()
		ce, ceErr = h.ai.EmbedText(tctx, embedQuery, aiclient.PriorityInteractive)
	}()
	wg.Wait()

	if hErr != nil {
		h.logger.Debug().Err(hErr).Msg("ai health check failed during query prepare")
	}
	if teErr != nil {
		h.logger.Debug().Err(teErr).Msg("ai text embedding failed during query prepare")
	} else if len(te.Embeddings) > 0 && len(te.Embeddings[0]) > 0 {
		model := te.Model
		if model == "" && hErr == nil {
			model = health.TextModel
		}
		if model != "" {
			p.TextModel = model
			p.TextVec = te.Embeddings[0]
		}
	}

	if ceErr != nil {
		h.logger.Debug().Err(ceErr).Msg("ai clip embedding failed during query prepare")
	} else if len(ce) > 0 {
		p.ClipVec = ce
	}

	return p
}

// Search runs hybrid search within one space: vector lookup, KQL rewrite, single engine query,
// RRF fusion, meaning snippet synthesis, and score-sorted truncation.
func (h *Searcher) Search(ctx context.Context, eng IndexSearcher, req *searchsvc.SearchIndexRequest, spaceRootID string, p Prepared) (*searchsvc.SearchIndexResponse, error) {
	if !p.HasFree {
		return eng.Search(ctx, req)
	}

	textHits, clipHits := h.lookupVectors(spaceRootID, p)
	ids, vecIDSet, textHitByID := collectVectorIDs(textHits, clipHits)

	queryStr, rewritten := p.Free.Rewrite(req.Query, ids)
	if !rewritten {
		queryStr = req.Query
		ids = nil
		textHits = nil
		clipHits = nil
		vecIDSet = nil
		textHitByID = nil
	}

	base := req.PageSize
	if base == 0 {
		base = defaultPageSize
	}
	pageSize := base
	if base > 0 {
		if sum := int64(base) + int64(len(ids)); sum > math.MaxInt32 {
			pageSize = math.MaxInt32
		} else {
			pageSize = int32(sum)
		}
	}

	engReq := &searchsvc.SearchIndexRequest{
		PageSize:  pageSize,
		PageToken: req.PageToken,
		Query:     queryStr,
		Ref:       req.Ref,
	}
	res, err := eng.Search(ctx, engReq)
	if err != nil {
		return nil, err
	}
	if res == nil {
		return &searchsvc.SearchIndexResponse{}, nil
	}

	kwIDs, kwCount, kwSet, returnedSet := h.classifyKeywordHits(res.Matches, p.Free, vecIDSet)
	textMeaningIDs := filterReturnedHits(textHits, returnedSet)
	clipMeaningIDs := filterReturnedHits(clipHits, returnedSet)

	meaningSet := make(map[string]struct{}, len(textMeaningIDs)+len(clipMeaningIDs))
	for _, id := range textMeaningIDs {
		meaningSet[id] = struct{}{}
	}
	for _, id := range clipMeaningIDs {
		meaningSet[id] = struct{}{}
	}

	fused := Fuse(kwIDs, textMeaningIDs, clipMeaningIDs)
	foldedWords := foldedWordSet(p.Free.Words)

	for _, m := range res.Matches {
		if m.GetEntity() == nil {
			continue
		}
		id := matchID(m)
		m.Score = float32(fused[id])
		m.Entity.NomidoMatchCount = kwCount[id]

		_, inKw := kwSet[id]
		_, inMeaning := meaningSet[id]
		switch {
		case inKw && inMeaning:
			m.Entity.NomidoMatchKind = "both"
		case inMeaning:
			m.Entity.NomidoMatchKind = "meaning"
		default:
			m.Entity.NomidoMatchKind = "keyword"
		}

		if m.Entity.NomidoMatchKind == "meaning" && m.Entity.GetHighlights() == "" {
			if hit, ok := textHitByID[id]; ok && hit.Start >= 0 && hit.End > hit.Start {
				m.Entity.Highlights = h.meaningSnippet(id, hit.Start, hit.End, foldedWords)
			}
		}
	}

	sort.SliceStable(res.Matches, func(i, j int) bool {
		return res.Matches[i].GetScore() > res.Matches[j].GetScore()
	})
	if base > 0 && int32(len(res.Matches)) > base {
		res.Matches = res.Matches[:base]
	}

	return res, nil
}

func (h *Searcher) lookupVectors(spaceRootID string, p Prepared) ([]vecindex.Hit, []vecindex.Hit) {
	if h.vec == nil || spaceRootID == "" {
		return nil, nil
	}
	spaces := map[string]bool{spaceRootID: true}

	var textHits, clipHits []vecindex.Hit
	if p.TextModel != "" && len(p.TextVec) > 0 {
		hits, err := h.vec.Search(p.TextModel, p.TextVec, spaces, h.kText)
		if err != nil {
			h.logger.Debug().Err(err).Msg("vector text search failed")
		} else {
			textHits = hits
		}
	}
	if len(p.ClipVec) > 0 {
		hits, err := h.vec.Search(clipModel, p.ClipVec, spaces, h.kClip)
		if err != nil {
			h.logger.Debug().Err(err).Msg("vector clip search failed")
		} else {
			clipHits = hits
		}
	}
	return textHits, clipHits
}

func collectVectorIDs(textHits, clipHits []vecindex.Hit) ([]string, map[string]struct{}, map[string]vecindex.Hit) {
	total := len(textHits) + len(clipHits)
	if total == 0 {
		return nil, nil, nil
	}
	vecIDSet := make(map[string]struct{}, total)
	textHitByID := make(map[string]vecindex.Hit, len(textHits))
	ids := make([]string, 0, total)
	for _, hit := range textHits {
		if _, ok := textHitByID[hit.ResourceID]; !ok {
			textHitByID[hit.ResourceID] = hit
		}
		if _, ok := vecIDSet[hit.ResourceID]; !ok {
			vecIDSet[hit.ResourceID] = struct{}{}
			ids = append(ids, hit.ResourceID)
		}
	}
	for _, hit := range clipHits {
		if _, ok := vecIDSet[hit.ResourceID]; !ok {
			vecIDSet[hit.ResourceID] = struct{}{}
			ids = append(ids, hit.ResourceID)
		}
	}
	return ids, vecIDSet, textHitByID
}

type kwEntry struct {
	id    string
	count uint32
	score float32
}

func (h *Searcher) classifyKeywordHits(matches []*searchmsg.Match, free FreeText, vecIDSet map[string]struct{}) ([]string, map[string]uint32, map[string]struct{}, map[string]struct{}) {
	foldedQuery := foldText(free.plainText())
	phraseDiv := uint32(1)
	if free.Phrase && len(free.Words) > 0 {
		phraseDiv = uint32(len(free.Words))
	}

	entries := make([]kwEntry, 0, len(matches))
	kwCount := make(map[string]uint32, len(matches))
	kwSet := make(map[string]struct{}, len(matches))
	returnedSet := make(map[string]struct{}, len(matches))

	for _, m := range matches {
		id := matchID(m)
		if id == "" {
			continue
		}
		returnedSet[id] = struct{}{}

		rawCount := m.GetEntity().GetNomidoMatchCount()
		count := rawCount / phraseDiv

		_, isVec := vecIDSet[id]
		nameMatch := foldedQuery != "" && strings.Contains(foldText(m.GetEntity().GetName()), foldedQuery)
		if count > 0 || nameMatch || !isVec {
			kwSet[id] = struct{}{}
			kwCount[id] = count
			entries = append(entries, kwEntry{id: id, count: count, score: m.GetScore()})
		}
	}

	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].count != entries[j].count {
			return entries[i].count > entries[j].count
		}
		return entries[i].score > entries[j].score
	})

	kwIDs := make([]string, len(entries))
	for i, e := range entries {
		kwIDs[i] = e.id
	}
	return kwIDs, kwCount, kwSet, returnedSet
}

func filterReturnedHits(hits []vecindex.Hit, returnedSet map[string]struct{}) []string {
	if len(hits) == 0 || len(returnedSet) == 0 {
		return nil
	}
	out := make([]string, 0, len(hits))
	for _, hit := range hits {
		if _, ok := returnedSet[hit.ResourceID]; ok {
			out = append(out, hit.ResourceID)
		}
	}
	return out
}

func (h *Searcher) meaningSnippet(id string, start, end int, foldedWords map[string]struct{}) string {
	if h.texts == nil {
		return ""
	}
	entry, ok, err := h.texts.Get(id)
	if err != nil || !ok {
		return ""
	}
	if start < 0 || end > len(entry.Text) || start >= end {
		return ""
	}
	passage := cutRunesWordBoundary(entry.Text[start:end], maxSnippetRunes)
	return highlightPassage(passage, foldedWords)
}

func (f FreeText) plainText() string {
	if f.Phrase && len(f.Text) >= 2 && strings.HasPrefix(f.Text, `"`) && strings.HasSuffix(f.Text, `"`) {
		return f.Text[1 : len(f.Text)-1]
	}
	return f.Text
}

func matchID(m *searchmsg.Match) string {
	id := m.GetEntity().GetId()
	if id == nil {
		return ""
	}
	return storagespace.FormatResourceID(&storageProvider.ResourceId{
		StorageId: id.GetStorageId(),
		SpaceId:   id.GetSpaceId(),
		OpaqueId:  id.GetOpaqueId(),
	})
}

func foldText(s string) string {
	t := norm.NFD.String(s)
	var b strings.Builder
	b.Grow(len(t))
	for _, r := range t {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

func foldedWordSet(words []string) map[string]struct{} {
	set := make(map[string]struct{}, len(words))
	for _, w := range words {
		if f := foldText(w); f != "" {
			set[f] = struct{}{}
		}
	}
	return set
}

func cutRunesWordBoundary(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	cut := maxRunes
	if !unicode.IsSpace(r[cut]) {
		for i := cut - 1; i > 0; i-- {
			if unicode.IsSpace(r[i]) {
				cut = i
				break
			}
		}
	}
	return strings.TrimRightFunc(string(r[:cut]), unicode.IsSpace)
}

func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

func highlightPassage(passage string, foldedWords map[string]struct{}) string {
	if passage == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(passage))

	wordStart := -1
	nonWordStart := 0
	for i, r := range passage {
		if isWordRune(r) {
			if wordStart < 0 {
				if i > nonWordStart {
					b.WriteString(html.EscapeString(passage[nonWordStart:i]))
				}
				wordStart = i
			}
		} else if wordStart >= 0 {
			writeWordToken(&b, passage[wordStart:i], foldedWords)
			wordStart = -1
			nonWordStart = i
		}
	}
	if wordStart >= 0 {
		writeWordToken(&b, passage[wordStart:], foldedWords)
	} else if nonWordStart < len(passage) {
		b.WriteString(html.EscapeString(passage[nonWordStart:]))
	}
	return b.String()
}

func writeWordToken(b *strings.Builder, word string, foldedWords map[string]struct{}) {
	escaped := html.EscapeString(word)
	if _, ok := foldedWords[foldText(word)]; ok {
		b.WriteString("<mark>")
		b.WriteString(escaped)
		b.WriteString("</mark>")
		return
	}
	b.WriteString(escaped)
}
