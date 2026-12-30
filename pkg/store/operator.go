package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/team"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

var ErrOperatorNotFound = errors.New("operator resource not found")

type OperatorFilter struct {
	Teams      []string
	Team       string
	States     []string
	NeedsHuman bool
	After      int64
	Before     int64
	Desc       bool
	Limit      int
	WorkItemID int64
	Provider   string
	ExternalID string
	// Actor keeps events whose attribution names this person as actor or
	// acting user (ADR-0108). Events only.
	Actor string
}

type OperatorTeam struct {
	ID string `json:"id"`
	// TeamID, Key, Aliases, Name, NameSource, Source and State are the
	// Team's identity (ADR-0198); ploegd fills them from its Team
	// directory, and they are absent while it has none.
	TeamID     string           `json:"teamId,omitempty"`
	Key        string           `json:"key,omitempty"`
	Aliases    []string         `json:"aliases,omitempty"`
	Name       string           `json:"name,omitempty"`
	NameSource *team.NameSource `json:"nameSource,omitempty"`
	Source     string           `json:"source,omitempty"`
	State      string           `json:"state,omitempty"`
	// Paused is deprecated and always nil: Ploeg pauses a tracker binding,
	// not a Team (ADR-0204). It stays until the deprecation window closes.
	Paused     *bool          `json:"paused"`
	QueueDepth int64          `json:"queueDepth"`
	Roles      []OperatorRole `json:"roles"`
	Assignees  []string       `json:"assignees"`
	// PinnedScopes are the tracker containers whose items always run as this team, whoever is assigned.
	PinnedScopes []string `json:"pinnedScopes"`
	// SpendCap is the team's spend cap and its spend in the current period
	// (ADR-0162); nil when the team has none.
	SpendCap *OperatorSpendCap `json:"spendCap"`
	// PrepareRepository is the team's bound on prepare_repository Work
	// Items (ADR-0194); ploegd fills it from its configuration.
	PrepareRepository *OperatorPrepareRepository `json:"prepareRepository,omitempty"`
	// MaxVersions is how many versions a task of the team can have, the first
	// included (ADR-0215); ploegd fills it.
	MaxVersions int `json:"maxVersions,omitempty"`
	// RoleChoices says that an admission and a tracker binding may name a
	// Harness and a model per Role (ADR-0216); ploegd fills it.
	RoleChoices bool `json:"roleChoices,omitempty"`
	// HandOver says that such a choice may name who goes on when a Run ends
	// stuck (ADR-0222); ploegd fills it.
	HandOver bool `json:"handOver,omitempty"`
	// RolesByLabel says that a tracker binding may choose per Role for the
	// items with one label (ADR-0223); ploegd fills it.
	RolesByLabel bool `json:"rolesByLabel,omitempty"`
	// Trials says that such a choice may name an agent to try next to it
	// (ADR-0224); ploegd fills it.
	Trials bool `json:"trials,omitempty"`
	// ChooseVersion says that a person can choose which version of a task to
	// go on with (ADR-0233); ploegd fills it.
	ChooseVersion bool `json:"chooseVersion,omitempty"`
}

// OperatorPrepareRepository is a Team's prepare cap as the Teams read shows
// it (ADR-0194).
type OperatorPrepareRepository struct {
	MaxBudgetUSD float64 `json:"maxBudgetUsd"`
}

// OperatorSpendCap is a Team's spend cap as the Teams read shows it.
type OperatorSpendCap struct {
	USD          float64   `json:"usd"`
	Period       string    `json:"period"`
	PeriodStart  time.Time `json:"periodStart"`
	PeriodEnd    time.Time `json:"periodEnd"`
	SettledUSD   float64   `json:"settledUsd"`
	HeldUSD      float64   `json:"heldUsd"`
	RemainingUSD float64   `json:"remainingUsd"`
}

type OperatorRole struct {
	ID         string `json:"id"`
	QueueDepth int64  `json:"queueDepth"`
	// Harness and Model are what the Role is configured with (ADR-0097);
	// ploegd fills them from its own configuration, nil when it has none.
	Harness *OperatorRoleHarness `json:"harness"`
	Model   *string              `json:"model"`
	// ObservedHarness is the newest Harness version a Run of this team and
	// Role recorded, nil when none did.
	ObservedHarness *OperatorObservedHarness `json:"observedHarness"`
	// Harnesses is the Role's Harness allowlist, each entry with its
	// qualification and the newest version a Run of the Role recorded with it
	// (ADR-0098); nil when ploegd was not given the Role's Harness.
	Harnesses []OperatorAllowedHarness `json:"harnesses"`
	// PendingByHarness counts the Role's pending Runs per stored Harness key
	// and says whether the current allowlist still contains it (ADR-0099).
	PendingByHarness []OperatorPendingHarness `json:"pendingByHarness"`
	// Models and DefaultModel are the models the Role's managed inference
	// policy lists and its default (ADR-0103); nil without a policy.
	Models       []string `json:"models"`
	DefaultModel *string  `json:"defaultModel"`
	// Round is the first Round of the Team's plan the Role works in, counted
	// from 1, and Writes whether it writes there (ADR-0218); nil for a Role
	// outside the plan.
	Round  *int  `json:"round"`
	Writes *bool `json:"writes"`
	// MaxBudgetUSD is what one Run of the Role may spend, nil without a cap.
	MaxBudgetUSD *float64 `json:"maxBudgetUsd"`
	// Skills and Tools are the skill sources and MCP servers the Role was
	// given (ADR-0199), which a choice may narrow; nil without a registry.
	Skills []OperatorRoleOffer `json:"skills"`
	Tools  []OperatorRoleOffer `json:"tools"`
}

// OperatorRoleOffer is one skill source or MCP server a Role was given.
type OperatorRoleOffer struct {
	ID   string `json:"id"`
	Key  string `json:"key"`
	Name string `json:"name"`
	// Contents are the skills of a source, or the tools of a server the Role
	// may call.
	Contents []string `json:"contents"`
}

// OperatorRoleHarness is a Role's configured Harness and agent profile.
type OperatorRoleHarness struct {
	Name    string  `json:"name"`
	Profile *string `json:"profile"`
}

// OperatorAllowedHarness is one entry of a Role's Harness allowlist.
// Qualification is qualified or unqualified, nil when ploegd was not told.
type OperatorAllowedHarness struct {
	Key             string  `json:"key"`
	Name            string  `json:"name"`
	Profile         *string `json:"profile"`
	Qualification   *string `json:"qualification"`
	Default         bool    `json:"default"`
	ObservedVersion *string `json:"observedVersion"`
	// OwnComputer says that the person a Work Item acts for may run this
	// Harness on their own computer (ADR-0232).
	OwnComputer bool `json:"ownComputer"`
}

// OperatorPendingHarness is the number of a Role's pending Runs that store
// one Harness key.
type OperatorPendingHarness struct {
	Harness string `json:"harness"`
	Pending int    `json:"pending"`
	Allowed bool   `json:"allowed"`
}

// OperatorObservedHarness is the Harness a Run of a Role recorded with its
// version, and when the version was recorded.
type OperatorObservedHarness struct {
	Name       *string               `json:"name"`
	Profile    *string               `json:"profile"`
	Version    string                `json:"version"`
	Agent      *OperatorHarnessAgent `json:"agent"`
	RecordedAt time.Time             `json:"recordedAt"`
}

type OperatorTarget struct {
	Forge      string `json:"forge"`
	Owner      string `json:"owner"`
	Repo       string `json:"repo"`
	BaseBranch string `json:"baseBranch"`
}

type OperatorLease struct {
	ExpiresAt time.Time `json:"expiresAt"`
	RenewedAt time.Time `json:"renewedAt"`
}

// OperatorPullRequest is where a Work Item's pull request stands: the reported
// link, the newest agent reviewer's verdict, whether a human asked for changes,
// which forge logins asked for them, and how many repair follow-ups it spawned. It is nil when no Run or Checkpoint
// ever reported a pull request link. URL selects the newest finished writer Run
// that opened or updated a pull request, exactly as AwaitingReview does, and
// falls back to the newest Checkpoint pr_url; the operator link sanitizer
// blanks it when it is not a safe http(s) URL.
//
// The merge facts and Reviews come from the newest pull request the forge
// reported for the Work Item (ADR-0045). A fact the forge has not reported is
// left out, and Reviews is empty when no review was recorded.
//
// ChangesRequestedBy lists each distinct reviewer login that asked for changes,
// ordered by its newest request first, and is empty when nobody did.
// Number is the pull request's number, nil when the link names none.
// MergeState is clean, conflicted or unknown as the review poll last
// confirmed it (ADR-0040); it is unknown until a forge that reports
// mergeability is polled. Draft is whether the pull request is marked as not
// ready, so that the forge lets nobody merge it whatever MergeState says.
// BaseBranch is the branch the forge said the pull request targets, falling
// back to the Work Item's target, and CheckedAt is when the merge state was
// last read; each is nil when unknown.
type OperatorPullRequest struct {
	Number                *int                        `json:"number"`
	MergeState            string                      `json:"mergeState"`
	Draft                 *bool                       `json:"draft,omitempty"`
	BaseBranch            *string                     `json:"baseBranch"`
	CheckedAt             *time.Time                  `json:"checkedAt"`
	URL                   string                      `json:"url"`
	AgentVerdict          string                      `json:"agentVerdict"`
	AgentVerdictRound     *int                        `json:"agentVerdictRound"`
	HumanChangesRequested bool                        `json:"humanChangesRequested"`
	ChangesRequestedBy    []string                    `json:"changesRequestedBy"`
	RepairFollowUps       int64                       `json:"repairFollowUps"`
	MergedAt              *time.Time                  `json:"mergedAt,omitempty"`
	MergedBy              string                      `json:"mergedBy,omitempty"`
	HeadSHA               string                      `json:"headSha,omitempty"`
	MergeCommitSHA        string                      `json:"mergeCommitSha,omitempty"`
	Reviews               []OperatorPullRequestReview `json:"reviews"`
	// State is the pull request's state as the forge answers it now: open,
	// merged, closed or unknown. Set on a prepare_repository Work Item only
	// (ADR-0194).
	State string `json:"state,omitempty"`
	// Fit is how the pull request stood to the others open in its repository
	// when a writing Run last merged it with them on trial (ADR-0226). Nil
	// when it was never tried, or changed since.
	Fit *OperatorPullRequestFit `json:"fit"`
}

// OperatorPullRequestFit is a work.Fit with the head commit it was tried at.
type OperatorPullRequestFit struct {
	HeadSHA   string    `json:"headSha"`
	CheckedAt time.Time `json:"checkedAt"`
	work.Fit
}

// OperatorPullRequestReview is one review a forge reported on the pull
// request. State is approved, changes_requested or commented, and is left
// out when the forge did not classify the review.
type OperatorPullRequestReview struct {
	Reviewer   string    `json:"reviewer"`
	State      string    `json:"state,omitempty"`
	HeadSHA    string    `json:"headSha,omitempty"`
	ReceivedAt time.Time `json:"receivedAt"`
}

type OperatorItem struct {
	ID             string               `json:"id"`
	Provider       string               `json:"provider"`
	ExternalID     string               `json:"externalId"`
	Revision       string               `json:"revision"`
	Team           string               `json:"team"`
	State          string               `json:"state"`
	Kind           string               `json:"kind"`
	Title          string               `json:"title"`
	Description    string               `json:"description"`
	URL            string               `json:"url"`
	Priority       int                  `json:"priority"`
	Attempts       int                  `json:"attempts"`
	InfraFailures  int                  `json:"infraFailures"`
	NextEligibleAt *time.Time           `json:"nextEligibleAt"`
	CreatedAt      time.Time            `json:"createdAt"`
	UpdatedAt      time.Time            `json:"updatedAt"`
	Target         *OperatorTarget      `json:"target"`
	LatestShift    *OperatorShift       `json:"latestShift"`
	Lease          *OperatorLease       `json:"lease"`
	PullRequest    *OperatorPullRequest `json:"pullRequest"`
	// WaitingFor lists the tracker items this Work Item waits for that are
	// not done; a queued Work Item with any gets no Shift (ADR-0123).
	WaitingFor []OperatorDependency `json:"waitingFor"`
	// PremiseCheck is the Work Item's premise check, nil when none ran.
	PremiseCheck *OperatorPremiseCheck `json:"premiseCheck"`
	// WaitingForClient is the Run that waits for its person to start it from
	// their own Claude Code (ADR-0112), nil when none waits.
	WaitingForClient *OperatorClientWait `json:"waitingForClient"`
	// Roles is what a person chose per Role (ADR-0216, ADR-0218).
	Roles []OperatorRoleChoice `json:"roles"`
	// Harness is the Harness the Work Item's Runs ask for (ADR-0098), nil
	// for each Role's default, and VersionOf the Work Item it is a version of
	// (ADR-0215), nil for a first or only version.
	Harness   *string `json:"harness"`
	VersionOf *string `json:"versionOf"`
	// AwaitsChoice says that a person has yet to choose between this version
	// of a task and others (ADR-0233).
	AwaitsChoice bool `json:"awaitsChoice"`
	// AwaitsAnswerTaken says that the last Shift ended with an answer instead
	// of a change, and that a person has yet to say whether it settles the
	// task (ADR-0236).
	AwaitsAnswerTaken bool `json:"awaitsAnswerTaken"`
	// OwnWork is the work a person does or did on this Work Item themselves
	// (ADR-0227), nil when nobody did.
	OwnWork *OperatorOwnWork `json:"ownWork"`
}

// OperatorOwnWork is the work a person does on a Work Item themselves
// (ADR-0227). They still do it while HandedOverAt is nil. CanReview says
// whether the Work Item's Team can read their pull request.
type OperatorOwnWork struct {
	By                string                  `json:"by"`
	Branch            string                  `json:"branch"`
	StartedAt         time.Time               `json:"startedAt"`
	PullRequest       *OperatorOwnPullRequest `json:"pullRequest"`
	ReviewWhenOpened  bool                    `json:"reviewWhenOpened"`
	ReviewRequestedAt *time.Time              `json:"reviewRequestedAt"`
	HandedOverAt      *time.Time              `json:"handedOverAt"`
	CanReview         bool                    `json:"canReview"`
}

// OperatorOwnPullRequest is the pull request a person opened for work they
// do themselves. URL is empty when the forge named none.
type OperatorOwnPullRequest struct {
	Number int    `json:"number"`
	URL    string `json:"url"`
}

// OperatorClientWait is a Run that waits for the person it acts for to start
// it. RunsOn is "own-computer" for one their computer runs (ADR-0232) and nil
// for one their client carries (ADR-0112). Harness is the Harness key the Run
// stores. ActsFor is nil while Ploeg knows no person; HandedBy is the tracker
// user who handed the Work Item, nil for admitted work.
type OperatorClientWait struct {
	Reason   string  `json:"reason"`
	Message  string  `json:"message"`
	Harness  *string `json:"harness"`
	RunsOn   *string `json:"runsOn"`
	ActsFor  *string `json:"actsFor"`
	HandedBy *string `json:"handedBy"`
	RunID    string  `json:"runId"`
	Role     string  `json:"role"`
	Round    int     `json:"round"`
	Writes   bool    `json:"writes"`
}

// OperatorDependency is one open tracker dependency of a Work Item.
// WorkItemID is Ploeg's Work Item for it, nil when Ploeg has none.
type OperatorDependency struct {
	Provider    string    `json:"provider"`
	ExternalID  string    `json:"externalId"`
	Title       string    `json:"title"`
	Kind        string    `json:"kind"`
	WorkItemID  *string   `json:"workItemId"`
	FirstSeenAt time.Time `json:"firstSeenAt"`
	CheckedAt   time.Time `json:"checkedAt"`
}

// OperatorPremiseCheck is a Work Item's premise check (ADR-0123). Verdict
// is null while attempts failed without an answer.
type OperatorPremiseCheck struct {
	Verdict   *string    `json:"verdict"`
	Question  string     `json:"question"`
	Reason    string     `json:"reason"`
	Model     string     `json:"model"`
	Attempts  int        `json:"attempts"`
	CheckedAt *time.Time `json:"checkedAt"`
}

type OperatorShift struct {
	ID          string     `json:"id"`
	WorkItemID  string     `json:"workItemId"`
	Team        string     `json:"team"`
	Branch      string     `json:"branch"`
	Round       int        `json:"round"`
	BudgetUSD   float64    `json:"budgetUsd"`
	SpentUSD    float64    `json:"spentUsd"`
	HeldUSD     float64    `json:"heldUsd"`
	OpenedAt    time.Time  `json:"openedAt"`
	ClosedAt    *time.Time `json:"closedAt"`
	CloseReason string     `json:"closeReason"`
}

// OperatorUsage is a Run's usage as the harness reported it, with the cost
// Ploeg observed. Every field is left out when unknown (ADR-0045).
type OperatorUsage struct {
	InputTokens              *int64                        `json:"inputTokens,omitempty"`
	OutputTokens             *int64                        `json:"outputTokens,omitempty"`
	CostUSD                  *float64                      `json:"costUsd,omitempty"`
	CacheReadInputTokens     *int64                        `json:"cacheReadInputTokens,omitempty"`
	CacheCreationInputTokens *int64                        `json:"cacheCreationInputTokens,omitempty"`
	Turns                    *int64                        `json:"turns,omitempty"`
	DurationMs               *int64                        `json:"durationMs,omitempty"`
	APIDurationMs            *int64                        `json:"apiDurationMs,omitempty"`
	ToolCalls                *int64                        `json:"toolCalls,omitempty"`
	ToolCallsByKind          map[string]int64              `json:"toolCallsByKind,omitempty"`
	PeakContextTokens        *int64                        `json:"peakContextTokens,omitempty"`
	ContextWindowTokens      *int64                        `json:"contextWindowTokens,omitempty"`
	ModelUsage               map[string]OperatorModelUsage `json:"modelUsage,omitempty"`
}

// OperatorModelUsage is the part of a Run's usage one model accounts for,
// as the harness reported it.
type OperatorModelUsage struct {
	InputTokens              *int64   `json:"inputTokens,omitempty"`
	OutputTokens             *int64   `json:"outputTokens,omitempty"`
	CacheReadInputTokens     *int64   `json:"cacheReadInputTokens,omitempty"`
	CacheCreationInputTokens *int64   `json:"cacheCreationInputTokens,omitempty"`
	CostUSD                  *float64 `json:"costUsd,omitempty"`
	ContextWindowTokens      *int64   `json:"contextWindowTokens,omitempty"`
}

type OperatorRun struct {
	ID            string         `json:"id"`
	WorkItemID    string         `json:"workItemId"`
	ShiftID       *string        `json:"shiftId"`
	Team          string         `json:"team"`
	Role          string         `json:"role"`
	Round         int            `json:"round"`
	Writes        bool           `json:"writes"`
	State         string         `json:"state"`
	StartedAt     *time.Time     `json:"startedAt"`
	FinishedAt    *time.Time     `json:"finishedAt"`
	ExpiresAt     *time.Time     `json:"expiresAt"`
	Outcome       *string        `json:"outcome"`
	Summary       string         `json:"summary"`
	StuckReason   string         `json:"stuckReason"`
	Links         []string       `json:"links"`
	Findings      string         `json:"findings"`
	Verdict       string         `json:"verdict"`
	Problem       string         `json:"problem"`
	Solution      string         `json:"solution"`
	FailureReason *string        `json:"failureReason"`
	AuthorizedUSD float64        `json:"authorizedUsd"`
	Usage         *OperatorUsage `json:"usage"`
	CostStatus    string         `json:"costStatus"`
	KeyAlias      *string        `json:"keyAlias"`
	// SettledAt is when the Run's gateway account was first settled.
	SettledAt *time.Time `json:"settledAt,omitempty"`
	// CostFinalAt is when the settled cost stops being corrected: the end of
	// the correction window, or SettledAt when there is none.
	CostFinalAt *time.Time `json:"costFinalAt,omitempty"`
	// CostFinal is true once the Run's cost will no longer change. Before
	// that a settled cost is provisional.
	CostFinal bool `json:"costFinal"`
	OperatorRunConfig
	// FindingItems, FindingAnswers, Questions and QuestionAnswers are what
	// the Run reported by id (ADR-0121), with the ids ploegd assigned; empty
	// for a Run that reported none.
	FindingItems    []harness.ReviewFinding  `json:"findingItems"`
	FindingAnswers  []harness.FindingAnswer  `json:"findingAnswers"`
	Questions       []harness.Question       `json:"questions"`
	QuestionAnswers []harness.QuestionAnswer `json:"questionAnswers"`
	// Equipment is what the Run's agent was given to work with (ADR-0225);
	// nil, and absent from the JSON, when unknown.
	Equipment *work.RunEquipment `json:"equipment,omitempty"`
}

const operatorRunBlackboardJSON = `jsonb_build_object(
	'findingItems', COALESCE(r.finding_items, '[]'::jsonb), 'findingAnswers', COALESCE(r.finding_answers, '[]'::jsonb),
	'questions', COALESCE(r.questions, '[]'::jsonb), 'questionAnswers', COALESCE(r.question_answers, '[]'::jsonb), 'equipment', r.equipment)`

type OperatorCheckpoint struct {
	ID         string    `json:"id"`
	WorkItemID string    `json:"workItemId"`
	Phase      string    `json:"phase"`
	Branch     string    `json:"branch"`
	PRURL      string    `json:"prUrl"`
	CreatedAt  time.Time `json:"createdAt"`
	NodeName   string    `json:"nodeName"`
	PodUID     string    `json:"podUid"`
}

type OperatorEvent struct {
	ID         string         `json:"id"`
	At         time.Time      `json:"at"`
	Actor      string         `json:"actor"`
	Action     string         `json:"action"`
	WorkItemID string         `json:"workItemId"`
	Team       string         `json:"team"`
	Detail     map[string]any `json:"detail"`
}

type OperatorDetail struct {
	Item        OperatorItem         `json:"item"`
	Shifts      []OperatorShift      `json:"shifts"`
	Runs        []OperatorRun        `json:"runs"`
	Checkpoints []OperatorCheckpoint `json:"checkpoints"`
	Events      []OperatorEvent      `json:"events"`
	// Executions are the operator executions bound to the Work Item, newest
	// first, so their owner can find one to steer.
	Executions []OperatorExecutionBrief `json:"executions"`
	Truncated  OperatorTruncated        `json:"truncated"`
	// Findings, Questions and ReviewDisagreements are the Work Item's
	// findings by id with their answers, the questions its Runs asked, and
	// the review Rounds where a shadow reviewer's verdict differed from the
	// acting reviewers' (ADR-0121).
	Findings            []OperatorFinding            `json:"findings"`
	Questions           []OperatorQuestion           `json:"questions"`
	EarlierAnswers      []OperatorEarlierAnswer      `json:"earlierAnswers"`
	ReviewDisagreements []OperatorReviewDisagreement `json:"reviewDisagreements"`
	// Resume is what resuming the Work Item would do when its last Shift
	// stopped on a question to a person; nil otherwise. The shift engine
	// fills it.
	Resume *OperatorResume `json:"resume"`
	// TakeOver is the Work Item's newest take-over by a person (ADR-0142);
	// nil when nobody took it over.
	TakeOver *OperatorTakeOver `json:"takeOver"`
	// Versions are all versions of the Work Item's task, this one included,
	// oldest first (ADR-0215); empty when it has only one.
	Versions []OperatorVersion `json:"versions"`
	// LiveMessages is whether an agent of the item's Team can say something to
	// other agents, and be told something, while it works (ADR-0220). The
	// server fills it. Messages are what the Work Item's agents said.
	LiveMessages bool               `json:"liveMessages"`
	Messages     []work.SaidMessage `json:"messages"`
}

// OperatorTakeOver is a take-over as the Work Item detail shows it (ADR-0142).
// Commit is the branch head the yielded Run left on the forge, WorkInProgress
// the commit the worker made of its uncommitted changes, and Pushed false
// with Detail when the work is not on the forge; all three are null until
// the Run yielded, and stay null when it finished another way.
type OperatorTakeOver struct {
	ID                string     `json:"id"`
	State             string     `json:"state"`
	By                string     `json:"by"`
	ShiftID           string     `json:"shiftId"`
	Round             int        `json:"round"`
	Branch            string     `json:"branch"`
	RequestedAt       time.Time  `json:"requestedAt"`
	YieldedAt         *time.Time `json:"yieldedAt"`
	Commit            *string    `json:"commit"`
	WorkInProgress    *string    `json:"workInProgress"`
	Pushed            *bool      `json:"pushed"`
	Detail            *string    `json:"detail"`
	HandedBackAt      *time.Time `json:"handedBackAt"`
	HandedBackShiftID *string    `json:"handedBackShiftId"`
}

// OperatorResume is a resume a consumer can offer (ADR-0121).
type OperatorResume struct {
	ShiftID            string   `json:"shiftId"`
	AskedRound         int      `json:"askedRound"`
	FromRound          int      `json:"fromRound"`
	RoundCapUSD        float64  `json:"roundCapUsd"`
	PoolUSD            float64  `json:"poolUsd"`
	Ready              bool     `json:"ready"`
	WaitingQuestionIDs []string `json:"waitingQuestionIds"`
	// Reason is why the parked Shift stopped: question_for_person, or
	// taken_over when the resume is a person's hand back (ADR-0142).
	Reason string `json:"reason,omitempty"`
}

type OperatorTruncated struct {
	Shifts      bool `json:"shifts"`
	Runs        bool `json:"runs"`
	Checkpoints bool `json:"checkpoints"`
	Events      bool `json:"events"`
	Executions  bool `json:"executions"`
}

const operatorShiftJSON = `jsonb_build_object(
	'id', sh.id::text, 'workItemId', sh.work_item_id::text, 'team', sh.team,
	'branch', left(sh.branch, 1024), 'round', sh.round, 'budgetUsd', sh.budget,
	'spentUsd', sh.spent, 'heldUsd', (SELECT COALESCE(SUM(reserved), 0) FROM run_budget_holds WHERE shift_id = sh.id),
	'openedAt', sh.opened_at, 'closedAt', sh.closed_at, 'closeReason', left(sh.close_reason, 4096))`

const operatorPullRequestURL = `COALESCE(
	(SELECT NULLIF(left(o.pull_request_url, 4096), '') FROM own_work o WHERE o.work_item_id = i.id AND o.handed_over_at IS NULL),
	(SELECT left(x.link, 4096) FROM agent_runs r
	 CROSS JOIN LATERAL unnest(r.links) WITH ORDINALITY AS x(link, ord)
	 WHERE r.work_item_id = i.id AND r.writes AND r.state = 'finished'
	   AND r.outcome IN ('pr_opened', 'pr_updated')
	   AND x.link ~ '/(pulls?|merge_requests)/[0-9]+/?$'
	 ORDER BY r.finished_at DESC NULLS LAST, r.id DESC, x.ord DESC LIMIT 1),
	(SELECT left(c.pr_url, 4096) FROM checkpoints c
	 WHERE c.work_item_id = i.id AND c.pr_url <> ''
	 ORDER BY c.created_at DESC, c.id DESC LIMIT 1),
	(SELECT NULLIF(left(o.pull_request_url, 4096), '') FROM own_work o WHERE o.work_item_id = i.id))`

// operatorOwnWorkJSON is the work a person does on a Work Item themselves
// (ADR-0227).
const operatorOwnWorkJSON = `(SELECT jsonb_build_object('by', left(o.person, 256), 'branch', left(o.branch, 1024), 'startedAt', o.started_at,
	'pullRequest', CASE WHEN o.pull_request <> 0 THEN jsonb_build_object('number', o.pull_request, 'url', left(o.pull_request_url, 4096)) END,
	'reviewWhenOpened', o.review_when_opened, 'reviewRequestedAt', o.review_requested_at, 'handedOverAt', o.handed_over_at)
	FROM own_work o WHERE o.work_item_id = i.id)`

const operatorAgentVerdictJSON = `(
	SELECT jsonb_build_object('verdict', v.verdict, 'round', v.round) FROM agent_runs v
	WHERE v.shift_id = (SELECT sh2.id FROM shifts sh2 WHERE sh2.work_item_id = i.id ORDER BY sh2.id DESC LIMIT 1)
	  AND v.writes = false AND NOT v.shadow AND v.state = 'finished'
	ORDER BY v.finished_at DESC NULLS LAST, v.id DESC LIMIT 1)`

var operatorItemJSON = `jsonb_build_object(
	'id', i.id::text, 'provider', i.provider, 'externalId', i.external_id, 'revision', i.revision,
	'team', i.team, 'state', i.state, 'kind', i.kind, 'title', left(i.title, 4096), 'description', left(i.description, 16384),
	'url', left(i.url, 4096), 'priority', i.priority, 'attempts', i.attempts, 'infraFailures', i.infra_failures,
	'nextEligibleAt', i.next_eligible_at, 'createdAt', i.created_at, 'updatedAt', i.updated_at,
	'harness', i.harness_requested, 'roles', ` + roleChoicesSQL("i.role_instructions", "i.role_choices") + `, 'versionOf', i.version_of::text, 'awaitsChoice', ` + awaitsChoiceSQL("i") + `, 'awaitsAnswerTaken', ` + awaitsAnswerTakenSQL("i") + `, 'ownWork', ` + operatorOwnWorkJSON + `,
	'target', CASE WHEN i.target_forge <> '' AND i.target_owner <> '' AND i.target_repo <> '' THEN
		jsonb_build_object('forge', i.target_forge, 'owner', i.target_owner, 'repo', i.target_repo, 'baseBranch', i.target_base_branch) ELSE NULL END,
	'latestShift', (SELECT ` + operatorShiftJSON + ` FROM shifts sh WHERE sh.work_item_id = i.id ORDER BY sh.id DESC LIMIT 1),
	'lease', (SELECT jsonb_build_object('expiresAt', l.expires_at, 'renewedAt', l.renewed_at) FROM leases l WHERE l.work_item_id = i.id),
	'pullRequest', CASE WHEN (` + operatorPullRequestURL + `) IS NOT NULL THEN jsonb_build_object(
		'url', ` + operatorPullRequestURL + `,
		'agentVerdict', COALESCE((` + operatorAgentVerdictJSON + `)->>'verdict', ''),
		'agentVerdictRound', (` + operatorAgentVerdictJSON + `)->'round',
		'humanChangesRequested', EXISTS (SELECT 1 FROM work_item_reviews w WHERE w.work_item_id = i.id AND w.state = 'changes_requested'),
		'changesRequestedBy', ` + operatorChangesRequestedByJSON + `,
		'repairFollowUps', (SELECT count(*) FROM work_items f WHERE f.source_work_item_id = i.id AND f.source_run_id IS NULL),
		'fit', ` + operatorFitJSON + `)
		|| COALESCE(` + operatorPullRequestFactsJSON + `, '{"reviews": []}'::jsonb)
		|| COALESCE(` + operatorPullRequestMergeJSON + `, jsonb_build_object(
			'number', substring((` + operatorPullRequestURL + `) from '/(?:pulls?|merge_requests)/([0-9]{1,9})/?$')::int,
			'mergeState', 'unknown', 'baseBranch', NULLIF(left(i.target_base_branch, 1024), ''), 'checkedAt', NULL))
		ELSE NULL END) || ` + operatorDispatchHoldJSON

// operatorDispatchHoldJSON is what holds a Work Item before its first Shift
// (ADR-0123): its open tracker dependencies and its premise check.
const operatorDispatchHoldJSON = `jsonb_build_object(
	'waitingFor', (SELECT COALESCE(jsonb_agg(jsonb_build_object('provider', d.provider, 'externalId', d.external_id,
			'title', left(d.title, 4096), 'kind', d.kind, 'workItemId', dw.id::text, 'firstSeenAt', d.first_seen_at,
			'checkedAt', i.dependencies_checked_at) ORDER BY d.first_seen_at, d.external_id), '[]'::jsonb)
		FROM (SELECT * FROM work_item_dependencies WHERE work_item_id = i.id AND NOT done ORDER BY first_seen_at, external_id LIMIT 50) d
		LEFT JOIN work_items dw ON dw.provider = d.provider AND dw.external_id = d.external_id),
	'premiseCheck', (SELECT jsonb_build_object('verdict', p.verdict, 'question', left(p.question, 1024), 'reason', left(p.reason, 512),
			'model', p.model, 'attempts', p.attempts, 'checkedAt', p.checked_at)
		FROM work_item_premise_checks p WHERE p.work_item_id = i.id),
	'waitingForClient', ` + operatorClientWaitJSON + `)`

// operatorClientWaitJSON is the oldest pending Run of a Work Item that its
// person starts, with that person (ADR-0112, ADR-0232). Its message is
// ClientWaitMessage's.
const operatorClientWaitJSON = `(SELECT jsonb_build_object('reason', '` + NeedsHumanStartFromClient + `',
		'message', CASE WHEN r.carrier = '` + CarrierOwnComputer + `' THEN CASE WHEN i.acts_for <> '' THEN format('` + computerWaitForPerson + `', left(i.acts_for, 256))
				WHEN i.handed_by <> '' THEN format('` + computerWaitForTrackerUser + `', left(i.handed_by, 256)) ELSE '` + computerWaitForNobody + `' END
			WHEN i.acts_for <> '' THEN format('` + clientWaitForPerson + `', left(i.acts_for, 256))
			WHEN i.handed_by <> '' THEN format('` + clientWaitForTrackerUser + `', left(i.handed_by, 256)) ELSE '` + clientWaitForNobody + `' END,
		'harness', r.harness_requested, 'runsOn', CASE WHEN r.carrier = '` + CarrierOwnComputer + `' THEN r.carrier END,
		'actsFor', NULLIF(left(i.acts_for, 256), ''), 'handedBy', NULLIF(left(i.handed_by, 256), ''),
		'runId', r.id::text, 'role', r.role, 'round', r.round, 'writes', r.writes)
	FROM agent_runs r WHERE r.work_item_id = i.id AND r.carrier IS NOT NULL AND r.state = 'pending'
	ORDER BY r.id LIMIT 1)`

const operatorPullRequestMergeJSON = `(SELECT jsonb_build_object(
	'number', p.number, 'mergeState', COALESCE(p.merge_state, 'unknown'),
	'baseBranch', COALESCE(left(p.base_branch, 1024), NULLIF(left(i.target_base_branch, 1024), '')),
	'checkedAt', p.merge_checked_at)
	FROM pull_requests p WHERE p.work_item_id = i.id ORDER BY p.updated_at DESC, p.id DESC LIMIT 1)`

const operatorChangesRequestedByJSON = `(SELECT COALESCE(jsonb_agg(c.reviewer ORDER BY c.newest DESC, c.last_id DESC), '[]'::jsonb)
	FROM (SELECT left(w.reviewer, 256) AS reviewer, max(w.received_at) AS newest, max(w.id) AS last_id
		FROM work_item_reviews w
		WHERE w.work_item_id = i.id AND w.state = 'changes_requested' AND w.reviewer <> ''
		GROUP BY 1) c)`

const operatorPullRequestFactsJSON = `(SELECT jsonb_strip_nulls(jsonb_build_object(
	'draft', p.draft, 'mergedAt', p.merged_at, 'mergedBy', left(p.merged_by, 256),
	'headSha', left(p.head_sha, 128), 'mergeCommitSha', left(p.merge_commit_sha, 128),
	'reviews', (SELECT COALESCE(jsonb_agg(jsonb_build_object(
			'reviewer', left(v.reviewer, 256), 'state', v.state, 'headSha', left(v.head_sha, 128), 'receivedAt', v.received_at)
			ORDER BY v.id), '[]'::jsonb)
		FROM (SELECT * FROM pull_request_reviews WHERE pull_request_id = p.id ORDER BY id DESC LIMIT 50) v)))
	FROM pull_requests p WHERE p.work_item_id = i.id ORDER BY p.updated_at DESC, p.id DESC LIMIT 1)`

const operatorRunCost = `CASE WHEN EXISTS (SELECT 1 FROM run_llm_accounts WHERE run_token = r.run_token)
	THEN (SELECT to_jsonb(CASE WHEN cost_known THEN COALESCE(reconciled_spend, observed_spend) END) FROM run_llm_accounts WHERE run_token = r.run_token)
	ELSE CASE WHEN jsonb_typeof(r.usage->'costUsd') = 'number' THEN r.usage->'costUsd' END END`

// operatorRunCostStatus is the Run's Cost Status (ADR-0093). A Run with a
// gateway account follows the account: observed until it settles,
// provisional inside its correction window, settled after. A Run without one
// is settled once it finished with a reported cost. No figure is unknown.
const operatorRunCostStatus = `CASE WHEN (` + operatorRunCost + `) IS NULL THEN 'unknown'
	WHEN EXISTS (SELECT 1 FROM run_llm_accounts WHERE run_token = r.run_token)
	THEN (SELECT CASE WHEN state = 'reconciled' AND COALESCE(corrections_until > now(), false) THEN 'provisional'
		WHEN state = 'reconciled' THEN 'settled' ELSE 'observed' END FROM run_llm_accounts WHERE run_token = r.run_token)
	WHEN r.state = 'finished' THEN 'settled' ELSE 'observed' END`

const operatorRunSettlementJSON = `'settledAt', (SELECT settled_at FROM run_llm_accounts WHERE run_token = r.run_token),
	'costFinalAt', (SELECT CASE WHEN state = 'reconciled' THEN COALESCE(corrections_until, settled_at) END
		FROM run_llm_accounts WHERE run_token = r.run_token),
	'costFinal', CASE WHEN EXISTS (SELECT 1 FROM run_llm_accounts WHERE run_token = r.run_token)
		THEN (SELECT state = 'reconciled' AND COALESCE(corrections_until <= now(), true) FROM run_llm_accounts WHERE run_token = r.run_token)
		ELSE r.state = 'finished' END`

func operatorUsageCount(object, key string) string {
	number := `(` + object + `->>'` + key + `')::numeric`
	return `CASE WHEN jsonb_typeof(` + object + `->'` + key + `') = 'number' THEN
		CASE WHEN ` + number + ` BETWEEN 0 AND 9000000000000000 THEN to_jsonb(floor(` + number + `)::bigint) END END`
}

func operatorUsageCost(object, key string) string {
	return `CASE WHEN jsonb_typeof(` + object + `->'` + key + `') = 'number' THEN
		CASE WHEN (` + object + `->>'` + key + `')::numeric >= 0 THEN ` + object + `->'` + key + `' END END`
}

var operatorRunUsageFacts = `'cacheReadInputTokens', ` + operatorUsageCount("r.usage", "cacheReadInputTokens") + `,
		'cacheCreationInputTokens', ` + operatorUsageCount("r.usage", "cacheCreationInputTokens") + `,
		'turns', ` + operatorUsageCount("r.usage", "turns") + `,
		'durationMs', ` + operatorUsageCount("r.usage", "durationMs") + `,
		'apiDurationMs', ` + operatorUsageCount("r.usage", "apiDurationMs") + `,
		'toolCalls', ` + operatorUsageCount("r.usage", "toolCalls") + `,
		'peakContextTokens', ` + operatorUsageCount("r.usage", "peakContextTokens") + `,
		'contextWindowTokens', ` + operatorUsageCount("r.usage", "contextWindowTokens") + `,
		'toolCallsByKind', CASE WHEN jsonb_typeof(r.usage->'toolCallsByKind') = 'object' THEN (
			SELECT jsonb_object_agg(left(k.key, 64), floor(k.n)::bigint)
			FROM (SELECT key, CASE WHEN jsonb_typeof(value) = 'number' THEN value::text::numeric END AS n
				FROM jsonb_each(r.usage->'toolCallsByKind') ORDER BY key LIMIT 32) k
			WHERE k.n BETWEEN 0 AND 9000000000000000) END,
		'modelUsage', CASE WHEN jsonb_typeof(r.usage->'modelUsage') = 'object' THEN (
			SELECT jsonb_object_agg(left(m.key, 256), jsonb_build_object(
				'inputTokens', ` + operatorUsageCount("m.value", "inputTokens") + `,
				'outputTokens', ` + operatorUsageCount("m.value", "outputTokens") + `,
				'cacheReadInputTokens', ` + operatorUsageCount("m.value", "cacheReadInputTokens") + `,
				'cacheCreationInputTokens', ` + operatorUsageCount("m.value", "cacheCreationInputTokens") + `,
				'costUsd', ` + operatorUsageCost("m.value", "costUsd") + `,
				'contextWindowTokens', ` + operatorUsageCount("m.value", "contextWindowTokens") + `))
			FROM (SELECT key, value FROM jsonb_each(r.usage->'modelUsage')
				WHERE jsonb_typeof(value) = 'object' ORDER BY key LIMIT 32) m) END`

var operatorRunJSON = `jsonb_build_object(
	'id', r.id::text, 'workItemId', r.work_item_id::text, 'shiftId', r.shift_id::text,
	'team', r.team, 'role', r.role, 'round', r.round, 'writes', r.writes, 'state', r.state,
	'startedAt', r.started_at, 'finishedAt', r.finished_at, 'expiresAt', r.expires_at,
	'outcome', r.outcome, 'summary', left(r.summary, 4096), 'stuckReason', left(r.stuck_reason, 4096),
	'links', to_jsonb(r.links[1:30]), 'findings', left(r.findings, 16384), 'verdict', r.verdict,
	'problem', left(r.problem, 4096), 'solution', left(r.solution, 4096),
	'failureReason', r.failure_reason, 'authorizedUsd', r.authorized,
	'usage', CASE WHEN r.usage IS NULL AND (` + operatorRunCost + `) IS NULL THEN NULL ELSE jsonb_strip_nulls(jsonb_build_object(
		'inputTokens', CASE WHEN jsonb_typeof(r.usage->'inputTokens') = 'number' THEN r.usage->'inputTokens' END,
		'outputTokens', CASE WHEN jsonb_typeof(r.usage->'outputTokens') = 'number' THEN r.usage->'outputTokens' END,
		'costUsd', ` + operatorRunCost + `,
		` + operatorRunUsageFacts + `)) END,
	'costStatus', ` + operatorRunCostStatus + `,
	` + operatorRunSettlementJSON + `,
	` + operatorRunConfigJSON + `,
	'keyAlias', CASE WHEN r.started_at IS NOT NULL THEN 'ploeg-' || left(r.run_token, 12) ELSE NULL END) || ` + operatorRunBlackboardJSON

const operatorCheckpointJSON = `jsonb_build_object(
	'id', c.id::text, 'workItemId', c.work_item_id::text, 'phase', c.phase, 'branch', left(c.branch, 1024),
	'prUrl', left(c.pr_url, 4096), 'createdAt', c.created_at, 'nodeName', c.node_name, 'podUid', c.pod_uid)`

const operatorEventJSON = `jsonb_build_object(
	'id', a.id::text, 'at', a.at, 'actor', left(a.actor, 256), 'action', a.action,
	'workItemId', a.work_item_id::text, 'team', i.team,
	'detail', jsonb_strip_nulls(jsonb_build_object(
		'shiftId', CASE WHEN jsonb_typeof(a.detail->'shift') = 'number' THEN a.detail->>'shift' END,
		'round', CASE WHEN jsonb_typeof(a.detail->'round') = 'number' THEN a.detail->'round' END,
		'role', CASE WHEN jsonb_typeof(a.detail->'role') = 'string' THEN left(a.detail->>'role', 256) END,
		'writes', CASE WHEN jsonb_typeof(a.detail->'writes') = 'boolean' THEN a.detail->'writes' END,
		'authorizedUsd', CASE WHEN jsonb_typeof(a.detail->'authorized') = 'number' THEN a.detail->'authorized' END,
		'phase', CASE WHEN jsonb_typeof(a.detail->'phase') = 'string' THEN left(a.detail->>'phase', 256) END,
		'reason', CASE WHEN jsonb_typeof(a.detail->'reason') = 'string' THEN left(a.detail->>'reason', 4096) END,
		'infraFailures', CASE WHEN jsonb_typeof(a.detail->'infra_failures') = 'number' THEN a.detail->'infra_failures' END,
		'requestId', CASE WHEN a.action = 'operator.work_item.admitted' AND jsonb_typeof(a.detail->'request_id') = 'string' THEN left(a.detail->>'request_id', 128) END,
		'attribution', CASE WHEN jsonb_typeof(a.detail->'attribution') = 'object' AND jsonb_typeof(a.detail->'attribution'->'consumer') = 'string' AND jsonb_typeof(a.detail->'attribution'->'actor') = 'string' THEN jsonb_build_object(
			'consumer', left(a.detail->'attribution'->>'consumer', 128),
			'actor', left(a.detail->'attribution'->>'actor', 128),
			'actingUser', CASE WHEN jsonb_typeof(a.detail->'attribution'->'actingUser') = 'string' THEN left(a.detail->'attribution'->>'actingUser', 128) END,
			'via', CASE WHEN jsonb_typeof(a.detail->'attribution'->'via') = 'string' THEN left(a.detail->'attribution'->>'via', 128) END,
			'confirmation', CASE WHEN jsonb_typeof(a.detail->'attribution'->'confirmation') = 'string' THEN left(a.detail->'attribution'->>'confirmation', 193) END,
			'proof', CASE WHEN a.detail->'attribution'->>'proof' IN ('proven', 'asserted') THEN a.detail->'attribution'->>'proof' END,
			'act', CASE WHEN jsonb_typeof(a.detail->'attribution'->'act') = 'string' THEN left(a.detail->'attribution'->>'act', 128) END) END)))`

func (s *Store) OperatorTeams(ctx context.Context, teams []string, registered map[string][]string) ([]OperatorTeam, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT team, '' AS role, count(*) FILTER (WHERE state = 'queued' AND NOT operator_owned AND (next_eligible_at IS NULL OR next_eligible_at <= now())), false
		FROM work_items WHERE ($1::text[] IS NULL OR team = ANY($1)) GROUP BY team
		UNION ALL
		SELECT team, role, count(*) FILTER (WHERE state = 'pending'), true
		FROM agent_runs WHERE ($1::text[] IS NULL OR team = ANY($1)) GROUP BY team, role`, teams)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byID := map[string]*OperatorTeam{}
	allowed := func(team string) bool {
		if teams == nil {
			return true
		}
		for _, v := range teams {
			if v == team {
				return true
			}
		}
		return false
	}
	ensure := func(id string) *OperatorTeam {
		if byID[id] == nil {
			byID[id] = &OperatorTeam{ID: id, Roles: []OperatorRole{}, Assignees: []string{}, PinnedScopes: []string{}}
		}
		return byID[id]
	}
	for id, roles := range registered {
		if !allowed(id) {
			continue
		}
		team := ensure(id)
		for _, role := range roles {
			team.Roles = append(team.Roles, OperatorRole{ID: role})
		}
	}
	for rows.Next() {
		var teamID, role string
		var depth int64
		var isRole bool
		if err := rows.Scan(&teamID, &role, &depth, &isRole); err != nil {
			return nil, err
		}
		team := ensure(teamID)
		if !isRole {
			team.QueueDepth = depth
			continue
		}
		found := false
		for idx := range team.Roles {
			if team.Roles[idx].ID == role {
				team.Roles[idx].QueueDepth = depth
				found = true
				break
			}
		}
		if !found {
			team.Roles = append(team.Roles, OperatorRole{ID: role, QueueDepth: depth})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := s.observeRoleHarnesses(ctx, byID); err != nil {
		return nil, err
	}
	if err := s.describeSpendCaps(ctx, byID); err != nil {
		return nil, err
	}
	out := make([]OperatorTeam, 0, len(byID))
	for _, team := range byID {
		sort.Slice(team.Roles, func(i, j int) bool { return team.Roles[i].ID < team.Roles[j].ID })
		out = append(out, *team)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (s *Store) observeRoleHarnesses(ctx context.Context, byID map[string]*OperatorTeam) error {
	var teams, roles []string
	for id, team := range byID {
		for _, role := range team.Roles {
			teams, roles = append(teams, id), append(roles, role.ID)
		}
	}
	if len(teams) == 0 {
		return nil
	}
	rows, err := s.pool.Query(ctx, `SELECT k.team, k.role, o.harness, o.harness_profile, o.harness_version, o.harness_agent, o.harness_recorded_at
		FROM unnest($1::text[], $2::text[]) AS k(team, role)
		CROSS JOIN LATERAL (SELECT r.harness, r.harness_profile, r.harness_version, r.harness_agent,
				COALESCE(r.harness_recorded_at, r.started_at) AS harness_recorded_at
			FROM agent_runs r WHERE r.team = k.team AND r.role = k.role AND r.harness_version IS NOT NULL
			ORDER BY r.id DESC LIMIT 1) o`, teams, roles)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var team, role string
		var observed OperatorObservedHarness
		if err := rows.Scan(&team, &role, &observed.Name, &observed.Profile, &observed.Version, &observed.Agent, &observed.RecordedAt); err != nil {
			return err
		}
		for idx := range byID[team].Roles {
			if byID[team].Roles[idx].ID == role {
				byID[team].Roles[idx].ObservedHarness = &observed
			}
		}
	}
	return rows.Err()
}

func (s *Store) OperatorItems(ctx context.Context, f OperatorFilter) ([]OperatorItem, bool, error) {
	if err := validateOperatorFilter(f); err != nil {
		return nil, false, err
	}
	cursor, order := `i.id > $5`, `i.id`
	position := f.After
	if f.Desc {
		cursor, order = `($5::bigint = 0 OR i.id < $5)`, `i.id DESC`
		position = f.Before
	}
	rows, err := s.pool.Query(ctx, `SELECT `+operatorItemJSON+` FROM work_items i
		WHERE ($1::text[] IS NULL OR i.team = ANY($1)) AND ($2 = '' OR i.team = $2)
		AND (cardinality($3::text[]) = 0 OR i.state = ANY($3)) AND (NOT $4 OR i.state = 'needs_human') AND `+cursor+`
		AND ($7 = '' OR (i.provider = $7 AND i.external_id = $8))
		ORDER BY `+order+` LIMIT $6`, f.Teams, f.Team, operatorStates(f.States), f.NeedsHuman, position, f.Limit+1, f.Provider, f.ExternalID)
	if err != nil {
		return nil, false, err
	}
	items, err := operatorDecodeRows[OperatorItem](rows)
	if err != nil {
		return nil, false, err
	}
	return operatorPage(items, f.Limit)
}

func (s *Store) OperatorItem(ctx context.Context, id int64, teams []string) (OperatorDetail, error) {
	var detail OperatorDetail
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return detail, err
	}
	defer tx.Rollback(ctx)
	var raw []byte
	if err := tx.QueryRow(ctx, `SELECT `+operatorItemJSON+` FROM work_items i WHERE i.id = $1 AND ($2::text[] IS NULL OR i.team = ANY($2))`, id, teams).Scan(&raw); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return detail, ErrOperatorNotFound
		}
		return detail, err
	}
	if err := operatorDecode(raw, &detail.Item); err != nil {
		return detail, err
	}
	const limit = 200
	shifts, err := tx.Query(ctx, `SELECT `+operatorShiftJSON+` FROM shifts sh WHERE sh.work_item_id = $1 ORDER BY sh.id DESC LIMIT $2`, id, limit+1)
	if err != nil {
		return detail, err
	}
	allShifts, err := operatorDecodeRows[OperatorShift](shifts)
	if err != nil {
		return detail, err
	}
	detail.Shifts, detail.Truncated.Shifts, _ = operatorPage(allShifts, limit)
	runs, err := tx.Query(ctx, `SELECT `+operatorRunJSON+` FROM agent_runs r WHERE r.work_item_id = $1 ORDER BY r.id DESC LIMIT $2`, id, limit+1)
	if err != nil {
		return detail, err
	}
	allRuns, err := operatorDecodeRows[OperatorRun](runs)
	if err != nil {
		return detail, err
	}
	detail.Runs, detail.Truncated.Runs, _ = operatorPage(allRuns, limit)
	checkpoints, err := tx.Query(ctx, `SELECT `+operatorCheckpointJSON+` FROM checkpoints c WHERE c.work_item_id = $1 ORDER BY c.id DESC LIMIT $2`, id, limit+1)
	if err != nil {
		return detail, err
	}
	allCheckpoints, err := operatorDecodeRows[OperatorCheckpoint](checkpoints)
	if err != nil {
		return detail, err
	}
	detail.Checkpoints, detail.Truncated.Checkpoints, _ = operatorPage(allCheckpoints, limit)
	events, err := tx.Query(ctx, `SELECT `+operatorEventJSON+` FROM audit_log a JOIN work_items i ON i.id = a.work_item_id WHERE i.id = $1 ORDER BY a.id DESC LIMIT $2`, id, limit+1)
	if err != nil {
		return detail, err
	}
	allEvents, err := operatorDecodeRows[OperatorEvent](events)
	if err != nil {
		return detail, err
	}
	detail.Events, detail.Truncated.Events, _ = operatorPage(allEvents, limit)
	executions, err := tx.Query(ctx, `SELECT e.id,i.team,e.actor,e.state,e.supervision,e.updated_at FROM operator_executions e JOIN work_items i ON i.id=e.work_item_id WHERE e.work_item_id=$1 ORDER BY e.created_at DESC,e.id LIMIT $2`, id, limit+1)
	if err != nil {
		return detail, err
	}
	allExecutions, err := pgx.CollectRows(executions, func(row pgx.CollectableRow) (OperatorExecutionBrief, error) {
		var b OperatorExecutionBrief
		err := row.Scan(&b.ID, &b.Team, &b.Owner, &b.State, &b.Supervision, &b.UpdatedAt)
		return b, err
	})
	if err != nil {
		return detail, err
	}
	detail.Executions, detail.Truncated.Executions, _ = operatorPage(allExecutions, limit)
	if detail.Findings, detail.Questions, detail.ReviewDisagreements, err = operatorLedger(ctx, tx, id); err != nil {
		return detail, err
	}
	if detail.EarlierAnswers, err = operatorEarlierAnswers(ctx, tx, id); err != nil {
		return detail, err
	}
	if detail.Versions, err = operatorVersions(ctx, tx, id, teams); err != nil {
		return detail, err
	}
	if detail.Messages, err = saidMessages(ctx, tx, id); err != nil {
		return detail, err
	}
	return detail, tx.Commit(ctx)
}

func (s *Store) OperatorRun(ctx context.Context, id int64, teams []string) (OperatorRun, error) {
	var run OperatorRun
	var raw []byte
	err := s.pool.QueryRow(ctx, `SELECT `+operatorRunJSON+` FROM agent_runs r JOIN work_items i ON i.id = r.work_item_id WHERE r.id = $1 AND ($2::text[] IS NULL OR i.team = ANY($2))`, id, teams).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return run, ErrOperatorNotFound
	}
	if err != nil {
		return run, err
	}
	if err := operatorDecode(raw, &run); err != nil {
		return run, err
	}
	return run, nil
}

func (s *Store) OperatorEvents(ctx context.Context, f OperatorFilter) ([]OperatorEvent, bool, error) {
	if err := validateOperatorFilter(f); err != nil {
		return nil, false, err
	}
	cursor, order := `a.id > $4`, `a.id`
	position := f.After
	if f.Desc {
		cursor, order = `($4::bigint = 0 OR a.id < $4)`, `a.id DESC`
		position = f.Before
	}
	args := []any{f.Teams, f.Team, f.WorkItemID, position, f.Limit + 1}
	person := ``
	if f.Actor != "" {
		person = ` AND a.detail ? 'attribution' AND (a.detail->'attribution'->>'actor' = $6 OR a.detail->'attribution'->>'actingUser' = $6)`
		args = append(args, f.Actor)
	}
	rows, err := s.pool.Query(ctx, `SELECT `+operatorEventJSON+` FROM audit_log a JOIN work_items i ON i.id = a.work_item_id
		WHERE ($1::text[] IS NULL OR i.team = ANY($1)) AND ($2 = '' OR i.team = $2)
		AND ($3::bigint = 0 OR i.id = $3) AND `+cursor+person+` ORDER BY `+order+` LIMIT $5`, args...)
	if err != nil {
		return nil, false, err
	}
	events, err := operatorDecodeRows[OperatorEvent](rows)
	if err != nil {
		return nil, false, err
	}
	return operatorPage(events, f.Limit)
}

func operatorStates(states []string) []string {
	if states == nil {
		return []string{}
	}
	return states
}

func validateOperatorFilter(f OperatorFilter) error {
	if f.Limit < 1 || f.Limit > 200 || f.After < 0 || f.Before < 0 || f.WorkItemID < 0 || (f.Desc && f.After != 0) || (!f.Desc && f.Before != 0) || (f.Provider == "") != (f.ExternalID == "") {
		return errors.New("invalid operator pagination")
	}
	return nil
}

func operatorDecodeRows[T any](rows pgx.Rows) ([]T, error) {
	defer rows.Close()
	values := []T{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var value T
		if err := operatorDecode(raw, &value); err != nil {
			return nil, err
		}
		values = append(values, value)
	}
	return values, rows.Err()
}

func operatorPage[T any](values []T, limit int) ([]T, bool, error) {
	more := len(values) > limit
	if more {
		values = values[:limit]
	}
	return values, more, nil
}

var operatorRunToken = regexp.MustCompile(`\b[0-9a-f]{48}\b`)
var operatorKey = regexp.MustCompile(`(?i)\b(?:sk-[A-Za-z0-9_-]{8,}|Bearer [A-Za-z0-9._~+/=-]{8,})`)

// operatorDecode reads one row Ploeg stored as JSON and leaves out what no
// reader may see. Most rows hold nothing to leave out, and reading them once
// costs a quarter of cleaning them, which decodes and encodes them again.
func operatorDecode(raw []byte, output any) error {
	if operatorHoldsNothingToClean(raw) {
		return json.Unmarshal(raw, output)
	}
	return operatorDecodeCleaned(raw, output)
}

func operatorDecodeCleaned(raw []byte, output any) error {
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return err
	}
	encoded, err := json.Marshal(operatorClean(value, ""))
	if err != nil {
		return err
	}
	return json.Unmarshal(encoded, output)
}

func operatorClean(value any, key string) any {
	switch v := value.(type) {
	case map[string]any:
		for k, item := range v {
			v[k] = operatorClean(item, k)
		}
		return v
	case []any:
		for i := range v {
			v[i] = operatorClean(v[i], key)
		}
		return v
	case string:
		v = operatorKey.ReplaceAllString(operatorRunToken.ReplaceAllString(v, "[redacted]"), "[redacted]")
		if key == "url" || key == "prUrl" || key == "links" {
			return operatorLink(v)
		}
		return v
	default:
		return value
	}
}

func OperatorCursor(id string) (int64, error) {
	if id == "" {
		return 0, nil
	}
	if len(id) > 19 || strings.Trim(id, "0123456789") != "" {
		return 0, errors.New("cursor must be a non-negative decimal identifier")
	}
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("cursor outside supported range")
	}
	return n, nil
}
