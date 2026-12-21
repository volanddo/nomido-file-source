// Package hybrid implements hybrid keyword + vector search and RRF fusion.
package hybrid

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/opencloud-eu/opencloud/pkg/ast"
	"github.com/opencloud-eu/opencloud/pkg/kql"
)

const maxFreeTextRunes = 1000

// FreeText describes the free-text term extracted from a KQL query for hybrid search.
type FreeText struct {
	Text      string
	Key       string
	Source    string
	StartRune int
	Phrase    bool
	Words     []string
}

// EscapeKQL escapes a value for a quoted KQL string literal (" -> "").
func EscapeKQL(v string) string {
	return strings.ReplaceAll(v, `"`, `""`)
}

// ExtractFreeText parses query as KQL and extracts its free-text term, preferring
// the first content restriction, then the first name:*T* restriction, then the first bare term.
func ExtractFreeText(query string) (FreeText, bool) {
	a, err := (kql.Builder{}).Build(query)
	if err != nil || a == nil {
		return FreeText{}, false
	}

	var contentNode, nameNode, bareNode *ast.StringNode
	walkStringNodes(a.Nodes, func(sn *ast.StringNode) {
		switch {
		case strings.EqualFold(sn.Key, "content"):
			if contentNode == nil {
				contentNode = sn
			}
		case strings.EqualFold(sn.Key, "name"):
			if nameNode == nil && isWildcardWrap(sn.Value) {
				nameNode = sn
			}
		case sn.Key == "":
			if bareNode == nil {
				bareNode = sn
			}
		}
	})

	var (
		chosen *ast.StringNode
		key    string
		text   string
	)
	switch {
	case contentNode != nil:
		chosen, key, text = contentNode, "content", contentNode.Value
	case nameNode != nil:
		chosen, key, text = nameNode, "name", nameNode.Value[1:len(nameNode.Value)-1]
	case bareNode != nil:
		chosen, key, text = bareNode, "", bareNode.Value
	default:
		return FreeText{}, false
	}

	if chosen.Loc == nil || chosen.Loc.Source == nil || *chosen.Loc.Source == "" {
		return FreeText{}, false
	}
	if rc := utf8.RuneCountInString(text); rc == 0 || rc > maxFreeTextRunes {
		return FreeText{}, false
	}

	var phrase bool
	var words []string
	if len(text) >= 2 && strings.HasPrefix(text, `"`) && strings.HasSuffix(text, `"`) {
		phrase = true
		inner := text[1 : len(text)-1]
		words = strings.FieldsFunc(inner, unicode.IsSpace)
	} else {
		words = strings.FieldsFunc(text, unicode.IsSpace)
	}
	if len(words) == 0 {
		return FreeText{}, false
	}

	return FreeText{
		Text:      text,
		Key:       key,
		Source:    *chosen.Loc.Source,
		StartRune: chosen.Loc.Start.Column - 1,
		Phrase:    phrase,
		Words:     words,
	}, true
}

func walkStringNodes(nodes []ast.Node, fn func(*ast.StringNode)) {
	for _, n := range nodes {
		switch v := n.(type) {
		case *ast.StringNode:
			fn(v)
		case ast.StringNode:
			fn(&v)
		case *ast.GroupNode:
			if v.Key == "" {
				walkStringNodes(v.Nodes, fn)
			}
		case ast.GroupNode:
			if v.Key == "" {
				walkStringNodes(v.Nodes, fn)
			}
		}
	}
}

func isWildcardWrap(v string) bool {
	if len(v) < 2 || !strings.HasPrefix(v, "*") || !strings.HasSuffix(v, "*") {
		return false
	}
	return !strings.ContainsAny(v[1:len(v)-1], "*?")
}

// KeywordClause returns the full-content KQL clause for the extracted free text.
func (f FreeText) KeywordClause() string {
	if f.Phrase {
		inner := f.Text
		if len(inner) >= 2 && strings.HasPrefix(inner, `"`) && strings.HasSuffix(inner, `"`) {
			inner = inner[1 : len(inner)-1]
		}
		return `content:"` + EscapeKQL(inner) + `"`
	}
	if len(f.Words) == 0 {
		return ""
	}
	parts := make([]string, len(f.Words))
	for i, w := range f.Words {
		parts[i] = `content:"` + EscapeKQL(w) + `"`
	}
	return strings.Join(parts, " AND ")
}

// Rewrite replaces the extracted free-text term in query with the hybrid keyword + id clause.
func (f FreeText) Rewrite(query string, ids []string) (string, bool) {
	if f.Source == "" {
		return "", false
	}
	rq := []rune(query)
	rs := []rune(f.Source)
	if f.StartRune < 0 || f.StartRune+len(rs) > len(rq) {
		return "", false
	}
	if string(rq[f.StartRune:f.StartRune+len(rs)]) != f.Source {
		return "", false
	}

	clause := f.KeywordClause()
	if clause == "" {
		return "", false
	}

	var idsPart string
	if len(ids) > 0 {
		quoted := make([]string, 0, len(ids))
		for _, id := range ids {
			if id == "" {
				continue
			}
			quoted = append(quoted, `"`+EscapeKQL(id)+`"`)
		}
		if len(quoted) > 0 {
			idsPart = ` OR id:(` + strings.Join(quoted, " OR ") + `)`
		}
	}

	var replacement string
	if strings.EqualFold(f.Key, "content") {
		replacement = "(" + clause + idsPart + ")"
	} else {
		replacement = "(" + f.Source + " OR " + clause + idsPart + ")"
	}

	return string(rq[:f.StartRune]) + replacement + string(rq[f.StartRune+len(rs):]), true
}
