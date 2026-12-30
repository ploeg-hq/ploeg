package work

// The bounds on what a writing Run learns about the pull requests open beside
// its own: how many it is told of, how many it is tried with, and how many
// paths of one are named.
const (
	MaxOpenPullRequests = 50
	MaxFitTrials        = 20
	MaxFitPaths         = 20
)

// BoardOpenPullRequest is the kind of a change that shows a writing Run an open
// pull request that changes a file it changed too.
const BoardOpenPullRequest = "open_pull_request"

// OpenPullRequest is an open pull request of a writing Run's repository that is
// not the Run's own and not another version of its task (ADR-0215). Title is
// its author's text. WorkItem names the Work Item it delivers, as an agent is
// shown one; it is empty for a pull request Ploeg did not deliver.
type OpenPullRequest struct {
	Number   int    `json:"number"`
	URL      string `json:"url,omitempty"`
	Title    string `json:"title"`
	Branch   string `json:"branch"`
	Base     string `json:"base"`
	Draft    bool   `json:"draft,omitempty"`
	WorkItem string `json:"workItem,omitempty"`
}

// OpenPullRequestsResponse is the body of GET
// /api/v1/runs/{token}/open-pull-requests: the newest MaxOpenPullRequests,
// newest first. Omitted counts the older ones left out.
type OpenPullRequestsResponse struct {
	PullRequests []OpenPullRequest `json:"pullRequests"`
	Omitted      int               `json:"omitted,omitempty"`
}

// Fit is how a pull request stands to the other open pull requests into its
// base branch, as merging them on trial showed. Beside lists those that change
// a file it changes too, lowest number first. Untried counts the open pull
// requests nothing is known of: over the limit, not readable, in conflict with
// the base branch themselves, or moved since the trial.
type Fit struct {
	Beside  []PullRequestBeside `json:"beside"`
	Untried int                 `json:"untried"`
}

// PullRequestBeside is one open pull request that changes a file another one
// changes too. Conflicts are the files that need a choice when both are merged;
// none means that they fit in either order. GoesFirst says that this one is to
// be merged first, and is set only when they conflict.
type PullRequestBeside struct {
	Number    int      `json:"number"`
	URL       string   `json:"url,omitempty"`
	Head      string   `json:"head"`
	Draft     bool     `json:"draft,omitempty"`
	Shared    []string `json:"shared"`
	Conflicts []string `json:"conflicts,omitempty"`
	GoesFirst bool     `json:"goesFirst,omitempty"`
}

// Conflicting are the pull requests beside this one that it conflicts with.
func (f Fit) Conflicting() []PullRequestBeside {
	var out []PullRequestBeside
	for _, b := range f.Beside {
		if len(b.Conflicts) > 0 {
			out = append(out, b)
		}
	}
	return out
}
