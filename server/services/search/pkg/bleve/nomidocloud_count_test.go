package bleve_test

import (
	"context"
	"strings"
	"testing"

	bleveSearch "github.com/blevesearch/bleve/v2/search"
	sprovider "github.com/cs3org/go-cs3apis/cs3/storage/provider/v1beta1"

	"github.com/opencloud-eu/opencloud/pkg/log"
	searchService "github.com/opencloud-eu/opencloud/protogen/gen/opencloud/services/search/v0"
	"github.com/opencloud-eu/opencloud/services/search/pkg/bleve"
	"github.com/opencloud-eu/opencloud/services/search/pkg/content"
	bleveQuery "github.com/opencloud-eu/opencloud/services/search/pkg/query/bleve"
	"github.com/opencloud-eu/opencloud/services/search/pkg/search"
)

func newTestBackend(t *testing.T) *bleve.Backend {
	t.Helper()
	idx, _, err := bleve.NewIndex(t.TempDir(), log.NopLogger())
	if err != nil {
		t.Fatalf("NewIndex: %v", err)
	}
	t.Cleanup(func() {
		if err := idx.Close(); err != nil {
			t.Errorf("idx.Close: %v", err)
		}
	})
	return bleve.NewBackend(idx, bleveQuery.DefaultCreator, log.NopLogger())
}

func TestAccentFolding(t *testing.T) {
	eng := newTestBackend(t)

	doc := search.Resource{
		ID:     "1$2!10",
		RootID: "1$2!2",
		Path:   "./note.txt",
		Type:   uint64(sprovider.ResourceType_RESOURCE_TYPE_FILE),
		Document: content.Document{
			Name:    "note.txt",
			Content: "Bonjour été",
		},
	}
	if err := eng.Upsert(doc.ID, doc); err != nil {
		t.Fatalf("Upsert: %v", err)
	}

	for _, q := range []string{"Content:ete", "Content:ÉTÉ"} {
		res, err := eng.Search(context.Background(), &searchService.SearchIndexRequest{Query: q})
		if err != nil {
			t.Fatalf("Search(%q): %v", q, err)
		}
		if len(res.GetMatches()) != 1 {
			t.Fatalf("Search(%q): got %d matches, want 1", q, len(res.GetMatches()))
		}
		if got := res.GetMatches()[0].GetEntity().GetId().GetOpaqueId(); got != "10" {
			t.Fatalf("Search(%q): got opaque id %q, want %q", q, got, "10")
		}
	}

	res, err := eng.Search(context.Background(), &searchService.SearchIndexRequest{Query: "Content:hiver"})
	if err != nil {
		t.Fatalf("Search(hiver): %v", err)
	}
	if len(res.GetMatches()) != 0 {
		t.Fatalf("Search(hiver): got %d matches, want 0", len(res.GetMatches()))
	}
}

func TestContentOccurrences(t *testing.T) {
	if got := bleve.ContentOccurrences(nil); got != 0 {
		t.Fatalf("ContentOccurrences(nil) = %d, want 0", got)
	}
	if got := bleve.ContentOccurrences(bleveSearch.FieldTermLocationMap{}); got != 0 {
		t.Fatalf("ContentOccurrences(empty) = %d, want 0", got)
	}

	eng := newTestBackend(t)

	doc := search.Resource{
		ID:     "1$2!20",
		RootID: "1$2!2",
		Path:   "./rapport.txt",
		Type:   uint64(sprovider.ResourceType_RESOURCE_TYPE_FILE),
		Document: content.Document{
			Name:    "rapport.txt",
			Content: "rapport annuel rapport trimestriel budget",
		},
	}
	if err := eng.Upsert(doc.ID, doc); err != nil {
		t.Fatalf("Upsert: %v", err)
	}

	res, err := eng.Search(context.Background(), &searchService.SearchIndexRequest{
		Query: `Content:"rapport" AND Content:"budget"`,
	})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(res.GetMatches()) != 1 {
		t.Fatalf("got %d matches, want 1", len(res.GetMatches()))
	}
	if got := res.GetMatches()[0].GetEntity().GetNomidoMatchCount(); got != 3 {
		t.Fatalf("NomidoMatchCount = %d, want 3", got)
	}
}

func TestHighlightsKept(t *testing.T) {
	eng := newTestBackend(t)

	doc := search.Resource{
		ID:     "1$2!30",
		RootID: "1$2!2",
		Path:   "./resume.txt",
		Type:   uint64(sprovider.ResourceType_RESOURCE_TYPE_FILE),
		Document: content.Document{
			Name:    "resume.txt",
			Content: "Bonjour été, voici le rapport",
		},
	}
	if err := eng.Upsert(doc.ID, doc); err != nil {
		t.Fatalf("Upsert: %v", err)
	}

	res, err := eng.Search(context.Background(), &searchService.SearchIndexRequest{Query: "Content:ete"})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(res.GetMatches()) != 1 {
		t.Fatalf("got %d matches, want 1", len(res.GetMatches()))
	}
	hl := res.GetMatches()[0].GetEntity().GetHighlights()
	if hl == "" || !strings.Contains(hl, "<mark>") {
		t.Fatalf("expected <mark> highlight in %q", hl)
	}
}
