package worker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/gatewaycontract"
	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/harness/claudeplugins"
	"github.com/ploeg-hq/ploeg/pkg/harness/skills"
	"github.com/ploeg-hq/ploeg/pkg/llmbroker"
	"github.com/ploeg-hq/ploeg/pkg/toolregistry"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

func skillNames(e *work.RunEquipment) []string {
	var out []string
	for _, s := range e.Skills {
		name := string(s.Source) + ":" + s.Name
		if s.From != "" {
			name += "@" + s.From
		}
		out = append(out, name)
	}
	return out
}

func clonedFiles(t *testing.T, paths ...string) (string, []work.InstructionFile) {
	t.Helper()
	dir := t.TempDir()
	for _, p := range paths {
		if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, p), []byte("# "+p+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	scan, err := scanInstructionFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	return dir, scan.Files
}

func TestEquipmentNamesOnlyWhatTheHarnessTakesFromTheClone(t *testing.T) {
	dir, files := clonedFiles(t, "AGENTS.md", "CLAUDE.md", "docs/AGENTS.md", ".claude/rules/php.md",
		".claude/skills/style/SKILL.md", ".claude/skills/style/more/SKILL.md", ".claude/skills/README.md",
		".agents/skills/style/SKILL.md", ".agents/skills/tests/SKILL.md", ".openhands/skills/hands/SKILL.md")
	for name, tc := range map[string]struct {
		harness      HarnessConfig
		skills       []string
		instructions []string
	}{
		"claude-code": {HarnessConfig{Name: "claude-code"},
			[]string{"repository:style@.claude/skills"}, []string{"CLAUDE.md", ".claude/rules/php.md"}},
		"openhands": {HarnessConfig{Name: "acp", ACP: ACPConfig{Profile: "openhands"}},
			[]string{"repository:style@.agents/skills", "repository:tests@.agents/skills", "repository:hands@.openhands/skills"}, []string{"AGENTS.md", ".claude/rules/php.md"}},
		"opencode": {HarnessConfig{Name: "acp", ACP: ACPConfig{Profile: "opencode"}},
			[]string{"repository:style@.agents/skills", "repository:tests@.agents/skills"}, []string{"AGENTS.md", ".claude/rules/php.md"}},
		"goose": {HarnessConfig{Name: "acp", ACP: ACPConfig{Profile: "goose"}},
			[]string{"repository:style@.agents/skills", "repository:tests@.agents/skills"}, []string{"AGENTS.md", ".claude/rules/php.md"}},
		"a replaced configuration": {HarnessConfig{Name: "acp", ACP: ACPConfig{Profile: "opencode", ConfigJSON: "{}"}},
			nil, []string{".claude/rules/php.md"}},
		"a program of the Team's own": {HarnessConfig{Name: "exec"}, nil, []string{".claude/rules/php.md"}},
	} {
		t.Run(name, func(t *testing.T) {
			got := runEquipment{reads: ReadsFromRepository(tc.harness), cloneDir: dir, instructions: files, rulesTold: true}.startedWith(tc.harness.Name, nil)
			if names := skillNames(got); !slices.Equal(names, tc.skills) {
				t.Errorf("skills = %v, want %v", names, tc.skills)
			}
			if !slices.Equal(got.Instructions, tc.instructions) {
				t.Errorf("instructions = %v, want %v", got.Instructions, tc.instructions)
			}
		})
	}
}

func TestEveryACPProfileButCustomNamesWhatItReads(t *testing.T) {
	for _, profile := range []string{"openhands", "opencode", "qwen-code", "goose", "pi", "hermes", "codex"} {
		if r := ReadsFromRepository(HarnessConfig{Name: "acp", ACP: ACPConfig{Profile: profile}}); len(r.SkillDirs) == 0 || len(r.Instructions) == 0 {
			t.Errorf("%s reads %+v", profile, r)
		}
	}
	if r := ReadsFromRepository(HarnessConfig{Name: "acp", ACP: ACPConfig{Profile: "custom"}}); len(r.SkillDirs)+len(r.Instructions) != 0 {
		t.Errorf("custom reads %+v, want unknown", r)
	}
}

func TestARunWithPluginsNamesTheirSkillsAndNotTheClones(t *testing.T) {
	dir, files := clonedFiles(t, "CLAUDE.md", ".claude/skills/style/SKILL.md")
	plugin, _ := clonedFiles(t, "skills/estimate/SKILL.md")
	got := runEquipment{reads: ReadsFromRepository(HarnessConfig{Name: "claude-code"}), cloneDir: dir, instructions: files,
		plugins: []claudeplugins.Result{{Name: "atelier", Version: "1.2.0", Dir: plugin}, {Name: "refused", Refused: "no marketplace"}},
	}.startedWith("claude-code", nil)
	if names := skillNames(got); !slices.Equal(names, []string{"plugin:estimate@atelier"}) {
		t.Errorf("skills = %v", names)
	}
	if !slices.Equal(got.Plugins, []work.EquippedPlugin{{Name: "atelier", Version: "1.2.0"}}) {
		t.Errorf("plugins = %+v", got.Plugins)
	}
}

func TestAHarnessThatWorksElsewhereReportsNoEquipment(t *testing.T) {
	if got := (runEquipment{}).startedWith("claude-environment", nil); got != nil {
		t.Fatalf("claude-environment reports %+v", got)
	}
}

type connectedAdapter struct{ promptingAdapter }

func (connectedAdapter) Run(ctx context.Context, _ harness.TaskSpec, env harness.RunEnv) (harness.OutcomeReport, error) {
	harness.ReportPromptStart(ctx, env, 0, 0)
	return harness.OutcomeReport{Outcome: work.OutcomeNoChangeNeeded, Summary: "nothing to change"}, nil
}

func TestTheWorkerReportsTheEquipmentOfTheRunItStarts(t *testing.T) {
	bundle := skillTar(t, map[string]string{"house-style/SKILL.md": "---\nname: house-style\n---\nKeep it small.\n"})
	read, e := toolregistry.ReadBundle(bundle)
	if e != nil {
		t.Fatal(e)
	}
	forge := gitForge(t, map[string]string{"AGENTS.md": "# rules\n", ".agents/skills/modules/SKILL.md": "---\nname: modules\n---\n"})
	var mu sync.Mutex
	var started []work.Checkpoint
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/api/v1/claim":
			_ = json.NewEncoder(w).Encode(ClaimResponse{RunToken: "rt", ControlToken: "capability", CredentialGateway: true, Deadline: time.Now().Add(time.Minute),
				WorkItem: work.WorkItem{ID: "1", ExternalID: "7", Title: "t"}, Role: "reviewer", PreAuthor: true})
		case "/api/v1/runs/rt/tools":
			_ = json.NewEncoder(w).Encode(gatewaycontract.RunTools{MCPServers: []string{"tracker"}, Skills: []gatewaycontract.RunSkills{{Key: "house", Digest: read.Digest}}})
		case "/api/v1/runs/rt/skills/" + read.Digest:
			_, _ = w.Write(bundle)
		case "/api/v1/runs/rt/checkpoint":
			var cp work.Checkpoint
			if err := json.NewDecoder(r.Body).Decode(&cp); err != nil {
				t.Errorf("checkpoint body: %v", err)
			}
			if cp.Phase == work.PhasePromptStarted {
				started = append(started, cp)
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()
	hc := HarnessConfig{Name: "acp", ACP: ACPConfig{Profile: "opencode"}}
	workDir := t.TempDir()
	makeWritable(t, workDir)
	cfg := Config{Team: "bronze", Role: "reviewer", WorkDir: workDir, HarnessTimeout: time.Minute, RepositoryReads: ReadsFromRepository(hc),
		CredentialGateway: true, GatewayMCPURL: srv.URL, GatewayForgeURL: forge, APIURL: srv.URL, ForgeURL: forge,
		DefaultForge: harness.ForgeForgejo, ForgeTokenAccess: ForgeTokenReadOnly, LLMBaseURL: srv.URL,
		RepoOwner: "webgrip", RepoName: "example", BaseBranch: "development"}
	if err := New(cfg, connectedAdapter{}, llmbroker.Static{Key: "sk-test"}, discardLog()).RunContext(context.Background()); err != nil {
		t.Fatalf("RunContext: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(started) != 1 || started[0].Equipment == nil {
		t.Fatalf("prompt_started checkpoints = %+v, want one with equipment", started)
	}
	got := started[0].Equipment
	want := []string{"ploeg:" + skills.ReviewAgainstWorkItem, "ploeg:" + skills.VerifyBeforeHandoff, "registry:house-style@house", "repository:modules@.agents/skills"}
	if names := skillNames(got); !slices.Equal(names, want) {
		t.Errorf("skills = %v, want %v", names, want)
	}
	for _, s := range got.Skills {
		if !strings.HasPrefix(s.Digest, "sha256:") {
			t.Errorf("%s has digest %q", s.Name, s.Digest)
		}
	}
	if !slices.Equal(got.Tools, []work.EquippedTool{{Name: "tracker", Source: work.ToolsFromRegistry}}) || !slices.Equal(got.Instructions, []string{"AGENTS.md"}) || got.Omitted != 0 {
		t.Errorf("equipment = %+v", got)
	}
}
