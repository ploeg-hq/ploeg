package main

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/worker"
)

func TestHarnessBoundsDefaultDisableAndRejectTypos(t *testing.T) {
	if d, err := boundEnv("PLOEG_HARNESS_TIMEOUT", defaultHarnessTimeout); err != nil || d != defaultHarnessTimeout {
		t.Fatalf("unset bound=%s err=%v", d, err)
	}
	t.Setenv("PLOEG_HARNESS_TIMEOUT", "0")
	if d, err := boundEnv("PLOEG_HARNESS_TIMEOUT", defaultHarnessTimeout); err != nil || d != 0 {
		t.Fatalf("explicit zero bound=%s err=%v", d, err)
	}
	for _, bad := range []string{"90", "-5m"} {
		t.Setenv("PLOEG_HARNESS_TIMEOUT", bad)
		if _, err := boundEnv("PLOEG_HARNESS_TIMEOUT", defaultHarnessTimeout); err == nil {
			t.Fatalf("bound %q accepted", bad)
		}
	}
}

func TestAdministrativeWorkerEnvironmentFailsClosedWithoutSecretDisclosure(t *testing.T) {
	t.Setenv("LITELLM_MASTER_KEY", "canary-management")
	err := rejectAdministrativeEnvironment()
	if err == nil || strings.Contains(err.Error(), "canary-management") {
		t.Fatal("worker must reject management authority without disclosing it")
	}
}

func TestForgeTokenAccessRejectsTypos(t *testing.T) {
	for _, ok := range []string{"", "read-only", "read-write"} {
		t.Setenv("PLOEG_FORGE_TOKEN_ACCESS", ok)
		if got, err := forgeTokenAccess(); err != nil || got != ok {
			t.Fatalf("%q: got %q err=%v", ok, got, err)
		}
	}
	t.Setenv("PLOEG_FORGE_TOKEN_ACCESS", "readonly")
	if _, err := forgeTokenAccess(); err == nil {
		t.Fatal("a misspelt access level must fail the boot, not read as read-write")
	}
}

func TestTheForgeBotPasswordNeverEntersAWorker(t *testing.T) {
	t.Setenv("PLOEG_FORGEJO_BOT_PASSWORD", "canary-bot-password")
	err := rejectAdministrativeEnvironment()
	if err == nil || strings.Contains(err.Error(), "canary-bot-password") {
		t.Fatalf("worker accepted the minting password or disclosed it: %v", err)
	}
}

func TestCredentialIsolationOffLogsOneWarningNamingHarnessAndReason(t *testing.T) {
	cases := []struct {
		name, reason, llm, forge string
		gateway                  bool
		hc                       worker.HarnessConfig
		wantWarn                 bool
		wantHarness, wantReason  string
	}{
		{name: "both proxies on", llm: "proxy", forge: "proxy", hc: worker.HarnessConfig{Name: "openhands"}},
		{name: "a worker behind the credential gateway, which holds none", gateway: true, hc: worker.HarnessConfig{Name: "acp"}},
		{name: "unqualified harness", reason: "unqualified", hc: worker.HarnessConfig{Name: "claude-code"}, wantWarn: true, wantHarness: "claude-code", wantReason: "unqualified"},
		{name: "dind", reason: "dind", hc: worker.HarnessConfig{Name: "openhands"}, wantWarn: true, wantHarness: "openhands", wantReason: "dind"},
		{name: "acp profile named", reason: "unqualified", hc: worker.HarnessConfig{Name: "acp"}, wantWarn: true, wantHarness: "acp/opencode", wantReason: "unqualified"},
		{name: "one proxy off without a chart reason", llm: "proxy", hc: worker.HarnessConfig{Name: "acp", ACP: worker.ACPConfig{Profile: "openhands"}}, wantWarn: true, wantHarness: "acp/openhands", wantReason: "disabled"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PLOEG_CREDENTIAL_ISOLATION_OFF_REASON", tc.reason)
			var out bytes.Buffer
			log := slog.New(slog.NewTextHandler(&out, nil))
			warnWhenCredentialIsolationOff(log, worker.Config{LLMKeyIsolation: tc.llm, ForgeTokenIsolation: tc.forge, CredentialGateway: tc.gateway}, tc.hc)
			got := out.String()
			if !tc.wantWarn {
				if got != "" {
					t.Fatalf("logged while the harness can read no credential: %s", got)
				}
				return
			}
			if strings.Count(got, "level=WARN") != 1 || strings.Count(got, "\n") != 1 {
				t.Fatalf("want exactly one WARN line, got %q", got)
			}
			for _, want := range []string{"harness=" + tc.wantHarness, "reason=" + tc.wantReason} {
				if !strings.Contains(got, want) {
					t.Fatalf("%q missing from %q", want, got)
				}
			}
		})
	}
}

func TestTheEnvForgeIsBothOrNeither(t *testing.T) {
	for _, c := range []struct{ url, token string }{{"https://forge.example", ""}, {"", "tok"}} {
		t.Setenv("FORGE_URL", c.url)
		t.Setenv("AGENT_BUILDER_TOKEN", c.token)
		if _, _, err := envForge(); err == nil {
			t.Errorf("FORGE_URL=%q with AGENT_BUILDER_TOKEN set=%v booted", c.url, c.token != "")
		}
	}
	t.Setenv("FORGE_URL", "")
	t.Setenv("AGENT_BUILDER_TOKEN", "")
	if url, token, err := envForge(); err != nil || url != "" || token != "" {
		t.Errorf("a multi-forge worker without an env forge = %q %q %v; it takes its forge from each claim", url, token, err)
	}
	t.Setenv("FORGE_URL", "https://forge.example/")
	t.Setenv("AGENT_BUILDER_TOKEN", "tok")
	if url, token, err := envForge(); err != nil || url != "https://forge.example" || token != "tok" {
		t.Errorf("a single-forge worker = %q %q %v", url, token, err)
	}
}

func TestOnlyAFailureOfTheWorkerFailsItsJob(t *testing.T) {
	quiet := slog.New(slog.DiscardHandler)
	for name, tc := range map[string]struct {
		err  error
		want int
	}{
		"work done":              {nil, 0},
		"the Run was cancelled":  {fmt.Errorf("outcome report failed: %w", worker.ErrRunEnded), 0},
		"the claim was refused":  {errors.New("claim: HTTP 401"), 1},
		"the settings are wrong": {errors.New("LITELLM_KEY_BUDGET is required"), 1},
	} {
		if got := exitCode(quiet, tc.err); got != tc.want {
			t.Errorf("%s: exit code %d, want %d", name, got, tc.want)
		}
	}
}
