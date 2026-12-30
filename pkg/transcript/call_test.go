package transcript

import (
	"testing"
	"time"
)

func command(status, input, output string) []Entry {
	at := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	return []Entry{
		{Seq: 1, At: at, Kind: KindToolCall, ToolCallID: "c1", Tool: "terminal", ToolKind: "execute", Status: "in_progress", Input: input},
		{Seq: 2, At: at.Add(3 * time.Second), Kind: KindToolCall, ToolCallID: "c1", Tool: "terminal", ToolKind: "execute", Status: status, Input: input},
		{Seq: 3, At: at.Add(3 * time.Second), Kind: KindToolOutput, ToolCallID: "c1", Text: output},
	}
}

func only(t *testing.T, entries []Entry) Call {
	t.Helper()
	calls := Calls(entries)
	if len(calls) != 1 {
		t.Fatalf("read %d calls, want one: %+v", len(calls), calls)
	}
	return calls[0]
}

func TestCallsReadWhatWentWrongFromWhatEachHarnessWrites(t *testing.T) {
	for name, c := range map[string]struct {
		status, output, failure string
		exit                    int
	}{
		"claude code":     {"failed", "Exit code 127\n/bin/bash: line 1: python3: command not found", "command_not_found", 127},
		"openhands cli":   {"completed", "Tool: terminal\nResult:\nbash: python3: command not found\n\n📁 Working directory: /work\n🐍 Python interpreter: /usr/bin/python\n❌ Exit code: 127", "command_not_found", 127},
		"agent server":    {"completed", "bash: python3: command not found\n\n[The command completed with exit code 127.]\n[Current working directory: /work]\n[Command finished with exit code 127]", "command_not_found", 127},
		"goose and pi":    {"failed", "bash: line 1: python3: command not found\n\nCommand exited with code 127", "command_not_found", 127},
		"opencode":        {"completed", "/usr/bin/bash: line 1: python3: command not found\n\nExit code: 127", "command_not_found", 127},
		"qwen code":       {"failed", "Directory: (root)\nOutput: bash: line 1: python3: command not found\nExecution Error: (none)\nExit Code: 127\nSignal: (none)\nProcess Group PGID: (none)", "command_not_found", 127},
		"hermes":          {"failed", "terminal result\n- **output:** /usr/bin/bash: line 25: python3: command not found\n- **exit_code:** 127\n- **hint:** not installed", "command_not_found", 127},
		"a failing test":  {"completed", "Tests: 1 failed, 12 passed\n\nExit code: 1", "nonzero_exit", 1},
		"a clean command": {"completed", "all good\n\nExit code: 0", "", 0},
	} {
		t.Run(name, func(t *testing.T) {
			got := only(t, command(c.status, "python3 -m json.tool file.json", c.output))
			if got.Failure() != c.failure || got.ExitCode == nil || *got.ExitCode != c.exit {
				t.Errorf("failure %q, exit %v, want %q and %d", got.Failure(), got.ExitCode, c.failure, c.exit)
			}
			if got.Program != "python3" || got.FinishedAt.Sub(got.StartedAt) != 3*time.Second {
				t.Errorf("program %q took %v, want python3 for 3s", got.Program, got.FinishedAt.Sub(got.StartedAt))
			}
		})
	}
}

func TestCallsNameTheSymptomOfAFailedCall(t *testing.T) {
	for output, want := range map[string]Symptom{
		"Error validating tool 'terminal': 1 validation error\nExtra inputs are not permitted [type=extra_forbidden]": SymptomInvalidArguments,
		"<tool_use_error>Error: No such tool available: Grep</tool_use_error>":                                        SymptomUnknownTool,
		"No replacement was performed, old_str `x` did not appear verbatim in a.php.":                                 SymptomEditMismatch,
		"curl: (6) Could not resolve host: example.com":                                                               SymptomNoRoute,
		"cat: missing.txt: No such file or directory":                                                                 SymptomMissingFile,
		"Command timed out after 120 seconds":                                                                         SymptomTimedOut,
		"mkdir: cannot create directory '/opt/x': Permission denied":                                                  SymptomDenied,
	} {
		if got := only(t, command("failed", "x", output)); got.Failure() != string(want) {
			t.Errorf("%q is recorded as %q, want %q", output, got.Failure(), want)
		}
	}
	if got := only(t, command("failed", "x", "it broke")); got.Failure() != "other" {
		t.Errorf("a failure without a known sign is recorded as %q", got.Failure())
	}
}

func TestACommandThatEndsWellStillTellsWhichProgramWasMissing(t *testing.T) {
	got := only(t, command("completed", "cat a.json | python3 -m json.tool | head", "bash: python3: command not found\n\nExit code: 0"))
	if got.Failure() != "" || got.Symptom != SymptomCommandNotFound || got.Missing != "python3" {
		t.Errorf("failure %q, symptom %q, missing %q", got.Failure(), got.Symptom, got.Missing)
	}
	got = only(t, command("completed", "x", "bash: python3: command not found"))
	if got.Failure() != string(SymptomCommandNotFound) {
		t.Errorf("without an exit code a missing program is recorded as %q", got.Failure())
	}
	got = only(t, command("failed", "x", "bash: my-private-tool: command not found\nExit code: 127"))
	if got.Missing != ProgramOther {
		t.Errorf("a program outside the list is recorded as %q", got.Missing)
	}
}

func TestAnErrorInTheMiddleOfALongOutputIsNotItsSymptom(t *testing.T) {
	filler := ""
	for range 40 {
		filler += "    ok 1 - this line of a test report says nothing about an error\n"
	}
	got := only(t, command("completed", "npm test", filler+"connection refused is handled\n"+filler+"\nExit code: 1"))
	if got.Failure() != "nonzero_exit" {
		t.Errorf("a failing test run is recorded as %q", got.Failure())
	}
}

func TestProgramNamesOnlyProgramsPloegKnows(t *testing.T) {
	for command, want := range map[string]string{
		"cd app && FOO=bar timeout 20 php artisan test": "php",
		"/bin/bash -lc 'git status'":                    "git",
		"/usr/bin/python3 -c 'print(1)'":                "python3",
		"export A=b; npm ci":                            "npm",
		"./scripts/deploy-to-customer.sh --token x":     ProgramOther,
		"(git log -1)":                                  "git",
		"cd app":                                        "",
	} {
		if got := Program(command); got != want {
			t.Errorf("Program(%q) = %q, want %q", command, got, want)
		}
	}
}

func TestCallsReadToolAndSkillFromWhatAHarnessShows(t *testing.T) {
	for name, c := range map[string]struct {
		entry             Entry
		tool, kind, skill string
	}{
		"claude's skill tool":     {Entry{Tool: "Skill", Title: "Skill", ToolKind: "other", Input: "review-changes"}, "Skill", "other", "review-changes"},
		"the agent server's":      {Entry{Tool: "invoke_skill", Title: "Open the rules", ToolKind: "read", Input: "frontend"}, "invoke_skill", "read", "frontend"},
		"opencode's":              {Entry{Title: "skill", ToolKind: "other", Input: `{"name":"frontend"}`}, "skill", "other", "frontend"},
		"hermes':":                {Entry{Title: "skill_view: frontend", ToolKind: "read"}, "skill_view", "read", "frontend"},
		"a skill read as a file":  {Entry{Tool: "read", ToolKind: "read", Input: ".agents/skills/frontend/SKILL.md"}, "read", "read", "frontend"},
		"a skill read by command": {Entry{Tool: "exec_command", ToolKind: "execute", Input: "cat .agents/skills/frontend/SKILL.md"}, "exec_command", "execute", "frontend"},
		"a listing of skills":     {Entry{Tool: "exec_command", ToolKind: "execute", Input: "ls .agents/skills/*/SKILL.md"}, "exec_command", "execute", ""},
		"goose without a kind":    {Entry{Tool: "shell", Title: "shell · ls"}, "shell", "execute", ""},
		"a sentence as title":     {Entry{Title: "Look at the routes", ToolKind: "execute", Input: "cat routes.php"}, "", "execute", ""},
		"a command as title":      {Entry{Title: "ls", ToolKind: "execute", Input: "ls"}, "", "execute", ""},
	} {
		t.Run(name, func(t *testing.T) {
			c.entry.Kind, c.entry.ToolCallID, c.entry.Status = KindToolCall, "c1", "in_progress"
			got := only(t, []Entry{c.entry})
			if got.Tool != c.tool || got.Kind != c.kind || got.Skill != c.skill {
				t.Errorf("tool %q, kind %q, skill %q, want %q, %q, %q", got.Tool, got.Kind, got.Skill, c.tool, c.kind, c.skill)
			}
		})
	}
}

func TestACallStartsWhenItWorksNotWhenItIsAnnounced(t *testing.T) {
	entries := command("completed", "ls", "ok\n\nExit code: 0")
	announced := entries[0]
	announced.Status, announced.At = "pending", announced.At.Add(-time.Minute)
	got := only(t, append([]Entry{announced}, entries...))
	if took := got.FinishedAt.Sub(got.StartedAt); took != 3*time.Second {
		t.Errorf("the call took %v, want the 3s it worked", took)
	}
}
