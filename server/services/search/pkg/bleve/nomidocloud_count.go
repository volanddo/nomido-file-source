package bleve

import "github.com/blevesearch/bleve/v2/search"

// ContentOccurrences returns the total number of matched term locations in the
// Content field across all matched terms, or 0 when locs is nil.
func ContentOccurrences(locs search.FieldTermLocationMap) uint32 {
	if locs == nil {
		return 0
	}
	var total uint32
	for _, termLocs := range locs["Content"] {
		total += uint32(len(termLocs))
	}
	return total
}
