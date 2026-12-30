// Package worker is the run orchestrator that executes one claimed work
// item: claim → clone → compose prompt → mint credential → harness adapter
// run → forge-poll outcome resolution → outcome report. The harness itself
// is behind harness.Adapter (design §5); the LLM gateway is behind
// llmbroker.Broker. The worker owns everything the harness must not:
// lease renewal, git identity, credential lifecycle, and outcome ground
// truth.
package worker

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/boardview"
	"github.com/ploeg-hq/ploeg/pkg/gatewaycontract"
	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/harness/claudeplugins"
	"github.com/ploeg-hq/ploeg/pkg/harness/skills"
	"github.com/ploeg-hq/ploeg/pkg/knowledge"
	"github.com/ploeg-hq/ploeg/pkg/litellm"
	"github.com/ploeg-hq/ploeg/pkg/llmbroker"
	"github.com/ploeg-hq/ploeg/pkg/taskprompt"
	"github.com/ploeg-hq/ploeg/pkg/transcript"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// Config is the environment-derived worker configuration (parsed by
// cmd/ploeg-worker).
type Config struct {
	APIURL         string // ploegd base URL
	BootstrapToken string
	WorkerID       string
	Team           string
	// HarnessVersion is what HarnessVersion read from the Harness binary at
	// startup; "" is unknown. It rides on the claim and the Outcome Report
	// (ADR-0097).
	HarnessVersion string
	// Version is this ploeg-worker's release; it rides on every claim so
	// ploegd can refuse a release it does not serve (ADR-0134).
	Version string
	// Role is this pod's slot in a Round (PLOEG_ROLE). Empty = the pre-Shift
	// claim over queued work items; the pod shape is fixed at render time, so
	// one workload serves exactly one role.
	Role string
	// RepoOwner/RepoName/BaseBranch are the FALLBACK target, used when the
	// claimed work item resolved none. The repository is a property of the
	// work (R11), so these are deprecated per-team config on the way out —
	// not a boot requirement.
	RepoOwner  string
	RepoName   string
	BaseBranch string
	// TargetSource pins this worker to the env target when set to "env";
	// anything else prefers a resolved claim target. The per-team lever for
	// rolling the decoupling forward or back one team at a time.
	TargetSource string
	ForgeURL     string // in-cluster forge base (global today; Target carries an id, not a URL)
	DefaultForge string
	BuilderToken string // agent-builder bot token
	// ForgeTokenAccess is what BuilderToken may do on the forge
	// (PLOEG_FORGE_TOKEN_ACCESS): ForgeTokenReadOnly or ForgeTokenReadWrite.
	// A reading claim is refused unless it is ForgeTokenReadOnly.
	ForgeTokenAccess string
	WorkDir          string

	LLMBaseURL string // OpenAI-compatible base URL handed to the harness
	// CredentialGateway puts the worker in gateway mode (ADR-0197): it holds
	// no credential, claims through the gateway at APIURL, and reaches the
	// forge at GatewayForgeURL and the model at LLMBaseURL with the Run's
	// capability, which the gateway replaces with the Run's credentials.
	CredentialGateway bool
	GatewayForgeURL   string
	// GatewayMCPURL is the credential gateway's MCP route family; a Run's
	// registered MCP servers are reached only there (ADR-0199).
	GatewayMCPURL string
	// LLMKeyIsolation is KeyIsolationProxy to keep the per-Run model key out of
	// the harness behind a loopback proxy, or "" to hand the key over.
	LLMKeyIsolation string
	// ForgeTokenIsolation is ForgeTokenIsolationProxy to keep a writer's forge
	// token out of the harness behind a loopback proxy scoped to its repository.
	ForgeTokenIsolation string
	LLMModel            string   // raw model name (proxy prefixes intact), for passthrough
	LLMModels           []string // stripped model scope for credential minting
	KeyBudget           float64  // max budget (USD) for the per-run credential
	KeyTTL              time.Duration

	HarnessTimeout     time.Duration // PLOEG_HARNESS_TIMEOUT: overall bound on one harness run; 0 = none
	HarnessIdleTimeout time.Duration // PLOEG_HARNESS_IDLE_TIMEOUT: no-output bound for spawned harnesses; 0 = none

	// Toolchains are mounted language toolchains put on the harness's PATH
	// (PLOEG_TOOLCHAINS).
	Toolchains []Toolchain
	// Telemetry points the harness at an OpenTelemetry collector
	// (PLOEG_TELEMETRY); nil exports nothing.
	Telemetry *Telemetry
	// VerifyCommands are the checks a Run is told to run and a writing Run
	// is verified with afterwards (PLOEG_VERIFY_COMMANDS).
	VerifyCommands []string
	VerifyTimeout  time.Duration // PLOEG_VERIFY_TIMEOUT; 0 = DefaultVerifyTimeout
	// PathRulesLoaded is set when the harness loads the repository's rules for
	// parts of the code itself, so the prompt does not list them.
	PathRulesLoaded bool
	// RepositoryReads is what the harness takes from the clone by itself.
	RepositoryReads RepositoryReads
	// SkillDirs are the directories under the Run's HOME where the harness
	// discovers skills, besides skills.CanonicalDir.
	SkillDirs []string
	// KnowledgeDirs are OKF bundles every Run may be briefed from
	// (PLOEG_KNOWLEDGE_DIRS), besides the repository's own.
	KnowledgeDirs []string
	// RepoKnowledgeDir is the repository's own OKF bundle, relative to its
	// root (PLOEG_REPO_KNOWLEDGE_DIR); "" is DefaultRepoKnowledgeDir and "-"
	// reads none.
	RepoKnowledgeDir string
	// KnowledgeBudget bounds a knowledge pack in bytes
	// (PLOEG_KNOWLEDGE_BUDGET_BYTES); 0 is knowledge.DefaultBudgetBytes.
	KnowledgeBudget int
	// KnowledgeOutbox is where a Run's proposed learnings are written as OKF
	// bundles for review (PLOEG_KNOWLEDGE_OUTBOX); "" keeps none.
	KnowledgeOutbox string
	// Transcript records the agent's session for people to follow and ships
	// it to ploegd (PLOEG_RUN_TRANSCRIPTS, ADR-0090); TranscriptThoughts
	// includes the agent's reasoning (PLOEG_RUN_TRANSCRIPT_THOUGHTS).
	Transcript         bool
	TranscriptThoughts bool
	// HarnessOutputInLog copies everything the harness prints to the
	// worker's own stdout and stderr, and so into the pod log
	// (PLOEG_HARNESS_OUTPUT_IN_LOG). Off by default: that output carries the
	// prompt, tool output and file contents.
	HarnessOutputInLog bool
	// ClaudePlugins are the Claude Code plugins a claude-code Run installs
	// (PLOEG_CLAUDE_PLUGINS, ADR-0139); empty installs none.
	ClaudePlugins []claudeplugins.Plugin
	// PluginHookGuard is the absolute path of the program that runs a
	// plugin's hooks under the guard: this worker binary.
	PluginHookGuard string
}

// IsolationRequested reports whether either credential isolation flag keeps a
// credential behind the worker's loopback proxy.
func (c Config) IsolationRequested() bool {
	return c.LLMKeyIsolation == KeyIsolationProxy || c.ForgeTokenIsolation == ForgeTokenIsolationProxy
}

type Worker struct {
	Cfg     Config
	Log     *slog.Logger
	API     *APIClient
	Adapter harness.Adapter
	Broker  llmbroker.Broker
	// Spawner starts the harness, its verification commands and the OpenSpec
	// CLI where the harness runs; nil starts them as the worker's children.
	Spawner harness.Spawner
	// HarnessEnviron is the environment of the container the harness runs in,
	// the source of its allowlisted variables; nil is the worker's own.
	HarnessEnviron []string
	agent          observedAgent
	// pluginFetch replaces the git fetch of plugin marketplaces in tests.
	pluginFetch claudeplugins.Fetcher
	// yield is the current Run's yield signal (ADR-0142); nil outside
	// RunContext, so a Run executed directly never yields.
	yield *yieldSignal
	// RenewTicks paces lease renewal: it returns a channel that fires once
	// per renewal and a function that stops it. Nil ticks every interval on
	// the wall clock; tests drive renewal with their own channel.
	RenewTicks func(interval time.Duration) (<-chan time.Time, func())
	clock      leaseClock
}

// profiledAdapter is a harness adapter that launches one of several agent
// profiles, such as the acp adapter.
type profiledAdapter interface {
	Profile() string
}

func New(cfg Config, adapter harness.Adapter, broker llmbroker.Broker, log *slog.Logger) *Worker {
	api := &APIClient{Base: strings.TrimRight(cfg.APIURL, "/"), HC: &http.Client{Timeout: 30 * time.Second}, BootstrapToken: cfg.BootstrapToken, WorkerID: cfg.WorkerID,
		WorkerVersion: cfg.Version}
	if adapter != nil {
		api.Harness = adapter.Name()
		if p, ok := adapter.(profiledAdapter); ok {
			api.HarnessProfile = p.Profile()
		}
		api.HarnessVersion = cfg.HarnessVersion
		api.Yields = harness.AdapterYields(adapter)
	}
	api.ForgeTokenIsolation = cfg.ForgeTokenIsolation
	api.LLMKeyIsolation = cfg.LLMKeyIsolation
	if broker == nil && cfg.CredentialGateway {
		broker = gatewayBroker{api: api}
	}
	if broker == nil {
		broker = api
	}
	return &Worker{
		Cfg:     cfg,
		Log:     log,
		API:     api,
		Adapter: adapter,
		Broker:  broker,
	}
}

// The values of Config.ForgeTokenAccess.
const (
	ForgeTokenReadOnly  = "read-only"
	ForgeTokenReadWrite = "read-write"
)

// Why a run ended early. The distinction is the whole point: a lost lease
// means another worker may own the item, while a terminated pod means this
// one was taken away mid-run and nothing about the work is in doubt.
var (
	errLeaseLost  = errors.New("lease renewal failed")
	errTerminated = errors.New("pod terminated")

	errHarnessTimeout = errors.New("harness exceeded its run timeout")
)

// claimWaits are the pauses between attempts to claim while ploegd does not
// answer. An upgrade of ploegd takes seconds, and a worker that starts in them
// would fail its Job, which a cluster's own alerts then report for a day.
var claimWaits = []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second}

func (w *Worker) claim(ctx context.Context) (sent time.Time, claimed *ClaimResponse, err error) {
	for attempt := 0; ; attempt++ {
		sent = w.leaseClock().Now()
		claimed, err = w.API.Claim(w.Cfg.Team, w.Cfg.Role)
		if !errors.Is(err, errPloegdAway) || attempt == len(claimWaits) {
			return sent, claimed, err
		}
		w.Log.Warn("ploegd does not answer; asking for work again", "after", claimWaits[attempt])
		select {
		case <-ctx.Done():
			return sent, nil, err
		case <-time.After(claimWaits[attempt]):
		}
	}
}

// RunContext claims one work item and drives it to a reported outcome. A nil
// claim (empty queue) is the empty-handed convention: exit 0 (backlog #49).
// Cancelling the parent — what cmd/ploeg-worker does on SIGTERM — aborts the
// harness and still reports an outcome, which is the only thing that stops a
// killed pod from stranding its Lease for the full TTL and charging the Round
// an attempt it never spent.
//
// It returns an error that wraps ErrRunEnded when ploegd ended the Run first.
func (w *Worker) RunContext(parent context.Context) error {
	claimSent, claimed, err := w.claim(parent)
	var unsupported *UnsupportedWorkerVersion
	if errors.As(err, &unsupported) {
		w.Log.Error("ploegd does not serve this worker version; exiting without claiming again",
			"worker_version", w.Cfg.Version, "ploegd_version", unsupported.Ploegd,
			"oldest_worker", unsupported.OldestWorker, "newest_worker", unsupported.NewestWorker,
			"upgrade_first", unsupported.Upgrade)
	}
	if err != nil {
		return fmt.Errorf("claim: %w", err)
	}
	if claimed == nil {
		w.Log.Info("no claimable work item; exiting empty-handed", "role", w.Cfg.Role)
		return nil
	}
	// Downward API identity for run forensics (VIK-597). Empty when not
	// running in-cluster (dev/test). Also passed via BaseEnv to the harness.
	nodeName := os.Getenv("NODE_NAME")
	podUID := os.Getenv("POD_UID")

	item := claimed.WorkItem
	branch := claimed.Branch
	if branch == "" {
		branch = work.Branch(item)
	}
	trace := litellm.Alias(claimed.RunToken)
	configured := w.Cfg
	w.Cfg = withClaimedModel(w.Cfg, claimed.Model)
	defer func() { w.Cfg = configured }()
	unscoped := w.Log
	w.Log = runLogger(unscoped, w.Cfg.Team, claimed, trace)
	defer func() { w.Log = unscoped }()
	w.Log.Info("claimed work item",
		"harness", w.Adapter.Name(), "harness_version", w.API.HarnessVersion, "node", nodeName, "pod_uid", podUID, "writes", claimed.Writes)

	// Deliberately NOT derived from parent: the harness must die with the
	// parent, but everything after it — revoke, settle, report — has to keep
	// running on a cancelled parent or the shutdown reports nothing, which is
	// the failure this whole path exists to prevent.
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	go abortOnTermination(parent, ctx, cancel, w.Log, item.ID, claimed.Role)

	// Lease renewal at TTL/4; three consecutive failures (or a 404 = lease
	// stolen) cancel the run — another worker may own the item now.
	ttl := claimed.leaseValidity()
	if ttl <= 0 {
		ttl = time.Minute
	}
	guard := &leaseGuard{clock: w.leaseClock(), margin: leaseStopMargin(ttl), cancel: cancel, log: w.Log}
	guard.holdUntil(claimSent.Add(ttl))
	defer guard.release()
	w.yield = newYieldSignal()
	defer func() { w.yield = nil }()
	ticks, stopTicks := w.renewTicks(renewInterval(ttl))
	defer stopTicks()
	go renewLoop(ctx, cancel, w.API, claimed.RunToken, ticks, guard, ttl, w.Log, w.yield.raise)

	// From here on, every terminal path must report an outcome; failing to
	// report leaves the lease to the sweeper (recorded failed/lease expired).
	w.agent.reset()
	report := w.execute(ctx, claimed, branch, trace, nodeName, podUID)
	report.Harness = w.runHarness()
	if dropped := discardMalformedCreated(&report); dropped != nil {
		w.Log.Warn("created work items discarded before reporting", "err", dropped)
	}
	// Log before reporting: if the POST fails, the pod log is the only place
	// the run's outcome survives. It carries no text the Run wrote.
	w.Log.Info("run finished", reportLogAttrs(report)...)
	guard.startReporting()
	if err := w.API.Outcome(claimed.RunToken, report); err != nil {
		return fmt.Errorf("outcome report failed (lease left to the sweeper): %w", err)
	}
	w.Log.Info("outcome reported", reportLogAttrs(report)...)
	return nil
}

// runLogger scopes every log line of a claimed Run to the keys that join it
// across ploegd, the worker, the gateway and the log store (ADR-0076): trace
// is the gateway alias, the others name the Run's place in its Shift.
func runLogger(base *slog.Logger, team string, claimed *ClaimResponse, trace string) *slog.Logger {
	return base.With(
		"trace", trace,
		"work_item", claimed.WorkItem.ID,
		"external_id", claimed.WorkItem.ExternalID,
		"team", team,
		"role", claimed.Role,
		"shift", claimed.Shift,
		"round", claimed.Round,
	)
}

// execute runs clone → prompt → credential mint → harness adapter → PR
// detection and returns the report to submit. It never returns an error:
// every failure maps to an outcome (stuck carries the mandatory reason, R4).
// nodeName and podUID come from the downward API (VIK-597); they are embedded
// in the first checkpoint and first log line for run forensics.
func (w *Worker) execute(ctx context.Context, claimed *ClaimResponse, branch, trace, nodeName, podUID string) harness.OutcomeReport {
	item := claimed.WorkItem

	if report, refused := refuseReaderWithoutReadOnlyToken(w.Cfg, claimed); refused {
		return report
	}
	if hidden := scanWorkItemText(item); hidden.Total > 0 {
		w.Log.Info("work item text hides characters", "hidden_characters", hidden.Total)
		return hiddenUnicodeReport(hidden)
	}

	// A credential minted for THIS run (ADR-0013 tier 2) beats the shared
	// env one: it dies when the run settles, so a partitioned pod whose Lease
	// lapsed cannot keep pushing. Empty = the deployment has no forge admin
	// credential and the shared token stands.
	if w.Cfg.CredentialGateway && (!claimed.CredentialGateway || claimed.ControlToken == "") {
		return stuckReport(gatewaycontract.RefusedUnavailable,
			"this worker runs behind a credential gateway, and ploegd answered a claim the gateway did not record, so no credential can be attached for this Run. The worker never uses a credential of its own (ADR-0197)")
	}
	forgeToken := w.Cfg.BuilderToken
	if w.Cfg.CredentialGateway {
		forgeToken = claimed.ControlToken
	} else if claimed.ForgeToken != "" {
		forgeToken = claimed.ForgeToken
		// Say which one it actually is. The Static broker returns the SHARED
		// token in this same field, and logging "per-run" for it claims a
		// revocation guarantee the deployment does not have — read during an
		// audit, that is worse than saying nothing.
		if claimed.ForgeTokenPerRun {
			w.Log.Info("using a per-run forge credential minted for this run")
		} else {
			w.Log.Info("using the shared forge credential supplied by ploegd")
		}
	}

	if forgeToken == "" {
		return stuckReport("no forge credential for this run",
			"the claim carries no forge credential and this worker has no AGENT_BUILDER_TOKEN: in a release with more than one forge, "+
				"ploegd must mint one per Run (ADR-0192)")
	}

	forgeCred := &forgeCredential{token: forgeToken, log: w.Log}
	if claimed.ForgeTokenPerRun && claimed.ForgeTokenExpiresAt != nil && !w.Cfg.CredentialGateway {
		forgeCred.expiresAt = *claimed.ForgeTokenExpiresAt
		forgeCred.refresh = func(ctx context.Context) (string, time.Time, error) {
			return w.API.RefreshForgeCredential(ctx, claimed.RunToken)
		}
	}

	// Resolve the repository BEFORE touching disk: a misconfigured run must
	// park itself without leaving a clone behind.
	ref, err := resolveClaimTarget(w.Cfg, claimed, w.Log)
	if err != nil {
		return stuckReport("no repository for this work item", err.Error())
	}
	if w.Cfg.CredentialGateway {
		ref.ForgeURL = w.Cfg.GatewayForgeURL
	}
	w.Log.Info("resolved work target", "repo", ref.Owner+"/"+ref.Name, "base", ref.BaseBranch, "forge", ref.Forge, "route_rule", item.RouteRule)

	cloneDir := filepath.Join(w.Cfg.WorkDir, "vik-"+item.ExternalID)
	_ = os.RemoveAll(cloneDir)
	cloneURL, err := plainURL(ref.ForgeURL, ref.Owner, ref.Name)
	if err != nil {
		return stuckReport("invalid forge URL", err.Error())
	}
	if out, err := w.clone(ctx, ref.BaseBranch, cloneURL, cloneDir, forgeToken); err != nil {
		return cloneFailedReport(out)
	}
	identity := claimedCommitIdentity(claimed, w.Log)
	trailers := attributionTrailers(claimed.Attribution, item)
	for _, kv := range [][2]string{{"user.name", identity.name}, {"user.email", identity.email}} {
		if out, err := runGit(ctx, cloneDir, cloneURL, forgeToken, "config", kv[0], kv[1]); err != nil {
			return stuckReport("git config failed", tail(out, 2000))
		}
	}

	baseCommit := headCommit(ctx, cloneDir)
	writes := claimed.Writes || claimed.Role == ""
	var handedBack *harness.Finding
	if writes && claimed.Handback != nil && claimed.Handback.Branch != "" {
		if err := checkoutHandback(ctx, cloneDir, cloneURL, forgeToken, *claimed.Handback); err != nil {
			return stuckReport("could not check out the branch a person handed back", err.Error())
		}
		brief := handbackBriefing(ctx, cloneDir, *claimed.Handback, claimed.Round)
		handedBack = &brief
		w.Log.Info("standing on the branch a person handed back", "branch", claimed.Handback.Branch, "yielded_at", claimed.Handback.YieldedCommit)
	}
	var baseline writerBaseline
	continuesBranch, keepsMerge, landed := false, false, ""
	if writes {
		if err := trackWriterBranch(ctx, cloneDir, cloneURL, forgeToken, branch); err != nil {
			return stuckReport("could not track the writer's branch in its clone", err.Error())
		}
		if out, err := reachForkPoint(ctx, cloneDir, cloneURL, forgeToken, baseCommit, "refs/remotes/origin/"+branch, cmp.Or(ref.BaseBranch, "HEAD"), branch); err != nil {
			return historyMissingReport(branch, out)
		}
		recorded, err := recordWriterBaseline(ctx, cloneDir, cloneURL, forgeToken, branch)
		if err != nil {
			return stuckReport("could not record the commit the writer starts from", err.Error())
		}
		baseline = recorded
		continuesBranch = handedBack != nil
		if started := recorded.branch.commit; started != "" {
			read := cloneReader(ctx, cloneDir)
			switch {
			case landedOn(read, "HEAD", started):
				landed = started
			case !holdsNothingNew(read, "HEAD", started):
				continuesBranch = true
			}
			if landed == "" {
				if keepsMerge, err = holdsResolvedMerge(read, "refs/remotes/origin/"+branch, baseCommit); err != nil {
					w.Log.Warn("whether the branch holds a merge with resolved conflicts is unknown; the agent is asked to rebase", "branch", branch, "err", err)
				}
			}
		}
	}
	var reviewedCommit string
	var writerInstructions *harness.Finding
	reader := readerCheckout{dir: cloneDir, cloneURL: cloneURL}
	if !writes && branch != "" {
		if baseCommit == "" {
			return stuckReport("could not read the base branch's commit", "git rev-parse HEAD in the fresh clone named no commit")
		}
		commit, failure, failed := checkoutBranchUnderReview(ctx, w.Log, cloneDir, cloneURL, forgeToken, branch, ref.BaseBranch, claimed.PreAuthor)
		if failed {
			return failure
		}
		reviewedCommit = commit
		if reviewedCommit != "" {
			pinned, err := pinBaseInstructionFiles(ctx, cloneDir, baseCommit)
			if err != nil {
				return stuckReport("could not give the reviewer the base branch's agent instruction files", err.Error())
			}
			reader.pinned = pinned
			writerInstructions = instructionFilesBriefing(pinned, cmp.Or(ref.BaseBranch, shortCommit(baseCommit)), claimed.Round)
			w.Log.Info("reviewer reads the base branch's agent instruction files", "changed_by_writer", pinned)
		}
		w.Log.Info("reading run prepared", "on_review_branch", reviewedCommit != "", "commit", reviewedCommit,
			"pre_author", claimed.PreAuthor, "branch", branch, "base", ref.BaseBranch)
	}
	onReviewBranch := reviewedCommit != ""
	if !writes {
		reader.start = headCommit(ctx, cloneDir)
	}

	instructions, scanErr := scanInstructionFiles(cloneDir)
	w.Log.Info("scanned agent instruction files", "files", len(instructions.Files), "hidden_characters", instructions.Hidden.Total)
	if err := w.API.Checkpoint(claimed.RunToken, work.Checkpoint{Phase: "branch_created", Branch: branch, Commit: reviewedCommit, NodeName: nodeName, PodUID: podUID,
		InstructionFiles: instructions.Files}); err != nil {
		w.Log.Warn("checkpoint failed", "err", err)
	}
	if scanErr != nil {
		return stuckReport("could not verify the agent instruction files", scanErr.Error())
	}
	if instructions.Hidden.Total > 0 {
		return hiddenUnicodeReport(instructions.Hidden)
	}

	openSpecID, err := work.OpenSpecChange(item.Description)
	if err != nil {
		return stuckReport("invalid OpenSpec directive", err.Error())
	}
	var openSpec *openSpecChange
	if openSpecID != "" {
		located, err := locateOpenSpecChange(cloneDir, openSpecID)
		if err != nil {
			return stuckReport("OpenSpec change not found", err.Error())
		}
		openSpec = &located
		w.Log.Info("work item names an OpenSpec change", "change", openSpecID, "root", located.RelRoot)
	}

	spec := harness.TaskSpec{
		WorkItem:    item,
		Role:        claimed.Role,
		Repo:        ref,
		Branch:      branch,
		TraceID:     trace,
		Trailers:    trailers,
		WorkItemURL: followedAt(claimed.Attribution),
		Briefing:    withHandback(withHandback(claimed.Briefing, handedBack), writerInstructions),

		KeepsMerge:     keepsMerge,
		StartsAnew:     landed != "",
		OpensDraft:     claimed.OpenAsDraft,
		ReviewFindings: claimed.ReviewFindings,
		ActiveWork:     claimed.ActiveWork,
		Questions:      claimed.Questions,
		Instructions:   claimed.Instructions,
	}

	// A PR on this branch BEFORE the harness runs is a previous run's work:
	// the branch name is derived from the ticket, so every retry, review round
	// and persona turn reuses it. Without this snapshot a run that crashes
	// instantly would inherit the earlier PR and report pr_opened → done.
	//
	// Looked up before the prompt is composed, not after: the contract has to
	// tell a writer whether to open a PR or update the one already there.
	prior, priorErr := readChangeRequest(ref, forgeToken, branch)
	if priorErr != nil {
		if writes {
			return forgeUnreadableBeforeRun(ref, branch, priorErr)
		}
		w.Log.Warn("pre-run PR lookup failed", "err", priorErr)
	}
	priorPR := prior.URL
	if priorErr == nil && priorPR == "" && branch != "" {
		elsewhere, err := openOntoAnotherBase(ref, forgeToken, branch)
		if err != nil {
			w.Log.Warn("could not tell whether the branch has a pull request onto another base", "err", err)
		}
		if elsewhere.URL != "" {
			return otherBaseBeforeRun(ref, elsewhere)
		}
	}
	if priorPR != "" {
		w.Log.Info("branch already has an open PR", "pr", priorPR, "branch", branch)
	}

	var logTail harness.TailBuffer
	scratchDir, err := os.MkdirTemp(w.Cfg.WorkDir, "run-")
	if err != nil {
		return stuckReport("workspace scratch allocation failed", err.Error())
	}
	home := filepath.Join(scratchDir, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		return stuckReport("workspace home allocation failed", err.Error())
	}
	// Context people attached is verified and unpacked before anything else
	// reads it; a Run never starts on context it could not verify.
	var contextEnv []string
	var contextConcepts []knowledge.Source
	if len(claimed.Context) > 0 {
		contextDir := filepath.Join(scratchDir, "context")
		items, index, err := PrepareContext(ctx, w.API, claimed.RunToken, claimed.Context, contextDir)
		if err != nil {
			return stuckReport("could not verify the context people attached to the Work Item", err.Error())
		}
		spec.Context, spec.ContextIndex, spec.ContextDir = items, index, contextDir
		contextEnv = append(contextEnv, contextDirEnv+"="+contextDir)
		contextConcepts = w.contextKnowledge(contextDir)
		w.Log.Info("unpacked the context people attached", "items", len(items), "dir", contextDir)
	}
	if text, long := taskprompt.TaskTextFile(item); long {
		file := filepath.Join(scratchDir, taskTextFileName)
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			return stuckReport("could not write the Work Item's text to a file", err.Error())
		}
		spec.TaskTextFile = file
		w.Log.Info("the Work Item's text is too long for the prompt; the agent gets the whole of it as a file", "bytes", len(text), "file", file)
	}
	model := w.Cfg.LLMModel
	if len(w.Cfg.LLMModels) > 0 {
		model = w.Cfg.LLMModels[0]
	}
	if openSpec != nil {
		brief := openSpecBriefFor(ctx, w.side(), *openSpec, home)
		spec.OpenSpec = &brief
		w.Log.Info("briefed from the OpenSpec change", "change", brief.Change, "source", brief.Source, "bytes", len(brief.Brief))
	}
	planner := claimed.Planner && !writes
	skillSet, err := skills.ForRun(writes, planner)
	if !writes && !planner && item.Origin == work.OriginPullRequest {
		skillSet, err = skills.ForPullRequestReader()
	}
	if err != nil {
		return stuckReport("could not load Ploeg's skills", err.Error())
	}
	skillPaths, err := skills.Install(home, w.Cfg.SkillDirs, skillSet)
	if err != nil {
		return stuckReport("could not install Ploeg's skills", err.Error())
	}
	gatewayMCP := ""
	if w.Cfg.CredentialGateway {
		gatewayMCP = w.Cfg.GatewayMCPURL
	}
	var registry registryTools
	if w.API != nil {
		registry = loadRegistryTools(ctx, w.API, claimed.RunToken, home, w.Cfg.SkillDirs, gatewayMCP)
	}
	skillPaths = append(skillPaths, registry.SkillPaths...)
	for _, note := range registry.Notes {
		w.Log.Warn("registry tools", "note", note)
	}
	var verifyCommands []string
	var runEnv []string
	var scripts []harness.Script
	if !planner {
		verifyCommands = w.Cfg.VerifyCommands
	}
	if len(verifyCommands) > 0 {
		script, err := writeVerifyScript(scratchDir, verifyCommands)
		if err != nil {
			return stuckReport("could not write the verification script", err.Error())
		}
		runEnv = append(runEnv, verifyScriptEnv+"="+script)
		scripts = append(scripts, harness.Script{Env: verifyScriptEnv, Path: script})
	}
	var fastCheck []string
	if writes {
		fastCheck = claimed.FastCheck
	}
	if len(fastCheck) > 0 {
		script, err := writeCheckScript(scratchDir, fastCheckScriptName, fastCheck)
		if err != nil {
			return stuckReport("could not write the fast check script", err.Error())
		}
		runEnv = append(runEnv, fastCheckScriptEnv+"="+script)
		scripts = append(scripts, harness.Script{Env: fastCheckScriptEnv, Path: script})
	}
	runEnv = append(runEnv, skillsDirectoryEnv+"="+filepath.Join(home, skills.CanonicalDir))
	runEnv = append(runEnv, contextEnv...)
	leaks := leakScope{run: trace, workItem: item.ExternalID, log: w.Log, watch: newLeakWatch()}
	forgeCred.guard = func(token string) { leaks.watch.guard(credentialForgeToken, token) }
	if writes {
		canary, err := newCanaryCredential()
		if err != nil {
			return stuckReport("could not generate the Run's canary credential", err.Error())
		}
		leaks.watch.guard(credentialCanary, canary)
		leaks.watch.guard(credentialForgeToken, forgeToken)
		runEnv = append(runEnv, canaryEnv+"="+canary)
	}
	knowledgeDir := filepath.Join(scratchDir, "knowledge")
	graphs := w.readTenantKnowledge(ctx, claimed.RunToken)
	if brief := w.knowledgePack(cloneDir, item, knowledgeDir, graphs, contextConcepts...); brief != nil {
		spec.Knowledge = brief
		if len(brief.Concepts) > 0 {
			runEnv = append(runEnv, knowledgeDirEnv+"="+knowledgeDir)
			w.Log.Info("briefed from the knowledge pack", "concepts", len(brief.Concepts), "bytes", brief.Bytes, "omitted", brief.Omitted)
		}
	}
	var notesLive *liveNotes
	if graphs.on && w.API != nil {
		path := filepath.Join(scratchDir, "notes.jsonl")
		if notesLive, err = startLiveNotes(path, w.API, claimed.RunToken, leaks, w.Log); err != nil {
			w.Log.Warn("could not create the notes file; learnings ride on the outcome", "err", err)
			notesLive = nil
		} else {
			runEnv = append(runEnv, notesFileEnv+"="+path)
			defer notesLive.Close(context.WithoutCancel(ctx))
		}
	}
	var support string
	if !planner {
		support = runSupportSection(skillPaths, w.Cfg.Toolchains, verifyCommands, writes) + fastCheckSection(fastCheck)
		if !w.Cfg.PathRulesLoaded {
			rules, err := readPathRules(cloneDir)
			if err != nil {
				w.Log.Warn("could not list the repository's rules for parts of the code", "err", err)
			}
			support += pathRulesSection(rules, writes)
			w.Log.Info("listed the repository's rules for parts of the code", "rules", len(rules))
		}
		if w.Cfg.KnowledgeOutbox != "" || graphs.on {
			mode := learningsReviewed
			switch {
			case notesLive != nil:
				mode = learningsLive
			case graphs.on:
				mode = learningsOnOutcome
			}
			var invitation strings.Builder
			writeLearningsInvitation(&invitation, mode)
			if writes {
				writeLastingLessonRule(&invitation)
			}
			support += invitation.String()
		}
	}
	var open *openChanges
	if writes && claimed.OpenPullRequests && w.API != nil && w.Adapter.Name() != "claude-environment" {
		if open, err = newOpenChanges(ctx, w.API, claimed.RunToken, cloneDir, cloneURL, ref.BaseBranch, branch, forgeCred.current, w.Log); err != nil {
			w.Log.Warn("the open pull requests are not read; the Run is not fitted beside them", "err", err)
			open = nil
		}
		defer open.Close()
	}
	beside, besideSection := open.section()
	support += beside
	var board *boardWatch
	if claimed.Board != nil && w.API != nil {
		since := *claimed.Board
		since.ForgeCommit = headCommit(ctx, cloneDir)
		cp := briefedCheckpoint(branch, since.ForgeCommit, spec, graphs, writes)
		since.NotesCommit, since.ConceptsCommit = cp.Board.NotesCommit, cp.Board.ConceptsCommit
		if open != nil {
			cp.Board.Sections = append(cp.Board.Sections, besideSection)
		}
		if err := w.API.Checkpoint(claimed.RunToken, cp); err != nil {
			w.Log.Warn("briefing versions not recorded; the Run cannot be replayed", "err", err)
		}
		forge := remoteForgeHead(cloneDir, cloneURL, forgeCred.current, branch, briefedBranchHead(ctx, cloneDir, branch, since.ForgeCommit, writes), writes)
		path := filepath.Join(scratchDir, "board.md")
		if board, err = startBoardWatch(path, w.API, claimed.RunToken, forge, w.Log); err != nil {
			w.Log.Warn("could not create the board file; the Run is not caught up", "err", err)
			board = nil
		} else {
			defer board.Close()
			if w.Adapter.Name() != "claude-environment" {
				runEnv = append(runEnv, boardview.FileEnv+"="+path)
				support += boardSection(since)
			}
		}
	}
	var messages *liveMessages
	if claimed.LiveMessages && board != nil && w.Adapter.Name() != "claude-environment" {
		path := filepath.Join(scratchDir, "outbox.jsonl")
		if messages, err = newLiveMessages(path, w.API, claimed.RunToken, board, leaks, w.Log); err != nil {
			w.Log.Warn("could not create the outbox; the agent cannot talk with others", "err", err)
			messages = nil
		} else {
			runEnv = append(runEnv, work.OutboxFileEnv+"="+path)
			support += messagesSection(writes)
		}
	}
	if messages == nil && open != nil && board != nil {
		messages = tellsOnly(board, leaks, w.Log)
	}
	messages.tellOfOpen(open)
	plugins := w.installClaudePlugins(ctx, scratchDir)
	pluginDirs := claudeplugins.Dirs(plugins)
	defer w.startPluginRunIdentity(ctx, claimed, plugins).Close()
	w.Log.Info("prepared the Run's sandbox", "skills", len(skillSet), "claude_plugins", len(pluginDirs), "toolchains", len(w.Cfg.Toolchains), "verify_commands", len(verifyCommands))
	equipment := runEquipment{reads: w.Cfg.RepositoryReads, cloneDir: cloneDir, instructions: instructions.Files,
		rulesTold: w.Cfg.PathRulesLoaded || !planner, ploeg: skillSet, registry: registry.Skills, plugins: plugins}
	// The Shift's authorization is the ceiling the credential must be minted
	// at: min(roleCap, poolRemaining), computed under the Shift row lock
	// (ADR-0012). Zero = no Shift authorized this run, so the env budget
	// stands, exactly as on the pre-Shift path.
	budget := w.Cfg.KeyBudget
	if claimed.Authorized > 0 {
		budget = claimed.Authorized
	}
	spec.Limits = runLimits(w.Cfg, w.Adapter, claimed, budget)
	harnessSpec, harnessForgeToken := spec, forgeToken
	var gitEnv []string
	if writes {
		gitEnv = gitAuthenticationEnvironment(cloneURL, forgeToken)
	}
	var deliverable *deliverableFence
	if writes && item.PreparesRepository() {
		if forgeToken == "" || (w.Cfg.ForgeTokenIsolation != ForgeTokenIsolationProxy && !w.Cfg.CredentialGateway) || w.Adapter.Name() == "claude-environment" {
			return stuckReport("prepare_unsupported_for_team",
				"Ploeg enforces a prepare Run's one deliverable at the worker's forge proxy (ADR-0194): this worker hands the harness its forge token or runs it in a Claude environment, whose runner pushes on its own. Set PLOEG_FORGE_TOKEN_ISOLATION=proxy and give the writing Role a worker-run Harness")
		}
		deliverable = &deliverableFence{dir: cloneDir, cloneURL: cloneURL, branch: branch, base: ref.BaseBranch, start: baseline.start, token: forgeCred.current}
	}
	var hooksFence *repositoryHooksFence
	if writes && loadsRepositoryHooks(w.Adapter) {
		hooksFence = &repositoryHooksFence{dir: cloneDir, cloneURL: cloneURL, branch: branch, base: ref.BaseBranch, start: baseline.start, token: forgeCred.current}
	}
	endHarnessForgeAccess := func() {}
	var pushes *pushAnswers
	if writes && forgeToken != "" && w.Cfg.ForgeTokenIsolation == ForgeTokenIsolationProxy {
		var fences []contentFence
		if deliverable != nil {
			fences = append(fences, deliverable)
		}
		if hooksFence != nil {
			fences = append(fences, hooksFence)
		}
		fences = append(fences, &overwriteFence{dir: cloneDir, cloneURL: cloneURL, base: ref.BaseBranch, start: baseline.branch.commit, landed: landed, token: forgeCred.current, identity: identity})
		forgeProxy, err := startForgeTokenProxy(ref, forgeCred, forgeWriter, branch, leaks, fences...)
		if err != nil {
			return stuckReport("could not isolate the forge token", err.Error())
		}
		defer forgeProxy.close()
		endHarnessForgeAccess = forgeProxy.endHarnessAccess
		pushes = forgeProxy.pushes
		harnessSpec.Repo.ForgeURL = forgeProxy.baseURL
		harnessForgeToken = forgeProxy.placeholder
		gitEnv = forgeProxy.gitEnvironment()
		w.Log.Info("forge token isolated behind the worker's loopback proxy", "repository", ref.ProjectPath())
	}
	var undelivered func(context.Context, harness.OutcomeReport) string
	if writes && forgeToken != "" {
		undelivered = deliveryReminder{ref: ref, dir: cloneDir, cloneURL: cloneURL, branch: branch, baseline: baseline, token: forgeCred.current, pushes: pushes}.ask
	}
	env := harness.RunEnv{
		RepoDir:    cloneDir,
		ScratchDir: scratchDir,
		Prompt:     taskPrompt(harnessSpec, planner, writes, priorPR, onReviewBranch || continuesBranch) + support,
		BaseEnv:    append(append(withToolchains(harnessEnvironment(w.side().environ, home, scratchDir, writes, harnessForgeToken, w.Cfg.LLMBaseURL, harnessModelName(w.Cfg)), w.Cfg.Toolchains), runEnv...), w.runTelemetryEnvironment(claimed.Role, trace)...),
		LLM:        harness.LLMEnv{BaseURL: w.Cfg.LLMBaseURL, Model: model, TraceID: trace, MCPServers: registry.MCPServers},
		Stdout:     w.harnessOutput(os.Stdout, &logTail),
		Stderr:     w.harnessOutput(os.Stderr, &logTail),
		Checkpoint: func(cp work.Checkpoint) {
			if err := w.API.Checkpoint(claimed.RunToken, cp); err != nil {
				w.Log.Warn("checkpoint failed", "err", err)
			}
		},
		Log:           w.Log,
		IdleTimeout:   w.Cfg.HarnessIdleTimeout,
		Activity:      harness.NewActivity(),
		RemoteSession: remoteSession{api: w.API, token: claimed.RunToken},
		AgentInfo:     w.agent.observe,
		PromptStarted: func(p harness.PromptStart) {
			if err := w.API.Checkpoint(claimed.RunToken, promptStartedCheckpoint(branch, p, equipment.startedWith(w.Adapter.Name(), p.Tools))); err != nil {
				w.Log.Warn("prompt start not recorded; the Run's limits and equipment stay unknown", "err", err)
			}
		},
		CatchUp: func(ctx context.Context) string {
			messages.beforeFinish(ctx)
			return strings.TrimSpace(board.catchUp(ctx) + "\n\n" + open.beforeFinish(ctx))
		},
		Inbox:       messages.Inbox(),
		Undelivered: undelivered,
		PluginDirs:  pluginDirs,
		Spawner:     w.side().spawner,
		Yield:       w.yield.channel(),
		Writes:      writes,
		Scripts:     scripts,
	}

	env.BaseEnv = append(env.BaseEnv, gitEnv...)
	env.Transcript = w.startTranscript(claimed, leaks.watch)
	defer closeTranscript(env.Transcript)

	if writes {
		messages.watchCheckout(checkoutEdits{dir: cloneDir, base: ref.BaseBranch, start: baseline.start})
	}
	open.start()
	messages.start(env.Transcript)
	started := time.Now()
	w.Log.Info("starting headless harness run", "harness", w.Adapter.Name(), "cwd", cloneDir,
		"role", claimed.Role, "budget_usd", budget, "briefing", len(claimed.Briefing))
	report, mintErr, runErr := runWatchedAgent(ctx, w.Log, w.Broker, w.Adapter, harnessSpec, env, llmbroker.MintRequest{
		RunToken:  claimed.RunToken,
		BudgetUSD: budget,
		Models:    w.Cfg.LLMModels,
		TTL:       w.Cfg.KeyTTL,
	}, runTimeout(w.Cfg, claimed), w.Cfg.LLMKeyIsolation, leaks.watch)
	endHarnessForgeAccess()
	if err := w.side().spawner.KillAll(context.WithoutCancel(ctx)); err != nil {
		w.Log.Warn("could not end the processes the harness left behind", "err", err)
	}
	messages.Close(context.WithoutCancel(ctx))
	env.Transcript.Stage(harnessFinished(w.Adapter.Name(), report, mintErr, runErr))
	closeTranscript(env.Transcript)
	notesLive.Close(context.WithoutCancel(ctx))
	board.Close()
	board.finish(context.WithoutCancel(ctx))
	if mintErr != nil {
		return mintFailedReport(mintErr)
	}

	forgeToken = forgeCred.current(context.WithoutCancel(ctx))
	if errors.Is(runErr, harness.ErrYielded) {
		return w.yielded(ctx, report, yieldCheck{writes: writes, dir: cloneDir, cloneURL: cloneURL, token: forgeToken, branch: branch,
			baseline: baseline, leaks: leaks, trace: trace, reference: work.Reference(item), identity: identity, trailers: trailers, deliverable: deliverable, hooks: hooksFence}, ref, prior, priorErr)
	}
	// The PR is the ground truth (git/forge state stays the durable medium).
	after, prErr := readChangeRequest(ref, forgeToken, branch)
	if prErr != nil {
		w.Log.Warn("PR lookup failed", "err", prErr)
	}
	prURL := after.URL
	report.StuckReason = string(redactedOutput([]byte(report.StuckReason), leaks.watch))
	headByOther := prErr == nil && writes && pushes.headByOther(after.HeadSHA, prior.HeadSHA, baseline.branch.commit)
	saidLast := redactedOutput(logTail.Bytes(), leaks.watch)
	final := resolveOutcome(w.Adapter.Name(), report, runErr, context.Cause(ctx), prURL, samePullRequest(prior, after),
		item.Title, branch, saidLast, w.Adapter.ExpectsLLM(), writes)
	delivery := deliveryCheck{
		writes: writes, dir: cloneDir, cloneURL: cloneURL, token: forgeToken, branch: branch, baseline: baseline, prErr: prErr,
		pushRefusal:      string(redactedOutput([]byte(pushes.lastRefusal()), leaks.watch)),
		onlyOthersPushed: headByOther && pushes.sentNothing(),
	}
	if writes && prErr == nil && prURL == "" {
		if elsewhere, err := openOntoAnotherBase(ref, forgeToken, branch); err == nil && elsewhere.URL != "" {
			delivery.otherBase = describeOtherBase(elsewhere, ref)
		}
	}
	if samePullRequest(prior, after) {
		final = creditPushToOpenPullRequest(context.WithoutCancel(ctx), final, delivery, updatedPullRequest(item.Title, branch, prURL))
	}
	final = withReviewedCommit(final, branch, prURL, reviewedCommit)
	final = deliverable.checkDelivered(final, after.HeadSHA)
	final = hooksFence.checkDelivered(final, after.HeadSHA)
	final = guardUnpublishedWork(context.WithoutCancel(ctx), final, delivery)
	if w.Adapter.Name() != "claude-environment" { // its checkout is on the runner, where the worker cannot look
		final = parkUnchangedTimeout(context.WithoutCancel(ctx), final, delivery, failureText(report, saidLast))
	}
	if !writes {
		disowned, err := disownReaderChanges(context.WithoutCancel(ctx), final, reader)
		if err != nil {
			w.Log.Warn("could not compare the reader's clone with the commit it read", "err", err)
		}
		final = disowned
	}
	if openSpec != nil && openSpecGateApplies(final, writes, onReviewBranch) {
		gate := runOpenSpecGate(ctx, w.side(), *openSpec, cloneURL, forgeToken, branch)
		w.Log.Info("OpenSpec gate", "change", openSpec.ID, "ran", gate.Ran, "passed", gate.Passed)
		final = applyOpenSpecGate(final, openSpec.ID, gate, writes)
	}
	checkEnv := withToolchains(harnessEnvironment(w.side().environ, home, scratchDir, false, "", w.Cfg.LLMBaseURL, harnessModelName(w.Cfg)), w.Cfg.Toolchains)
	if writes && verifiesOutcome(final.Outcome) && ctx.Err() == nil {
		synced := syncWithBase(ctx, w.side(), baseCandidate{
			pushedCandidate: pushedCandidate{dir: filepath.Join(w.Cfg.WorkDir, "rebase-vik-"+item.ExternalID), cloneURL: cloneURL, token: forgeToken,
				branch: branch, commit: after.HeadSHA},
			base:     syncBase(after, ref, deliverable),
			identity: identity,
		}, checkEnv, fastCheck, w.Cfg.VerifyTimeout)
		w.Log.Info("brought the pull request up to date with its base", "result", string(synced.result), "base", synced.base,
			"base_commit", synced.baseCommit, "head", synced.head, "pushed", synced.pushed, "conflicts", synced.conflicts,
			"fast_check", synced.fastCheck != nil, "reason", synced.reason)
		final = withBaseSync(final, synced)
		if synced.pushed != "" {
			after = afterBaseSync(ref, forgeToken, branch, after, synced.pushed)
		}
	}
	final.Delivery = observedDelivery(ref, branch, prior, after, errors.Join(priorErr, prErr))
	final.Delivery.HeadByOther = headByOther
	nameCommitRead(final.Delivery, reviewedCommit)
	final = open.atDelivery(ctx, final)
	if writes && len(verifyCommands) > 0 && verifiesOutcome(final.Outcome) && ctx.Err() == nil {
		v := verifyPushedCommit(ctx, w.side(), pushedCandidate{
			dir: filepath.Join(w.Cfg.WorkDir, "verify-vik-"+item.ExternalID), cloneURL: cloneURL, token: forgeToken,
			branch: branch, commit: after.HeadSHA,
		}, checkEnv, verifyCommands, w.Cfg.VerifyTimeout)
		failedCheck, failed := v.failed()
		w.Log.Info("verified the pushed commit", "commit", v.Commit, "expected", after.HeadSHA, "fresh", v.Fresh,
			"failed", failed, "failed_check", failedCheck.Command, "stopped", v.Stopped)
		final = withVerification(final, v)
	}
	scanCtx, cancelScan := context.WithTimeout(context.WithoutCancel(ctx), leakScanTimeout)
	defer cancelScan()
	final = guardCredentialLeaks(scanCtx, final, leaks, pushedCommitScan{
		dir: cloneDir, cloneURL: cloneURL, token: forgeToken, branch: branch, start: baseline.start, publishedBefore: baseline.branch,
	}, writes)
	if notesLive != nil && stopNoteFor(final) {
		note := stopNote(final, env.Transcript.Progress(), time.Since(started), branch, prURL != "")
		sendStopNote(context.WithoutCancel(ctx), w.API, claimed.RunToken, leaks, w.Log, note)
	}
	return w.keepLearnings(final, trace, work.Reference(item))
}

// transcriptCloseTimeout bounds how long the last transcript batch may delay
// the Run's outcome.
const transcriptCloseTimeout = 10 * time.Second

// startTranscript starts recording the Run's transcript, or returns nil when
// the worker records none (ADR-0090).
func (w *Worker) startTranscript(claimed *ClaimResponse, leaks *leakWatch) *transcript.Recorder {
	if !w.Cfg.Transcript {
		return nil
	}
	token := claimed.RunToken
	rec := transcript.New(func(ctx context.Context, entries []transcript.Entry) error {
		return w.API.Transcript(ctx, token, entries)
	}, transcript.Options{Thoughts: w.Cfg.TranscriptThoughts, Secrets: leaks.values, Log: w.Log})
	role := claimed.Role
	if role == "" {
		role = "default"
	}
	rec.Stage(fmt.Sprintf("Harness %s started for role %s", w.Adapter.Name(), role))
	return rec
}

func closeTranscript(rec *transcript.Recorder) {
	ctx, cancel := context.WithTimeout(context.Background(), transcriptCloseTimeout)
	defer cancel()
	rec.Close(ctx)
}

// harnessFinished says in one sentence how the harness ended.
func harnessFinished(name string, report harness.OutcomeReport, mintErr, runErr error) string {
	switch {
	case mintErr != nil:
		return "The harness did not start: the Run's model key could not be minted"
	case runErr != nil:
		return fmt.Sprintf("Harness %s ended with an error: %v", name, runErr)
	case report.Outcome != "":
		return fmt.Sprintf("Harness %s finished: %s", name, report.Outcome)
	default:
		return fmt.Sprintf("Harness %s finished; the pull request decides the outcome", name)
	}
}

// runAgent mints the per-run credential, runs the harness adapter, and
// revokes the credential on every return path (deferred). Returns the
// adapter's report, a mint error (nothing ran), and the run error.
func runAgent(ctx context.Context, log *slog.Logger, broker llmbroker.Broker, adapter harness.Adapter,
	spec harness.TaskSpec, env harness.RunEnv, req llmbroker.MintRequest, limit time.Duration, isolation string) (report harness.OutcomeReport, mintErr, runErr error) {
	return runWatchedAgent(ctx, log, broker, adapter, spec, env, req, limit, isolation, nil)
}

func runWatchedAgent(ctx context.Context, log *slog.Logger, broker llmbroker.Broker, adapter harness.Adapter,
	spec harness.TaskSpec, env harness.RunEnv, req llmbroker.MintRequest, limit time.Duration, isolation string, leaks *leakWatch) (report harness.OutcomeReport, mintErr, runErr error) {

	mintCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	cred, err := broker.Mint(mintCtx, req)
	cancel()
	if err != nil {
		return harness.OutcomeReport{}, err, nil
	}
	leaks.guard(credentialModelKey, cred.APIKey)
	if cred.APIKey != "" {
		log.Info("minted per-run key", "trace", cred.Alias)
	}

	// Deferred revoke on EVERY return path (agent success, agent error,
	// context cancel). The gateway TTL is the backstop, never the mechanism.
	defer func() {
		revokeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := broker.Revoke(revokeCtx, cred); err != nil {
			log.Warn("revoke per-run key failed", "err", err, "trace", cred.Alias)
		} else if cred.APIKey != "" {
			log.Info("revoked per-run key", "trace", cred.Alias)
		}
	}()

	harnessKey := cred.APIKey
	lastCall := newLastModelCall()
	switch {
	case isolation == KeyIsolationProxy && cred.APIKey != "":
		proxy, err := startLLMKeyProxy(env.LLM.BaseURL, cred.APIKey, env.Activity, proxyRun{trace: cred.Alias, log: log})
		if err != nil {
			return harness.OutcomeReport{}, fmt.Errorf("isolate the per-run key: %w", err), nil
		}
		defer proxy.close()
		harnessKey = proxy.placeholder
		lastCall = proxy.lastCall
		env.LLM.BaseURL = proxy.baseURL
		env.BaseEnv = withEnv(env.BaseEnv, "LLM_BASE_URL", proxy.baseURL)
		log.Info("per-run key isolated behind the worker's loopback proxy", "trace", cred.Alias)
	case env.IdleTimeout > 0 && env.Activity != nil && env.LLM.BaseURL != "":
		proxy, err := startLLMObserver(env.LLM.BaseURL, env.Activity)
		if err != nil {
			log.Warn("model traffic will not count as harness activity", "err", err, "trace", cred.Alias)
			break
		}
		defer proxy.close()
		lastCall = proxy.lastCall
		env.LLM.BaseURL = proxy.baseURL
		env.BaseEnv = withEnv(env.BaseEnv, "LLM_BASE_URL", proxy.baseURL)
	}
	env.LLM.APIKey = harnessKey
	if len(cred.MCPAccessGroups) > 0 && harnessKey != "" && env.LLM.BaseURL != "" {
		env.LLM.MCPURL, env.LLM.MCPAccessGroups = gatewayMCPURL(env.LLM.BaseURL), cred.MCPAccessGroups
		log.Info("gateway MCP tools granted to the Run", "trace", cred.Alias, "groups", cred.MCPAccessGroups)
	}
	env.BaseEnv = append(env.BaseEnv, "LLM_TRACE_ID="+spec.TraceID)
	if harnessKey != "" {
		env.BaseEnv = append(env.BaseEnv, "LLM_API_KEY="+harnessKey)
	}

	report, runErr = runBounded(ctx, adapter, spec, env, limit)
	last := lastCall.failed()
	report = blameModelFailure(report, adapter.Name(), last)
	if last.reason == work.FailureInfraLLM && (errors.Is(runErr, harness.ErrIdle) || errors.Is(runErr, errHarnessTimeout)) {
		runErr = modelOutageError{stop: runErr, cause: last.cause}
	}

	if m, ok := broker.(llmbroker.Metered); ok && cred.APIKey != "" {
		observeCtx, observeCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer observeCancel()
		if spend, err := observeSpend(observeCtx, m, cred, log); err != nil {
			log.Warn("gateway spend observation unavailable", "err", err, "trace", cred.Alias)
		} else {
			report.Usage = withObservedSpend(report.Usage, spend, lastCall.anyAnswered())
			log.Info("observed provisional run cost", "trace", cred.Alias, "cost_usd", spend)
		}
	}
	return report, nil, runErr
}

// withObservedSpend adds what the gateway charged to what the harness reported.
//
// A charge of nothing does not say that the Run made no model calls. A model
// without a price costs nothing, and a gateway can book its charges later. So
// when the model did answer and the harness reported no usage, the usage stays
// unknown: nil, which noLLMTraffic never reads as "none".
func withObservedSpend(usage *harness.Usage, spend float64, modelAnswered bool) *harness.Usage {
	if usage == nil && spend == 0 && modelAnswered {
		return nil
	}
	if usage == nil {
		usage = &harness.Usage{}
	}
	usage.CostUSD = spend
	return usage
}

// gatewayMCPURL is the model gateway's MCP endpoint: its root, the
// OpenAI-compatible base URL without the /v1 suffix, plus /mcp. The worker's
// loopback proxies forward the path unchanged, so this holds for a proxied
// base URL too.
func gatewayMCPURL(baseURL string) string {
	return gatewayRoot(baseURL) + "/mcp"
}

func runBounded(ctx context.Context, adapter harness.Adapter, spec harness.TaskSpec, env harness.RunEnv, limit time.Duration) (harness.OutcomeReport, error) {
	if limit <= 0 {
		return adapter.Run(ctx, spec, env)
	}
	runCtx, cancel := context.WithTimeoutCause(ctx, limit, errHarnessTimeout)
	defer cancel()
	report, err := adapter.Run(runCtx, spec, env)
	if errors.Is(context.Cause(runCtx), errHarnessTimeout) {
		return report, fmt.Errorf("%w after %s: %v", errHarnessTimeout, limit, err)
	}
	return report, err
}

func observeSpend(ctx context.Context, m llmbroker.Metered, cred llmbroker.Credential, log *slog.Logger) (float64, error) {
	const (
		every  = 2 * time.Second
		budget = 20 * time.Second
	)
	deadline := time.Now().Add(budget)

	readCtx, cancel := context.WithTimeout(ctx, budget+10*time.Second)
	defer cancel()

	prev, err := m.Spend(readCtx, cred)
	if err != nil {
		return 0, err
	}
	for time.Now().Before(deadline) {
		select {
		case <-readCtx.Done():
			return prev, nil
		case <-time.After(every):
		}
		cur, err := m.Spend(readCtx, cred)
		if err != nil {
			// A transient read failure should not throw away a good figure.
			log.Debug("spend re-read failed, keeping previous", "err", err)
			return prev, nil
		}
		if cur == prev {
			return cur, nil
		}
		prev = cur
	}
	return prev, nil
}

// noLLMTraffic reports whether usage telemetry proves the run made no LLM
// calls at all. Zero cost ALONE is not that proof: ACP agents report token
// counts without a cost (UsageUpdate.cost is optional in the protocol), so
// keying VIK-586 on cost alone would relabel a genuine agent error as an
// infra failure. nil usage means "unknown", never "none".
func noLLMTraffic(u *harness.Usage) bool {
	return u != nil && u.CostUSD == 0 && u.InputTokens == 0 && u.OutputTokens == 0 && !u.HasActivity()
}

// resolveOutcome is the orchestrator's outcome precedence (design §5):
// a NEW PR on the branch always wins; then a valid structured harness
// report; then the exit-code heuristics. Usage from the harness report is
// preserved regardless of which branch decides.
//
// prExisted says a PR was already open on this branch before the harness
// ran. The branch is derived from the ticket, so retries, review rounds and
// persona turns all reuse it — without this flag a run that crashed
// instantly would inherit its predecessor's PR and report pr_opened, marking
// the item done on work it never did.
//
// expectsLLM is true for LLM-driven adapters (openhands, claude-code) —
// used by the VIK-586 heuristic: an LLM adapter that produced no LLM
// traffic at all maps to failed/infra_llm; exec adapters and unknown
// telemetry keep the default no_change_needed so exec-harness smoke runs do
// not burn attempts.
//
// The adapter's delivery claims are always discarded (ADR-0059): a pr_opened
// or pr_updated outcome, links, a checkpoint, a verification and a delivery
// are the worker's to set from what it read on the forge.
func resolveOutcome(adapterName string, report harness.OutcomeReport, runErr, ctxErr error,
	prURL string, prExisted bool, itemTitle, branch string, logTail []byte, expectsLLM, writes bool) harness.OutcomeReport {

	report = withoutDeliveryClaims(report)
	resolved := func(r harness.OutcomeReport) harness.OutcomeReport {
		if r.Usage == nil {
			r.Usage = report.Usage
		}
		if r.CreatedWorkItems == nil {
			r.CreatedWorkItems = report.CreatedWorkItems
		}
		if r.Learnings == nil {
			r.Learnings = report.Learnings
		}
		if r.Problem == "" && r.Solution == "" {
			r.Problem, r.Solution = report.Problem, report.Solution
		}
		if r.FindingItems == nil {
			r.FindingItems = report.FindingItems
		}
		if r.FindingAnswers == nil {
			r.FindingAnswers = report.FindingAnswers
		}
		if r.Questions == nil {
			r.Questions = report.Questions
		}
		if r.QuestionAnswers == nil {
			r.QuestionAnswers = report.QuestionAnswers
		}
		if r.CommentAnswers == nil {
			r.CommentAnswers = report.CommentAnswers
		}
		return r
	}
	switch {
	case prURL != "" && !prExisted:
		opened := harness.OutcomeReport{
			Outcome:    work.OutcomePROpened,
			Summary:    "Opened a pull request for " + itemTitle,
			Links:      []string{prURL},
			Checkpoint: &work.Checkpoint{Phase: "pr_opened", Branch: branch, PRURL: prURL},
		}
		if runErr != nil {
			reason, note := lateFailure(runErr, ctxErr)
			opened.Summary += note
			opened.StuckReason = failureText(report, logTail)
			opened.FailureReason = string(reason)
		} else if report.Outcome == work.OutcomeFailed {
			opened.Summary += ", then " + report.Summary
			opened.FailureReason = report.FailureReason
		}
		return resolved(opened)
	case errors.Is(runErr, errHarnessTimeout) || errors.Is(runErr, harness.ErrIdle):
		var links []string
		if prURL != "" {
			links = []string{prURL}
		}
		return resolved(harness.OutcomeReport{
			Outcome:       work.OutcomeFailed,
			Summary:       adapterName + " run was stopped: " + runErr.Error(),
			Links:         links,
			FailureReason: string(stopReason(runErr)),
		})
	case report.Outcome.Valid() && !failedBecauseStopped(report, runErr, ctxErr):
		if report.Outcome == work.OutcomeStuck && report.StuckReason == "" {
			report.StuckReason = tail(logTail, 2000) // R4: stuck always carries a reason
		}
		// A structured report says what the agent DID, not where the work
		// lives — an agent is never given the pull request URL and must not be
		// trusted to assert one. Ploeg polled the forge and knows, so it fills
		// the gap it left.
		//
		// Without this, a READING Run that correctly wrote a drop box returned
		// a report with no link, while one that returned nothing got a link
		// from the reader branch below. publishRound finds the pull request by
		// scanning reported links, so a review-only Shift published its
		// findings nowhere — the reviewer worked and no one could read it.
		if len(report.Links) == 0 && prURL != "" {
			report.Links = []string{prURL}
		}
		// VIK-586: LLM adapter that made no LLM calls → infra_llm failure.
		// An adapter that already classified the failure is trusted over the
		// heuristic — a structured taxonomy beats an inference.
		if report.Outcome == work.OutcomeFailed && expectsLLM &&
			report.FailureReason == "" && noLLMTraffic(report.Usage) {
			report.FailureReason = string(work.FailureInfraLLM)
			if refused, ok := sharedBudgetRefusal(adapterName, logTail); ok {
				report.FailureReason = refused.FailureReason
				report.Summary = refused.Summary
				if report.StuckReason == "" {
					report.StuckReason = refused.StuckReason
				}
			}
		}
		return report
	case runErr == nil && prURL != "" && !writes:
		// A READER standing on the writer's branch finds the writer's PR. It
		// did not push it — it cannot push at all — so crediting it with
		// pr_updated would record work that never happened, and on a plan
		// whose last Round is a review that is every successful Shift.
		return resolved(harness.OutcomeReport{
			Outcome:    work.OutcomeNoChangeNeeded,
			Summary:    "Read the change for " + itemTitle,
			Links:      []string{prURL},
			Findings:   report.Findings,
			Verdict:    report.Verdict,
			Checkpoint: &work.Checkpoint{Phase: "reviewed", Branch: branch, PRURL: prURL},
		})
	case runErr == nil && prURL != "":
		// The PR predates this run and the harness exited cleanly: it pushed
		// to an existing PR (a retry, a review round, or the next persona).
		return resolved(updatedPullRequest(itemTitle, branch, prURL))
	case runErr == nil:
		// nil Usage = no telemetry = UNKNOWN → keep no_change_needed (VIK-586).
		if expectsLLM && noLLMTraffic(report.Usage) {
			if refused, ok := sharedBudgetRefusal(adapterName, logTail); ok {
				return resolved(refused)
			}
			return resolved(harness.OutcomeReport{
				Outcome:       work.OutcomeFailed,
				Summary:       adapterName + " run finished with zero LLM spend and no PR — likely LLM infra failure",
				FailureReason: string(work.FailureInfraLLM),
			})
		}
		return resolved(harness.OutcomeReport{
			Outcome: work.OutcomeNoChangeNeeded,
			Summary: "Finished without opening a pull request",
		})
	case errors.Is(ctxErr, errTerminated):
		// R2: an eviction should not need a person. `failed` is the sweeper's
		// own verdict for a pod that stopped renewing, and it is retryable by
		// construction — `stuck` would demand a human for a machine's doing.
		// Reporting it at all is the point: the Round reopens now instead of
		// fifteen minutes later, and it reopens knowing why.
		return resolved(harness.OutcomeReport{
			Outcome:       work.OutcomeFailed,
			Summary:       adapterName + " run was terminated mid-run (pod shutdown)",
			FailureReason: string(work.FailureInfraNode),
		})
	case ctxErr != nil:
		var links []string
		if prURL != "" {
			links = []string{prURL}
		}
		return resolved(harness.OutcomeReport{
			Outcome:       work.OutcomeFailed,
			Summary:       adapterName + " run was cancelled: lease renewal failed, so another worker may own the Work Item",
			Links:         links,
			FailureReason: string(work.FailureLeaseLost),
		})
	default:
		// The run failed. A pre-existing PR is carried in Links for the
		// reviewer's convenience but must NOT read as this run's success.
		var links []string
		if prURL != "" {
			links = []string{prURL}
		}
		if expectsLLM && noLLMTraffic(report.Usage) {
			if refused, ok := sharedBudgetRefusal(adapterName, logTail); ok {
				refused.Links = links
				return resolved(refused)
			}
		}
		failed := harness.OutcomeReport{
			Outcome:     work.OutcomeStuck,
			Summary:     adapterName + " run failed",
			StuckReason: failureText(report, logTail),
			Links:       links,
		}
		if reason := harness.KilledReason(runErr); reason != "" {
			failed.Summary = adapterName + " run was killed before it finished"
			failed.StuckReason = strings.TrimSpace(reason + "\n\n" + failed.StuckReason)
		}
		r := resolved(failed)
		r.FailureReason = string(work.FailureAgentError)
		return r
	}
}

// failedBecauseStopped reports whether a harness that says it failed was ended
// from outside, so that the stop explains the failure and not the harness.
func failedBecauseStopped(report harness.OutcomeReport, runErr, ctxErr error) bool {
	return report.Outcome == work.OutcomeFailed && runErr != nil && ctxErr != nil
}

// failureText is why a Run failed: the adapter's own account of it, else the
// end of what the harness printed.
func failureText(report harness.OutcomeReport, logTail []byte) string {
	if said := strings.TrimSpace(report.StuckReason); said != "" {
		return tail([]byte(said), 2000)
	}
	return tail(logTail, 2000)
}

func updatedPullRequest(itemTitle, branch, prURL string) harness.OutcomeReport {
	return harness.OutcomeReport{
		Outcome:    work.OutcomePRUpdated,
		Summary:    "Updated the pull request for " + itemTitle,
		Links:      []string{prURL},
		Checkpoint: &work.Checkpoint{Phase: "pr_updated", Branch: branch, PRURL: prURL},
	}
}

func discardMalformedCreated(report *harness.OutcomeReport) error {
	err := harness.ValidateCreatedWorkItems(report.CreatedWorkItems)
	if err == nil {
		return nil
	}
	n := len(report.CreatedWorkItems)
	report.CreatedWorkItems = nil
	report.Summary = strings.TrimSpace(report.Summary + fmt.Sprintf(" [%d created Work Items discarded: %v]", n, err))
	return err
}

func refuseReaderWithoutReadOnlyToken(cfg Config, claimed *ClaimResponse) (harness.OutcomeReport, bool) {
	if claimed.Role == "" || claimed.Writes || cfg.ForgeTokenAccess == ForgeTokenReadOnly || claimed.ForgeTokenPerRun {
		return harness.OutcomeReport{}, false
	}
	access := cfg.ForgeTokenAccess
	if access == "" {
		access = "unset"
	}
	return stuckReport("reading Run refused: no read-only forge token",
		fmt.Sprintf("role %q reads, but this worker's forge token is not read-only (PLOEG_FORGE_TOKEN_ACCESS=%s). "+
			"A reader must never hold the read-write token (ADR-0013 tier 1); set executor.<forge>.readTokenSecret "+
			"and redeploy the chart", claimed.Role, access)), true
}

// lateFailure classifies what ended a Run after it had already opened its
// pull request. The outcome stays pr_opened; only the failure is recorded.
func lateFailure(runErr, ctxErr error) (reason work.FailureReason, note string) {
	switch {
	case errors.Is(runErr, harness.ErrIdle), errors.Is(runErr, errHarnessTimeout):
		return stopReason(runErr), ", then was stopped: " + runErr.Error()
	case errors.Is(ctxErr, errTerminated):
		return work.FailureInfraNode, ", then was terminated mid-run (pod shutdown)"
	case ctxErr != nil:
		return work.FailureLeaseLost, ", then lost its lease"
	case harness.KilledReason(runErr) != "":
		return work.FailureAgentError, ", then was killed before finishing, most often for lack of memory"
	default:
		return work.FailureAgentError, ", then exited with an error before finishing"
	}
}

// stopReason names why a watchdog stopped the harness.
func stopReason(runErr error) work.FailureReason {
	var outage modelOutageError
	switch {
	case errors.As(runErr, &outage):
		return work.FailureInfraLLM
	case errors.Is(runErr, harness.ErrIdle):
		return work.FailureIdle
	}
	return work.FailureTimeout
}

func stuckReport(summary, reason string) harness.OutcomeReport {
	return harness.OutcomeReport{Outcome: work.OutcomeStuck, Summary: summary, StuckReason: reason}
}

// abortOnTermination cancels the run with errTerminated when the parent
// context goes away — the pod is being shut down. It is renewLoop's sibling:
// both watch for a reason to stop, and both name the reason, because the name
// is what decides whether the Round retries or a person gets called.
func abortOnTermination(parent, runCtx context.Context, cancel context.CancelCauseFunc,
	log *slog.Logger, workItemID, role string) {
	select {
	case <-parent.Done():
		log.Warn("termination signalled; aborting the harness and reporting",
			"work_item", workItemID, "role", role)
		cancel(errTerminated)
	case <-runCtx.Done():
	}
}

func withClaimedModel(cfg Config, model string) Config {
	if model == "" {
		return cfg
	}
	prefix := ""
	if scope := ModelList(cfg.LLMModel); len(scope) == 1 {
		prefix = strings.TrimSuffix(cfg.LLMModel, scope[0])
	}
	cfg.LLMModel = prefix + model
	cfg.LLMModels = []string{model}
	return cfg
}

// ModelList returns a singleton slice containing model (with common proxy
// prefixes stripped), or nil if empty. LiteLLM rejects '/' in a key's model
// scope, so the prefix the router uses must go.
func ModelList(model string) []string {
	if model == "" {
		return nil
	}
	for _, prefix := range []string{"litellm_proxy/", "openai/"} {
		if after, ok := strings.CutPrefix(model, prefix); ok {
			model = after
			break
		}
	}
	return []string{model}
}

func tail(b []byte, n int) string {
	if len(b) > n {
		b = b[len(b)-n:]
	}
	return string(b)
}
