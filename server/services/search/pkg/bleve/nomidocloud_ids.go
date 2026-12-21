package bleve

import (
	"github.com/blevesearch/bleve/v2"
	"github.com/blevesearch/bleve/v2/search/query"
)

// NomidoKnownIDs reports which of the given resource ids still have a
// document in the index. There is no Deleted filter on purpose: a trashed
// document still counts as known, so the cache sweep never removes the entry
// of a file that is only in the trash bin.
func (b *Backend) NomidoKnownIDs(ids []string) (map[string]bool, error) {
	known := make(map[string]bool, len(ids))
	if len(ids) == 0 {
		return known, nil
	}
	disjuncts := make([]query.Query, 0, len(ids))
	for _, id := range ids {
		disjuncts = append(disjuncts, &query.TermQuery{FieldVal: "ID", Term: id})
	}
	req := bleve.NewSearchRequest(bleve.NewDisjunctionQuery(disjuncts...))
	req.Size = len(ids)
	req.Fields = []string{"ID"}
	res, err := b.index.Search(req)
	if err != nil {
		return nil, err
	}
	for _, hit := range res.Hits {
		known[hit.ID] = true
	}
	return known, nil
}
