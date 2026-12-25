package harness

import "testing"

func TestWithoutBaseCurrentKeepsWhatAPersonShouldRead(t *testing.T) {
	current := BaseSyncHeading + "\n\n" + BaseCurrentNote("111111111111", "`main` at `222222222222`")
	rebased := BaseSyncHeading + "\n\nThe base branch moved after the agent pushed. Ploeg rebased `111111111111` onto `main`.\n"
	for name, tc := range map[string]struct{ findings, want string }{
		"nothing else":              {current + "\n", ""},
		"after the agent's words":   {"The total is rounded.\n\n" + current, "The total is rounded."},
		"before Ploeg's checks":     {current + "\n\n### Ploeg verification\n\npassed", "### Ploeg verification\n\npassed"},
		"a rebase is news":          {rebased, BaseSyncHeading + "\n\nThe base branch moved after the agent pushed. Ploeg rebased `111111111111` onto `main`."},
		"more words on the line":    {current + " The rest is broken.", current + " The rest is broken."},
		"no base sync in the words": {"The total is rounded.", "The total is rounded."},
	} {
		t.Run(name, func(t *testing.T) {
			if got := WithoutBaseCurrent(tc.findings); got != tc.want {
				t.Errorf("WithoutBaseCurrent(%q) = %q, want %q", tc.findings, got, tc.want)
			}
		})
	}
}
