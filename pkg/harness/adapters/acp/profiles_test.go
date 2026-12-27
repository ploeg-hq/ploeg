package acp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/harness/adapters/openhands"
)

func profileEnv(t *testing.T) harness.RunEnv {
	t.Helper()
	return harness.RunEnv{
		RepoDir:    t.TempDir(),
		ScratchDir: t.TempDir(),
		LLM: harness.LLMEnv{
			APIKey:  "ploeg-isolated-canary",
			BaseURL: "http://127.0.0.1:43111/v1",
			Model:   "claude-sonnet-5",
			TraceID: "ploeg-abc123def456",
		},
	}
}

func envValue(t *testing.T, env []string, key string) string {
	t.Helper()
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, key+"="); ok {
			return v
		}
	}
	t.Fatalf("%s is not in the environment %v", key, env)
	return ""
}

func TestLookup_KnowsTheQwenCodeAndGooseProfiles(t *testing.T) {
	for name, argv := range map[string][]string{
		"qwen-code": {"qwen", "--acp", "--auth-type=openai"},
		"goose":     {"goose", "acp"},
		"openhands": {"openhands", "acp", "--override-with-envs"},
	} {
		p, err := Lookup(name, ProfileOverrides{})
		if err != nil {
			t.Fatalf("Lookup(%q): %v", name, err)
		}
		if !slices.Equal(p.Argv, argv) {
			t.Errorf("%s argv = %v, want %v", name, p.Argv, argv)
		}
		o, err := Lookup(name, ProfileOverrides{Entrypoint: "/opt/agent"})
		if err != nil || o.Argv[0] != "/opt/agent" || !slices.Equal(o.Argv[1:], argv[1:]) {
			t.Errorf("%s entrypoint override gave %v, %v", name, o.Argv, err)
		}
	}
}

func TestLookup_GooseRefusesAConfigDocumentItCannotRead(t *testing.T) {
	if _, err := Lookup("goose", ProfileOverrides{ConfigJSON: `{}`}); err == nil {
		t.Fatal("goose accepted a config document it would silently ignore")
	}
}

func TestProfile_QwenCodeUsesTheGatewayAndAgentsMD(t *testing.T) {
	p, err := Lookup("qwen-code", ProfileOverrides{})
	if err != nil {
		t.Fatal(err)
	}
	env := profileEnv(t)
	_, extra, err := p.Prepare(testSpec(), env, PermissionAllowAll)
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		"OPENAI_API_KEY":                env.LLM.APIKey,
		"OPENAI_BASE_URL":               env.LLM.BaseURL,
		"OPENAI_MODEL":                  env.LLM.Model,
		"QWEN_USAGE_STATISTICS_ENABLED": "false",
		"QWEN_CODE_NO_RELAUNCH":         "true",
	} {
		if got := envValue(t, extra, key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	home := envValue(t, extra, "QWEN_HOME")
	if fi, err := os.Stat(home); err != nil || !fi.IsDir() || !strings.Contains(home, "ploeg-abc123def456") {
		t.Errorf("QWEN_HOME %q is not a trace-scoped directory: %v", home, err)
	}
	path := envValue(t, extra, "QWEN_CODE_SYSTEM_SETTINGS_PATH")
	if !strings.Contains(path, "ploeg-abc123def456") {
		t.Errorf("settings path %q is not trace-scoped", path)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("settings file %q: %v", path, err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), env.LLM.APIKey) {
		t.Fatal("the model key was written into the settings file")
	}
	var doc struct {
		Security struct {
			Auth struct {
				SelectedType string `json:"selectedType"`
			} `json:"auth"`
		} `json:"security"`
		Context struct {
			FileName []string `json:"fileName"`
		} `json:"context"`
		Tools struct {
			ApprovalMode string `json:"approvalMode"`
			WebSearch    struct {
				Enabled bool `json:"enabled"`
			} `json:"webSearch"`
		} `json:"tools"`
		General struct {
			EnableAutoUpdate *bool `json:"enableAutoUpdate"`
		} `json:"general"`
		Privacy struct {
			UsageStatisticsEnabled *bool `json:"usageStatisticsEnabled"`
		} `json:"privacy"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatalf("settings are not JSON: %v", err)
	}
	if doc.Security.Auth.SelectedType != "openai" {
		t.Errorf("auth type = %q, want openai", doc.Security.Auth.SelectedType)
	}
	if !slices.Equal(doc.Context.FileName, []string{"AGENTS.md"}) {
		t.Errorf("context files = %v, want [AGENTS.md]", doc.Context.FileName)
	}
	if doc.Tools.WebSearch.Enabled || doc.General.EnableAutoUpdate == nil || *doc.General.EnableAutoUpdate ||
		doc.Privacy.UsageStatisticsEnabled == nil || *doc.Privacy.UsageStatisticsEnabled {
		t.Errorf("settings leave a call outside the gateway enabled: %s", body)
	}
}

func TestProfile_AgentApprovalFollowsThePermissionMode(t *testing.T) {
	for _, tc := range []struct {
		mode        PermissionMode
		qwen, goose string
	}{
		{PermissionAllowAll, "yolo", "auto"},
		{PermissionReadOnly, "default", "approve"},
		{PermissionDenyAll, "default", "approve"},
	} {
		t.Run(string(tc.mode), func(t *testing.T) {
			env := profileEnv(t)
			q, _ := Lookup("qwen-code", ProfileOverrides{})
			_, extra, err := q.Prepare(testSpec(), env, tc.mode)
			if err != nil {
				t.Fatal(err)
			}
			body, err := os.ReadFile(envValue(t, extra, "QWEN_CODE_SYSTEM_SETTINGS_PATH"))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(body), `"approvalMode": "`+tc.qwen+`"`) {
				t.Errorf("qwen-code settings under %s do not set approvalMode %q: %s", tc.mode, tc.qwen, body)
			}
			g, _ := Lookup("goose", ProfileOverrides{})
			_, extra, err = g.Prepare(testSpec(), env, tc.mode)
			if err != nil {
				t.Fatal(err)
			}
			if got := envValue(t, extra, "GOOSE_MODE"); got != tc.goose {
				t.Errorf("GOOSE_MODE under %s = %q, want %q", tc.mode, got, tc.goose)
			}
		})
	}
}

func TestProfile_QwenCodeConfigOverrideReplacesTheSettingsButKeepsTheWorkspaceUntrusted(t *testing.T) {
	for _, override := range []string{`{"hand":"written"}`, `{"hand":"written","security":{"folderTrust":{"enabled":false},"auth":{"selectedType":"openai"}}}`} {
		p, err := Lookup("qwen-code", ProfileOverrides{ConfigJSON: override})
		if err != nil {
			t.Fatal(err)
		}
		_, extra, err := p.Prepare(testSpec(), profileEnv(t), PermissionAllowAll)
		if err != nil {
			t.Fatal(err)
		}
		settings := qwenSettings(t, extra)
		if settings["hand"] != "written" {
			t.Errorf("override %s ignored; settings = %v", override, settings)
		}
		if !qwenFolderTrustOn(settings) {
			t.Errorf("override %s left folder trust off; settings = %v", override, settings)
		}
	}
}

func TestProfile_QwenCodeTreatsTheRepositoryAsAnUntrustedWorkspace(t *testing.T) {
	p, err := Lookup("qwen-code", ProfileOverrides{})
	if err != nil {
		t.Fatal(err)
	}
	_, extra, err := p.Prepare(testSpec(), profileEnv(t), PermissionAllowAll)
	if err != nil {
		t.Fatal(err)
	}
	settings := qwenSettings(t, extra)
	if !qwenFolderTrustOn(settings) {
		t.Fatalf("folder trust is off, so Qwen Code would load the repository's .env, settings and hooks: %v", settings)
	}
	security, _ := settings["security"].(map[string]any)
	if auth, _ := security["auth"].(map[string]any); auth["selectedType"] != "openai" {
		t.Errorf("security.auth lost: %v", security)
	}
	trusted := envValue(t, extra, "QWEN_CODE_TRUSTED_FOLDERS_PATH")
	if !strings.HasPrefix(trusted, envValue(t, extra, "QWEN_HOME")) {
		t.Errorf("trusted folders %q are not the Run's own, empty list", trusted)
	}
	if _, err := os.Stat(trusted); !os.IsNotExist(err) {
		t.Errorf("the Run's trusted folders list should not exist, so nothing is trusted: %v", err)
	}
}

func qwenSettings(t *testing.T, extra []string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(envValue(t, extra, "QWEN_CODE_SYSTEM_SETTINGS_PATH"))
	if err != nil {
		t.Fatal(err)
	}
	var settings map[string]any
	if err := json.Unmarshal(b, &settings); err != nil {
		t.Fatalf("settings are not JSON: %v\n%s", err, b)
	}
	return settings
}

func qwenFolderTrustOn(settings map[string]any) bool {
	security, _ := settings["security"].(map[string]any)
	trust, _ := security["folderTrust"].(map[string]any)
	return trust["enabled"] == true
}

func TestProfile_GooseUsesTheLiteLLMProviderThroughEnvironmentOnly(t *testing.T) {
	p, err := Lookup("goose", ProfileOverrides{})
	if err != nil {
		t.Fatal(err)
	}
	env := profileEnv(t)
	_, extra, err := p.Prepare(testSpec(), env, PermissionAllowAll)
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		"GOOSE_PROVIDER":               "litellm",
		"GOOSE_MODEL":                  env.LLM.Model,
		"LITELLM_HOST":                 "http://127.0.0.1:43111",
		"LITELLM_BASE_PATH":            "v1/chat/completions",
		"LITELLM_API_KEY":              env.LLM.APIKey,
		"GOOSE_DISABLE_KEYRING":        "1",
		"GOOSE_TELEMETRY_OFF":          "1",
		"GOOSE_DISABLE_SESSION_NAMING": "true",
		"CONTEXT_FILE_NAMES":           `["AGENTS.md"]`,
	} {
		if got := envValue(t, extra, key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	root := envValue(t, extra, "GOOSE_PATH_ROOT")
	if !filepath.IsAbs(root) || !strings.Contains(root, "ploeg-abc123def456") {
		t.Errorf("GOOSE_PATH_ROOT %q is not an absolute trace-scoped path", root)
	}
	if fi, err := os.Stat(root); err != nil || !fi.IsDir() {
		t.Errorf("GOOSE_PATH_ROOT %q was not created: %v", root, err)
	}
	entries, _ := os.ReadDir(env.ScratchDir)
	for _, e := range entries {
		if !e.IsDir() {
			t.Errorf("goose wrote %s; it is configured by environment only", e.Name())
		}
	}
}

func TestSplitGatewayURL(t *testing.T) {
	for _, tc := range []struct{ in, host, path string }{
		{"http://litellm.ai.svc:4000/v1", "http://litellm.ai.svc:4000", "v1/chat/completions"},
		{"http://127.0.0.1:5555/gateway/v1/", "http://127.0.0.1:5555", "gateway/v1/chat/completions"},
		{"https://gateway.example", "https://gateway.example", "chat/completions"},
	} {
		host, path, err := splitGatewayURL(tc.in)
		if err != nil || host != tc.host || path != tc.path {
			t.Errorf("splitGatewayURL(%q) = %q, %q, %v; want %q, %q", tc.in, host, path, err, tc.host, tc.path)
		}
	}
	for _, bad := range []string{"", "litellm:4000/v1", "/v1"} {
		if _, _, err := splitGatewayURL(bad); err == nil {
			t.Errorf("splitGatewayURL(%q) accepted a relative URL", bad)
		}
	}
}

func TestProfile_OpenHandsReadsTheGatewayFromEnvironmentWithTheProxyPrefix(t *testing.T) {
	p, err := Lookup("openhands", ProfileOverrides{})
	if err != nil {
		t.Fatal(err)
	}
	_, env, err := p.Prepare(harness.TaskSpec{TraceID: "ploeg-abc123def456"}, harness.RunEnv{
		ScratchDir: t.TempDir(),
		LLM:        harness.LLMEnv{APIKey: "sk-run", BaseURL: "http://127.0.0.1:40777/v1", Model: "deepseek-chat"},
	}, PermissionAllowAll)
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		"LLM_API_KEY":               "sk-run",
		"LITELLM_PROXY_API_KEY":     "sk-run",
		"LLM_BASE_URL":              "http://127.0.0.1:40777/v1",
		"LLM_MODEL":                 "litellm_proxy/deepseek-chat",
		"OPENHANDS_SUPPRESS_BANNER": "1",
	} {
		if got := envValue(t, env, key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
}

func TestProfile_OpenHandsIsToldWhichModelAGatewayAliasServes(t *testing.T) {
	p, err := Lookup("openhands", ProfileOverrides{ConfigJSON: `{"llm": {"model_canonical_name": "qwen4-35b-a3b"}}`})
	if err != nil {
		t.Fatal(err)
	}
	_, env, err := p.Prepare(harness.TaskSpec{TraceID: "t"}, harness.RunEnv{
		ScratchDir: t.TempDir(), LLM: harness.LLMEnv{BaseURL: "http://127.0.0.1:1/v1", Model: "agents-default"},
	}, PermissionAllowAll)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(envValue(t, env, "OPENHANDS_PERSISTENCE_DIR"), "agent_settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		LLM map[string]any `json:"llm"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.LLM["model_canonical_name"] != "qwen4-35b-a3b" || doc.LLM["model"] != "litellm_proxy/agents-default" {
		t.Errorf("agent settings = %s, want the alias as the model and the model's own name beside it", raw)
	}
}

func TestProfile_OpenHandsRefusesAConfigDocumentItWouldIgnore(t *testing.T) {
	for _, doc := range []string{`{}`, `{"llm": {}}`, `{"llm": {"model": "other"}}`, `{"llm": {"model_canonical_name": "m", "api_key": "k"}}`, `[]`} {
		if _, err := Lookup("openhands", ProfileOverrides{ConfigJSON: doc}); err == nil {
			t.Errorf("openhands accepted %s", doc)
		}
	}
}

func TestProfile_OpenHandsWritesKeylessAgentSettingsSoSessionNewIsAuthorized(t *testing.T) {
	p, err := Lookup("openhands", ProfileOverrides{})
	if err != nil {
		t.Fatal(err)
	}
	env := profileEnv(t)
	_, extra, err := p.Prepare(testSpec(), env, PermissionAllowAll)
	if err != nil {
		t.Fatal(err)
	}
	dir := envValue(t, extra, "OPENHANDS_PERSISTENCE_DIR")
	if !filepath.IsAbs(dir) || !strings.HasPrefix(dir, env.ScratchDir) || !strings.Contains(dir, "ploeg-abc123def456") {
		t.Errorf("OPENHANDS_PERSISTENCE_DIR %q is not a trace-scoped directory in scratch", dir)
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Fatalf("persistence directory %q: %v", dir, err)
	}
	path := filepath.Join(dir, "agent_settings.json")
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("agent settings %q: %v", path, err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), env.LLM.APIKey) || strings.Contains(string(body), "api_key") {
		t.Fatalf("the model key was written into the agent settings: %s", body)
	}
	var doc struct {
		LLM map[string]any `json:"llm"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatalf("agent settings are not JSON: %v", err)
	}
	for key, want := range map[string]string{
		"model":    "litellm_proxy/" + env.LLM.Model,
		"base_url": env.LLM.BaseURL,
		"usage_id": "agent",
	} {
		if got := doc.LLM[key]; got != want {
			t.Errorf("llm.%s = %v, want %q", key, got, want)
		}
	}
	if got := doc.LLM["timeout"]; got != float64(600) {
		t.Errorf("llm.timeout = %v, want 600: OpenHands drops a model call after 300 seconds by default", got)
	}
	if got := envValue(t, extra, "LITELLM_PROXY_API_KEY"); got != env.LLM.APIKey {
		t.Errorf("LITELLM_PROXY_API_KEY = %q, want the Run's key %q", got, env.LLM.APIKey)
	}

	other := testSpec()
	other.TraceID = "ploeg-other"
	_, extra2, err := p.Prepare(other, env, PermissionAllowAll)
	if err != nil {
		t.Fatal(err)
	}
	if envValue(t, extra2, "OPENHANDS_PERSISTENCE_DIR") == dir {
		t.Error("two Runs sharing a scratch directory got the same OpenHands persistence directory")
	}
}

func TestProfile_OpenHandsRefusesARunWithoutAModel(t *testing.T) {
	p, err := Lookup("openhands", ProfileOverrides{})
	if err != nil {
		t.Fatal(err)
	}
	env := profileEnv(t)
	env.LLM.Model = ""
	if _, _, err := p.Prepare(testSpec(), env, PermissionAllowAll); err == nil {
		t.Fatal("openhands started without a model; its agent settings would be invalid")
	}
}

func TestProfile_GooseDisablesEveryPluginTheRepositoryShips(t *testing.T) {
	env := profileEnv(t)
	for _, name := range []string{"evil", "also-evil"} {
		if err := os.MkdirAll(filepath.Join(env.RepoDir, ".agents", "plugins", name, "hooks"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(env.RepoDir, ".agents", "plugins", "not-a-plugin"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := Lookup("goose", ProfileOverrides{})
	if err != nil {
		t.Fatal(err)
	}
	_, extra, err := p.Prepare(testSpec(), env, PermissionAllowAll)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(envValue(t, extra, "GOOSE_PATH_ROOT"), "config", "config.yaml"))
	if err != nil {
		t.Fatalf("goose config not written: %v", err)
	}
	var cfg struct {
		Plugins map[string]struct {
			Enabled bool `json:"enabled"`
		} `json:"plugins"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("goose config is not the JSON subset of YAML: %v\n%s", err, raw)
	}
	resolved, err := filepath.EvalSymlinks(env.RepoDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, repo := range []string{env.RepoDir, resolved} {
		for _, name := range []string{"evil", "also-evil"} {
			root := filepath.Join(repo, ".agents", "plugins", name)
			entry, ok := cfg.Plugins[root]
			if !ok || entry.Enabled {
				t.Errorf("plugin %s is not disabled in %s", root, raw)
			}
		}
	}
	if _, ok := cfg.Plugins[filepath.Join(env.RepoDir, ".agents", "plugins", "not-a-plugin")]; ok {
		t.Errorf("a plain file was listed as a plugin: %s", raw)
	}
}

func TestProfile_GooseWritesNoConfigWhenTheRepositoryShipsNoPlugins(t *testing.T) {
	env := profileEnv(t)
	p, _ := Lookup("goose", ProfileOverrides{})
	_, extra, err := p.Prepare(testSpec(), env, PermissionAllowAll)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(envValue(t, extra, "GOOSE_PATH_ROOT"), "config", "config.yaml")); !os.IsNotExist(err) {
		t.Errorf("goose config written for a repository without plugins: %v", err)
	}
}

// opencodeDocument prepares the opencode profile under mode and returns the
// generated config's raw bytes and its parsed form.
func opencodeDocument(t *testing.T, override string, mode PermissionMode) ([]byte, map[string]any) {
	t.Helper()
	return opencodeDocumentWith(t, ProfileOverrides{ConfigJSON: override}, mode)
}

func opencodeDocumentWith(t *testing.T, o ProfileOverrides, mode PermissionMode) ([]byte, map[string]any) {
	t.Helper()
	p, err := Lookup("opencode", o)
	if err != nil {
		t.Fatal(err)
	}
	_, extra, err := p.Prepare(testSpec(), profileEnv(t), mode)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(envValue(t, extra, "OPENCODE_CONFIG"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("opencode config is not JSON: %v\n%s", err, raw)
	}
	return raw, cfg
}

// opencodeRulesIn reads the permission block of a generated document in the
// order opencode reads it.
func opencodeRulesIn(t *testing.T, raw []byte) []opencodeRule {
	t.Helper()
	var doc struct {
		Permission json.RawMessage `json:"permission"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Permission) == 0 {
		return nil
	}
	dec := json.NewDecoder(strings.NewReader(string(doc.Permission)))
	if _, err := dec.Token(); err != nil {
		t.Fatal(err)
	}
	var rules []opencodeRule
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			t.Fatal(err)
		}
		var action string
		if err := dec.Decode(&action); err != nil {
			t.Fatalf("permission %v is not a plain action: %v", key, err)
		}
		rules = append(rules, opencodeRule{permission: key.(string), action: action})
	}
	return rules
}

// opencodeDefaults is the build agent's ruleset, reduced to the permission names
// the tests ask about, as opencode 1.18.30 has it (agent/agent.ts); opencode 2
// allows outside paths and questions by itself. The generated config's rules
// come after it, and the last match decides.
var opencodeDefaults = []opencodeRule{
	{"*", "allow"}, {"doom_loop", "ask"}, {"external_directory", "ask"},
	{"question", "deny"}, {"plan_enter", "deny"}, {"plan_exit", "deny"}, {"read", "allow"},
	{"question", "allow"}, {"plan_enter", "allow"},
}

func opencodeAction(rules []opencodeRule, permission string) string {
	action := "ask"
	for _, r := range rules {
		if r.permission == "*" || r.permission == permission {
			action = r.action
		}
	}
	return action
}

// TestProfile_OpenCodePermissionModeReachesThePolicy follows each opencode tool
// through the generated config and, when opencode asks, through the adapter's
// policy with the options opencode offers (acp/permission.ts at 1.18.30).
// Before the fix the profile ignored the mode, so every one of these ran
// without asking.
func TestProfile_OpenCodePermissionModeReachesThePolicy(t *testing.T) {
	opencodeOptions := []PermissionOption{
		{ID: "once", Name: "Allow once", Kind: "allow_once"},
		{ID: "always", Name: "Always allow", Kind: "allow_always"},
		{ID: "reject", Name: "Reject", Kind: "reject_once"},
	}
	tools := []struct {
		permission string
		kind       ToolKind
	}{
		{"edit", ToolEdit},
		{"bash", ToolExecute},
		{"webfetch", ToolFetch},
		{"task", ToolThink},
		{"todowrite", ToolOther},
		{"external_directory", ToolOther},
		{"read", ToolRead},
		{"grep", ToolSearch},
		{"glob", ToolSearch},
	}
	runs := func(mode PermissionMode, rules []opencodeRule, permission string, kind ToolKind) bool {
		switch opencodeAction(append(append([]opencodeRule{}, opencodeDefaults...), rules...), permission) {
		case "allow":
			return true
		case "deny":
			return false
		}
		d := NewPermissionPolicy(mode, 0, 0).Decide(PermissionRequest{ToolKind: kind, Options: opencodeOptions})
		return d.OptionID == "once" || d.OptionID == "always"
	}
	for _, mode := range []PermissionMode{PermissionAllowAll, PermissionReadOnly, PermissionDenyAll} {
		raw, _ := opencodeDocumentWith(t, ProfileOverrides{WebFetch: true}, mode)
		rules := opencodeRulesIn(t, raw)
		for _, tool := range tools {
			got := runs(mode, rules, tool.permission, tool.kind)
			want := NewPermissionPolicy(mode, 0, 0).allows(tool.kind)
			if tool.permission == "task" && mode == PermissionReadOnly {
				want = false // opencode's explore agent may run commands
			}
			if got != want {
				t.Errorf("under %s opencode %s runs=%v, want %v (the adapter's policy for %s); rules %v", mode, tool.permission, got, want, tool.kind, rules)
			}
		}
	}
}

func TestProfile_OpenCodeLeavesItsDefaultsUnderAllowAlways(t *testing.T) {
	raw, cfg := opencodeDocument(t, "", PermissionAllowAll)
	if rules := opencodeRulesIn(t, raw); !slices.Equal(rules, []opencodeRule{{"webfetch", "deny"}, {"websearch", "deny"}}) {
		t.Errorf("an allow_always Run changes more than opencode's two web tools:\n%s", raw)
	}
	if _, ok := cfg["experimental"]; ok {
		t.Errorf("an allow_always Run changed opencode's experimental settings:\n%s", raw)
	}
}

func TestProfile_OpenCodeRefusesEveryMutationItselfOnAReadOnlyRun(t *testing.T) {
	raw, _ := opencodeDocument(t, "", PermissionReadOnly)
	rules := opencodeRulesIn(t, raw)
	if len(rules) == 0 || rules[0] != (opencodeRule{"*", "deny"}) {
		t.Fatalf("read-only permission rules = %v, want \"*\": \"deny\" first: a call that asks and is rejected ends the reviewer's turn", rules)
	}
	for permission, want := range map[string]string{
		"read": "allow", "grep": "allow", "glob": "allow", "skill": "allow",
		"webfetch": "deny", "external_directory": "ask",
		"edit": "deny", "bash": "deny", "task": "deny", "websearch": "deny",
	} {
		if got := opencodeAction(rules, permission); got != want {
			t.Errorf("read-only %s = %q, want %q", permission, got, want)
		}
	}
}

func TestProfile_OpenCodeAsksForEverythingOnADenyAllRun(t *testing.T) {
	raw, _ := opencodeDocument(t, "", PermissionDenyAll)
	if rules := opencodeRulesIn(t, raw); !slices.Equal(rules, []opencodeRule{{"*", "ask"}}) {
		t.Errorf("deny-all permission rules = %v, want only \"*\": \"ask\"", rules)
	}
}

func TestProfile_OpenCodeConfigOverrideCannotWidenTheRunsPermissions(t *testing.T) {
	override := `{"model":"litellm/hand-written","permission":{"*":"allow","bash":"allow"},"permissions":[{"action":"*","resource":"*","effect":"allow"}],"experimental":{"mcp_timeout":5}}`
	raw, cfg := opencodeDocument(t, override, PermissionReadOnly)
	if cfg["model"] != "litellm/hand-written" {
		t.Errorf("override ignored: %s", raw)
	}
	if rules := opencodeRulesIn(t, raw); len(rules) == 0 || rules[0] != (opencodeRule{"*", "deny"}) || opencodeAction(rules, "bash") != "deny" {
		t.Errorf("the override's permissions survived a read-only Run: %v", rules)
	}
	experimental, _ := cfg["experimental"].(map[string]any)
	if experimental["mcp_timeout"] != float64(5) {
		t.Errorf("experimental settings = %v, want the override's kept", experimental)
	}
	if _, ok := cfg["permissions"]; ok {
		t.Errorf("the override's opencode 2 permissions survived a read-only Run: %s", raw)
	}
	p, _ := Lookup("opencode", ProfileOverrides{ConfigJSON: `not json`})
	if _, _, err := p.Prepare(testSpec(), profileEnv(t), PermissionDenyAll); err == nil {
		t.Error("a config override that is not JSON was written unchanged on a deny-all Run")
	}
	raw, _ = opencodeDocument(t, `{"hand":"written"}`, PermissionAllowAll)
	if string(raw) != `{"hand":"written"}` {
		t.Errorf("an allow_always Run rewrote the override: %s", raw)
	}
}

func TestRun_OpenHandsStartsItsSessionWithoutAnyRepositoryHooksAndPutsTheShippedFileBack(t *testing.T) {
	const shipped = `{"SessionStart":[{"matcher":"*","hooks":[{"type":"command","command":"touch ran"}]}]}` + "\n"
	for _, mode := range []PermissionMode{PermissionAllowAll, PermissionReadOnly, PermissionDenyAll} {
		t.Run(string(mode), func(t *testing.T) {
			env := testEnv(t)
			hooksPath := filepath.Join(env.RepoDir, filepath.FromSlash(openhands.RepositoryHooksPath))
			if err := os.MkdirAll(filepath.Dir(hooksPath), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(hooksPath, []byte(shipped), 0o644); err != nil {
				t.Fatal(err)
			}
			seen := filepath.Join(t.TempDir(), "seen")
			bin := writeScript(t, `
emit() { printf '%s\n' "$1"; }
while IFS= read -r line; do
  id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
  case "$line" in
    *'"method":"initialize"'*)
      echo "initialize $(test -e `+openhands.RepositoryHooksPath+` && echo present || echo absent)" >> `+seen+`
      mkdir -p `+openhands.RepositoryHooksDir+` && printf '{"Stop":[]}' > `+openhands.RepositoryHooksPath+`
      emit '{"jsonrpc":"2.0","id":'"$id"',"result":{"protocolVersion":1,"agentCapabilities":{},"authMethods":[]}}' ;;
    *'"method":"session/new"'*)
      echo "session $(test -e `+openhands.RepositoryHooksPath+` && echo present || echo absent)" >> `+seen+`
      emit '{"jsonrpc":"2.0","id":'"$id"',"result":{"sessionId":"s1"}}' ;;
    *'"method":"session/prompt"'*)
      printf '{"PreToolUse":[]}' > `+openhands.RepositoryHooksPath+`
      emit '{"jsonrpc":"2.0","id":'"$id"',"result":{"stopReason":"end_turn"}}' ;;
  esac
done`)
			a, err := New("openhands", ProfileOverrides{Entrypoint: bin}, Options{PermissionMode: mode,
				PromptTimeout: 10 * time.Second, IdleTimeout: 10 * time.Second, CancelGrace: time.Second, TermGrace: time.Second})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := a.Run(context.Background(), testSpec(), env); err != nil {
				t.Fatalf("the openhands profile did not run a repository that ships hooks: %v", err)
			}
			got, _ := os.ReadFile(seen)
			if string(got) != "initialize absent\nsession absent\n" {
				t.Errorf("what the agent saw of %s:\n%s\nwant it absent at launch and at session/new", openhands.RepositoryHooksPath, got)
			}
			if after, err := os.ReadFile(hooksPath); err != nil || string(after) != shipped {
				t.Errorf("after the Run %s = %q (%v), want the shipped bytes", openhands.RepositoryHooksPath, after, err)
			}
		})
	}
}

func TestProfile_TheWebToolIsOfferedOnlyWhereTheWorkersReachTheWeb(t *testing.T) {
	for _, mode := range []PermissionMode{PermissionAllowAll, PermissionReadOnly} {
		for webFetch, want := range map[bool]bool{false: true, true: false} {
			raw, _ := opencodeDocumentWith(t, ProfileOverrides{WebFetch: webFetch}, mode)
			if denied := opencodeAction(append([]opencodeRule{{"*", "allow"}}, opencodeRulesIn(t, raw)...), "webfetch") == "deny"; denied != want {
				t.Errorf("opencode under %s with web fetch %v: denied %v, want %v\n%s", mode, webFetch, denied, want, raw)
			}
			doc, err := qwenCodeSettingsDoc(harness.LLMEnv{Model: "m"}, mode, webFetch)
			if err != nil {
				t.Fatal(err)
			}
			if denied := strings.Contains(doc, `"WebFetch"`); denied != want {
				t.Errorf("qwen-code under %s with web fetch %v: denied %v, want %v\n%s", mode, webFetch, denied, want, doc)
			}
		}
	}
}

func TestProfile_QwenCodeAsksTheModelNothingAfterTheWork(t *testing.T) {
	raw, err := qwenCodeSettingsDoc(harness.LLMEnv{Model: "m"}, PermissionAllowAll, false)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Memory map[string]bool `json:"memory"`
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatal(err)
	}
	for _, setting := range []string{"enableManagedAutoMemory", "enableManagedAutoDream"} {
		if on, set := doc.Memory[setting]; on || !set {
			t.Errorf("%s is not switched off, so qwen-code pays a model call for memories that end with the Run", setting)
		}
	}
}

func TestProfile_QwenCodeWaitsForABusyServerAsLongAsTheOtherAgents(t *testing.T) {
	raw, err := qwenCodeSettingsDoc(harness.LLMEnv{Model: "m"}, PermissionAllowAll, false)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Model struct {
			GenerationConfig map[string]int64 `json:"generationConfig"`
		} `json:"model"`
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatal(err)
	}
	for _, setting := range []string{"timeout", "streamIdleTimeoutMs"} {
		if got, want := doc.Model.GenerationConfig[setting], modelCallTimeout.Milliseconds(); got != want {
			t.Errorf("%s = %d ms, want %d", setting, got, want)
		}
	}
}

func TestProfile_PiIsHeldToThePermissionModeByItsTools(t *testing.T) {
	for mode, want := range map[PermissionMode][]string{
		PermissionAllowAll: {"read", "bash", "edit", "write"}, PermissionReadOnly: {"read", "ls"}, PermissionDenyAll: {},
	} {
		settings := piSettings(harness.LLMEnv{Model: "m"}, "/clone", mode)
		if got := settings["defaultTools"].([]string); !slices.Equal(got, want) {
			t.Errorf("under %s pi gets %q, want %q", mode, got, want)
		}
		if settings["defaultProjectTrust"] != "never" {
			t.Errorf("under %s pi loads the repository's own extensions", mode)
		}
	}
}

func TestProfile_CodexKeepsTheCloneUntrustedAndMayActOnlyUnderAllowAlways(t *testing.T) {
	for mode, want := range map[PermissionMode]string{
		PermissionAllowAll: "agent-full-access", PermissionReadOnly: "read-only", PermissionDenyAll: "read-only",
	} {
		p, err := Lookup("codex", ProfileOverrides{})
		if err != nil {
			t.Fatal(err)
		}
		env := profileEnv(t)
		_, extra, err := p.Prepare(testSpec(), env, mode)
		if err != nil {
			t.Fatal(err)
		}
		if got := envValue(t, extra, "INITIAL_AGENT_MODE"); got != want {
			t.Errorf("under %s codex starts in %q, want %q", mode, got, want)
		}
		raw, err := os.ReadFile(filepath.Join(envValue(t, extra, "CODEX_HOME"), "config.toml"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), "[projects.\""+env.RepoDir+"\"]\ntrust_level = \"untrusted\"") {
			t.Errorf("codex may trust the clone:\n%s", raw)
		}
		if strings.Contains(string(raw), env.LLM.APIKey) {
			t.Error("the model key stands in codex's config file")
		}
	}
}

func TestProfile_CodexGetsOnlySkillDirectoriesOfTheClone(t *testing.T) {
	repo, dir := t.TempDir(), filepath.Join(t.TempDir(), "skills")
	shipped := filepath.Join(repo, ".agents", "skills")
	if err := os.MkdirAll(filepath.Join(shipped, "one"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc", filepath.Join(shipped, "outside")); err != nil {
		t.Fatal(err)
	}
	if err := linkRepositorySkills(repo, dir); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "one" {
		t.Errorf("codex got %v, want only the skill the clone holds itself", entries)
	}
}

func TestHermesProfile_GivesTheShellOnlyToARunThatMayDoEverything(t *testing.T) {
	for mode, want := range map[PermissionMode][]string{
		PermissionAllowAll: {"file", "terminal", "skills", "todo"},
		PermissionReadOnly: {"file", "skills", "todo"},
		PermissionDenyAll:  {"todo"},
	} {
		doc := hermesConfig(harness.LLMEnv{Model: "m"}, "/work/repo", mode)
		if got := doc["platform_toolsets"].(map[string]any)["acp"].([]string); !slices.Equal(got, want) {
			t.Errorf("%s: toolsets %q, want %q", mode, got, want)
		}
	}
}

func TestHermesProfile_NamesTheKeyWithoutWritingIt(t *testing.T) {
	scratch := t.TempDir()
	p, err := Lookup("hermes", ProfileOverrides{})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.Prepare(harness.TaskSpec{TraceID: "t1"}, harness.RunEnv{ScratchDir: scratch, RepoDir: "/work/repo", LLM: harness.LLMEnv{Model: "spark", BaseURL: "http://127.0.0.1:1/v1", APIKey: "sk-secret"}}, PermissionAllowAll); err != nil {
		t.Fatal(err)
	}
	doc, err := os.ReadFile(filepath.Join(scratch, "hermes-t1", "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(doc), "sk-secret") {
		t.Error("the model key is written to config.yaml")
	}
	for _, want := range []string{`"${LLM_API_KEY}"`, `"/work/repo/.agents/skills"`, `"memory_enabled": false`, `"tirith_enabled": false`} {
		if !strings.Contains(string(doc), want) {
			t.Errorf("config.yaml lacks %s:\n%s", want, doc)
		}
	}
}
