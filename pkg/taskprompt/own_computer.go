package taskprompt

import (
	"fmt"

	"github.com/ploeg-hq/ploeg/pkg/harness"
)

// OwnComputerReport is the name of the file in the checkout's git directory
// that a Run on a person's own computer writes its report to.
const OwnComputerReport = "ploeg-outcome.json"

// OwnComputerContract replaces the delivery contract's push, pull request and
// outcome-file steps for a Run a person carries out on their own computer
// (ADR-0230): Ploeg has no credential and no process there.
func OwnComputerContract(spec harness.TaskSpec, base string, branchExists bool) string {
	noun := changeRequestNoun(spec.Repo)
	stand := fmt.Sprintf("Make it from the newest %[1]s when it does not exist yet:\n  git fetch origin %[1]s && git switch -c %[2]s --no-track origin/%[1]s", base, spec.Branch)
	if branchExists {
		stand = fmt.Sprintf("It holds earlier work, on the forge as well:\n  git fetch origin %[1]s, then stand on it and take over what is there.", spec.Branch)
	}
	return fmt.Sprintf(`

## Where you run

You run on the computer of the person who does this work, in a checkout of
theirs and with the tools and sign-ins they have there, not in Ploeg's worker.
They can follow you and tell you things, and what they tell you goes before
what stands here. There is no AGENT_BUILDER_TOKEN and no PLOEG_OUTCOME_FILE,
so these rules replace the steps above that push, open or update a %[1]s,
or write that file:

- Work on the branch %[2]s and on no other. %[3]s
- Commit your work there; every commit still ends with the trailers above.
  Then push it with: git push -u origin %[2]s
- Do not open, update or merge a %[1]s. Ploeg opens it from your branch
  into %[4]s, under its own account, so that this person can review it.
- As the LAST thing you do, write the JSON you would have written to
  PLOEG_OUTCOME_FILE to the file this command names. It is outside the working
  tree, so it is never committed:
      git rev-parse --git-path %[5]s
- When you committed work, add two fields to that JSON: "title", the title of
  the %[1]s in the form this repository uses, and "description", the whole
  description the rules above ask for, as markdown. Ploeg uses them only when
  it opens the %[1]s.
`, noun, spec.Branch, stand, base, OwnComputerReport)
}
