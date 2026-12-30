package taskprompt

import (
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/harness"
)

func TestTheContractForAPersonsOwnComputerPushesOneBranchAndOpensNothing(t *testing.T) {
	spec := harness.TaskSpec{Branch: "agent/vik-42", Repo: harness.RepoRef{Forge: "gitlab"}}
	first := OwnComputerContract(spec, "main", false)
	for _, want := range []string{"git switch -c agent/vik-42 --no-track origin/main", "git push -u origin agent/vik-42",
		"Do not open, update or merge a merge request", "git rev-parse --git-path " + OwnComputerReport, `"title"`, `"description"`} {
		if !strings.Contains(first, want) {
			t.Errorf("the contract does not say %q:\n%s", want, first)
		}
	}
	later := OwnComputerContract(spec, "main", true)
	if strings.Contains(later, "switch -c") || !strings.Contains(later, "git fetch origin agent/vik-42") {
		t.Errorf("a branch with earlier work must be taken over, not made again:\n%s", later)
	}
}
