package worker

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/harness/adapters/acp"
	"github.com/ploeg-hq/ploeg/pkg/harness/adapters/agentserver"
	"github.com/ploeg-hq/ploeg/pkg/harness/adapters/claudecode"
	"github.com/ploeg-hq/ploeg/pkg/harness/adapters/claudeenv"
	"github.com/ploeg-hq/ploeg/pkg/harness/adapters/execbin"
	"github.com/ploeg-hq/ploeg/pkg/harness/adapters/openhands"
)

// HarnessConfig selects and configures the harness adapter for this worker
// (per-team via the Helm harness block → PLOEG_HARNESS* env).
type HarnessConfig struct {
	Name           string   // PLOEG_HARNESS: openhands (default) | openhands-agent-server | exec | claude-code | acp | claude-environment
	Entrypoint     string   // PLOEG_HARNESS_ENTRYPOINT: binary override (adapter default when empty)
	Args           []string // PLOEG_HARNESS_ARGS (JSON array): exec adapter argv template
	OutcomeFile    string   // PLOEG_OUTCOME_FILE: exec adapter outcome path override
	PermissionMode string   // PLOEG_CLAUDE_PERMISSION_MODE: claude-code only
	// ClaudePermissions are the Team's own Claude Code permission rules
	// (PLOEG_CLAUDE_PERMISSIONS, claude-code only, ADR-0208).
	ClaudePermissions claudecode.Rules
	ACP               ACPConfig
	// EarlierReasoning is what openhands-agent-server does with the reasoning
	// of earlier steps (PLOEG_AGENT_SERVER_EARLIER_REASONING, ADR-0211):
	// send (default) | drop.
	EarlierReasoning string
	// WebFetch keeps an agent's own tool for reading a web page
	// (PLOEG_HARNESS_WEB_FETCH). Without a route to the web each call only
	// waits for its timeout, so it is off unless a Team's workers have one.
	WebFetch bool
	// ClaudeEnvironment configures claude-environment (ADR-0084).
	ClaudeEnvironment ClaudeEnvironmentConfig
}

// ClaudeEnvironmentConfig configures the claude-environment harness: the
// Team's self-hosted environment and the Team member login that dispatches
// to it.
type ClaudeEnvironmentConfig struct {
	EnvironmentID string        // PLOEG_CLAUDE_ENVIRONMENT_ID: ccpool_…
	ConfigDir     string        // PLOEG_CLAUDE_CONFIG_DIR: a CLAUDE_CONFIG_DIR holding the login
	RefreshToken  string        // CLAUDE_CODE_OAUTH_REFRESH_TOKEN when ConfigDir is empty
	Scopes        string        // CLAUDE_CODE_OAUTH_SCOPES
	PollEvery     time.Duration // PLOEG_CLAUDE_POLL_INTERVAL: 0 = adapter default (15s)
}

// ACPConfig configures the acp harness. Grouped rather than flattened into
// HarnessConfig because it carries six knobs where the other adapters carry
// one each — and because every one of them is a `PLOEG_ACP_*` env var, so the
// grouping mirrors the wire.
//
// NOTE: "ACP" here is Zed's Agent CLIENT Protocol (editor ↔ local coding
// agent, stdio JSON-RPC). It is unrelated to IBM's former Agent COMMUNICATION
// Protocol, which merged into A2A in 2025 and is archived. See ADR-0007.
type ACPConfig struct {
	Profile        string        // PLOEG_ACP_PROFILE: opencode (default) | custom
	Argv           []string      // PLOEG_ACP_ARGV (JSON array): whole command; required for profile=custom
	ConfigJSON     string        // PLOEG_ACP_CONFIG_JSON: replaces a profile's generated agent config
	PermissionMode string        // PLOEG_ACP_PERMISSION_MODE: allow_always (default) | allow_read_only | deny_all
	PromptTimeout  time.Duration // PLOEG_ACP_PROMPT_TIMEOUT: 0 = adapter default (45m)
	IdleTimeout    time.Duration // PLOEG_ACP_IDLE_TIMEOUT: 0 = adapter default (10m)
}

// HarnessBinary names the program the configured harness executes, resolved
// the same way the adapter resolves argv[0].
func HarnessBinary(hc HarnessConfig) (string, error) {
	switch hc.Name {
	case "", "openhands":
		return firstNonEmpty(hc.Entrypoint, openhands.DefaultEntrypoint), nil
	case agentserver.Name:
		return firstNonEmpty(hc.Entrypoint, agentserver.DefaultBin), nil
	case "claude-code":
		return firstNonEmpty(hc.Entrypoint, claudecode.DefaultBin), nil
	case claudeenv.Name:
		return firstNonEmpty(hc.Entrypoint, claudeenv.DefaultBin), nil
	case "exec":
		if len(hc.Args) == 0 {
			return "", fmt.Errorf("exec harness requires a non-empty args template (PLOEG_HARNESS_ARGS)")
		}
		return hc.Args[0], nil
	case "acp":
		p, err := acp.Lookup(hc.ACP.Profile, acp.ProfileOverrides{Entrypoint: hc.Entrypoint, Argv: hc.ACP.Argv, ConfigJSON: hc.ACP.ConfigJSON})
		if err != nil {
			return "", err
		}
		if len(p.Argv) == 0 {
			return "", fmt.Errorf("acp profile %q has no argv", p.Name)
		}
		return p.Argv[0], nil
	default:
		return "", fmt.Errorf("unknown harness %q (known: openhands, openhands-agent-server, exec, claude-code, acp, claude-environment)", hc.Name)
	}
}

// CheckHarnessBinary fails before a claim when the harness program cannot be
// executed. A path relative to the clone, or one built from a task
// placeholder, cannot be checked before the clone exists and is accepted.
func CheckHarnessBinary(hc HarnessConfig, lookPath func(string) (string, error)) error {
	bin, err := HarnessBinary(hc)
	if err != nil {
		return err
	}
	if bin == "" {
		return fmt.Errorf("harness %q has no program to execute", hc.Name)
	}
	if strings.Contains(bin, execbin.PlaceholderTaskSpec) || strings.Contains(bin, execbin.PlaceholderTaskFile) || (strings.ContainsRune(bin, '/') && !filepath.IsAbs(bin)) {
		return nil
	}
	if _, err := lookPath(bin); err != nil {
		return fmt.Errorf("harness %q program %q is not executable in this image: %w", firstNonEmpty(hc.Name, "openhands"), bin, err)
	}
	return nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// NewAdapter is the explicit adapter registry — a switch, not init-magic,
// matching the provider SPI's compile-time philosophy. An unknown name
// fails at worker startup, before anything is claimed.
func NewAdapter(hc HarnessConfig) (harness.Adapter, error) {
	switch hc.Name {
	case "", "openhands":
		return openhands.NewRunner(hc.Entrypoint), nil
	case agentserver.Name:
		reasoning, ok := agentserver.ParseEarlierReasoning(hc.EarlierReasoning)
		if !ok {
			return nil, fmt.Errorf("unknown earlier reasoning setting %q (known: send, drop)", hc.EarlierReasoning)
		}
		return agentserver.New(hc.Entrypoint, reasoning), nil
	case "exec":
		a, err := execbin.New(hc.Args, hc.OutcomeFile)
		if err != nil {
			return nil, err
		}
		return harness.RunCommand(a), nil
	case "claude-code":
		if !claudecode.ValidPermissionMode(hc.PermissionMode) {
			return nil, fmt.Errorf("unknown claude-code permission mode %q (known: %s)", hc.PermissionMode, strings.Join(claudecode.PermissionModes, ", "))
		}
		if err := claudecode.ValidateRules(hc.ClaudePermissions); err != nil {
			return nil, err
		}
		return harness.RunCommand(&claudecode.Adapter{Bin: hc.Entrypoint, PermissionMode: hc.PermissionMode, Rules: hc.ClaudePermissions, WebFetch: hc.WebFetch}), nil
	case claudeenv.Name:
		c := hc.ClaudeEnvironment
		if !strings.HasPrefix(c.EnvironmentID, "ccpool_") {
			return nil, fmt.Errorf("claude-environment needs PLOEG_CLAUDE_ENVIRONMENT_ID set to a ccpool_ id")
		}
		if c.ConfigDir == "" && (c.RefreshToken == "" || c.Scopes == "") {
			return nil, fmt.Errorf("claude-environment needs PLOEG_CLAUDE_CONFIG_DIR, or CLAUDE_CODE_OAUTH_REFRESH_TOKEN with CLAUDE_CODE_OAUTH_SCOPES")
		}
		return &claudeenv.Adapter{Bin: hc.Entrypoint, EnvironmentID: c.EnvironmentID, ConfigDir: c.ConfigDir,
			RefreshToken: c.RefreshToken, Scopes: c.Scopes, PollEvery: c.PollEvery}, nil
	case "acp":
		// Session-protocol adapter: implements harness.Adapter directly, so no
		// RunCommand lift. Profile resolution and permission-mode validation
		// both happen here, which is what keeps a misconfigured team failing at
		// startup rather than after it has leased a ticket it cannot work.
		mode, ok := acp.ParsePermissionMode(hc.ACP.PermissionMode)
		if !ok {
			return nil, fmt.Errorf("unknown acp permission mode %q (known: allow_always, allow_read_only, deny_all)", hc.ACP.PermissionMode)
		}
		return acp.New(hc.ACP.Profile, acp.ProfileOverrides{
			Entrypoint: hc.Entrypoint,
			Argv:       hc.ACP.Argv,
			ConfigJSON: hc.ACP.ConfigJSON,
			WebFetch:   hc.WebFetch,
		}, acp.Options{
			PermissionMode: mode,
			PromptTimeout:  hc.ACP.PromptTimeout,
			IdleTimeout:    hc.ACP.IdleTimeout,
		})
	default:
		return nil, fmt.Errorf("unknown harness %q (known: openhands, openhands-agent-server, exec, claude-code, acp, claude-environment)", hc.Name)
	}
}

// ParseClaudePermissions decodes PLOEG_CLAUDE_PERMISSIONS: a JSON object
// with "allow" and "deny" arrays of Claude Code permission rules.
func ParseClaudePermissions(raw string) (claudecode.Rules, error) {
	var r claudecode.Rules
	if strings.TrimSpace(raw) == "" {
		return r, nil
	}
	dec := json.NewDecoder(bytes.NewReader([]byte(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return claudecode.Rules{}, fmt.Errorf("PLOEG_CLAUDE_PERMISSIONS must be a JSON object with allow and deny string arrays: %w", err)
	}
	if err := claudecode.ValidateRules(r); err != nil {
		return claudecode.Rules{}, fmt.Errorf("PLOEG_CLAUDE_PERMISSIONS: %w", err)
	}
	return r, nil
}

// SkillDirectories names where the configured harness discovers user-level
// skills, relative to the Run's HOME. Every Run also gets
// skills.CanonicalDir, which the Agent Skills clients that follow the
// cross-client convention read, and the prompt names each installed skill by
// path for a harness that discovers none.
func SkillDirectories(hc HarnessConfig) []string {
	switch hc.Name {
	case "", "openhands":
		return []string{".openhands/skills/installed"}
	case "claude-code":
		return []string{".claude/skills"}
	default:
		return nil
	}
}
