package work

import (
	"regexp"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// OwnBranchPrefix starts the branch of work a person does themselves, as
// agent/ starts the branch of work Ploeg does.
const OwnBranchPrefix = "own/"

const (
	maxOwnBranchReference = 60
	maxOwnBranchTitle     = 40
)

var (
	trackerReference = regexp.MustCompile(`^[A-Za-z0-9]+(?:-[A-Za-z0-9]+)+$`)
	accent           = regexp.MustCompile(`\p{Mn}`)
	notInABranch     = regexp.MustCompile(`[^a-z0-9]+`)
)

// OwnBranch is the branch a person starts for a Work Item they do themselves
// (ADR-0225). It names the tracker's reference when that has the form
// trackers link on, such as VIK-624, and the Work Item otherwise.
func OwnBranch(item WorkItem) string {
	named := "work-item-" + item.ID
	if ref := Reference(item); !HeldByNoTracker(item.Provider) && len(ref) <= maxOwnBranchReference && trackerReference.MatchString(ref) {
		named = strings.ToLower(ref)
	}
	if title := branchWords(item.Title); title != "" {
		named += "-" + title
	}
	return OwnBranchPrefix + named
}

func branchWords(title string) string {
	plain := accent.ReplaceAllString(norm.NFKD.String(title), "")
	words := notInABranch.ReplaceAllString(strings.ToLower(plain), "-")
	return strings.Trim(words[:min(len(words), maxOwnBranchTitle)], "-")
}

var branchName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/#+-]{0,199}$`)

// ValidBranch reports whether name is a branch name that git and every forge
// accept and that needs no quoting in a shell.
func ValidBranch(name string) bool {
	if !branchName.MatchString(name) || strings.HasSuffix(name, "/") || strings.HasSuffix(name, ".") || strings.HasSuffix(name, ".lock") {
		return false
	}
	for _, refused := range []string{"..", "//", "/.", ".lock/"} {
		if strings.Contains(name, refused) {
			return false
		}
	}
	return true
}
