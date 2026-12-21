package hybrid_test

import (
	"math"
	"strings"
	"testing"

	"github.com/opencloud-eu/opencloud/pkg/kql"
	"github.com/opencloud-eu/opencloud/services/search/pkg/hybrid"
)

func TestExtractFreeText(t *testing.T) {
	t.Run("web query prefers content over name and tag", func(t *testing.T) {
		q := `(name:"*été rapport*" OR content:"été rapport" OR tag:"*été rapport*") AND mediatype:document`
		ft, ok := hybrid.ExtractFreeText(q)
		if !ok {
			t.Fatalf("expected ExtractFreeText to succeed")
		}
		if ft.Key != "content" {
			t.Fatalf("Key = %q, want %q", ft.Key, "content")
		}
		if ft.Text != "été rapport" {
			t.Fatalf("Text = %q, want %q", ft.Text, "été rapport")
		}
		if ft.Source != `content:"été rapport"` {
			t.Fatalf("Source = %q, want %q", ft.Source, `content:"été rapport"`)
		}
		if ft.Phrase {
			t.Fatalf("Phrase = true, want false")
		}
		if len(ft.Words) != 2 || ft.Words[0] != "été" || ft.Words[1] != "rapport" {
			t.Fatalf("Words = %#v, want [été rapport]", ft.Words)
		}
	})

	t.Run("ios name wildcard", func(t *testing.T) {
		q := `name:"*budget 2025*" AND mtime:today`
		ft, ok := hybrid.ExtractFreeText(q)
		if !ok {
			t.Fatalf("expected ExtractFreeText to succeed")
		}
		if ft.Key != "name" || ft.Text != "budget 2025" || ft.Source != `name:"*budget 2025*"` {
			t.Fatalf("got %+v", ft)
		}
		if len(ft.Words) != 2 || ft.Words[0] != "budget" || ft.Words[1] != "2025" {
			t.Fatalf("Words = %#v", ft.Words)
		}
	})

	t.Run("bare term", func(t *testing.T) {
		ft, ok := hybrid.ExtractFreeText(`rapport`)
		if !ok {
			t.Fatalf("expected ExtractFreeText to succeed")
		}
		if ft.Key != "" || ft.Text != "rapport" || ft.Source != "rapport" {
			t.Fatalf("got %+v", ft)
		}
		if len(ft.Words) != 1 || ft.Words[0] != "rapport" {
			t.Fatalf("Words = %#v", ft.Words)
		}
	})

	t.Run("nested group and case-insensitive Content key", func(t *testing.T) {
		q := `((mediatype:pdf AND (Content:"été")))`
		ft, ok := hybrid.ExtractFreeText(q)
		if !ok {
			t.Fatalf("expected ExtractFreeText to succeed")
		}
		if ft.Key != "content" || ft.Text != "été" || ft.Source != `Content:"été"` {
			t.Fatalf("got %+v", ft)
		}
	})

	t.Run("boundary 1000 runes succeeds", func(t *testing.T) {
		val := strings.Repeat("é", 1000)
		ft, ok := hybrid.ExtractFreeText(`content:"` + val + `"`)
		if !ok || ft.Text != val {
			t.Fatalf("expected 1000 runes to succeed, ok=%v", ok)
		}
	})

	t.Run("none", func(t *testing.T) {
		cases := []string{
			`mediatype:document AND mtime:today`,
			`name:"*a*b*"`,
			`name:"*a?b*"`,
			`name:"**"`,
			`content:""`,
			`content:"   "`,
			`content:"` + strings.Repeat("a", 1001) + `"`,
			`tag:(foo)`,
			`(unclosed`,
			``,
		}
		for _, q := range cases {
			if ft, ok := hybrid.ExtractFreeText(q); ok {
				t.Fatalf("ExtractFreeText(%q) = %+v, want false", q, ft)
			}
		}
	})
}

func TestRewrite(t *testing.T) {
	t.Run("content key with and without ids", func(t *testing.T) {
		q := `author:"Élodie" AND (name:"*été rapport*" OR content:"été rapport" OR tag:"*été rapport*")`
		ft, ok := hybrid.ExtractFreeText(q)
		if !ok {
			t.Fatalf("ExtractFreeText failed")
		}

		noIDs, ok := ft.Rewrite(q, nil)
		if !ok {
			t.Fatalf("Rewrite(nil) failed")
		}
		wantNoIDs := `author:"Élodie" AND (name:"*été rapport*" OR (content:"été" AND content:"rapport") OR tag:"*été rapport*")`
		if noIDs != wantNoIDs {
			t.Fatalf("Rewrite(nil) = %q, want %q", noIDs, wantNoIDs)
		}
		if _, err := (kql.Builder{}).Build(noIDs); err != nil {
			t.Fatalf("rewritten query invalid KQL: %v", err)
		}

		withIDs, ok := ft.Rewrite(q, []string{"1$2!10", "1$2!11"})
		if !ok {
			t.Fatalf("Rewrite(ids) failed")
		}
		wantWithIDs := `author:"Élodie" AND (name:"*été rapport*" OR (content:"été" AND content:"rapport" OR id:("1$2!10" OR "1$2!11")) OR tag:"*été rapport*")`
		if withIDs != wantWithIDs {
			t.Fatalf("Rewrite(ids) = %q, want %q", withIDs, wantWithIDs)
		}
		if _, err := (kql.Builder{}).Build(withIDs); err != nil {
			t.Fatalf("rewritten query invalid KQL: %v", err)
		}
	})

	t.Run("name wildcard preserves source", func(t *testing.T) {
		q := `name:"*budget*" AND mediatype:pdf`
		ft, ok := hybrid.ExtractFreeText(q)
		if !ok {
			t.Fatalf("ExtractFreeText failed")
		}
		got, ok := ft.Rewrite(q, []string{"1$2!99"})
		if !ok {
			t.Fatalf("Rewrite failed")
		}
		want := `(name:"*budget*" OR content:"budget" OR id:("1$2!99")) AND mediatype:pdf`
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
		if _, err := (kql.Builder{}).Build(got); err != nil {
			t.Fatalf("invalid KQL: %v", err)
		}
	})

	t.Run("bare term preserves source", func(t *testing.T) {
		q := `rapport`
		ft, ok := hybrid.ExtractFreeText(q)
		if !ok {
			t.Fatalf("ExtractFreeText failed")
		}
		got, ok := ft.Rewrite(q, []string{"1$2!5"})
		if !ok {
			t.Fatalf("Rewrite failed")
		}
		want := `(rapport OR content:"rapport" OR id:("1$2!5"))`
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
		if _, err := (kql.Builder{}).Build(got); err != nil {
			t.Fatalf("invalid KQL: %v", err)
		}
	})

	t.Run("mismatch returns false", func(t *testing.T) {
		q := `content:"rapport"`
		ft, ok := hybrid.ExtractFreeText(q)
		if !ok {
			t.Fatalf("ExtractFreeText failed")
		}
		if _, ok := ft.Rewrite(`mediatype:pdf AND content:"rapport"`, nil); ok {
			t.Fatalf("expected false when offset shifted")
		}
		if _, ok := ft.Rewrite(`short`, nil); ok {
			t.Fatalf("expected false when query shorter than StartRune+len(Source)")
		}
		bad := ft
		bad.StartRune = -1
		if _, ok := bad.Rewrite(q, nil); ok {
			t.Fatalf("expected false for negative StartRune")
		}
	})
}

func TestRewriteEscaping(t *testing.T) {
	if got := hybrid.EscapeKQL(`a"b"c`); got != `a""b""c` {
		t.Fatalf("EscapeKQL = %q, want %q", got, `a""b""c`)
	}

	q := `content:"a""b"`
	ft, ok := hybrid.ExtractFreeText(q)
	if !ok {
		t.Fatalf("ExtractFreeText failed")
	}
	if ft.Text != `a"b` {
		t.Fatalf("Text = %q, want %q", ft.Text, `a"b`)
	}
	if got := ft.KeywordClause(); got != `content:"a""b"` {
		t.Fatalf("KeywordClause = %q, want %q", got, `content:"a""b"`)
	}

	rewritten, ok := ft.Rewrite(q, []string{`1$2!3"4`})
	if !ok {
		t.Fatalf("Rewrite failed")
	}
	want := `(content:"a""b" OR id:("1$2!3""4"))`
	if rewritten != want {
		t.Fatalf("Rewrite = %q, want %q", rewritten, want)
	}
	if _, err := (kql.Builder{}).Build(rewritten); err != nil {
		t.Fatalf("escaped rewritten query failed KQL parse: %v", err)
	}
}

func TestPhrase(t *testing.T) {
	q := `(name:"*""rapport annuel""*" OR content:"""rapport annuel""")`
	ft, ok := hybrid.ExtractFreeText(q)
	if !ok {
		t.Fatalf("ExtractFreeText failed")
	}
	if !ft.Phrase {
		t.Fatalf("Phrase = false, want true")
	}
	if len(ft.Words) != 2 || ft.Words[0] != "rapport" || ft.Words[1] != "annuel" {
		t.Fatalf("Words = %#v, want [rapport annuel]", ft.Words)
	}
	if got := ft.KeywordClause(); got != `content:"rapport annuel"` {
		t.Fatalf("KeywordClause = %q, want %q", got, `content:"rapport annuel"`)
	}
	rewritten, ok := ft.Rewrite(q, []string{"1$2!10"})
	if !ok {
		t.Fatalf("Rewrite failed")
	}
	if _, err := (kql.Builder{}).Build(rewritten); err != nil {
		t.Fatalf("rewritten phrase query invalid KQL: %v", err)
	}

	// Empty inner phrase is rejected.
	if _, ok := hybrid.ExtractFreeText(`content:""""""`); ok {
		t.Fatalf("expected empty quoted phrase to return false")
	}
	if _, ok := hybrid.ExtractFreeText(`content:"""   """`); ok {
		t.Fatalf("expected whitespace-only quoted phrase to return false")
	}
}

func TestFuse(t *testing.T) {
	if hybrid.RRFK != 60 {
		t.Fatalf("RRFK = %d, want 60", hybrid.RRFK)
	}

	got := hybrid.Fuse(
		[]string{"a", "b", "a", "c"},
		[]string{"b", "d"},
		nil,
		[]string{"c", ""},
	)

	want := map[string]float64{
		"a": 1.0 / 61.0,
		"b": 1.0/62.0 + 1.0/61.0,
		"c": 1.0/63.0 + 1.0/61.0,
		"d": 1.0 / 62.0,
	}
	if len(got) != len(want) {
		t.Fatalf("len(got) = %d, want %d", len(got), len(want))
	}
	for id, w := range want {
		if math.Abs(got[id]-w) > 1e-12 {
			t.Fatalf("score[%q] = %v, want %v", id, got[id], w)
		}
	}

	// Ties across symmetric lists produce identical scores.
	ties := hybrid.Fuse([]string{"x", "y"}, []string{"y", "x"})
	if math.Abs(ties["x"]-ties["y"]) > 1e-12 {
		t.Fatalf("expected tie: x=%v y=%v", ties["x"], ties["y"])
	}
}
