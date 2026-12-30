package taskprompt

import (
	"fmt"
	"net/url"

	"github.com/ploeg-hq/ploeg/pkg/githubapi"
	"github.com/ploeg-hq/ploeg/pkg/harness"
)

// forgeAPI is what an agent needs to know of a forge to open and update a pull
// request there with the Run's own token. Each text stands in a list item of
// the prompt.
type forgeAPI struct {
	// changeRequests is where a pull request is opened. One that exists is at
	// the same address, followed by its number.
	changeRequests                             string
	header                                     string
	fieldsToOpen, fieldsToUpdate, updateMethod string
	// draft is how a pull request is opened as a draft.
	draft string
	// comments says where people's comments on pull request number are.
	comments func(number string) string
	// limit is what the Run's credential cannot do there.
	limit string
}

func forgeAPIOf(repo harness.RepoRef) forgeAPI {
	switch repo.Dialect() {
	case harness.ForgeGitLab:
		at := fmt.Sprintf("%s/api/v4/projects/%s/merge_requests", repo.ForgeURL, url.QueryEscape(repo.ProjectPath()))
		return forgeAPI{
			changeRequests: at,
			header:         `"PRIVATE-TOKEN: $AGENT_BUILDER_TOKEN"`,
			fieldsToOpen:   "source_branch, target_branch, title and description",
			fieldsToUpdate: "title and description",
			updateMethod:   "PUT",
			draft:          `start its title with "Draft: "`,
			comments: func(number string) string {
				return fmt.Sprintf(`  GET %s/%s/notes
  A note with "resolved": true is settled.
`, at, number)
			},
		}
	case harness.ForgeGitHub:
		at := fmt.Sprintf("%s/repos/%s/pulls", githubapi.APIURL(repo.ForgeURL), repo.ProjectPath())
		return forgeAPI{
			changeRequests: at,
			header:         `"Authorization: Bearer $AGENT_BUILDER_TOKEN"`,
			fieldsToOpen:   "head, base, title and body",
			fieldsToUpdate: "title and body",
			updateMethod:   "PATCH",
			draft:          `send "draft": true`,
			comments: func(number string) string {
				return fmt.Sprintf(`  GET %[1]s/%[2]s/comments for single lines and
  GET %[1]s/%[2]s/reviews for summaries.
`, at, number)
			},
			limit: `  Leave .github/workflows unchanged: the Run's credential cannot push it.
`,
		}
	}
	at := fmt.Sprintf("%s/api/v1/repos/%s/pulls", repo.ForgeURL, repo.ProjectPath())
	return forgeAPI{
		changeRequests: at,
		header:         `"Authorization: token $AGENT_BUILDER_TOKEN"`,
		fieldsToOpen:   "head, base, title and body",
		fieldsToUpdate: "title and body",
		updateMethod:   "PATCH",
		draft:          `start its title with "WIP: "`,
		comments: func(number string) string {
			return fmt.Sprintf(`  GET %[1]s/%[2]s/reviews, then
  GET %[1]s/%[2]s/reviews/<id>/comments for single lines.
  A comment whose "resolver" names someone is settled.
`, at, number)
		},
	}
}

// changeRequestTemplate is where a repository keeps the description it wants.
// A forge fills it in on its own screen only, never for the API an agent uses.
func changeRequestTemplate(repo harness.RepoRef) string {
	switch repo.Dialect() {
	case harness.ForgeGitLab:
		return ".gitlab/merge_request_templates/Default.md"
	case harness.ForgeGitHub:
		return ".github/pull_request_template.md"
	}
	return ".forgejo/pull_request_template.md"
}
