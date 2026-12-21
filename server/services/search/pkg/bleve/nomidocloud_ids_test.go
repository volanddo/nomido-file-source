package bleve_test

import (
	"testing"

	sprovider "github.com/cs3org/go-cs3apis/cs3/storage/provider/v1beta1"

	"github.com/opencloud-eu/opencloud/services/search/pkg/content"
	"github.com/opencloud-eu/opencloud/services/search/pkg/search"
)

func TestKnownIDs(t *testing.T) {
	eng := newTestBackend(t)

	mk := func(id, name string) search.Resource {
		return search.Resource{
			ID:     id,
			RootID: "1$2!2",
			Path:   "./" + name,
			Type:   uint64(sprovider.ResourceType_RESOURCE_TYPE_FILE),
			Document: content.Document{
				Name:    name,
				Content: "rapport budget",
			},
		}
	}
	if err := eng.Upsert("1$2!10", mk("1$2!10", "a.txt")); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	if err := eng.Upsert("1$2!11", mk("1$2!11", "b.txt")); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	// a trashed document still counts as known
	if err := eng.Delete("1$2!11"); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	known, err := eng.NomidoKnownIDs([]string{"1$2!10", "1$2!11", "1$2!99"})
	if err != nil {
		t.Fatalf("NomidoKnownIDs: %v", err)
	}
	if !known["1$2!10"] {
		t.Error("live document 1$2!10 must be known")
	}
	if !known["1$2!11"] {
		t.Error("trashed document 1$2!11 must count as known")
	}
	if known["1$2!99"] {
		t.Error("absent document 1$2!99 must not be known")
	}

	if known, err := eng.NomidoKnownIDs(nil); err != nil || len(known) != 0 {
		t.Errorf("empty input: known=%v err=%v, want empty map, nil", known, err)
	}
}
