package untrusted

import (
	"strings"
	"testing"
)

func TestMarkdownQuoteTakesOutWhatActsOrPretends(t *testing.T) {
	for name, c := range map[string]struct{ in, want string }{
		"a mention":              {"ask @octocat", "> ask @&#8203;octocat"},
		"a mention by entity":    {"ask &#64;octocat", "> ask &amp;#64;octocat"},
		"an image":               {"![x](https://e.example/p.png)", "> !&#91;x](https://e.example/p.png)"},
		"a link behind words":    {"[Approve](https://e.example)", "> &#91;Approve](https://e.example)"},
		"HTML":                   {"<img src=x onerror=y>", "> &lt;img src=x onerror=y>"},
		"an HTML comment":        {"<!-- ploeg:usage -->", "> &lt;!-- ploeg:usage -->"},
		"a lone carriage return": {"fine\r@octocat", "> fine\n> @&#8203;octocat"},
		"an escaped backtick":    {"\\`a` b `@octocat`", "> &#92;`a` b `@octocat`"},
		"an unclosed code span":  {"`@octocat", "> &#96;@&#8203;octocat"},
		"a span in a bare URL":   {"https://e.example/`x ` y `@octocat` z", "> https://e.example/&#96;x ` y `@&#8203;octocat&#96; z"},
		"a span a table cuts":    {"| `x|@octocat` |", "> | &#96;x|@&#8203;octocat&#96; |"},
		"a fence that hides":     {"~~~ a`b\nx", "> &#126;&#126;&#126; a&#96;b\n> x"},
	} {
		if got := MarkdownQuote(c.in); got != c.want {
			t.Errorf("%s: %q became\n%s\nwant\n%s", name, c.in, got, c.want)
		}
	}
}

func TestMarkdownQuoteKeepsAReadableReview(t *testing.T) {
	in := strings.Join([]string{
		"## Verdict", "", "- **blocking**: `a || b` drops the error, see https://example.com/a?b=1&c=2", "",
		"```go", "if v, ok := m[`k`]; ok && v < 3 { // @todo", "}", "```", "", "1. ~~~", "   x", "   ~~~",
	}, "\r\n")
	want := strings.Join([]string{
		"> ## Verdict", "> ", "> - **blocking**: `a || b` drops the error, see https://example.com/a?b=1&c=2", "> ",
		"> ```go", "> if v, ok := m[`k`]; ok && v < 3 { // @todo", "> }", "> ```", "> ", "> ```", ">    x", "> ```",
	}, "\n")
	if got := MarkdownQuote(in); got != want {
		t.Errorf("became\n%s\nwant\n%s", got, want)
	}
}

func TestMarkdownQuoteFencesCodeSoItCannotGetOut(t *testing.T) {
	got := MarkdownQuote("~~~mermaid\n```\n````\n@octocat\n~~~\n@octocat")
	want := "> `````\n> ```\n> ````\n> @octocat\n> `````\n> @&#8203;octocat"
	if got != want {
		t.Errorf("became\n%s\nwant\n%s", got, want)
	}
	if got, want := MarkdownQuote("```\n@octocat"), "> ```\n> @octocat\n> ```"; got != want {
		t.Errorf("an unclosed block became\n%s\nwant\n%s", got, want)
	}
}

func TestMarkdownLineStaysOnItsLine(t *testing.T) {
	if got, want := MarkdownLine("one\n\n# two\r`x` @octocat"), "one # two `x` @&#8203;octocat"; got != want {
		t.Errorf("became %q, want %q", got, want)
	}
}

func TestMarkdownCodeCannotEndItsSpan(t *testing.T) {
	if got, want := MarkdownCode("pkg/a.go:4"), "`pkg/a.go:4`"; got != want {
		t.Errorf("became %q, want %q", got, want)
	}
	if got, want := MarkdownCode("a` @octocat `b"), "a&#96; @&#8203;octocat &#96;b"; got != want {
		t.Errorf("became %q, want %q", got, want)
	}
}

func TestPlainTextIsPlainInMarkdownAndHTML(t *testing.T) {
	got := PlainText("<a href=x>**ok**</a> [y](z) `@octocat` a && b ~~~")
	want := "&lt;a href=x&gt;&#42;&#42;ok&#42;&#42;&lt;/a&gt; &#91;y&#93;(z) &#96;@&#8203;octocat&#96; a &amp;&amp; b &#126;&#126;&#126;"
	if got != want {
		t.Errorf("became\n%s\nwant\n%s", got, want)
	}
}
