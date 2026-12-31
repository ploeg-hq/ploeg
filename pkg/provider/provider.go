// Package provider defines Ploeg's SPI. Everything vendor-specific lives
// behind these two interfaces; the core never assumes a vendor.
// Stability of this package is the project's compatibility promise.
// See docs/design.md §4.
package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

// TrackerEventKind is a normalized tracker event.
type TrackerEventKind string

const (
	TrackerAssigned   TrackerEventKind = "assigned"
	TrackerUpdated    TrackerEventKind = "updated"
	TrackerUnassigned TrackerEventKind = "unassigned"
	// TrackerClosed is an item marked done, closed or deleted in the tracker.
	TrackerClosed TrackerEventKind = "closed"
)

// TrackerEvent is the normalized result of parsing a tracker webhook.
type TrackerEvent struct {
	Kind       TrackerEventKind
	ExternalID string
	Team       string // resolved assignee → team name, when applicable
	// Scope is the vendor's own container for this item — a Vikunja project
	// id, a Jira project key, a GitHub repository. It is OPAQUE to the core,
	// which only ever compares it for equality; interpreting it here would be
	// the vendor leak R7 forbids. Empty when the provider has no such concept.
	Scope Scope
	// Item is the payload's snapshot of the tracker item — the fallback when
	// FetchItem cannot supply authoritative state (thin-payload rule: the
	// webhook is a trigger, the provider read is the truth).
	Item *work.WorkItem
	// Actor is the tracker username that caused the event, when the
	// payload names one.
	Actor string
	// At is when the tracker says the change happened; zero when the
	// payload does not say.
	At time.Time
	// SameTask is true when the payload says the change left the item's
	// title, description, priority and comments as they were, so there is
	// nothing to read again.
	SameTask bool
}

// BoardStatus is where a tracker item sits on its board when read
// (ADR-0051). Scope is the container id, as in TrackerEvent.Scope.
// Statuses holds every status or bucket title the item is in; Labels holds
// its label or tag titles. Created is when the tracker says the item was
// created, zero when it did not say. Estimates is true when the tracker
// keeps a time estimate, and EstimateSeconds is then the item's estimate
// or nil when none is set (ADR-0057).
type BoardStatus struct {
	Scope           string
	Statuses        []string
	Labels          []string
	Created         time.Time
	Estimates       bool
	EstimateSeconds *int64
}

// BoardComment is one comment on a tracker item.
type BoardComment struct {
	// ID is set on a comment Ploeg can put an answer under, and is the forge's
	// own id for it.
	ID     string
	Text   string
	Author string
	At     time.Time
}

// BoardReader is implemented by a TrackerProvider that can read an item's
// board status and comments, which Ploeg needs to record gate transitions
// and bounce reasons (ADR-0051). A provider without it records no gates.
type BoardReader interface {
	BoardStatus(ctx context.Context, externalID string) (BoardStatus, error)
	BoardComments(ctx context.Context, externalID string) ([]BoardComment, error)
}

// ReplyReader is implemented by a TrackerProvider that can tell what people
// wrote on an item from what Ploeg wrote, so a comment can answer the
// question a Run asked (ADR-0121). PeopleComments returns the comments people
// made after since, oldest first, and fails rather than return one it cannot
// attribute. Without it a question is answered on the operator API only.
type ReplyReader interface {
	PeopleComments(ctx context.Context, externalID string, since time.Time) ([]BoardComment, error)
}

// Scope is a provider-scoped container id: the vendor's own answer to "which
// body of work does this belong to". Ploeg compares Scopes; it never parses
// them.
type Scope struct {
	Kind string // provider-defined: "project", "board", "repo", "list"
	ID   string // provider-scoped, opaque
	Name string // human label for audit and logs — NEVER a routing key
}

// TaskLinker is implemented by a TrackerProvider that can name the page a
// person opens for one of its items. TaskURL returns "" when it cannot.
type TaskLinker interface {
	TaskURL(externalID string) string
}

// ErrDeliverAgain says a verified webhook carries work Ploeg could not read
// from the tracker just now. ploegd keeps the delivery and acts on it later;
// only when too many wait does it ask the tracker to send it again.
var ErrDeliverAgain = errors.New("webhook not acted on; deliver it again")

// TrackerProvider adapts one task-management system (reference: Vikunja).
type TrackerProvider interface {
	Name() string
	// ParseWebhook verifies the request signature and returns normalized events.
	ParseWebhook(r *http.Request) ([]TrackerEvent, error)
	// FetchItem reads the authoritative item for mirroring into a WorkItem.
	FetchItem(ctx context.Context, externalID string) (work.WorkItem, error)
	// Comment writes an audited comment back to the tracker item.
	Comment(ctx context.Context, externalID, htmlBody string) error
	// SetStatus applies the provider's mapping of Ploeg states (label, column…).
	SetStatus(ctx context.Context, externalID string, state work.State) error
}

// ForgeEventKind is a normalized forge event relevant to follow-up routing.
type ForgeEventKind string

const (
	ForgeReviewSubmitted ForgeEventKind = "review_submitted"
	// ForgeReviewerUpdated reports that a reviewer who asked for changes, or
	// who submitted comments, did something the forge does not name: submitted
	// another review, or for example resolved a thread. OpenRequestsForChanges
	// tells the two apart.
	ForgeReviewerUpdated ForgeEventKind = "reviewer_updated"
	ForgeCheckFailed     ForgeEventKind = "check_failed"
	ForgeMergeStateDirty ForgeEventKind = "merge_state_dirty"
	// ForgePRMerged reports that a pull request was merged.
	ForgePRMerged ForgeEventKind = "pr_merged"
	// ForgePRClosed reports that a pull request was closed without merging.
	ForgePRClosed ForgeEventKind = "pr_closed"
	// ForgePROpened reports that a pull request was opened or reopened.
	ForgePROpened ForgeEventKind = "pr_opened"
	// ForgePRSynchronized reports that new commits reached a pull request's
	// head branch.
	ForgePRSynchronized ForgeEventKind = "pr_synchronized"
	// ForgeGrantChanged reports a change to an App installation's grant;
	// the event carries it in Grant.
	ForgeGrantChanged ForgeEventKind = "grant_changed"
)

// PullRequestState is a forge's answer to "what happened to this pull request".
type PullRequestState string

const (
	PullRequestOpen   PullRequestState = "open"
	PullRequestMerged PullRequestState = "merged"
	PullRequestClosed PullRequestState = "closed"
)

// ForgeReviewState is a submitted review's verdict, normalized from the
// forge's own vocabulary.
type ForgeReviewState string

const (
	ForgeReviewApproved         ForgeReviewState = "approved"
	ForgeReviewChangesRequested ForgeReviewState = "changes_requested"
	ForgeReviewCommented        ForgeReviewState = "commented"
)

// ForgeEvent is the normalized result of parsing a forge webhook.
type ForgeEvent struct {
	Kind   ForgeEventKind
	Repo   string
	PR     int
	Branch string
	Body   string // feedback payload for classification
	// Actor is the forge login that caused the event. Empty when the forge
	// did not say.
	Actor string
	// Review is the verdict of a ForgeReviewSubmitted event. Empty when the
	// provider cannot classify it.
	Review ForgeReviewState
	// ReviewID is the forge's own id for the review or comment of a
	// ForgeReviewSubmitted event. Empty when the forge sends none.
	ReviewID string
	// Submitted is set on a ForgeReviewCommented event when its author
	// submitted a review without a verdict, so what they wrote is complete. A
	// forge that reports every loose comment leaves it out there.
	Submitted bool
	// Edited is set when Body replaces an earlier text of the same comment.
	Edited bool
	// Place is where on the change a comment was written, nil for one on the
	// pull request as a whole.
	Place *CommentPlace
	// PullRequest is what the payload said about the pull request itself:
	// its head for every event, and the merge or close facts for
	// ForgePRMerged and ForgePRClosed (ADR-0045).
	PullRequest PullRequestFacts
	// Grant is the installation change of a ForgeGrantChanged event.
	Grant *GrantEvent
}

// PullRequestFacts is what a forge reports about one pull request. A zero
// field is a fact the forge did not report.
type PullRequestFacts struct {
	State   PullRequestState
	HeadSHA string
	// BaseSHA is the commit the forge compares the pull request against,
	// where it reports one (ADR-0119).
	BaseSHA        string
	MergeCommitSHA string
	MergedAt       *time.Time
	MergedBy       string
	ClosedAt       *time.Time
	// Additions, Deletions and ChangedFiles are the diff size (ADR-0046).
	// Nil is a figure the forge did not report; a reported zero is zero.
	Additions    *int
	Deletions    *int
	ChangedFiles *int
	// OpenedAt is when the forge says the pull request was created, Author
	// the login that opened it and Draft whether it is a draft (or WIP) now
	// (ADR-0058). Nil and empty are facts the forge did not report.
	OpenedAt *time.Time
	Author   string
	Draft    *bool
}

// CommitState is the combined result of the checks on one commit.
type CommitState string

const (
	CommitSuccess CommitState = "success"
	CommitFailure CommitState = "failure"
	CommitPending CommitState = "pending"
	CommitError   CommitState = "error"
)

// CommitCheck is one named check on a commit, in the CommitState vocabulary.
// Description and TargetURL are what the forge says about the check and where
// its run is. Cancelled is the provider's reading that the check did not fail
// on its own but was stopped (ADR-0119). AllowedToFail is the repository's
// own statement that the check may be red without failing its CI. NeverStarted
// is set when the forge failed CI before it ran anything. LostByRunner is set
// when the forge says that its own side ended the check, such as a runner that
// fell over, and not the check's own commands. UpdatedAt is when the forge
// last changed the check, zero when it did not say.
type CommitCheck struct {
	Context       string
	State         CommitState
	Description   string
	TargetURL     string
	Cancelled     bool
	AllowedToFail bool
	NeverStarted  bool
	LostByRunner  bool
	UpdatedAt     time.Time
}

// Failed reports whether the check ended in failure or error and is not
// allowed to.
func (c CommitCheck) Failed() bool {
	return !c.AllowedToFail && (c.State == CommitFailure || c.State == CommitError)
}

// CommitStatus is the combined state of every check a forge reports on one
// commit, with each check. A commit with no checks has no CommitStatus.
type CommitStatus struct {
	SHA    string
	State  CommitState
	Checks []CommitCheck
}

// CommitStatusReader is implemented by a ForgeProvider that can read the
// combined commit status at a pull request's head (ADR-0046). A forge without
// it leaves CI unknown.
type CommitStatusReader interface {
	// CommitStatus reads the combined status of sha in repo. ok is false
	// when the forge reports no check on the commit.
	CommitStatus(ctx context.Context, repo, sha string) (status CommitStatus, ok bool, err error)
}

// CIJobLogReader is implemented by a ForgeProvider that can read the log of
// the CI job behind a check (ADR-0190 section 4). Ploeg reads it when it
// briefs the writer of a fix round and keeps no copy.
type CIJobLogReader interface {
	// CIJobLog returns the end of the job's log, cut at a line and at most
	// maxBytes long. It is empty when no job of the forge is behind check.
	CIJobLog(ctx context.Context, repo string, check CommitCheck, maxBytes int) (string, error)
}

// ReadCommitStatus reads the combined status at sha when fp can. ok is false
// when fp cannot read statuses, sha is empty or the commit has no check.
func ReadCommitStatus(ctx context.Context, fp ForgeProvider, repo, sha string) (CommitStatus, bool, error) {
	reader, can := fp.(CommitStatusReader)
	if !can || sha == "" || repo == "" {
		return CommitStatus{}, false, nil
	}
	return reader.CommitStatus(ctx, repo, sha)
}

// VisibilityReader is implemented by a ForgeProvider that can say whether
// only people with access can read a repository.
type VisibilityReader interface {
	// RepositoryIsPrivate reports whether the forge asks for an account with
	// access before it shows repo, "owner/name".
	RepositoryIsPrivate(ctx context.Context, repo string) (bool, error)
}

// RepositoryIsPrivate asks fp whether repo is private. A forge that cannot
// tell answers false: what is written there may be read by anyone.
func RepositoryIsPrivate(ctx context.Context, fp ForgeProvider, repo string) (bool, error) {
	reader, can := fp.(VisibilityReader)
	if !can || repo == "" {
		return false, nil
	}
	return reader.RepositoryIsPrivate(ctx, repo)
}

// CIReRunner is implemented by a ForgeProvider that can ask the forge to run
// a commit's failed or cancelled CI again (ADR-0119).
type CIReRunner interface {
	// ReRunCI asks the forge to run the CI of sha in repo again.
	ReRunCI(ctx context.Context, repo, sha string) error
}

// ErrNoReRun is returned by ReRunCI when the forge cannot re-run CI.
var ErrNoReRun = errors.New("forge cannot re-run CI")

// ReRunCI asks fp to run the CI of sha again, or returns ErrNoReRun when it
// cannot.
func ReRunCI(ctx context.Context, fp ForgeProvider, repo, sha string) error {
	runner, can := fp.(CIReRunner)
	if !can {
		return ErrNoReRun
	}
	if repo == "" || sha == "" {
		return errors.New("a CI re-run needs a repository and a commit")
	}
	return runner.ReRunCI(ctx, repo, sha)
}

// CIStarter is implemented by a ForgeProvider that can start the CI of a pull
// request that never started.
type CIStarter interface {
	// StartCI starts the CI of pull request pr in repo with Ploeg's own
	// account. It returns an error when no job came of it.
	StartCI(ctx context.Context, repo string, pr int) error
}

// WriteAccessReader is implemented by a ForgeProvider that can read whether
// a login may write to a repository: push to it, or more. A request for
// changes from such a login may send work back (F-36).
type WriteAccessReader interface {
	// HasWriteAccess reports whether login has write access or more to repo.
	// A login the forge does not know has none, and neither has one the
	// forge made for a program's token.
	HasWriteAccess(ctx context.Context, repo, login string) (bool, error)
}

// ErrNoWriteAccessRead is returned by HasWriteAccess when the forge cannot
// read repository permissions.
var ErrNoWriteAccessRead = errors.New("forge cannot read repository permissions")

// HasWriteAccess asks fp whether login has write access or more to repo, or
// returns ErrNoWriteAccessRead when it cannot tell.
func HasWriteAccess(ctx context.Context, fp ForgeProvider, repo, login string) (bool, error) {
	if repo == "" || strings.TrimSpace(login) == "" {
		return false, errors.New("a permission read needs a repository and a login")
	}
	reader, can := fp.(WriteAccessReader)
	if !can {
		return false, ErrNoWriteAccessRead
	}
	return reader.HasWriteAccess(ctx, repo, strings.TrimSpace(login))
}

// RequestForChanges is one time a reviewer asked for changes. ID is the
// forge's own and differs for every request.
type RequestForChanges struct {
	ID       string
	Reviewer string
	At       time.Time
	// WithoutVerdict is set for a review its author submitted with comments
	// and no verdict. It asks for changes only when it says something.
	WithoutVerdict bool
}

// ChangesRequestReader is implemented by a ForgeProvider whose webhooks do not
// name every request for changes, so Ploeg reads them back.
type ChangesRequestReader interface {
	// OpenRequestsForChanges is each reviewer's newest request for changes on
	// a pull request, and their newest review without a verdict, since
	// somebody else last pushed to it, oldest first.
	OpenRequestsForChanges(ctx context.Context, repo string, pr int) ([]RequestForChanges, error)
}

// CommentPlace is the part of a change a person commented on. FirstLine and
// LastLine are the same for a comment on one line, and zero for one on a whole
// file.
type CommentPlace struct {
	Path      string
	FirstLine int
	LastLine  int
	// Removed is set when the change takes the line away. The lines then count
	// in the file as the base branch has it.
	Removed bool
}

func (p CommentPlace) String() string {
	lines := ""
	switch {
	case p.LastLine <= 0:
	case p.FirstLine > 0 && p.FirstLine < p.LastLine:
		lines = fmt.Sprintf(", lines %d to %d", p.FirstLine, p.LastLine)
	default:
		lines = fmt.Sprintf(", line %d", p.LastLine)
	}
	if lines != "" && p.Removed {
		lines += " of the version before the change"
	}
	return p.Path + lines
}

// ReviewComment is one thing a person wrote on a pull request. ID is the one
// the webhook of that comment carries.
type ReviewComment struct {
	ID    string
	Body  string
	Place *CommentPlace
	// Reply is set on an answer to an earlier comment, on a forge that makes a
	// review of its own out of each one.
	Reply bool
}

// ReviewCommentReader is implemented by a ForgeProvider whose webhook of a
// review does not carry every comment that says what must change.
type ReviewCommentReader interface {
	// ReviewCommentsBy is what one person wrote on a pull request since
	// somebody else last pushed to it and nobody resolved, oldest first. A
	// forge that carries the summary of a review in its webhook leaves that out.
	ReviewCommentsBy(ctx context.Context, repo string, pr int, login string) ([]ReviewComment, error)
}

// TakenBackCommentReader is implemented by a ForgeProvider that sends nothing
// when a person deletes their comment or resolves its thread, so Ploeg asks
// before an agent reads the comment as an instruction.
type TakenBackCommentReader interface {
	// CommentsTakenBack is which of the comments ids on a pull request were
	// deleted or stand in a resolved thread. One it cannot tell is left out.
	CommentsTakenBack(ctx context.Context, repo string, pr int, ids []string) ([]string, error)
}

// SameChangeReader is implemented by a ForgeProvider that can tell a rebase
// from new work: a person who presses the forge's rebase button becomes the
// one who pushed, and the change stays what it was.
type SameChangeReader interface {
	// SameChange reports whether head, on whatever base it stands, changes
	// exactly what one of the earlier heads of the pull request changed.
	SameChange(ctx context.Context, repo string, pr int, head string, earlier []string) (bool, error)
}

// AncestryReader is implemented by a ForgeProvider that can tell, through
// its compare API, whether one commit is in the history of another
// (ADR-0047). A forge without it never marks a pull request as deployed.
type AncestryReader interface {
	// IsAncestor reports whether ancestor is reachable from descendant in
	// repo. A commit is its own ancestor.
	IsAncestor(ctx context.Context, repo, ancestor, descendant string) (bool, error)
}

// ErrNoAncestry is returned by IsAncestor when the forge cannot compare
// commits.
var ErrNoAncestry = errors.New("forge cannot compare commits")

// IsAncestor asks fp whether ancestor is reachable from descendant in repo.
// Equal commits answer true without a forge read; a forge that cannot
// compare returns ErrNoAncestry.
func IsAncestor(ctx context.Context, fp ForgeProvider, repo, ancestor, descendant string) (bool, error) {
	if ancestor == "" || descendant == "" || repo == "" {
		return false, errors.New("ancestry needs a repository and two commits")
	}
	if strings.EqualFold(ancestor, descendant) {
		return true, nil
	}
	reader, can := fp.(AncestryReader)
	if !can {
		return false, ErrNoAncestry
	}
	return reader.IsAncestor(ctx, repo, ancestor, descendant)
}

// CompareListsCommits reads a forge compare response and reports whether it
// lists any commit. It stops at the first answer, a total_commits count or
// the first entry of the commits array, so a long comparison is never read
// whole. A response with neither is an error.
func CompareListsCommits(body io.Reader) (bool, error) {
	dec := json.NewDecoder(body)
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return false, errors.New("compare response is not a JSON object")
	}
	sawCommits := false
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return false, fmt.Errorf("compare response: %w", err)
		}
		switch key, _ := tok.(string); key {
		case "total_commits":
			var total int
			if err := dec.Decode(&total); err != nil {
				return false, fmt.Errorf("compare response total_commits: %w", err)
			}
			return total > 0, nil
		case "commits":
			open, err := dec.Token()
			if err != nil {
				return false, fmt.Errorf("compare response commits: %w", err)
			}
			if open == nil {
				sawCommits = true
				continue
			}
			if open != json.Delim('[') {
				return false, errors.New("compare response commits is not an array")
			}
			if dec.More() {
				return true, nil
			}
			if _, err := dec.Token(); err != nil {
				return false, fmt.Errorf("compare response commits: %w", err)
			}
			sawCommits = true
		default:
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return false, fmt.Errorf("compare response: %w", err)
			}
		}
	}
	if !sawCommits {
		return false, errors.New("compare response has neither total_commits nor commits")
	}
	return false, nil
}

// CombineCommitStates folds the states of several checks into one: any
// failure fails, then any error errors, then anything pending is pending,
// and only all-success succeeds. ok is false when states is empty.
func CombineCommitStates(states []CommitState) (CommitState, bool) {
	if len(states) == 0 {
		return "", false
	}
	seen := map[CommitState]bool{}
	for _, s := range states {
		seen[s] = true
	}
	for _, s := range []CommitState{CommitFailure, CommitError, CommitPending} {
		if seen[s] {
			return s, true
		}
	}
	return CommitSuccess, true
}

// ParseForgeTime reads a forge timestamp in RFC 3339 or GitLab's older
// "2006-01-02 15:04:05 UTC" form. It returns nil for an empty or unreadable
// value, so a timestamp the forge did not give stays unknown.
func ParseForgeTime(s string) *time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05 MST", "2006-01-02 15:04:05 -0700"} {
		if t, err := time.Parse(layout, s); err == nil {
			utc := t.UTC()
			return &utc
		}
	}
	return nil
}

// ForgeTimeOrZero is ParseForgeTime with the zero time for no time.
func ForgeTimeOrZero(s string) time.Time {
	if t := ParseForgeTime(s); t != nil {
		return *t
	}
	return time.Time{}
}

// Comment is one conversation comment on a pull request, as the forge reports
// it. ID is the forge's own comment identifier, used to edit it in place.
type Comment struct {
	ID   int64
	Body string
}

// ForgeProvider adapts one git forge (reference: Forgejo).
type ForgeProvider interface {
	Name() string
	ParseWebhook(r *http.Request) ([]ForgeEvent, error)
	Comment(ctx context.Context, repo string, pr int, body string) error
	// Comments lists a pull request's conversation comments, oldest-first.
	// Implementations return the WHOLE thread, following pagination to
	// exhaustion: a caller that looks for a marker on any page must not miss
	// one the forge put on a later page.
	Comments(ctx context.Context, repo string, pr int) ([]Comment, error)
	// EditComment replaces the body of one existing comment.
	EditComment(ctx context.Context, repo string, pr int, id int64, body string) error
	// PullRequestState reads whether a pull request is open, merged, or closed
	// without merging. repo is the forge's project path; pr is the number a
	// human sees in the forge's UI.
	PullRequestState(ctx context.Context, repo string, pr int) (PullRequestState, error)
	// PullRequestFacts reads the same pull request with its head and, once
	// it left the open state, its merge or close facts (ADR-0045).
	PullRequestFacts(ctx context.Context, repo string, pr int) (PullRequestFacts, error)
}
