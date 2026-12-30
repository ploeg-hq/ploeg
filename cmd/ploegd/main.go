// ploegd is Ploeg's single daemon: webhook ingest, provider SPI host,
// lease manager, outcome ingestion. Prototype: Vikunja ingest + run API +
// expiry sweeper over Postgres.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/config"
	"github.com/ploeg-hq/ploeg/pkg/forgebroker"
	"github.com/ploeg-hq/ploeg/pkg/httpapi"
	"github.com/ploeg-hq/ploeg/pkg/litellm"
	"github.com/ploeg-hq/ploeg/pkg/llmbroker"
	"github.com/ploeg-hq/ploeg/pkg/plan"
	"github.com/ploeg-hq/ploeg/pkg/premise"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/provider/clickup"
	"github.com/ploeg-hq/ploeg/pkg/provider/forgejo"
	"github.com/ploeg-hq/ploeg/pkg/provider/gitlab"
	"github.com/ploeg-hq/ploeg/pkg/provider/vikunja"
	"github.com/ploeg-hq/ploeg/pkg/secretstore"
	"github.com/ploeg-hq/ploeg/pkg/shiftengine"
	"github.com/ploeg-hq/ploeg/pkg/spendcap"
	"github.com/ploeg-hq/ploeg/pkg/store"
)

var version = "0.0.0-dev"

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, log); err != nil {
		log.Error("ploegd exiting", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, log *slog.Logger) error {
	return runWithSecretStore(ctx, log, secretStore)
}

func runWithSecretStore(ctx context.Context, log *slog.Logger, openSecretStore func(*slog.Logger, secretStoreEnv) (secretstore.Store, error)) error {
	registerReferenceNamers()
	dbURL := os.Getenv("PLOEG_DATABASE_URL")
	if dbURL == "" {
		return errors.New("PLOEG_DATABASE_URL is required")
	}
	listen := envOr("PLOEG_LISTEN", ":8080")
	leaseTTL := durationOr("PLOEG_LEASE_TTL", 60*time.Second)
	sweepEvery := durationOr("PLOEG_SWEEP_INTERVAL", 15*time.Second)
	settleAfter := durationOr("PLOEG_LLM_SETTLE_AFTER", 15*time.Minute)
	correctionWindow := durationOr("PLOEG_LLM_CORRECTION_WINDOW", 24*time.Hour)
	if correctionWindow < 0 {
		return errors.New("PLOEG_LLM_CORRECTION_WINDOW must not be negative")
	}
	reviewEvery := durationOr("PLOEG_REVIEW_RECONCILE_INTERVAL", 10*time.Minute)

	poolCfg, err := poolConfigFromEnv()
	if err != nil {
		return err
	}

	gate := newBootGate()
	server, err := listenEarly(listen, gate)
	if err != nil {
		return fmt.Errorf("PLOEG_LISTEN %s: %w", listen, err)
	}
	defer server.abort()
	log.Info("ploegd listening; not ready until boot completes", "version", version, "addr", listen)

	gate.enter("waiting for the database")
	st, err := store.New(ctx, dbURL, poolCfg)
	if err != nil {
		return err
	}
	defer st.Close()
	// The database may still be bootstrapping when ploegd starts (fresh CNPG
	// cluster, compose cold start); retry instead of crash-looping.
	for deadline := time.Now().Add(2 * time.Minute); ; {
		if err = st.Ping(ctx); err == nil {
			break
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return fmt.Errorf("database unreachable after retries: %w", err)
		}
		log.Warn("database not ready; retrying", "err", err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
	gate.enter("applying migrations")
	if err := st.Migrate(ctx); err != nil {
		return err
	}
	grantObserver(ctx, st, log)
	gate.enter("resolving configuration")

	// File-backed configuration (PLOEG_CONFIG). Replaces three env-var DSLs
	// with one reviewable YAML file; absent = the env vars still apply, so
	// this rolls out without a flag day.
	cfg, err := config.Load(os.Getenv("PLOEG_CONFIG"))
	if err != nil {
		return fmt.Errorf("PLOEG_CONFIG: %w", err)
	}
	gate.enter("reconciling Teams")
	teams := teamDirectory(ctx, log, cfg, st)
	go backfillTeamIDs(ctx, log, st)
	gate.enter("resolving configuration")

	// Tracker write-backs are opt-in by credential: without a URL and token
	// the provider keeps its logging no-op, so a deployment that has not been
	// given one still finishes runs — it just does not update the board.
	vik := &vikunja.Provider{
		Secret:      os.Getenv("PLOEG_VIKUNJA_SECRET"),
		DefaultTeam: envOr("PLOEG_DEFAULT_TEAM", "default"),
		TeamMap:     mergeTeamMap(cfg.AssigneeTeams(), parseTeamMap(os.Getenv("PLOEG_TEAM_MAP"))),
		BaseURL:     trimSlash(os.Getenv("PLOEG_VIKUNJA_URL")),
		Token:       os.Getenv("PLOEG_VIKUNJA_TOKEN"),
		Log:         log,
	}
	if vik.BaseURL != "" && vik.Token != "" {
		log.Info("vikunja write-backs enabled", "url", vik.BaseURL)
	} else {
		log.Info("vikunja write-backs disabled (PLOEG_VIKUNJA_URL/PLOEG_VIKUNJA_TOKEN unset)")
	}
	if vik.Secret == "" {
		log.Warn("PLOEG_VIKUNJA_SECRET is unset; every Vikunja webhook is rejected")
	}

	// The tracker registry. Keyed by dialect name, which is what the webhook
	// route names (/webhooks/tracker/{provider}) and what a mirrored WorkItem
	// carries in Provider. More than one may be live at once: a board
	// migration runs both for a while, and nothing in the core cares which one
	// an item came from.
	trackers := map[string]provider.TrackerProvider{vik.Name(): vik}

	// ClickUp is registered only when a secret or a token says the deployment
	// actually uses it. Without a secret its route rejects every delivery.
	var cu *clickup.Provider
	if cuSecret, cuToken := os.Getenv("PLOEG_CLICKUP_SECRET"), os.Getenv("PLOEG_CLICKUP_TOKEN"); cuSecret != "" || cuToken != "" {
		cuStatuses, err := provider.ParseStatusMap(os.Getenv("PLOEG_CLICKUP_STATUS_MAP"))
		if err != nil {
			return fmt.Errorf("PLOEG_CLICKUP_STATUS_MAP: %w", err)
		}
		cu = &clickup.Provider{
			Secret:      cuSecret,
			DefaultTeam: envOr("PLOEG_DEFAULT_TEAM", "default"),
			TeamMap:     mergeTeamMap(cfg.AssigneeTeams(), parseTeamMap(os.Getenv("PLOEG_TEAM_MAP"))),
			BaseURL:     trimSlash(os.Getenv("PLOEG_CLICKUP_URL")),
			Token:       cuToken,
			DoneStatus:  os.Getenv("PLOEG_CLICKUP_DONE_STATUS"),
			Statuses:    cuStatuses,
			Workspace:   strings.TrimSpace(os.Getenv("PLOEG_CLICKUP_WORKSPACE_ID")),
			Agents:      cfg.Trackers.Clickup.Agents,
			Log:         log,
		}
		trackers[cu.Name()] = cu
		if cuSecret == "" {
			log.Warn("PLOEG_CLICKUP_SECRET is unset; every ClickUp webhook is rejected")
		}
		log.Info("clickup tracker configured",
			"write_backs", cuToken != "",
			"done_status", cu.DoneStatus != "",
			"mapped_statuses", len(cuStatuses),
			"agent_members", len(cu.Agents),
			"capabilities", provider.TrackerCapabilities(cu))
	}
	gh, err := githubTracker(cfg, githubTrackerEnvFromOS(), log)
	if err != nil {
		return err
	}
	if gh != nil {
		trackers[gh.Name()] = gh
	}

	// The forge seam. Ploeg comments as the same bot that opens the pull
	// requests; commenting is not pushing, so it needs no second credential.
	//
	// Registered under the forge ID a Work Target carries, not under the
	// provider's dialect name. Those are different things (ADR-0016): the id
	// identifies an INSTANCE, the name identifies the API dialect, and one
	// deployment could have two Forgejo instances with different ids. The
	// engine looks up `Forges[target.Forge]`, so keying this by Name() would
	// silently match nothing and skip every publication. The route is
	// registered under both, since a webhook path names the dialect.
	forgeID := forgeIDFromEnv()
	forges := map[string]provider.ForgeProvider{}
	active := map[string]activeForge{}
	if forgeURL := trimSlash(os.Getenv("PLOEG_FORGEJO_URL")); forgeURL != "" {
		fj := &forgejo.Provider{
			BaseURL: forgeURL,
			Token:   os.Getenv("PLOEG_FORGEJO_TOKEN"),
			Secret:  os.Getenv("PLOEG_FORGEJO_SECRET"),
			Log:     log,
		}
		forges[fj.Name()] = fj
		active[fj.Name()] = activeForge{provider: fj, url: forgeURL, workerURL: workerURLFromEnv(fj.Name()),
			committer: staticCommitter(fj.Name(), forgeURL, fj.Token)}
		log.Info("forge provider configured", "dialect", fj.Name(), "url", forgeURL)
		if fj.Secret == "" {
			log.Warn("PLOEG_FORGEJO_SECRET is unset; every Forgejo webhook is rejected")
		}
	}
	if glURL := trimSlash(os.Getenv("PLOEG_GITLAB_URL")); glURL != "" {
		gl := &gitlab.Provider{
			BaseURL: glURL,
			Token:   os.Getenv("PLOEG_GITLAB_TOKEN"),
			Secret:  os.Getenv("PLOEG_GITLAB_SECRET"),
			Log:     log,
		}
		forges[gl.Name()] = gl
		active[gl.Name()] = activeForge{provider: gl, url: glURL, workerURL: workerURLFromEnv(gl.Name()),
			committer: staticCommitter(gl.Name(), glURL, gl.Token)}
		log.Info("forge provider configured", "dialect", gl.Name(), "url", glURL)
		if gl.Secret == "" {
			log.Warn("PLOEG_GITLAB_SECRET is unset; every GitLab webhook is rejected")
		}
	}
	ghForge, ghApp, err := githubForge(log, githubForgeEnvFromOS())
	if err != nil {
		return err
	}
	if ghForge != nil {
		forges[ghForge.Name()] = ghForge
		active[ghForge.Name()] = activeForge{provider: ghForge, url: ghForge.BaseURL, workerURL: workerURLFromEnv(ghForge.Name()),
			committer: githubCommitter(ghForge, ghApp)}
		log.Info("forge provider configured", "dialect", ghForge.Name(), "url", ghForge.BaseURL)
	}
	// Bind the INSTANCE id (ADR-0016) to a dialect. PLOEG_TARGET_FORGE names
	// the instance a Work Target carries; when it happens to equal a dialect
	// name that binding is already exact. Otherwise a single configured forge
	// is unambiguous and takes the id. With two forges and an id matching
	// neither, nothing is bound: guessing which one a Target meant would
	// publish findings to the wrong forge, which is worse than not publishing.
	switch {
	case forges[forgeID] != nil:
		// PLOEG_TARGET_FORGE already names a configured dialect.
	case len(forges) == 1:
		for _, only := range forges {
			forges[forgeID] = only
		}
		log.Info("forge instance bound to the only configured dialect", "forge_id", forgeID)
	case len(forges) > 1:
		log.Warn("PLOEG_TARGET_FORGE matches no configured dialect; targets naming it will not publish",
			"forge_id", forgeID)
	}
	if len(forges) == 0 {
		log.Info("no forge provider configured (PLOEG_FORGEJO_URL/PLOEG_GITLAB_URL/PLOEG_GITHUB_URL unset); findings will not reach a pull request")
	}

	forgejoCreds, forgejoSweeper, err := forgeCredentials(ctx, log)
	if err != nil {
		return err
	}
	gitlabCreds, err := gitlabMinter(log, active)
	if err != nil {
		return err
	}
	release := releaseForges{registry: forges, defaultForge: forgeID, byDialect: active,
		forgejoCreds: forgejoCreds, forgejoSweeper: forgejoSweeper, githubApp: ghApp, gitlabCreds: gitlabCreds}
	if err := release.requireMinting(); err != nil {
		return err
	}
	forgeCreds, forgeSweeper := release.credentials(log)
	sharedForgeToken, err := release.sharedForgeToken(log)
	if err != nil {
		return err
	}
	secrets, err := openSecretStore(log, secretStoreEnvFromOS())
	if err != nil {
		return err
	}

	// Gateway credential sweeper (llmbroker.Sweeper) for per-run key
	// lifecycle: nil = no gateway configured, revocation disabled.
	var sweeper llmbroker.Sweeper
	if url := os.Getenv("LITELLM_ADMIN_URL"); url != "" {
		key := os.Getenv("LITELLM_MASTER_KEY")
		if key != "" {
			sweeper = llmbroker.NewLiteLLM(litellm.NewClient(url, key))
			log.Info("litellm sweeper configured", "url", url)
		} else {
			log.Warn("LITELLM_ADMIN_URL set but LITELLM_MASTER_KEY is empty — key revocation disabled")
		}
	} else {
		log.Info("LITELLM_ADMIN_URL not set — key revocation disabled")
	}

	// Work Target resolution: the repository belongs to the work item, not to
	// the team (R11). Entries are rendered from the git org.yaml roster
	// manifest. Empty = nothing resolves and workers keep using their
	// env-configured repo, which is exactly the pre-decoupling behavior.
	// Routing rules come from the config file when it names projects — which
	// is where the project IDs get resolved from names, so nothing in cluster
	// config is a bare number. The env var remains as the fallback.
	staticTable, targets, readiness, err := staticRouting(ctx, log, cfg, vik, forges, forgeID)
	if err != nil {
		return err
	}
	release.sweepGitLabTargets(staticTable.Targets)

	// Team plans (run-multi-agent-shifts): config for the shift engine, parsed
	// and validated at boot so a plan that could open a malformed Round never
	// starts. Empty = every team is plan-less and dispatch is unchanged. The
	// engine that consumes these lands in a follow-up change; parsing first
	// means a bad values edit fails loudly at rollout, not at first dispatch.
	plans := cfg.Plans()
	if len(plans) == 0 {
		if plans, err = plan.Parse(os.Getenv("PLOEG_TEAM_PLANS")); err != nil {
			return fmt.Errorf("PLOEG_TEAM_PLANS: %w", err)
		}
	}
	log.Info("team plans loaded", "teams", len(plans))

	envCaps, err := config.ParseRunCaps(os.Getenv("PLOEG_TEAM_MAX_RUNNING"))
	if err != nil {
		return fmt.Errorf("PLOEG_TEAM_MAX_RUNNING: %w", err)
	}
	runCaps := cfg.RunCaps(envCaps)
	envSpendCaps, err := spendcap.Parse(os.Getenv("PLOEG_TEAM_SPEND_CAPS"))
	if err != nil {
		return fmt.Errorf("PLOEG_TEAM_SPEND_CAPS: %w", err)
	}
	spendCaps := cfg.SpendCaps(envSpendCaps)
	st.SetTeamSpendCaps(spendCaps)
	log.Info("team spend caps loaded", "teams", len(spendCaps))
	log.Info("team concurrency caps loaded", "caps", runCaps)

	// Uniform dispatch: a team with no plan still gets a Shift — one Round,
	// one writer — so every item has exactly one answer to "what is happening
	// with this". Default on; PLOEG_SHIFTS_UNIFORM=false is the kill switch
	// back to the pre-Shift path, and needs only a ploegd restart.
	uniform := envOr("PLOEG_SHIFTS_UNIFORM", "true") != "false"

	// The usage and evidence report on every agent pull request. Default on;
	// PLOEG_USAGE_REPORT=false silences it without a rollback (the report is
	// additive transport and changes no lifecycle state). The two base URLs
	// are where its links point; unset omits the links section.
	usageReport := usageReportFromEnv()
	trackerDoneOnMerge := envOr("PLOEG_TRACKER_DONE_ON_MERGE", "false") == "true"

	// The engine is nil only when it would have nothing to do: no plans AND
	// no uniform dispatch. Then dispatch is exactly the pre-Shift path.
	var engine *shiftengine.Engine
	if len(plans) > 0 || uniform {
		engine = &shiftengine.Engine{
			Store: st, Plans: plans, Log: log,
			Forges:             forges,
			DefaultForge:       forgeID,
			Trackers:           trackers,
			Uniform:            uniform,
			UsageReport:        usageReport,
			CIWaits:            ciWaits(cfg),
			StartsCI:           startsCIFromEnv(),
			ChangeProofWait:    durationOr("PLOEG_CHANGE_PROOF_WAIT", shiftengine.DefaultChangeProofWait),
			ReworkCaps:         reworkCaps(cfg),
			SentBackByReview:   sentBackByReview(cfg),
			TrackerDoneOnMerge: trackerDoneOnMerge,
			ReportLinks: shiftengine.ReportLinks{
				WorkItem:       os.Getenv("PLOEG_REPORT_WORK_ITEM_URL"),
				TeamDashboard:  os.Getenv("PLOEG_REPORT_TEAM_DASHBOARD_URL"),
				RunDashboard:   os.Getenv("PLOEG_REPORT_RUN_DASHBOARD_URL"),
				SpendDashboard: os.Getenv("PLOEG_REPORT_SPEND_DASHBOARD_URL"),
			},
		}
		log.Info("shift engine enabled", "planned_teams", len(plans), "uniform", uniform, "usage_report", usageReport)
		if err := dispatchGate(engine, cfg, log); err != nil {
			return err
		}
	} else {
		log.Info("shift engine disabled (no plans, PLOEG_SHIFTS_UNIFORM=false)")
	}

	transactionTokens, err := transactionTokenSigner(log)
	if err != nil {
		return err
	}
	teamNames := make([]string, 0, len(cfg.Teams))
	for name := range cfg.Teams {
		teamNames = append(teamNames, name)
	}
	warnUnsponsoredTeams(transactionTokens, teamNames, cfg.Sponsors(), log)
	workerSecurity, err := workerSecurityFromEnv(transactionTokens, log)
	if err != nil {
		return fmt.Errorf("worker security: %w", err)
	}
	var llmControl *httpapi.LLMControl
	if !workerSecurity.AllowLegacy {
		managed, ok := sweeper.(httpapi.ManagedLLMBroker)
		if !ok {
			return errors.New("managed worker mode requires a LiteLLM management broker")
		}
		llmControl, err = httpapi.NewLLMControl(st, managed, os.Getenv("PLOEG_WORKER_LLM_POLICIES"))
		if err != nil {
			return fmt.Errorf("worker inference policy: %w", err)
		}
		llmControl.CorrectionWindow = correctionWindow
	}
	operator, err := operatorConfig(cfg, plans)
	if err != nil {
		return fmt.Errorf("operator configuration: %w", err)
	}
	credentialGateways, err := credentialGatewaysFromEnv(workerSecurity, log)
	if err != nil {
		return fmt.Errorf("credential gateways: %w", err)
	}
	operator.ComputerPods, err = httpapi.ReadComputerPods(os.Getenv("PLOEG_OWN_COMPUTER_PODS_FILE"), credentialGateways.Gates)
	if err != nil {
		return err
	}
	routines, err := claudeRoutines(log, operator.TeamHarnesses)
	if err != nil {
		return err
	}
	if err := httpapi.CheckIndependentReview(plans, llmControl, operator.TeamHarnesses); err != nil {
		return fmt.Errorf("team plans: %w", err)
	}
	if engine != nil {
		engine.Selections = httpapi.RunSelections{Harnesses: operator.TeamHarnesses, LLM: llmControl, Computer: operator.ComputerPods.Harnesses(engine.PlanFacts)}
	}
	deploys, err := deployAuth()
	if err != nil {
		return err
	}
	log.Info("deploy endpoint", "enabled", deploys != nil)
	createdWork, err := cfg.CreatedWorkPolicies()
	if err != nil {
		return fmt.Errorf("created work: %w", err)
	}
	gates, err := cfg.GateBoards(ctx, vik, log)
	if err != nil {
		return fmt.Errorf("gates: %w", err)
	}
	contextMax, err := byteCountFromEnv("PLOEG_CONTEXT_MAX_BYTES", httpapi.DefaultContextMaxBytes)
	if err != nil {
		return err
	}
	contextMaxTotal, err := byteCountFromEnv("PLOEG_CONTEXT_MAX_TOTAL_BYTES", httpapi.DefaultContextMaxTotalBytes)
	if err != nil {
		return err
	}
	askAllowance, err := usdFromEnv("PLOEG_ASK_ALLOWANCE_USD", httpapi.DefaultAskAllowanceUSD)
	if err != nil {
		return err
	}
	askBudget, err := usdFromEnv("PLOEG_ASK_BUDGET_USD", httpapi.DefaultAskBudgetUSD)
	if err != nil {
		return err
	}
	chatAllowance, err := usdFromEnv("PLOEG_CHAT_ALLOWANCE_USD", httpapi.DefaultChatAllowanceUSD)
	if err != nil {
		return err
	}
	chatBudget, err := usdFromEnv("PLOEG_CHAT_BUDGET_USD", httpapi.DefaultChatBudgetUSD)
	if err != nil {
		return err
	}
	runTranscripts, err := switchEnv("PLOEG_RUN_TRANSCRIPTS", true)
	if err != nil {
		return err
	}
	notesGraph, concepts, err := tenantGraphs(log)
	if err != nil {
		return err
	}
	notes, err := noteHome(st, notesGraph)
	if err != nil {
		return err
	}
	identities, identityAudiences, err := runIdentitySigner(log)
	if err != nil {
		return err
	}
	runtimeConns, err := runtimeConnections(log, cfg, st, secrets, trackers, forges)
	if err != nil {
		return fmt.Errorf("connections: %w", err)
	}
	receiver, err := runtimeClickUpReceiver(cfg, runtimeConns, trackers, log)
	if err != nil {
		return err
	}
	if receiver != nil {
		trackers[receiver.Name()] = receiver
		log.Info("clickup receiver for runtime connections configured; no static ClickUp tracker is set")
	}
	readiness = ensureGate(readiness, cfg, forges)
	bindings := trackerBindings(log, st, cfg, staticTable, targets, readiness, trackers, forgeID, secrets, runtimeConns)
	workTargets := runtimeTargets(ctx, log, cfg, st, runtimeConns, staticTable, readiness, bindings, forgeID, release.directory())
	release.runtime = runtimeForges(log, runtimeConns, forges, workTargets)
	showChangesThrough(forges, os.Getenv("PLOEG_CHANGE_PROOF_JOB"), log)
	tools := toolRegistry(ctx, log, cfg, st, secrets, teams)
	runtimeTeams, err := runtimeTeamService(ctx, log, cfg, st, teams, func(key string) bool {
		if _, ok := staticTable.Targets[key]; ok {
			return true
		}
		if workTargets == nil {
			return false
		}
		for _, t := range workTargets.Live() {
			if t.Key == key {
				return true
			}
		}
		return false
	}, bindings)
	if err != nil {
		return fmt.Errorf("runtime Teams: %w", err)
	}
	loadTrackerBindings(ctx, log, bindings)
	if llmControl != nil {
		llmControl.Runtime = runtimeLLMPolicy(runtimeTeams, llmControl.Policies)
	}
	if engine != nil {
		engine.ForgeURLs = release.directory().WebURLs()
		engine.Runtime = runtimeTeams.Plan
		engine.Selections = httpapi.RunSelections{Harnesses: operator.TeamHarnesses, LLM: llmControl, Runtime: runtimeTeams.Harness, Computer: operator.ComputerPods.Harnesses(engine.PlanFacts)}
	}
	if workTargets != nil {
		withConnections := &forgebroker.WithConnections{Base: forgeCreds, BaseSweeper: forgeSweeper, Resolve: connectionBroker(runtimeConns, targetProjects(workTargets)), Connections: targetConnectionIDs(workTargets)}
		runtimeConns.RevokeMinted = revokeMinted(log, st.RunningForgeTokens, withConnections)
		forgeCreds, forgeSweeper = withConnections, withConnections
		runtimeConns.OnChange = func(id string) {
			withConnections.Forget(id)
			workTargets.ConnectionChanged(ctx, id)
			bindings.ConnectionChanged(id)
		}
	} else if runtimeConns != nil {
		runtimeConns.OnChange = bindings.ConnectionChanged
	}
	liveMessages, err := switchEnv("PLOEG_LIVE_MESSAGES", false)
	if err != nil {
		return err
	}
	srv := &httpapi.Server{
		CredentialGateways: credentialGateways,
		OperatorConfig:     operator,
		Teams:              teams,
		RuntimeTeams:       runtimeTeams,
		WorkerSecurity:     workerSecurity,
		LLMControl:         llmControl,
		Store:              st,
		Trackers:           trackers,
		Targets:            bindings.Live,
		Readiness:          readiness,
		ScopeTeams:         cfg.ScopeTeams(),
		TrackerPeople:      cfg.TrackerPeople(),
		LeaseTTL:           leaseTTL,
		Log:                log,
		Version:            version,
		RoleCaps:           plans,
		TeamCaps:           runCaps,
		Forges:             forges,
		ForgeCreds:         forgeCreds,
		SharedForgeToken:   sharedForgeToken,
		SecretStore:        secrets,

		ConnectionService:    runtimeConns,
		AppWebhooks:          appWebhooks(log, runtimeConns, forges),
		RegisteredRepository: registeredRepositories(registeredRepository(cfg, forgeID), workTargets),
		ClaimForges:          release.directory(),
		ClaudeSessions:       claudeSessions(log),
		ClaudeRoutines:       routines,
		CreatedWork:          createdWork,

		MetricsCacheTTL:  durationOr("PLOEG_METRICS_CACHE_TTL", httpapi.DefaultMetricsCacheTTL),
		AskAllowanceUSD:  askAllowance,
		AskBudgetUSD:     askBudget,
		ChatAllowanceUSD: chatAllowance,
		ChatBudgetUSD:    chatBudget,
		FollowUps:        cfg.ForgeFollowUps(),
		FastChecks:       fastChecks(cfg),
		ForgeBots:        forgeBots(),
		Deploys:          deploys,
		Gates:            gates,

		ContextMaxBytes:      contextMax,
		ContextMaxTotalBytes: contextMaxTotal,

		DisableRunTranscripts: !runTranscripts,
		RunIdentity:           identities,
		RunIdentityAudiences:  identityAudiences,
		TransactionTokens:     transactionTokens,
		TeamSponsors:          cfg.Sponsors(),
		PrepareRepositoryCaps: cfg.PrepareRepositoryCaps(),
		ForgeTokenIsolation:   os.Getenv("PLOEG_WORKER_FORGE_TOKEN_ISOLATION"),
		TrackerBindings:       &httpapi.TrackerBindings{Registry: bindings},
		WorkTargets:           &httpapi.WorkTargets{Service: workTargets},
		ToolRegistry:          tools,
		LiveMessages:          liveMessages,
		TeamLiveMessages:      cfg.LiveMessages(),
		FitOpenPullRequests:   cfg.FitsOpenPullRequests(),
	}
	runtimeTeams.OnStopped = func(ctx context.Context, runTokens, forgeTokenIDs []string) {
		srv.StopRunCredentials(ctx, "expired Team drain", runTokens, forgeTokenIDs)
	}

	srv.Notes = notes
	if concepts != nil {
		srv.Knowledge = concepts
		if concepts.Review != nil {
			srv.Concepts = concepts
		}
	}
	log.Info("forge follow-ups loaded", "teams", len(srv.FollowUps))
	log.Info("fast checks loaded", "repositories", len(srv.FastChecks))
	log.Info("teams that fit their pull requests beside the others open", "teams", len(srv.FitOpenPullRequests))
	if engine != nil {
		engine.OutcomeNotes = srv.Notes != nil
		srv.WorkItemLink = engine.PrivateWorkItemLink
		srv.Engine = engine
		engine.Versions = srv
	}
	var reviews *shiftengine.ReviewWatch
	if len(forges) > 0 {
		reviews = &shiftengine.ReviewWatch{
			Store:           st,
			Forges:          forges,
			DefaultForge:    forgeID,
			Trackers:        trackers,
			MarkTrackerDone: trackerDoneOnMerge,
			OutcomeNotes:    srv.Notes != nil,
			CIWaits:         ciWaits(cfg),
			StartsCI:        startsCIFromEnv(),
			ClaimFor:        reviewClaim(reviewEvery),
			Log:             log,
		}
		reviews.Conflicts, reviews.Requests, reviews.Versions = srv, srv, srv
		if readiness != nil {
			reviews.Readiness = readiness
		}
		srv.Reviews = reviews
		log.Info("pull request merge detection enabled", "reconcile_every", reviewEvery,
			"tracker_done_on_merge", reviews.MarkTrackerDone)
	}
	ownWork := &shiftengine.OwnWorkWatch{
		Store: st, Forges: forges, DefaultForge: forgeID, Trackers: trackers, MarkTrackerDone: trackerDoneOnMerge, Engine: engine, Log: log,
	}
	srv.OwnWork = ownWork
	var readPullRequests *shiftengine.PullRequestReadWatch
	if routes, registered := cfg.PullRequestReads(), cfg.RegisteredPullRequestReads(); len(routes)+len(registered) > 0 {
		if engine == nil || len(forges) == 0 {
			return fmt.Errorf("readPullRequests needs the shift engine and a forge provider")
		}
		readPullRequests = &shiftengine.PullRequestReadWatch{
			Store: st, Forges: forges, DefaultForge: forgeID, Routes: routes, Plans: plans, Engine: engine, Log: log,
		}
		if workTargets != nil {
			readPullRequests.Registered = workTargets.PullRequestReads
		}
		srv.PullRequestReads = readPullRequests
		for _, r := range registered {
			log.Info("pull request reads are enabled while a runtime target works in the repository",
				"repo", r.Repository, "forge", r.Forge, "team", r.Team, "authors", r.Authors, "quiet_for", r.QuietFor,
				"silent", r.Silent, "reconcile_every", reviewEvery)
		}
		for _, r := range routes {
			log.Info("pull request reads are enabled", "target", r.Key,
				"repo", r.Target.Owner+"/"+r.Target.Repo, "team", r.Policy.Team, "authors", r.Policy.Authors,
				"reconcile_every", reviewEvery)
		}
	}
	srv.Connections = connections(cfg, forges, forgeID)
	go refreshConnections(ctx, srv.Connections)
	webhookCheck, err := newVikunjaWebhookCheck(vik, cfg.Trackers.Vikunja.Projects, log)
	if err != nil {
		return err
	}
	var clickupTracker provider.TrackerProvider
	if cu != nil && cu.Token != "" && cu.Workspace != "" {
		clickupTracker = cu
	}
	clickupCheck, err := newTrackerWebhookCheck("clickup", clickupTracker, cfg.Trackers.Clickup.Projects, clickupWebhookSettings(), nil, log)
	if err != nil {
		return err
	}
	var loops backgroundLoops
	srv.TrackerWebhooks = map[string]*httpapi.WebhookCoverage{}
	if webhookCheck != nil {
		srv.TrackerWebhooks["vikunja"] = webhookCheck.coverage
		webhookCheck.connections = srv.Connections
	}
	if clickupCheck != nil {
		srv.TrackerWebhooks["clickup"] = clickupCheck.coverage
		clickupCheck.connections = srv.Connections
	}

	gate.open(srv.Handler())
	if webhookCheck != nil {
		loops.Go(func() { webhookCheck.loop(ctx) })
	}
	if clickupCheck != nil {
		loops.Go(func() { clickupCheck.loop(ctx) })
	}

	loops.Go(func() { assignmentCatchUpLoop(ctx, srv, assignmentCatchUpEvery, returnedBoardsEvery) })
	loops.Go(func() { readLaterLoop(ctx, srv, readLaterEvery) })
	startSweepLoops(ctx, &loops, log, st, sweeper, forgeSweeper, engine, srv, sweepEvery, settleAfter)
	if reviews != nil {
		loops.Go(func() { reviewLoop(ctx, reviews, reviewEvery) })
	}
	if len(forges) > 0 {
		loops.Go(func() { ownWorkLoop(ctx, ownWork, reviewEvery) })
	}
	if readPullRequests != nil {
		loops.Go(func() { pullRequestReadLoop(ctx, readPullRequests, reviewEvery) })
	}
	loops.Go(func() { deployCheckLoop(ctx, srv, deployCheckEvery) })
	loops.Go(func() { connectionReconcileLoop(ctx, runtimeConns, time.Hour) })
	loops.Go(func() { bindings.Poll(ctx) })
	loops.Go(func() { runtimeTeamLoop(ctx, log, runtimeTeams, time.Minute) })
	if workTargets != nil {
		loops.Go(func() { workTargets.Poll(ctx) })
	}
	if srv.Notes != nil {
		notesEvery := durationOr("PLOEG_NOTES_WRITE_INTERVAL", 15*time.Second)
		loops.Go(func() { noteWriteLoop(ctx, srv, notesEvery) })
	}

	log.Info("ploegd ready", "version", version, "addr", listen, "lease_ttl", leaseTTL)
	if err := serveUntilStopped(ctx, log, server.http, server.wait, defaultShutdownBudget,
		drain{name: "background loops", wait: loops.Wait},
		drain{name: "pull request reads", wait: srv.WaitBackground}); err != nil {
		return err
	}
	log.Info("ploegd stopped")
	return nil
}

func trimSlash(s string) string { return strings.TrimRight(s, "/") }

// mergeTeamMap prefers the config file's roster and keeps env entries it does
// not define, so a deployment can move one team at a time.
func mergeTeamMap(fromFile, fromEnv map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range fromEnv {
		out[k] = v
	}
	for k, v := range fromFile {
		out[k] = v
	}
	return out
}

// parseTeamMap parses "user1=teamA,user2=teamB" (usernames lowercased).
func parseTeamMap(s string) map[string]string {
	m := map[string]string{}
	for _, pair := range strings.Split(s, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(pair), "=")
		if ok && k != "" && v != "" {
			m[strings.ToLower(k)] = v
		}
	}
	return m
}

func forgeBots() []string {
	bots := []string{envOr("PLOEG_FORGEJO_BOT", "agent-builder")}
	if gl := os.Getenv("PLOEG_GITLAB_BOT"); gl != "" {
		bots = append(bots, gl)
	}
	if gh := os.Getenv("PLOEG_GITHUB_BOT"); gh != "" {
		bots = append(bots, gh)
	}
	return bots
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// usageReportFromEnv reads PLOEG_USAGE_REPORT. Default on: the outcome is
// "every agent pull request", and the value exists so a noisy deployment can
// silence the report without a rollback.
func usageReportFromEnv() bool {
	return envOr("PLOEG_USAGE_REPORT", "true") != "false"
}

// byteCountFromEnv reads a positive byte count; unset is def.
func byteCountFromEnv(key string, def int64) (int64, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("%s: want a positive byte count, got %q", key, v)
	}
	return n, nil
}

// usdFromEnv reads a positive US dollar amount of at most 10000 with at most
// four decimals; unset is def.
// switchEnv reads an on/off setting; empty is def.
func switchEnv(key string, def bool) (bool, error) {
	switch os.Getenv(key) {
	case "":
		return def, nil
	case "on", "true":
		return true, nil
	case "off", "false":
		return false, nil
	}
	return false, fmt.Errorf("%s must be on or off, got %q", key, os.Getenv(key))
}

func usdFromEnv(key string, def float64) (float64, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	n, err := strconv.ParseFloat(v, 64)
	if err != nil || !(n > 0 && n <= 10000) || math.Abs(math.Round(n*1e4)-n*1e4) > 1e-6 {
		return 0, fmt.Errorf("%s: want a positive US dollar amount of at most 10000 with at most four decimals, got %q", key, v)
	}
	return n, nil
}

func durationOr(key string, def time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return def
}

// dispatchGate wires what holds a Work Item before its first Shift
// (ADR-0123). A tracker dependency holds it unless
// PLOEG_DEPENDENCY_HOLD=false; a Team's premise check needs the LiteLLM
// management credentials, because ploegd reads the model's price and mints
// the check's key with them.
func dispatchGate(engine *shiftengine.Engine, cfg *config.File, log *slog.Logger) error {
	hold, err := switchEnv("PLOEG_DEPENDENCY_HOLD", true)
	if err != nil {
		return err
	}
	engine.HoldDependencies = hold
	engine.DependencyRecheck = durationOr("PLOEG_DEPENDENCY_RECHECK", shiftengine.DefaultDependencyRecheck)
	models := cfg.PremiseChecks()
	if len(models) > 0 {
		url, key := os.Getenv("LITELLM_ADMIN_URL"), os.Getenv("LITELLM_MASTER_KEY")
		if url == "" || key == "" {
			log.Warn("premise check configured for a Team but LITELLM_ADMIN_URL or LITELLM_MASTER_KEY is unset; no premise check runs", "teams", len(models))
		} else {
			engine.Premise = &premise.Checker{Gateway: litellm.NewClient(url, key), Log: log}
			engine.PremiseModels = models
		}
	}
	log.Info("dispatch gate", "dependency_hold", hold, "dependency_recheck", engine.DependencyRecheck.String(), "premise_check_teams", len(engine.PremiseModels))
	return nil
}

func fastChecks(cfg *config.File) map[string][]string {
	out := map[string][]string{}
	for _, c := range cfg.FastChecks() {
		out[httpapi.FastCheckRoute(c.Forge, c.Repo)] = c.Commands
	}
	return out
}

func reworkCaps(cfg *config.File) store.ReworkCaps {
	policies := cfg.ForgeFollowUps()
	return func(team string) int { return policies[team].ReworkCap() }
}

func sentBackByReview(cfg *config.File) func(team string) bool {
	policies := cfg.ForgeFollowUps()
	return func(team string) bool { return policies[team].ReworkOnChangesRequested }
}

// startsCIFromEnv reads PLOEG_START_CI. Off unless it is "true": the CI that
// Ploeg starts runs an agent's code with what Ploeg's account may read.
func startsCIFromEnv() bool {
	return envOr("PLOEG_START_CI", "false") == "true"
}

// showChangesThrough names the CI job that shows a change (ADR-0217) to every
// forge that can start one, so runtimeForges has to add its forges first. Empty
// shows a change with what its writer wrote.
func showChangesThrough(forges map[string]provider.ForgeProvider, job string, log *slog.Logger) {
	job = strings.TrimSpace(job)
	if job == "" {
		return
	}
	named := 0
	for _, fp := range forges {
		if gl, can := fp.(*gitlab.Provider); can {
			gl.ProofJobName = job
			named++
		}
	}
	if named == 0 {
		log.Warn("PLOEG_CHANGE_PROOF_JOB is set, but only a GitLab forge can start a CI job; changes are shown with what their writer wrote", "job", job)
		return
	}
	log.Info("changes are shown by a CI job before a person is asked", "job", job)
}

func ciWaits(cfg *config.File) shiftengine.CIWaits {
	out := shiftengine.CIWaits{}
	for _, w := range cfg.CIWaits() {
		out[shiftengine.CIRoute(w.Forge, w.Repo)] = w.Timeout
	}
	return out
}
