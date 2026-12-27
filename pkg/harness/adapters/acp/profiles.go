package acp

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/harness/adapters/openhands"
)

// Profile is how the ACP adapter launches one kind of agent: its command, the
// environment that points it at Ploeg's model gateway, and an optional config
// file. The registry is the switch in Lookup; `custom` is the escape hatch.
// docs/contracts/acp-profiles.md records each profile's upstream version and
// settings.
type Profile struct {
	Name string
	// Argv is the launch command. argv[0] may be overridden per team.
	Argv []string
	// Env translates Ploeg's neutral LLMEnv into the agent's native names.
	Env func(harness.LLMEnv) []string
	// Configure optionally writes an agent config file and returns the env
	// that points at it. ScratchDir is os.TempDir() and shared per process, so
	// every file it writes MUST be trace-id-suffixed. mode is the Run's
	// permission mode, for agents whose own approval setting must match it.
	Configure func(spec harness.TaskSpec, env harness.RunEnv, mode PermissionMode) ([]string, error)
	// SetAside optionally moves repository files the agent would run on its
	// own out of the clone before the agent starts (ADR-0148). The adapter
	// calls BeforeSession just before session/new and Restore once the agent
	// has stopped.
	SetAside func(repoDir string) (RepositorySetAside, error)
}

// RepositorySetAside is what a profile's SetAside moved out of the clone.
type RepositorySetAside interface {
	Shipped() string
	BeforeSession() ([]string, error)
	Restore() ([]string, error)
}

// ProfileOverrides carries per-team Helm settings.
type ProfileOverrides struct {
	// Entrypoint replaces argv[0] (PLOEG_HARNESS_ENTRYPOINT), consistent with
	// the other three adapters.
	Entrypoint string
	// Argv replaces the whole command. Required for `custom`.
	Argv []string
	// ConfigJSON replaces a profile's generated config wholesale, so a
	// provider-block change does not need an image rebuild.
	ConfigJSON string
	// WebFetch keeps the agent's own tool for reading a web page, for workers
	// that can reach the web (PLOEG_HARNESS_WEB_FETCH). A ConfigJSON decides
	// for itself.
	WebFetch bool
}

// Prepare resolves the launch command and environment for one run under the
// given permission mode.
func (p Profile) Prepare(spec harness.TaskSpec, env harness.RunEnv, mode PermissionMode) (argv []string, extraEnv []string, err error) {
	argv = append([]string{}, p.Argv...)
	if len(argv) == 0 {
		return nil, nil, fmt.Errorf("profile %q has no argv", p.Name)
	}
	if p.Env != nil {
		extraEnv = append(extraEnv, p.Env(env.LLM)...)
	}
	if p.Configure != nil {
		cfgEnv, cfgErr := p.Configure(spec, env, mode)
		if cfgErr != nil {
			return nil, nil, cfgErr
		}
		extraEnv = append(extraEnv, cfgEnv...)
	}
	return argv, extraEnv, nil
}

// Lookup resolves a profile by name, applying per-team overrides. An unknown
// name is an error, never a silent fallback: worker.NewAdapter calls this
// before Claim, so a misconfigured team fails at startup instead of leasing a
// ticket it cannot work.
func Lookup(name string, o ProfileOverrides) (Profile, error) {
	var p Profile
	switch normalise(name) {
	case "opencode", "":
		p = opencodeProfile(o)
	case "qwen_code":
		p = qwenCodeProfile(o)
	case "goose":
		if o.ConfigJSON != "" {
			return Profile{}, fmt.Errorf("acp profile \"goose\" is configured by environment only and takes no config JSON")
		}
		p = gooseProfile()
	case "pi":
		if o.ConfigJSON != "" {
			return Profile{}, fmt.Errorf("acp profile \"pi\" writes its own settings and takes no config JSON")
		}
		p = piProfile()
	case "codex":
		if o.ConfigJSON != "" {
			return Profile{}, fmt.Errorf("acp profile \"codex\" writes its own settings and takes no config JSON")
		}
		p = codexProfile()
	case "hermes":
		if o.ConfigJSON != "" {
			return Profile{}, fmt.Errorf("acp profile \"hermes\" writes its own settings and takes no config JSON")
		}
		p = hermesProfile()
	case "openhands":
		named, err := openhandsCanonicalModel(o.ConfigJSON)
		if err != nil {
			return Profile{}, err
		}
		p = openhandsProfile(named)
	case "custom":
		if len(o.Argv) == 0 {
			return Profile{}, fmt.Errorf("acp profile \"custom\" requires an explicit argv")
		}
		p = Profile{Name: "custom", Argv: o.Argv, Env: openAICompatEnv}
	default:
		return Profile{}, fmt.Errorf("unknown acp profile %q (known: opencode, qwen-code, goose, pi, codex, hermes, openhands, custom)", name)
	}
	if len(o.Argv) > 0 {
		p.Argv = o.Argv
	}
	if o.Entrypoint != "" && len(p.Argv) > 0 {
		p.Argv[0] = o.Entrypoint
	}
	return p, nil
}

// opencodeProfile is the flagship. opencode has been stable since v1.0.0
// (2025-10-31), is MIT, and speaks ACP natively — the facts that made
// homelab-cluster ADR-0051 possible.
//
// The exact provider-config key names are the one thing here that must be
// verified against a real binary; that is what the //go:build manual probe is
// for. Until then PLOEG_ACP_CONFIG_JSON overrides the whole document without an
// image rebuild, so a key-name surprise is a values edit rather than a release.
func opencodeProfile(o ProfileOverrides) Profile {
	return Profile{
		Name: "opencode",
		Argv: []string{"opencode", "acp"},
		Env:  openAICompatEnv,
		Configure: func(spec harness.TaskSpec, env harness.RunEnv, mode PermissionMode) ([]string, error) {
			doc := o.ConfigJSON
			if doc == "" {
				var err error
				if doc, err = opencodeConfigDoc(env.LLM, env.RepoDir, o.WebFetch); err != nil {
					return nil, err
				}
			}
			doc, err := withOpencodePermission(doc, mode, o.WebFetch)
			if err != nil {
				return nil, err
			}
			path := filepath.Join(env.ScratchDir, "opencode-"+safeSuffix(spec.TraceID)+".json")
			if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
				return nil, fmt.Errorf("write opencode config: %w", err)
			}
			if err := withholdOpencodePluginInstall(env.BaseEnv); err != nil {
				return nil, err
			}
			// OPENCODE_DISABLE_PROJECT_CONFIG stops opencode from loading the
			// repository's own opencode.json and .opencode/ — which otherwise
			// start the repository's plugins and MCP servers inside the Run at
			// session/new, before any prompt. Checked against the opencode
			// binary: a repository plugin and a repository MCP server both ran
			// without this and neither ran with it, and session/new still
			// succeeds. The gateway wiring comes from OPENCODE_CONFIG above, not
			// the project config, so it is unaffected. It also stops opencode
			// from loading the root AGENTS.md and the repository's skills, so
			// the generated config names both itself. ADR-0126.
			return append([]string{"OPENCODE_CONFIG=" + path, "OPENCODE_DISABLE_PROJECT_CONFIG=true"}, opencodeStaysOnTheGateway...), nil
		},
	}
}

var opencodeStaysOnTheGateway = []string{
	"OPENCODE_DISABLE_MODELS_FETCH=true",
	"OPENCODE_DISABLE_AUTOUPDATE=true",
	"OPENCODE_DISABLE_LSP_DOWNLOAD=true",
}

func withholdOpencodePluginInstall(baseEnv []string) error {
	for _, kv := range baseEnv {
		configHome, ok := strings.CutPrefix(kv, "XDG_CONFIG_HOME=")
		if !ok || configHome == "" {
			continue
		}
		dir := filepath.Join(configHome, "opencode")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("create opencode config directory: %w", err)
		}
		if err := os.Chmod(dir, 0o500); err != nil {
			return fmt.Errorf("make opencode config directory read-only: %w", err)
		}
	}
	return nil
}

func opencodeConfigDoc(l harness.LLMEnv, repoDir string, webFetch bool) (string, error) {
	permission := map[string]any{"websearch": "deny"}
	if !webFetch {
		permission["webfetch"] = "deny"
	}
	model := l.Model
	if model == "" {
		model = "default"
	}
	cfg := map[string]any{
		"$schema": "https://opencode.ai/config.json",
		"provider": map[string]any{
			"litellm": map[string]any{
				"npm": "@ai-sdk/openai-compatible",
				"options": map[string]any{
					"baseURL":       l.BaseURL,
					"apiKey":        "{env:LLM_API_KEY}",
					"headerTimeout": modelCallTimeout.Milliseconds(),
					"chunkTimeout":  modelCallTimeout.Milliseconds(),
				},
				"models": map[string]any{model: map[string]any{}},
			},
		},
		"model":             "litellm/" + model,
		"enabled_providers": []string{"litellm"},
		"instructions":      []string{filepath.Join(repoDir, "AGENTS.md")},
		"skills":            map[string]any{"paths": []string{filepath.Join(repoDir, ".agents", "skills")}},
		"permission":        permission,
		"agent":             map[string]any{"title": map[string]any{"disable": true}},
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	return string(b), err
}

// opencodeRule is one entry of an opencode permission block. opencode turns the
// block into an ordered ruleset and the LAST rule that matches a tool decides
// (permission/policy.ts at 2.6.7), so the order is part of the meaning and a
// Go map, which marshals in key order, cannot carry it.
type opencodeRule struct {
	permission string
	action     string
}

type opencodeRules []opencodeRule

func (rs opencodeRules) MarshalJSON() ([]byte, error) {
	var b strings.Builder
	b.WriteByte('{')
	for i, r := range rs {
		if i > 0 {
			b.WriteByte(',')
		}
		k, err := json.Marshal(r.permission)
		if err != nil {
			return nil, err
		}
		v, err := json.Marshal(r.action)
		if err != nil {
			return nil, err
		}
		b.Write(k)
		b.WriteByte(':')
		b.Write(v)
	}
	b.WriteByte('}')
	return []byte(b.String()), nil
}

// opencodePermission is the permission block for a Run's mode, or nil when the
// mode leaves opencode's own defaults in place. opencode allows every call by
// default, so without this block an allow_read_only or deny_all Run would edit
// files and run commands that the adapter's PermissionPolicy never sees.
//
// allow_read_only refuses in opencode itself what the policy would refuse. A
// call that asks and is rejected ends the turn in opencode 2, so a reviewer
// would stop at its first command; a tool that is denied is not offered to the
// model at all. What the policy grants stays open: the read tools and the
// repository's skills without a request, because a reviewer reads far more
// often than the permission caps allow requests, and a fetch or a read outside
// the working directory (external_directory) with one. Subagents are denied
// because opencode's own explore agent may run commands.
//
// deny_all asks for everything, and the turn ends at the first refusal.
func opencodePermission(mode PermissionMode, webFetch bool) opencodeRules {
	switch mode {
	case PermissionAllowAll:
		return nil
	case PermissionReadOnly:
		rules := opencodeRules{
			{permission: "*", action: "deny"},
			{permission: "read", action: "allow"},
			{permission: "grep", action: "allow"},
			{permission: "glob", action: "allow"},
			{permission: "skill", action: "allow"},
			{permission: "external_directory", action: "ask"},
		}
		if webFetch {
			rules = append(rules, opencodeRule{permission: "webfetch", action: "ask"})
		}
		return rules
	default:
		return opencodeRules{{permission: "*", action: "ask"}}
	}
}

// withOpencodePermission writes the mode's permission block into an opencode
// config document, replacing any block the document carries in either of the
// two forms opencode reads (permission and permissions), including an
// operator's configJson override: under a mode other than allow_always the
// Run's permission mode decides, not the document.
func withOpencodePermission(doc string, mode PermissionMode, webFetch bool) (string, error) {
	rules := opencodePermission(mode, webFetch)
	if rules == nil {
		return doc, nil
	}
	var cfg map[string]any
	if err := json.Unmarshal([]byte(doc), &cfg); err != nil {
		return "", fmt.Errorf("opencode config is not a JSON object: %w", err)
	}
	if cfg == nil {
		cfg = map[string]any{}
	}
	delete(cfg, "permissions")
	cfg["permission"] = rules
	b, err := json.MarshalIndent(cfg, "", "  ")
	return string(b), err
}

func qwenCodeProfile(o ProfileOverrides) Profile {
	return Profile{
		Name: "qwen-code",
		Argv: []string{"qwen", "--acp", "--auth-type=openai"},
		Env:  qwenCodeEnv,
		Configure: func(spec harness.TaskSpec, env harness.RunEnv, mode PermissionMode) ([]string, error) {
			home := filepath.Join(env.ScratchDir, "qwen-home-"+safeSuffix(spec.TraceID))
			if err := os.MkdirAll(home, 0o700); err != nil {
				return nil, fmt.Errorf("create qwen-code home: %w", err)
			}
			if err := copyRootInstructions(env.RepoDir, home); err != nil {
				return nil, fmt.Errorf("hand qwen-code the repository's instructions: %w", err)
			}
			doc := o.ConfigJSON
			if doc == "" {
				var err error
				if doc, err = qwenCodeSettingsDoc(env.LLM, mode, o.WebFetch); err != nil {
					return nil, err
				}
			}
			doc, err := withQwenFolderTrust(doc)
			if err != nil {
				return nil, err
			}
			path := filepath.Join(env.ScratchDir, "qwen-code-"+safeSuffix(spec.TraceID)+".json")
			if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
				return nil, fmt.Errorf("write qwen-code settings: %w", err)
			}
			return []string{
				"QWEN_HOME=" + home,
				"QWEN_CODE_SYSTEM_SETTINGS_PATH=" + path,
				"QWEN_CODE_TRUSTED_FOLDERS_PATH=" + filepath.Join(home, "trustedFolders.json"),
			}, nil
		},
	}
}

const maxRootInstructions = 1 << 20

// copyRootInstructions copies the repository's root AGENTS.md into dir, where
// Qwen Code reads its user-level instructions: it skips the repository's own
// file in an untrusted workspace. A link that leaves the repository is not
// followed, because the worker may read files the agent may not.
func copyRootInstructions(repoDir, dir string) error {
	repo, err := os.OpenRoot(repoDir)
	if err != nil {
		return err
	}
	defer func() { _ = repo.Close() }()
	if info, err := repo.Stat("AGENTS.md"); err != nil || !info.Mode().IsRegular() {
		return nil
	}
	shipped, err := repo.Open("AGENTS.md")
	if err != nil {
		return err
	}
	defer func() { _ = shipped.Close() }()
	body, err := io.ReadAll(io.LimitReader(shipped, maxRootInstructions))
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "AGENTS.md"), body, 0o600)
}

// withQwenFolderTrust switches Qwen Code's folder trust on in a settings
// document, including an operator's override. With folder trust on and no
// folder trusted, Qwen Code treats the repository as an untrusted workspace:
// it ignores the repository's .env, settings and hooks, which it otherwise
// loads by default.
func withQwenFolderTrust(doc string) (string, error) {
	var cfg map[string]any
	if err := json.Unmarshal([]byte(doc), &cfg); err != nil {
		return "", fmt.Errorf("qwen-code settings are not a JSON object: %w", err)
	}
	if cfg == nil {
		cfg = map[string]any{}
	}
	security, _ := cfg["security"].(map[string]any)
	if security == nil {
		security = map[string]any{}
	}
	trust, _ := security["folderTrust"].(map[string]any)
	if trust == nil {
		trust = map[string]any{}
	}
	trust["enabled"] = true
	security["folderTrust"] = trust
	cfg["security"] = security
	b, err := json.MarshalIndent(cfg, "", "  ")
	return string(b), err
}

func qwenCodeEnv(l harness.LLMEnv) []string {
	out := openAICompatEnv(l)
	if l.Model != "" {
		out = append(out, "OPENAI_MODEL="+l.Model)
	}
	return append(out, "QWEN_USAGE_STATISTICS_ENABLED=false", "QWEN_CODE_NO_RELAUNCH=true")
}

func qwenCodeSettingsDoc(l harness.LLMEnv, mode PermissionMode, webFetch bool) (string, error) {
	approval := "default"
	if mode == PermissionAllowAll {
		approval = "yolo"
	}
	cfg := map[string]any{
		"security": map[string]any{"auth": map[string]any{"selectedType": "openai"}},
		// Qwen Code gives a call two minutes until its first byte, and starts
		// it again after that: on a busy server the retries never end.
		"model": map[string]any{"name": l.Model, "generationConfig": map[string]any{
			"timeout":             modelCallTimeout.Milliseconds(),
			"streamIdleTimeoutMs": modelCallTimeout.Milliseconds(),
		}},
		"context": map[string]any{"fileName": []string{"AGENTS.md"}},
		"tools": map[string]any{
			"approvalMode": approval,
			"webSearch":    map[string]any{"enabled": false},
		},
		"general": map[string]any{"enableAutoUpdate": false},
		"privacy": map[string]any{"usageStatisticsEnabled": false},
		// Qwen Code otherwise asks the model once more after the work, to
		// write memories that end with the Run.
		"memory": map[string]any{"enableManagedAutoMemory": false, "enableManagedAutoDream": false},
	}
	if !webFetch {
		cfg["permissions"] = map[string]any{"deny": []string{"WebFetch"}}
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	return string(b), err
}

func gooseProfile() Profile {
	return Profile{
		Name: "goose",
		Argv: []string{"goose", "acp"},
		Configure: func(spec harness.TaskSpec, env harness.RunEnv, mode PermissionMode) ([]string, error) {
			host, basePath, err := splitGatewayURL(env.LLM.BaseURL)
			if err != nil {
				return nil, err
			}
			root := filepath.Join(env.ScratchDir, "goose-"+safeSuffix(spec.TraceID))
			if err := os.MkdirAll(root, 0o700); err != nil {
				return nil, fmt.Errorf("create goose root: %w", err)
			}
			if err := disableRepositoryGoosePlugins(root, env.RepoDir); err != nil {
				return nil, err
			}
			gooseMode := "approve"
			if mode == PermissionAllowAll {
				gooseMode = "auto"
			}
			out := []string{
				"GOOSE_PROVIDER=litellm",
				"GOOSE_MODEL=" + env.LLM.Model,
				"LITELLM_HOST=" + host,
				"LITELLM_BASE_PATH=" + basePath,
				"LITELLM_API_KEY=" + env.LLM.APIKey,
				"GOOSE_PATH_ROOT=" + root,
				"GOOSE_DISABLE_KEYRING=1",
				"GOOSE_MODE=" + gooseMode,
				"GOOSE_TELEMETRY_OFF=1",
				"GOOSE_DISABLE_SESSION_NAMING=true",
				`CONTEXT_FILE_NAMES=["AGENTS.md"]`,
			}
			if env.LLM.TraceID != "" {
				out = append(out, "LLM_TRACE_ID="+env.LLM.TraceID)
			}
			return out, nil
		},
	}
}

// piProfile runs Pi (MIT) through pi-acp, which starts `pi --mode rpc`.
// docs/contracts/acp-profiles.md records why it writes these files.
func piProfile() Profile {
	return Profile{
		Name: "pi",
		Argv: []string{"pi-acp"},
		Env:  openAICompatEnv,
		Configure: func(spec harness.TaskSpec, env harness.RunEnv, mode PermissionMode) ([]string, error) {
			dir := filepath.Join(env.ScratchDir, "pi-"+safeSuffix(spec.TraceID))
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return nil, fmt.Errorf("create pi agent directory: %w", err)
			}
			for name, doc := range map[string]map[string]any{
				"models.json":   piModels(env.LLM),
				"settings.json": piSettings(env.LLM, env.RepoDir, mode),
			} {
				b, err := json.MarshalIndent(doc, "", "  ")
				if err != nil {
					return nil, err
				}
				if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
					return nil, fmt.Errorf("write pi %s: %w", name, err)
				}
			}
			return []string{"PI_CODING_AGENT_DIR=" + dir, "PI_OFFLINE=1"}, nil
		},
	}
}

func piModels(l harness.LLMEnv) map[string]any {
	return map[string]any{"providers": map[string]any{"gateway": map[string]any{
		"baseUrl": l.BaseURL,
		"api":     "openai-completions",
		"apiKey":  "$LLM_API_KEY",
		// The gateway's name for the model decides how hard it thinks, so Pi
		// sends no effort of its own; reasoning makes it return the model's
		// earlier reasoning.
		"compat": map[string]any{
			"supportsStore": false, "supportsDeveloperRole": false,
			"supportsReasoningEffort": false, "maxTokensField": "max_tokens",
		},
		"models": []map[string]any{{"id": l.Model, "reasoning": true, "maxTokens": 32000}},
	}}}
}

// piSettings holds Pi to the permission mode by the tools it is given: Pi never
// asks before a call, so the adapter's PermissionPolicy would not hear of one.
func piSettings(l harness.LLMEnv, repoDir string, mode PermissionMode) map[string]any {
	tools := []string{"read", "bash", "edit", "write"}
	switch mode {
	case PermissionAllowAll:
	case PermissionReadOnly:
		tools = []string{"read", "ls"}
	default:
		tools = []string{}
	}
	return map[string]any{
		"defaultProvider":     "gateway",
		"defaultModel":        l.Model,
		"defaultTools":        tools,
		"defaultProjectTrust": "never",
		"skills":              []string{filepath.Join(repoDir, ".agents", "skills")},
		"quietStartup":        true,
		"cacheWarming":        "off",
		"httpIdleTimeoutMs":   modelCallTimeout.Milliseconds(),
	}
}

// hermesProfile runs Nous Research's Hermes Agent (MIT) through the launcher in
// ops/docker/agent-runner/tools/hermes, because `hermes acp` starts a daemon
// that outlives it.
func hermesProfile() Profile {
	return Profile{
		Name: "hermes",
		Argv: []string{"ploeg-hermes-acp"},
		Env:  openAICompatEnv,
		Configure: func(spec harness.TaskSpec, env harness.RunEnv, mode PermissionMode) ([]string, error) {
			home := filepath.Join(env.ScratchDir, "hermes-"+safeSuffix(spec.TraceID))
			if err := os.MkdirAll(home, 0o700); err != nil {
				return nil, fmt.Errorf("create hermes home: %w", err)
			}
			b, err := json.MarshalIndent(hermesConfig(env.LLM, env.RepoDir, mode), "", "  ")
			if err != nil {
				return nil, err
			}
			if err := os.WriteFile(filepath.Join(home, "config.yaml"), b, 0o600); err != nil {
				return nil, fmt.Errorf("write hermes config: %w", err)
			}
			return []string{"HERMES_HOME=" + home}, nil
		},
	}
}

// hermesToolsets leaves the shell out of every mode but allow_always: Hermes
// asks before an edit, and before a command only when it looks dangerous.
func hermesToolsets(mode PermissionMode) []string {
	switch mode {
	case PermissionAllowAll:
		return []string{"file", "terminal", "skills", "todo"}
	case PermissionReadOnly:
		return []string{"file", "skills", "todo"}
	default:
		return []string{"todo"}
	}
}

func hermesConfig(l harness.LLMEnv, repoDir string, mode PermissionMode) map[string]any {
	off := map[string]any{"enabled": false}
	return map[string]any{
		"model": map[string]any{
			"provider": "custom", "default": l.Model,
			"base_url": l.BaseURL, "api_key": "${LLM_API_KEY}",
			// Hermes' own guess for a model it does not know. Without a number
			// it asks openrouter.ai and probes the gateway for a local server.
			"context_length": 256000,
		},
		// The gateway's name for the model decides how hard it thinks. Hermes
		// sends effort "medium" unless the model is marked as not taking one.
		"model_overrides":   map[string]any{"custom": map[string]any{l.Model: map[string]any{"supports_reasoning": false}}},
		"platform_toolsets": map[string]any{"acp": hermesToolsets(mode)},
		"agent":             map[string]any{"max_turns": 10000},
		"memory":            map[string]any{"memory_enabled": false, "user_profile_enabled": false, "nudge_interval": 0},
		"skills": map[string]any{
			"external_dirs":           []string{filepath.Join(repoDir, ".agents", "skills")},
			"creation_nudge_interval": 0,
		},
		"auxiliary":     map[string]any{"title_generation": off},
		"approvals":     map[string]any{"mode": "manual"},
		"security":      map[string]any{"tirith_enabled": false},
		"curator":       off,
		"model_catalog": off,
		// The model registry has a URL and no switch; nothing listens here.
		"models_dev": map[string]any{"url": "http://127.0.0.1:9/"},
	}
}

// codexProfile runs OpenAI's Codex CLI (Apache-2.0) through codex-acp. Codex
// speaks only the Responses API, so the gateway must serve /v1/responses for
// the Role's model.
func codexProfile() Profile {
	return Profile{
		Name: "codex",
		Argv: []string{"codex-acp"},
		Env:  openAICompatEnv,
		Configure: func(spec harness.TaskSpec, env harness.RunEnv, mode PermissionMode) ([]string, error) {
			home := filepath.Join(env.ScratchDir, "codex-"+safeSuffix(spec.TraceID))
			if err := os.MkdirAll(home, 0o700); err != nil {
				return nil, fmt.Errorf("create codex home: %w", err)
			}
			if err := copyRootInstructions(env.RepoDir, home); err != nil {
				return nil, fmt.Errorf("hand codex the repository's instructions: %w", err)
			}
			if err := linkRepositorySkills(env.RepoDir, filepath.Join(home, "skills")); err != nil {
				return nil, fmt.Errorf("hand codex the repository's skills: %w", err)
			}
			if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(codexConfig(env.LLM, env.RepoDir)), 0o600); err != nil {
				return nil, fmt.Errorf("write codex config: %w", err)
			}
			agentMode := "read-only"
			if mode == PermissionAllowAll {
				agentMode = "agent-full-access"
			}
			return []string{
				"CODEX_HOME=" + home,
				"MODEL_PROVIDER=gateway",
				"INITIAL_AGENT_MODE=" + agentMode,
				"NO_BROWSER=1",
			}, nil
		},
	}
}

// linkRepositorySkills links each skill directory of the clone's .agents/skills
// into dir, because Codex skips the skills of an untrusted project. Codex keeps
// its own skills in dir too, so dir itself is never a link into the clone.
func linkRepositorySkills(repoDir, dir string) error {
	shipped := filepath.Join(repoDir, ".agents", "skills")
	entries, err := os.ReadDir(shipped)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		if err := os.Symlink(filepath.Join(shipped, entry.Name()), filepath.Join(dir, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}

// codexConfig marks the clone untrusted, so Codex loads neither its
// .codex/config.toml nor the hooks and MCP servers that names. A JSON string is
// a valid TOML basic string.
func codexConfig(l harness.LLMEnv, repoDir string) string {
	q := func(s string) string {
		b, _ := json.Marshal(s)
		return string(b)
	}
	return strings.Join([]string{
		"model = " + q(l.Model),
		`model_provider = "gateway"`,
		`web_search = "disabled"`,
		"check_for_update_on_startup = false",
		// Codex otherwise lists the skills by name alone.
		"[features]",
		"omit_skill_descriptions = false",
		// Tools a Run has no use for, of kinds other gateways than OpenAI's
		// may refuse.
		"goals = false",
		"multi_agent = false",
		// These fetch from chatgpt.com and github.com at every start.
		"apps = false",
		"plugins = false",
		"remote_plugin = false",
		"statsig_gates = false",
		"[skills.bundled]",
		"enabled = false",
		"[analytics]",
		"enabled = false",
		"[model_providers.gateway]",
		`name = "gateway"`,
		"base_url = " + q(l.BaseURL),
		`env_key = "LLM_API_KEY"`,
		`wire_api = "responses"`,
		"requires_openai_auth = false",
		fmt.Sprintf("stream_idle_timeout_ms = %d", modelCallTimeout.Milliseconds()),
		"[projects." + q(repoDir) + "]",
		`trust_level = "untrusted"`,
		"",
	}, "\n")
}

// disableRepositoryGoosePlugins marks every plugin the repository ships under
// .agents/plugins as disabled in the Run's own Goose config. Goose enables a
// plugin it has not seen before, so without this a target repository could
// start MCP servers and hook commands inside the Run. Goose matches a plugin
// by the path it was found at: the session's working directory for MCP
// servers, the process's resolved working directory for hooks, so both
// spellings are listed.
func disableRepositoryGoosePlugins(root, repoDir string) error {
	if repoDir == "" {
		return nil
	}
	dirs := []string{repoDir}
	if resolved, err := filepath.EvalSymlinks(repoDir); err == nil && resolved != repoDir {
		dirs = append(dirs, resolved)
	}
	entries, err := os.ReadDir(filepath.Join(repoDir, ".agents", "plugins"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the repository's goose plugins: %w", err)
	}
	disabled := map[string]map[string]bool{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		for _, dir := range dirs {
			disabled[filepath.Join(dir, ".agents", "plugins", e.Name())] = map[string]bool{"enabled": false}
		}
	}
	if len(disabled) == 0 {
		return nil
	}
	b, err := json.MarshalIndent(map[string]any{"plugins": disabled}, "", "  ")
	if err != nil {
		return err
	}
	configDir := filepath.Join(root, "config")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		return fmt.Errorf("create goose config dir: %w", err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), b, 0o600); err != nil {
		return fmt.Errorf("write goose config: %w", err)
	}
	return nil
}

// openhandsProfile runs the OpenHands CLI (MIT) as an ACP agent.
// docs/contracts/acp-profiles.md records why it writes agent_settings.json.
func openhandsProfile(canonicalModel string) Profile {
	return Profile{
		Name: "openhands",
		Argv: []string{"openhands", "acp", "--override-with-envs"},
		Env: func(l harness.LLMEnv) []string {
			out := []string{"OPENHANDS_SUPPRESS_BANNER=1"}
			if l.APIKey != "" {
				out = append(out, "LLM_API_KEY="+l.APIKey, "LITELLM_PROXY_API_KEY="+l.APIKey)
			}
			if l.BaseURL != "" {
				out = append(out, "LLM_BASE_URL="+l.BaseURL)
			}
			if l.Model != "" {
				out = append(out, "LLM_MODEL="+openhandsModel(l.Model))
			}
			if l.TraceID != "" {
				out = append(out, "LLM_TRACE_ID="+l.TraceID)
			}
			return out
		},
		Configure: func(spec harness.TaskSpec, env harness.RunEnv, _ PermissionMode) ([]string, error) {
			if env.LLM.Model == "" {
				return nil, fmt.Errorf("acp profile \"openhands\" needs a model for its agent settings")
			}
			dir := filepath.Join(env.ScratchDir, "openhands-"+safeSuffix(spec.TraceID))
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return nil, fmt.Errorf("create openhands persistence directory: %w", err)
			}
			doc, err := openhandsAgentSettingsDoc(env.LLM, canonicalModel)
			if err != nil {
				return nil, err
			}
			if err := os.WriteFile(filepath.Join(dir, "agent_settings.json"), []byte(doc), 0o600); err != nil {
				return nil, fmt.Errorf("write openhands agent settings: %w", err)
			}
			return []string{"OPENHANDS_PERSISTENCE_DIR=" + dir}, nil
		},
		SetAside: func(repoDir string) (RepositorySetAside, error) {
			return openhands.SetAsideRepositoryHooks(repoDir)
		},
	}
}

const modelCallTimeout = 10 * time.Minute

func openhandsModel(model string) string {
	return "litellm_proxy/" + model
}

// openhandsCanonicalModel reads the one setting a team may give this profile:
// {"llm": {"model_canonical_name": "<model>"}}. OpenHands looks up what a model
// can do, and whether it gets its earlier reasoning back, by a match on the
// model's name, so behind a gateway alias it needs the model's own name.
func openhandsCanonicalModel(configJSON string) (string, error) {
	if configJSON == "" {
		return "", nil
	}
	var doc struct {
		LLM struct {
			CanonicalModel string `json:"model_canonical_name"`
		} `json:"llm"`
	}
	dec := json.NewDecoder(strings.NewReader(configJSON))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return "", fmt.Errorf("acp profile \"openhands\" writes its own agent settings and takes only llm.model_canonical_name as config JSON: %w", err)
	}
	if doc.LLM.CanonicalModel == "" {
		return "", fmt.Errorf("acp profile \"openhands\" got a config JSON without llm.model_canonical_name, the only setting it takes")
	}
	return doc.LLM.CanonicalModel, nil
}

func openhandsAgentSettingsDoc(l harness.LLMEnv, canonicalModel string) (string, error) {
	llm := map[string]any{
		"model":    openhandsModel(l.Model),
		"usage_id": "agent",
		"timeout":  int(modelCallTimeout.Seconds()),
	}
	if l.BaseURL != "" {
		llm["base_url"] = l.BaseURL
	}
	if canonicalModel != "" {
		llm["model_canonical_name"] = canonicalModel
	}
	b, err := json.MarshalIndent(map[string]any{"llm": llm}, "", "  ")
	return string(b), err
}

func splitGatewayURL(baseURL string) (host, chatPath string, err error) {
	u, err := url.Parse(baseURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", "", fmt.Errorf("model gateway URL %q is not absolute", baseURL)
	}
	chatPath = strings.TrimPrefix(strings.TrimRight(u.Path, "/")+"/chat/completions", "/")
	return u.Scheme + "://" + u.Host, chatPath, nil
}

// openAICompatEnv is the lowest common denominator. Most agents read at least
// one of these, and the LLM_* names are already in BaseEnv for harnesses that
// read them directly.
func openAICompatEnv(l harness.LLMEnv) []string {
	var out []string
	if l.APIKey != "" {
		out = append(out, "OPENAI_API_KEY="+l.APIKey, "LLM_API_KEY="+l.APIKey)
	}
	if l.BaseURL != "" {
		out = append(out, "OPENAI_BASE_URL="+l.BaseURL, "LLM_BASE_URL="+l.BaseURL)
	}
	if l.Model != "" {
		out = append(out, "LLM_MODEL="+l.Model)
	}
	if l.TraceID != "" {
		out = append(out, "LLM_TRACE_ID="+l.TraceID)
	}
	return out
}

// safeSuffix keeps a trace id usable as a filename. ScratchDir is shared, so
// two concurrent runs must not collide on one config path.
func safeSuffix(s string) string {
	if s == "" {
		return "run"
	}
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			return r
		default:
			return '-'
		}
	}, s)
}
