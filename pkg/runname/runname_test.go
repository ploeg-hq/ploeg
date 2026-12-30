package runname

import "testing"

func TestARunIsNamedByItsRoleItsAgentAndItsNumber(t *testing.T) {
	for want, run := range map[string]Run{
		"Ploeg builder · Claude Code · run 273":  {ID: 273, Role: "builder", Harness: "claude-code"},
		"Ploeg builder · OpenCode · run 274":     {ID: 274, Role: "builder", Harness: "acp", Profile: "opencode"},
		"Ploeg reviewer · OpenHands · run 275":   {ID: 275, Role: "reviewer", Harness: "openhands"},
		"Ploeg builder · our-own-tool · run 276": {ID: 276, Role: "builder", Harness: "our-own-tool"},
		"Ploeg builder · run 277":                {ID: 277, Role: "builder"},
		"Ploeg builder · run 278":                {ID: 278, Role: "builder", Harness: "exec"},
		"Ploeg OpenHands · run 279":              {ID: 279, Harness: "openhands"},
		"Ploeg run 280":                          {ID: 280},
	} {
		if got := run.Account(); got != want {
			t.Errorf("%+v is named %q, want %q", run, got, want)
		}
	}
}

func TestOnlyTheNameOfARunsAccountLeadsBackToItsRun(t *testing.T) {
	for name, want := range map[string]string{
		"Ploeg builder · Claude Code · run 273": "273",
		"Ploeg run 280": "280",
	} {
		if got, ok := OfAccount(name); !ok || got != want {
			t.Errorf("%q leads to run %q, %v, want %q", name, got, ok, want)
		}
	}
	for _, name := range []string{"", "Ploeg", "Ploeg fan", "Ploeg run", "Ploeg builder run 273", "Ploeg run 273 of Dana",
		"Dana · run 273", "ploeg builder · run 273", "ploeg-run-0123456789ab"} {
		if run, ok := OfAccount(name); ok {
			t.Errorf("%q leads to run %q, want none", name, run)
		}
	}
}
