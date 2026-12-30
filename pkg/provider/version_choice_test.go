package provider

import "testing"

func TestTitleWithoutMark(t *testing.T) {
	marks := []string{"Draft:", "[Draft]", "(Draft)", "WIP:"}
	for title, want := range map[string]string{
		"Draft: Add a filter":        "Add a filter",
		"draft:Add a filter":         "Add a filter",
		"[Draft] WIP: Add a filter":  "Add a filter",
		" (DRAFT)  Add a filter ":    "Add a filter",
		"Add a filter":               "Add a filter",
		"Drafting table: add a seat": "Drafting table: add a seat",
		"Add Draft: to the title":    "Add Draft: to the title",
		"Draft:":                     "Draft:",
		"Één filter erbij":           "Één filter erbij",
	} {
		if got := TitleWithoutMark(title, marks); got != want {
			t.Errorf("TitleWithoutMark(%q) = %q, want %q", title, got, want)
		}
	}
}
