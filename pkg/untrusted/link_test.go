package untrusted

import "testing"

func TestMarkdownLinkKeepsItsTextAndAddressApart(t *testing.T) {
	for name, tc := range map[string]struct{ text, address, want string }{
		"a task":                    {"VIK-7 Add gift wrap", "https://board.example/tasks/7", "[VIK-7 Add gift wrap](https://board.example/tasks/7)"},
		"a text that is a link":     {"[free](https://evil.example)", "https://board.example/tasks/7", "[&#91;free&#93;(https://evil.example)](https://board.example/tasks/7)"},
		"an address with brackets":  {"Wrap", "https://board.example/a(b)", "[Wrap](https://board.example/a%28b%29)"},
		"a script":                  {"Wrap", "javascript:alert(1)", "Wrap"},
		"an address over two lines": {"Wrap", "https://board.example/a\nb", "Wrap"},
		"no address":                {"Wrap\n@everyone", "", "Wrap @&#8203;everyone"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := MarkdownLink(tc.text, tc.address); got != tc.want {
				t.Errorf("MarkdownLink = %q, want %q", got, tc.want)
			}
		})
	}
}
