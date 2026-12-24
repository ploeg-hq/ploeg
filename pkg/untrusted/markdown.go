package untrusted

import (
	"regexp"
	"strings"
)

// An entity shows as its character in Markdown and in HTML and starts no
// markup in either.
const (
	mentionBreak  = "@&#8203;"
	quotePrefix   = "> "
	fenceMinimum  = 3
	codeCharacter = "`"
)

var (
	plainText = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "[", "&#91;", "]", "&#93;",
		"*", "&#42;", "`", "&#96;", "~", "&#126;", `\`, "&#92;", "@", mentionBreak)
	proseText = strings.NewReplacer("<", "&lt;", "[", "&#91;", "`", "&#96;", `\`, "&#92;", "@", mentionBreak)

	entity     = regexp.MustCompile(`&(#?\w+;)`)
	tildeFence = regexp.MustCompile(`~{3,}`)
	backticks  = regexp.MustCompile("`+")
	fence      = regexp.MustCompile("^([ \t]*)(?:(?:[-*+]|[0-9]{1,9}[.)])[ \t]+)*(`{3,}|~{3,})[ \t]*([^`]*?)[ \t]*$")
	fenceLabel = regexp.MustCompile(`^[A-Za-z0-9+#-]{1,20}$`)
)

// drawnByForge are the code block labels a forge draws or offers to apply
// instead of showing the code.
var drawnByForge = map[string]bool{"mermaid": true, "geojson": true, "topojson": true, "stl": true, "math": true,
	"plantuml": true, "suggestion": true}

// PlainText writes text an agent wrote so that it shows as the same plain
// characters in Markdown, in HTML and in a tracker's rich text: no mention,
// image, link behind other words, markup or code.
func PlainText(text string) string {
	return plainText.Replace(withLineFeeds(text))
}

// MarkdownLine writes text an agent wrote on one Markdown line. Code spans and
// emphasis stay; mentions, images, HTML and links behind other words show as
// the characters they are made of.
func MarkdownLine(text string) string {
	return prose(strings.Join(strings.Fields(text), " "))
}

// MarkdownCode writes text an agent wrote on one line as a code span.
func MarkdownCode(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	if strings.ContainsAny(text, "`|") {
		return PlainText(text)
	}
	return codeCharacter + text + codeCharacter
}

// MarkdownQuote writes text an agent wrote as a Markdown block quote, so a
// reader can tell it from Ploeg's own words. Code blocks, lists, headings and
// emphasis stay; what MarkdownLine takes out is taken out here too.
func MarkdownQuote(text string) string {
	var out []string
	lines := strings.Split(strings.Trim(withLineFeeds(text), "\n"), "\n")
	for i := 0; i < len(lines); i++ {
		opening := fence.FindStringSubmatch(lines[i])
		if opening == nil {
			out = append(out, prose(lines[i]))
			continue
		}
		code, next := codeBlock(lines, i, opening[1], opening[2])
		out = append(out, fenced(code, opening[3])...)
		i = next
	}
	return quotePrefix + strings.Join(out, "\n"+quotePrefix)
}

func codeBlock(lines []string, opened int, indent, marker string) (code []string, closed int) {
	for i := opened + 1; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if len(line) >= len(marker) && strings.Trim(line, marker[:1]) == "" {
			return code, i
		}
		code = append(code, strings.TrimPrefix(lines[i], indent))
	}
	return code, len(lines)
}

// fenced writes code between fences no line of it can close.
func fenced(code []string, label string) []string {
	longest := fenceMinimum - 1
	for _, run := range backticks.FindAllString(strings.Join(code, "\n"), -1) {
		longest = max(longest, len(run))
	}
	mark := strings.Repeat(codeCharacter, longest+1)
	if !fenceLabel.MatchString(label) || drawnByForge[strings.ToLower(label)] {
		label = ""
	}
	return append(append([]string{mark + label}, code...), mark)
}

// prose keeps a code span only when a forge must read the same span: closed
// on its own line, not started inside a bare URL, and without a character
// that matters if a table cell cuts it in two.
func prose(line string) string {
	var out strings.Builder
	written := 0
	for written < len(line) {
		run := backticks.FindStringIndex(line[written:])
		if run == nil {
			break
		}
		opened, inside := written+run[0], written+run[1]
		out.WriteString(withoutMarkup(line[written:opened]))
		closed := closingRun(line, inside, run[1]-run[0])
		if closed < 0 || insideURL(line[:opened]) || isCuttable(line[inside:closed]) {
			out.WriteString(withoutMarkup(line[opened:inside]))
			written = inside
			continue
		}
		written = closed + run[1] - run[0]
		out.WriteString(line[opened:written])
	}
	out.WriteString(withoutMarkup(line[written:]))
	return out.String()
}

func withoutMarkup(text string) string {
	text = proseText.Replace(entity.ReplaceAllString(text, "&amp;$1"))
	return tildeFence.ReplaceAllStringFunc(text, func(run string) string {
		return strings.Repeat("&#126;", len(run))
	})
}

func closingRun(line string, from, length int) int {
	for _, run := range backticks.FindAllStringIndex(line[from:], -1) {
		if run[1]-run[0] == length {
			return from + run[0]
		}
	}
	return -1
}

func insideURL(before string) bool {
	word := strings.ToLower(before[strings.LastIndexAny(before, " \t")+1:])
	return strings.Contains(word, "://") || strings.Contains(word, "www.")
}

func isCuttable(span string) bool {
	return strings.Contains(span, "|") && strings.ContainsAny(span, "@<[&")
}

func withLineFeeds(text string) string {
	return strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
}
