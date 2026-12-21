// Package indexer runs the Nomidocloud background indexing worker.
package indexer

import "unicode"

// Passage is a window of words of a text. Start and End are byte offsets.
type Passage struct {
	Start, End int
	Text       string
}

// SplitPassages splits text into overlapping windows of `words` words. At most
// max passages are returned when max > 0.
func SplitPassages(text string, words, overlap, max int) []Passage {
	if words <= 0 {
		return nil
	}
	if overlap < 0 || overlap >= words {
		overlap = 0
	}
	type span struct{ s, e int }
	var spans []span
	start := -1
	for i, r := range text {
		if unicode.IsSpace(r) {
			if start >= 0 {
				spans = append(spans, span{start, i})
				start = -1
			}
		} else if start < 0 {
			start = i
		}
	}
	if start >= 0 {
		spans = append(spans, span{start, len(text)})
	}

	var out []Passage
	step := words - overlap
	for i := 0; i < len(spans); i += step {
		j := i + words
		if j > len(spans) {
			j = len(spans)
		}
		s, e := spans[i].s, spans[j-1].e
		out = append(out, Passage{Start: s, End: e, Text: text[s:e]})
		if max > 0 && len(out) >= max {
			break
		}
		if j == len(spans) {
			break
		}
	}
	return out
}
