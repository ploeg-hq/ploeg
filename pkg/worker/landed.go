package worker

import (
	"fmt"
	"strings"
)

// maxLandingCommits bounds the search on a base that changes the same files
// all day.
const maxLandingCommits = 200

// landedOn reports whether base took in the change head makes, also by
// squashing, and also when base moved on since. A squash leaves the commits
// themselves out of base's history, so what tells is a commit on base that
// merging head into would not change. False when git cannot tell, and for a
// head that changes nothing.
func landedOn(git gitReader, base, head string) bool {
	fork, err := git("merge-base", base, head)
	if err != nil {
		return false
	}
	fork = strings.TrimSpace(fork)
	changed, err := git("diff", "--no-renames", "--name-only", "-z", fork, head)
	if err != nil || changed == "" {
		return false
	}
	landings, err := git(append([]string{"--literal-pathspecs", "rev-list", "--first-parent", fmt.Sprintf("--max-count=%d", maxLandingCommits), fork + ".." + base, "--"},
		pathsIn([]byte(changed))...)...)
	if err != nil {
		return false
	}
	for _, commit := range strings.Fields(landings) {
		if holdsNothingNew(git, commit, head) {
			return true
		}
	}
	return false
}

// holdsNothingNew reports whether merging head into base would change no file.
func holdsNothingNew(git gitReader, base, head string) bool {
	merged, err := git("merge-tree", "--write-tree", base, head)
	if err != nil {
		return false
	}
	tree, err := git("rev-parse", base+"^{tree}")
	return err == nil && strings.TrimSpace(merged) == strings.TrimSpace(tree)
}
