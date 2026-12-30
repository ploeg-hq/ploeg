package harness

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

// The schemas in docs/contracts/ are the published contract (backlog #59);
// these tests pin the Go types to them. A failure here means either the Go
// shape or the schema changed without the other — v1 allows additive
// optional fields only (docs/contracts/README.md).

const contractIDPrefix = "https://ploeg-hq.github.io/ploeg/contracts/"

var contractsDir = filepath.Join("..", "..", "docs", "contracts")

type contractsLoader struct{ dir string }

func (l contractsLoader) Load(url string) (any, error) {
	name, ok := strings.CutPrefix(url, contractIDPrefix)
	if !ok || name != path.Base(name) {
		return nil, fmt.Errorf("%s is not a contract identifier under %s", url, contractIDPrefix)
	}
	f, err := os.Open(filepath.Join(l.dir, name))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return jsonschema.UnmarshalJSON(f)
}

func compileSchema(t *testing.T, name string) *jsonschema.Schema {
	t.Helper()
	c := jsonschema.NewCompiler()
	c.UseLoader(contractsLoader{dir: contractsDir})
	sch, err := c.Compile(contractIDPrefix + name)
	if err != nil {
		t.Fatalf("compile %s: %v", name, err)
	}
	return sch
}

func TestEverySchemaIDIsItsPublishedURL(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(contractsDir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatalf("no schemas found in %s", contractsDir)
	}
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var schema struct {
			ID string `json:"$id"`
		}
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		if want := contractIDPrefix + filepath.Base(file); schema.ID != want {
			t.Errorf("%s: $id = %q, want %q", filepath.Base(file), schema.ID, want)
		}
	}
}

func TestTheContractsLoaderRefusesAnIdentifierOutsideThePublishedPrefix(t *testing.T) {
	loader := contractsLoader{dir: contractsDir}
	for _, url := range []string{
		"https://example.com/ploeg/contracts/taskspec.v1.schema.json",
		contractIDPrefix + "nested/taskspec.v1.schema.json",
	} {
		if _, err := loader.Load(url); err == nil {
			t.Errorf("Load(%q) resolved an identifier outside %s", url, contractIDPrefix)
		}
	}
	if _, err := loader.Load(contractIDPrefix + "taskspec.v1.schema.json"); err != nil {
		t.Errorf("Load of a published identifier: %v", err)
	}
}

func validate(t *testing.T, sch *jsonschema.Schema, v any) error {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	return sch.Validate(inst)
}

func fullTaskSpec() TaskSpec {
	now := time.Date(2026, 7, 28, 12, 0, 0, 0, time.UTC)
	return TaskSpec{
		WorkItem: work.WorkItem{
			ID: "42", Provider: "vikunja", ExternalID: "596", Revision: "7",
			Team: "silver", State: work.StateActive, Origin: work.OriginAssignment,
			Priority: 3, Title: "fix the thing", Description: "<p>details</p>",
			URL: "https://vikunja.example/tasks/596", CreatedAt: now, UpdatedAt: now,
			ExternalScope: "11",
			Target:        &work.Target{Forge: "webgrip", Owner: "webgrip", Repo: "ploeg", BaseBranch: "development"},
			RouteRule:     "11/silver",
			RouteHint:     "repo/ploeg",
		},
		Role:       "builder",
		Checkpoint: &work.Checkpoint{Phase: "branch_created", Branch: "agent/vik-596"},
		Repo: RepoRef{
			Forge:    ForgeForgejo,
			ForgeURL: "http://forgejo-http.forgejo.svc.cluster.local:3000",
			Owner:    "webgrip", Name: "example", BaseBranch: "development",
		},
		Branch:  "agent/vik-596",
		TraceID: "ploeg-1cd43e1dfd6c",
		Briefing: []Finding{
			{Role: "human comments on pull request #7", Round: 1, Findings: "dana, comment 1801:\n\n> why?", CommentIDs: []string{"1801"}},
			{Role: "analyst", Round: 1, Findings: "## analyst\n- the retry loop is unbounded"},
			{Role: "security", Round: 1, Findings: "## security\n- the token is logged at debug"},
		},
		ReviewFindings: []BriefedFinding{
			{ReviewFinding: ReviewFinding{ID: "f12-1", Severity: SeverityBlocking, Title: "unbounded retry", Body: "cap it", Path: "pkg/a.go", Line: 3},
				Role: "reviewer", Round: 2, Answer: &BriefedAnswer{Status: AnswerDisagree, Reason: "bounded by ctx", Role: "builder", Round: 3}},
			{ReviewFinding: ReviewFinding{ID: "f12-2", Title: "naming"}, Role: "reviewer", Round: 2, Unanswered: true},
		},
		Questions: []BriefedQuestion{
			{ID: "q10-1", To: AskPerson, Text: "which locale?", Role: "builder", Round: 1, Answer: "nl-NL", AnsweredBy: "person",
				Options: []QuestionOption{{Answer: "Dutch", Advised: true}, {Answer: "English"}}, Background: "a.go", WorkItemID: "16"},
			{ID: "q10-2", To: AskNextRun, Text: "did it migrate?", Role: "builder", Round: 1},
		},
		OpenSpec: &OpenSpecBrief{Change: "add-widget", Root: "apps/ploeg", Source: OpenSpecSourceCLI,
			Brief: "Pending tasks:\n- 1.1 add the widget"},
		Knowledge: &KnowledgeBrief{
			Index:    "# Knowledge pack\n\n- [Commits](repo/conventions/commits.md)\n",
			Concepts: []string{"repo/conventions/commits.md"},
			Sources:  []KnowledgeSource{{Name: "repo", Digest: "sha256:2238c0e05ac88b70"}},
			Bytes:    512, Omitted: 1,
		},
		Context: []ContextItem{{ID: "ctx_" + strings.Repeat("ab", 16), Name: "design.zip", SHA256: strings.Repeat("0f", 32),
			Files: 3, Bytes: 2048, AddedAt: now, Phase: "while_steering", Note: "the customer changed their mind"}},
		ContextIndex: "not published",
	}
}

// Context bundles (proposed): the claim's context references are on the run
// API contract, and a malformed one is refused by it.
func TestClaimResponseContext_MatchesSchema(t *testing.T) {
	sch := compileSchema(t, "run-api.v1.schema.json#/$defs/claimResponse")
	ref := ContextRef{ID: "ctx_" + strings.Repeat("ab", 16), Name: "notes.md", MediaType: "text/markdown", SHA256: strings.Repeat("0f", 32),
		Bytes: 12, Files: 1, Note: "read this first", AddedAt: time.Date(2026, 10, 4, 9, 0, 0, 0, time.UTC), Phase: "before_start"}
	claim := map[string]any{"runToken": strings.Repeat("a1", 24), "deadline": "2026-10-04T10:00:00Z",
		"workItem": fullTaskSpec().WorkItem, "context": []ContextRef{ref}}
	if err := validate(t, sch, claim); err != nil {
		t.Errorf("claim with context does not validate: %v", err)
	}
	ref.Phase = "later"
	claim["context"] = []ContextRef{ref}
	if err := validate(t, sch, claim); err == nil {
		t.Error("a context reference with an unknown phase validates")
	}
}

func TestClaimResponseMaxRounds_MatchesSchema(t *testing.T) {
	sch := compileSchema(t, "run-api.v1.schema.json#/$defs/claimResponse")
	claim := map[string]any{"runToken": strings.Repeat("a1", 24), "deadline": "2026-10-04T10:00:00Z",
		"workItem": fullTaskSpec().WorkItem, "round": 3, "maxRounds": 6}
	if err := validate(t, sch, claim); err != nil {
		t.Errorf("claim with maxRounds does not validate: %v", err)
	}
	claim["maxRounds"] = 0
	if err := validate(t, sch, claim); err == nil {
		t.Error("a claim with maxRounds 0 validates; the field is absent when unknown")
	}
}

func TestClaimResponseRoleChoice_MatchesSchema(t *testing.T) {
	sch := compileSchema(t, "run-api.v1.schema.json#/$defs/claimResponse")
	claim := map[string]any{"runToken": strings.Repeat("a1", 24), "deadline": "2026-10-04T10:00:00Z",
		"workItem": fullTaskSpec().WorkItem, "instructions": "Watch for missing tests.", "maxMinutes": 20}
	if err := validate(t, sch, claim); err != nil {
		t.Errorf("claim with a choice for its Role does not validate: %v", err)
	}
	claim["maxMinutes"] = 0
	if err := validate(t, sch, claim); err == nil {
		t.Error("a claim with maxMinutes 0 validates; the field is absent when nobody chose one")
	}
}

func TestClaimResponseForgeTokenExpiry_MatchesSchema(t *testing.T) {
	sch := compileSchema(t, "run-api.v1.schema.json#/$defs/claimResponse")
	claim := map[string]any{"runToken": strings.Repeat("a1", 24), "deadline": "2026-10-04T10:00:00Z",
		"workItem": fullTaskSpec().WorkItem, "forgeToken": "ghs_x", "forgeTokenPerRun": true, "forgeTokenExpiresAt": "2026-10-04T11:00:00Z"}
	if err := validate(t, sch, claim); err != nil {
		t.Errorf("claim with an expiring forge token does not validate: %v", err)
	}
}

func TestClaimResponseForge_MatchesSchema(t *testing.T) {
	sch := compileSchema(t, "run-api.v1.schema.json#/$defs/claimResponse")
	claim := map[string]any{"runToken": strings.Repeat("a1", 24), "deadline": "2026-11-17T10:00:00Z",
		"workItem": fullTaskSpec().WorkItem, "forgeToken": "ghs_x", "forgeTokenPerRun": true,
		"forgeDialect": ForgeGitHub, "forgeUrl": "https://github.com"}
	if err := validate(t, sch, claim); err != nil {
		t.Errorf("claim carrying its forge does not validate: %v", err)
	}
	claim["forgeDialect"] = "bitbucket"
	if err := validate(t, sch, claim); err == nil {
		t.Error("a claim naming an unknown forge dialect validates")
	}
}

func TestClaimRequestHarnessVersion_MatchesSchema(t *testing.T) {
	sch := compileSchema(t, "run-api.v1.schema.json#/$defs/claimRequest")
	claim := map[string]any{"team": "bronze", "role": "reviewer", "harness": "acp", "harnessProfile": "opencode", "harnessVersion": "opencode 1.18.30"}
	if err := validate(t, sch, claim); err != nil {
		t.Errorf("claim with a harness version does not validate: %v", err)
	}
	for _, bad := range []string{"", strings.Repeat("v", 129)} {
		claim["harnessVersion"] = bad
		if err := validate(t, sch, claim); err == nil {
			t.Errorf("claim with harness version of %d bytes validates", len(bad))
		}
	}
}

func TestTaskSpec_MatchesSchema(t *testing.T) {
	sch := compileSchema(t, "taskspec.v1.schema.json")
	if err := validate(t, sch, fullTaskSpec()); err != nil {
		t.Errorf("full TaskSpec does not validate: %v", err)
	}
}

func TestCheckpointWithInstructionFileEvidence_MatchesSchema(t *testing.T) {
	sch := compileSchema(t, "checkpoint.v1.schema.json")
	cp := work.Checkpoint{Phase: "branch_created", Branch: "agent/vik-596", InstructionFiles: []work.InstructionFile{
		{Path: "AGENTS.md", SHA256: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"},
		{Path: "pkg/CLAUDE.md", SHA256: "5feceb66ffc86f38d952786c6d696c79c2dbc239dd4e91b46729d73a27fb57e9"},
	}}
	if err := validate(t, sch, cp); err != nil {
		t.Errorf("checkpoint with instruction-file evidence does not validate: %v", err)
	}
}

func TestPromptStartedCheckpoint_MatchesSchema(t *testing.T) {
	sch := compileSchema(t, "checkpoint.v1.schema.json")
	at := time.Date(2026, 10, 17, 8, 34, 5, 0, time.UTC)
	cp := work.Checkpoint{Phase: work.PhasePromptStarted, Branch: "agent/vik-596", At: at,
		Limits: &work.RunLimits{PromptSeconds: 5400, IdleSeconds: 600, PromptStartedAt: at}}
	if err := validate(t, sch, cp); err != nil {
		t.Errorf("prompt_started checkpoint does not validate: %v", err)
	}
	if err := validate(t, sch, work.Checkpoint{Phase: work.PhasePromptStarted, Limits: &work.RunLimits{PromptStartedAt: at}}); err != nil {
		t.Errorf("a prompt start without limits does not validate: %v", err)
	}
}

func TestCheckpointWithEquipment_MatchesSchema(t *testing.T) {
	sch := compileSchema(t, "checkpoint.v1.schema.json")
	for name, equipment := range map[string]work.RunEquipment{
		"nothing": {},
		"everything": {
			Skills: []work.EquippedSkill{{Name: "review", Source: work.SkillFromRegistry, From: "house", Digest: "sha256:ab"},
				{Name: "verify", Source: work.SkillFromPloeg}, {Name: "estimate", Source: work.SkillFromPlugin, From: "atelier"},
				{Name: "modules", Source: work.SkillFromRepository, From: ".agents/skills"}},
			Tools:        []work.EquippedTool{{Name: "tracker", Source: work.ToolsFromRegistry}, {Name: "docs", Source: work.ToolsFromGateway}},
			Plugins:      []work.EquippedPlugin{{Name: "atelier", Version: "1.2.0"}, {Name: "bare"}},
			Instructions: []string{"AGENTS.md", ".claude/rules/php.md"},
			Omitted:      2,
		},
	} {
		bounded := equipment.Bounded()
		if err := validate(t, sch, work.Checkpoint{Phase: work.PhasePromptStarted, Equipment: &bounded}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestCheckpointWithPlannedPaths_MatchesSchema(t *testing.T) {
	sch := compileSchema(t, "checkpoint.v1.schema.json")
	cp := work.Checkpoint{Phase: "changes_made", PlannedPaths: []string{"pkg/store/", "docs/index.md"}}
	if err := validate(t, sch, cp); err != nil {
		t.Errorf("checkpoint with planned paths does not validate: %v", err)
	}
}

func TestOutcomeReport_MatchesSchema(t *testing.T) {
	sch := compileSchema(t, "outcomereport.v1.schema.json")

	full := OutcomeReport{
		Outcome:    work.OutcomePROpened,
		Summary:    "opened a PR",
		Links:      []string{"https://forgejo.example/webgrip/example/pulls/7"},
		Checkpoint: &work.Checkpoint{Phase: "pr_opened", Branch: "agent/vik-596", PRURL: "https://forgejo.example/webgrip/example/pulls/7"},
		Usage:      &Usage{InputTokens: 100, OutputTokens: 50, CostUSD: 0.42, SessionID: "sess-1"},
		Learnings: []Learning{{Type: "Pitfall", Title: "Registry pulls time out", Description: "the sandbox reaches only its gateway",
			Resource: "https://example.test/AGENTS.md", Tags: []string{"sandbox"}, Body: "Skip the gate and list it.", Scope: "repository"}},
		FindingItems: []ReviewFinding{{Severity: SeverityShouldFix, Title: "new", Body: "b", Path: "a.go", Line: 1},
			{ID: "f12-1", Title: "raised again"}},
		FindingAnswers: []FindingAnswer{{FindingID: "f12-1", Status: AnswerFixed},
			{FindingID: "f12-2", Status: AnswerDisagree, Reason: "intended"}},
		Questions:       []Question{{To: AskPerson, Text: "which locale?", Background: "a.go", Options: []QuestionOption{{Answer: "Dutch", Consequence: "as now", Advised: true}, {Answer: "English"}}}, {To: AskReviewer, Text: "cache?"}},
		QuestionAnswers: []QuestionAnswer{{QuestionID: "q10-2", Answer: "yes"}},
		CommentAnswers:  []CommentAnswer{{CommentID: "1801", Answer: "It is 9.50 now."}},
		DoneWhen:        []DoneWhen{{Criterion: "An order can be saved", Proof: "saves an order", Where: "/orders"}},
	}
	if err := ValidateBlackboard(full); err != nil {
		t.Errorf("full OutcomeReport fails ValidateBlackboard: %v", err)
	}
	if err := validate(t, sch, full); err != nil {
		t.Errorf("full OutcomeReport does not validate: %v", err)
	}
	if err := validate(t, sch, OutcomeReport{Outcome: work.OutcomeNoChangeNeeded, Learnings: []Learning{{Type: "Pitfall", Title: "no body"}}}); err == nil {
		t.Error("a learning without a body validates")
	}

	// ADR-0045: every usage figure a harness can report is on the contract.
	n := func(v int64) *int64 { return &v }
	cost := 0.41
	richUsage := OutcomeReport{
		Outcome: work.OutcomePROpened, Summary: "opened a PR",
		Usage: &Usage{
			InputTokens: 1200, OutputTokens: 9876, CostUSD: 0.58, SessionID: "sess-2",
			CacheReadInputTokens: n(812004), CacheCreationInputTokens: n(45210),
			Turns: n(37), DurationMs: n(412345), APIDurationMs: n(301200),
			ToolCalls: n(4), ToolCallsByKind: map[string]int64{"edit": 2, "read": 2},
			PeakContextTokens: n(150000), ContextWindowTokens: n(200000),
			ModelUsage: map[string]ModelUsage{"claude-sonnet-5": {
				InputTokens: n(1100), OutputTokens: n(9500), CacheReadInputTokens: n(800000),
				CacheCreationInputTokens: n(45000), CostUSD: &cost, ContextWindowTokens: n(200000),
			}},
		},
	}
	if err := validate(t, sch, richUsage); err != nil {
		t.Errorf("OutcomeReport with every usage figure does not validate: %v", err)
	}
	zeroes := OutcomeReport{Outcome: work.OutcomeNoChangeNeeded, Summary: "x",
		Usage: &Usage{ToolCalls: n(0), Turns: n(0), ToolCallsByKind: map[string]int64{}}}
	if err := validate(t, sch, zeroes); err != nil {
		t.Errorf("reported zero usage figures do not validate: %v", err)
	}

	minimal := OutcomeReport{Outcome: work.OutcomeNoChangeNeeded, Summary: "nothing to do"}
	if err := validate(t, sch, minimal); err != nil {
		t.Errorf("minimal OutcomeReport does not validate: %v", err)
	}

	// A reading Run's blackboard contribution (ADR-0011) and its verdict
	// (ADR-0017) — the one field by which an agent influences what runs next.
	for _, verdict := range []string{VerdictApprove, VerdictRequestChanges} {
		reader := OutcomeReport{
			Outcome: work.OutcomeNoChangeNeeded, Summary: "reviewed",
			Findings: "## security\n- the token is logged at debug",
			Verdict:  verdict,
		}
		if err := validate(t, sch, reader); err != nil {
			t.Errorf("OutcomeReport with verdict %q does not validate: %v", verdict, err)
		}
	}

	// A writing Run's account of its change (ADR-0042).
	writer := OutcomeReport{
		Outcome: work.OutcomePROpened, Summary: "opened a PR",
		Problem: "Refunds over €500 fail.", Solution: "- `refund.go` checks the limit first.",
	}
	if err := validate(t, sch, writer); err != nil {
		t.Errorf("OutcomeReport with a problem and solution does not validate: %v", err)
	}

	// ADR-0059: the worker's forge observation, in every state it can take.
	for _, d := range []Delivery{
		{Forge: "forgejo", Repository: "webgrip/example", Branch: "agent/vik-596", Observed: DeliveryOpened, Number: 7,
			URL: "https://forgejo.example/webgrip/example/pulls/7", Base: "main", Head: "2222222222222222222222222222222222222222"},
		{Repository: "webgrip/example", Branch: "agent/vik-596", Observed: DeliveryUpdated, Number: 7, URL: "https://forgejo.example/webgrip/example/pulls/7",
			Base: "main", Head: "2222222222222222222222222222222222222222", HeadBefore: "1111111111111111111111111111111111111111", HeadByOther: true},
		{Repository: "webgrip/example", Branch: "agent/vik-596", Observed: DeliveryNone},
		{Repository: "webgrip/example", Branch: "agent/vik-596", Observed: DeliveryUnknown, Reason: "GET /api/v1/repos/webgrip/example/pulls: HTTP 500"},
	} {
		delivered := OutcomeReport{Outcome: work.OutcomeNoChangeNeeded, Summary: "x", Delivery: &d}
		if err := validate(t, sch, delivered); err != nil {
			t.Errorf("delivery %q does not validate: %v", d.Observed, err)
		}
	}

	for _, h := range []RunHarness{
		{Name: "acp", Profile: "opencode", Version: "1.18.30", Agent: &HarnessAgent{Name: "opencode", Version: "1.18.30"}},
		{Name: "claude-code", Version: "2.1.4 (Claude Code)"},
		{Name: "exec"},
		{Name: "acp", Profile: "custom", Agent: &HarnessAgent{Name: "my-agent"}},
	} {
		recorded := OutcomeReport{Outcome: work.OutcomeNoChangeNeeded, Summary: "x", Harness: &h}
		if err := validate(t, sch, recorded); err != nil {
			t.Errorf("harness %+v does not validate: %v", h, err)
		}
	}
	for name, h := range map[string]RunHarness{
		"upper-case name":  {Name: "ACP"},
		"long version":     {Name: "acp", Version: strings.Repeat("v", 129)},
		"agent no name":    {Name: "acp", Agent: &HarnessAgent{Version: "1"}},
		"long agent title": {Name: "acp", Agent: &HarnessAgent{Name: strings.Repeat("a", 129)}},
	} {
		if err := validate(t, sch, OutcomeReport{Outcome: work.OutcomeNoChangeNeeded, Summary: "x", Harness: &h}); err == nil {
			t.Errorf("harness with %s validates", name)
		}
	}

	stuckOK := OutcomeReport{Outcome: work.OutcomeStuck, Summary: "blocked", StuckReason: "gate failed"}
	if err := validate(t, sch, stuckOK); err != nil {
		t.Errorf("stuck-with-reason does not validate: %v", err)
	}

	// failureReason is posted by the worker and stored in agent_runs; every
	// value of the taxonomy must be on the wire contract.
	for _, fr := range work.FailureReasons() {
		r := OutcomeReport{Outcome: work.OutcomeFailed, Summary: "failed", FailureReason: string(fr)}
		if err := validate(t, sch, r); err != nil {
			t.Errorf("failureReason %q does not validate: %v", fr, err)
		}
	}
}

func TestOutcomeReport_SchemaRejectsInvalid(t *testing.T) {
	sch := compileSchema(t, "outcomereport.v1.schema.json")

	// Stuck without a reason violates R4.
	stuckNoReason := OutcomeReport{Outcome: work.OutcomeStuck, Summary: "blocked"}
	if err := validate(t, sch, stuckNoReason); err == nil {
		t.Error("stuck without stuckReason validated; R4 requires the schema to reject it")
	}

	// Unknown outcome enum.
	if err := validate(t, sch, map[string]any{"outcome": "shipped", "summary": "x"}); err == nil {
		t.Error("unknown outcome enum validated")
	}

	// Unknown failure taxonomy value.
	if err := validate(t, sch, map[string]any{
		"outcome": "failed", "summary": "x", "failureReason": "vibes",
	}); err == nil {
		t.Error("unknown failureReason enum validated")
	}

	// An invented verdict. The enum is closed precisely because this field
	// decides whether more agent Runs happen (ADR-0017).
	if err := validate(t, sch, map[string]any{
		"outcome": "no_change_needed", "summary": "x", "verdict": "ship_it",
	}); err == nil {
		t.Error("unknown verdict enum validated")
	}

	// ADR-0121: the blackboard fields' shapes are closed, and Go agrees.
	for name, extra := range map[string]map[string]any{
		"disagree without reason": {"findingAnswers": []any{map[string]any{"findingId": "f1-1", "status": "disagree"}}},
		"disagree blank reason":   {"findingAnswers": []any{map[string]any{"findingId": "f1-1", "status": "disagree", "reason": " "}}},
		"unknown answer status":   {"findingAnswers": []any{map[string]any{"findingId": "f1-1", "status": "ignored"}}},
		"answer names a question": {"findingAnswers": []any{map[string]any{"findingId": "q1-1", "status": "fixed"}}},
		"finding without title":   {"findingItems": []any{map[string]any{"body": "x"}}},
		"invented finding id":     {"findingItems": []any{map[string]any{"id": "F-1", "title": "x"}}},
		"unknown severity":        {"findingItems": []any{map[string]any{"title": "x", "severity": "critical"}}},
		"question to a team":      {"questions": []any{map[string]any{"to": "team", "text": "x"}}},
		"question with an id":     {"questions": []any{map[string]any{"id": "q1-1", "to": "person", "text": "x"}}},
		"empty question answer":   {"questionAnswers": []any{map[string]any{"questionId": "q1-1", "answer": ""}}},
		"empty comment answer":    {"commentAnswers": []any{map[string]any{"commentId": "1801", "answer": " "}}},
		"comment id with a space": {"commentAnswers": []any{map[string]any{"commentId": "18 01", "answer": "yes"}}},
		"answer to no comment":    {"commentAnswers": []any{map[string]any{"answer": "yes"}}},
	} {
		body := map[string]any{"outcome": "no_change_needed", "summary": "x"}
		for k, v := range extra {
			body[k] = v
		}
		if err := validate(t, sch, body); err == nil {
			t.Errorf("%s: schema accepted it", name)
		}
		b, _ := json.Marshal(body)
		var rep OutcomeReport
		if err := json.Unmarshal(b, &rep); err == nil && ValidateBlackboard(rep) == nil {
			t.Errorf("%s: ValidateBlackboard accepted it", name)
		}
	}

	for name, usage := range map[string]map[string]any{
		"negative turns":         {"turns": -1},
		"unknown usage key":      {"vibes": 3},
		"unknown modelUsage key": {"modelUsage": map[string]any{"m": map[string]any{"webSearchRequests": 0}}},
		"fractional tool calls":  {"toolCalls": 1.5},
	} {
		if err := validate(t, sch, map[string]any{"outcome": "no_change_needed", "summary": "x", "usage": usage}); err == nil {
			t.Errorf("usage with %s validated", name)
		}
	}

	for name, delivery := range map[string]map[string]any{
		"invented observation": {"repository": "o/r", "branch": "b", "observed": "merged"},
		"no repository":        {"branch": "b", "observed": "none"},
		"short head":           {"repository": "o/r", "branch": "b", "observed": "opened", "number": 1, "head": "abc123"},
		"unknown key":          {"repository": "o/r", "branch": "b", "observed": "none", "trusted": true},
	} {
		if err := validate(t, sch, map[string]any{"outcome": "no_change_needed", "summary": "x", "delivery": delivery}); err == nil {
			t.Errorf("delivery with %s validated", name)
		}
	}

	// A learning's scope is a closed enum (ADR-0088, proposed): an invented
	// one would be a Promotion request nothing can decide.
	if err := validate(t, sch, map[string]any{"outcome": "no_change_needed", "summary": "x",
		"learnings": []any{map[string]any{"type": "Fact", "title": "t", "body": "b", "scope": "everyone"}}}); err == nil {
		t.Error("a learning with scope everyone validated")
	}

	// Zero-value report ("no structured signal") is an internal sentinel,
	// never a valid wire message.
	if err := validate(t, sch, OutcomeReport{}); err == nil {
		t.Error("zero-value OutcomeReport validated; outcome enum must reject the empty string")
	}
}

func TestRunAPI_SchemaCompiles(t *testing.T) {
	sch := compileSchema(t, "run-api.v1.schema.json")
	_ = sch // compilation exercises the cross-file $refs
}

func TestRunNotes_MatchTheRunAPISchema(t *testing.T) {
	learning := Learning{Type: "Pitfall", Title: "t", Body: "b"}
	for def, body := range map[string]any{
		"runNotesRequest":  RunNotesRequest{Notes: []RunNote{{Key: "3", Learning: learning}, {Key: "stop", ByWorker: true, Learning: learning}}},
		"runNotesResponse": RunNotesResponse{Queued: 2},
	} {
		if err := validate(t, compileSchema(t, "run-api.v1.schema.json#/$defs/"+def), body); err != nil {
			t.Errorf("%s violates the contract: %v", def, err)
		}
	}
	if err := validate(t, compileSchema(t, "run-api.v1.schema.json#/$defs/runNotesRequest"),
		map[string]any{"notes": []any{map[string]any{"key": "../x", "learning": map[string]any{"type": "F", "title": "t", "body": "b"}}}}); err == nil {
		t.Error("a note key outside [a-z0-9-] validated")
	}
}
