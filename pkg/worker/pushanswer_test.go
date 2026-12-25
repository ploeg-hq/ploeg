package worker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/llmbroker"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

func TestAPushTheForgeRefusedSaysWhatTheForgeSaid(t *testing.T) {
	const wantsATicket = `#!/bin/sh
while read old new ref; do
  git log -1 --format=%s "$new" | grep -q '(VIK-7)$' || { echo 'GL-HOOK-ERR: the subject must end with the ticket, for example (VIK-7)' >&2; exit 1; }
done
`
	const commitAndPush = `
      printf 'func main() {}\n' >> main.go
      git checkout -q -b ` + writerBranch + ` >&2 && git commit -qam 'add main' >&2; git push -q origin ` + writerBranch + ` >&2`
	for name, tc := range map[string]struct {
		steps   string
		says    []string
		not     string
		arrives bool
	}{
		"refused by the forge": {
			steps: commitAndPush,
			says: []string{"the writer's last push did not arrive, the forge refused it: the subject must end with the ticket, for example (VIK-7) (pre-receive hook declined)",
				"1 commit(s) not on the forge"},
			not: "GL-HOOK-ERR",
		},
		"refused by Ploeg": {
			steps: strings.Replace(commitAndPush, "origin "+writerBranch, "origin "+writerBranch+":release", 1),
			says:  []string{"the writer's last push did not arrive, Ploeg refused it: this Run may push only refs/heads/" + writerBranch},
			not:   "the forge refused",
		},
		"taken after a correction": {
			steps:   commitAndPush + `; git commit -q --amend -m 'add main (VIK-7)' >&2; git push -q origin ` + writerBranch + ` >&2`,
			says:    []string{"the work is on branch ", "no pull request was opened for it, so there is nothing to review yet"},
			not:     "refused",
			arrives: true,
		},
		"never tried": {
			steps: strings.Split(commitAndPush, "; git push")[0],
			says:  []string{"the writer opened no pull request, but its checkout differs"},
			not:   "refused",
		},
	} {
		t.Run(name, func(t *testing.T) {
			forge := newWriterForge(t, false, pullsNone)
			if err := os.WriteFile(filepath.Join(forge.bare, "hooks", "pre-receive"), []byte(wantsATicket), 0o755); err != nil {
				t.Fatal(err)
			}
			report := runIsolatedWriter(t, forge, acpAgentDuringPrompt(t, editToolCall+tc.steps))
			if forge.hasBranch() != tc.arrives {
				t.Fatalf("the branch is on the forge: %v, want %v", !tc.arrives, tc.arrives)
			}
			wantStuck(t, report, "nothing was delivered", tc.says...)
			if strings.Contains(report.StuckReason, tc.not) {
				t.Errorf("stuck reason %q mentions %q", report.StuckReason, tc.not)
			}
		})
	}
}

func runIsolatedWriter(t *testing.T, forge *writerForge, adapter harness.Adapter) harness.OutcomeReport {
	t.Helper()
	var rec checkpointRecorder
	w := New(Config{APIURL: rec.server(t), ForgeURL: forge.url, DefaultForge: harness.ForgeForgejo, BuilderToken: "real-forge-token",
		RepoOwner: "webgrip", RepoName: "example", BaseBranch: "development", WorkDir: t.TempDir(), ForgeTokenIsolation: ForgeTokenIsolationProxy},
		adapter, llmbroker.Static{}, discardLog())
	claimed := &ClaimResponse{RunToken: "rt", Role: "builder", Writes: true, WorkItem: work.WorkItem{ID: "1", ExternalID: "7", Title: "t"}}
	return w.execute(context.Background(), claimed, writerBranch, "trace", "", "")
}

func TestALongAnswerToARefusedPushIsCut(t *testing.T) {
	report := sideBandPackets(sideBandReport, pktLine("unpack ok\n")+pktLine("ng refs/heads/"+writerBranch+" pre-receive hook declined\n")+flushPkt)
	for name, answer := range map[string]string{
		"long":      sideBandPackets(sideBandMessage, strings.Repeat("no ", 400)+"\n") + report + flushPkt,
		"cut short": sideBandPackets(sideBandMessage, "no\n") + report,
	} {
		refusal, answered := forgeRefusal([]byte(answer))
		if !answered || !strings.HasPrefix(refusal, "no") || len([]rune(refusal)) > maxPushRefusalRunes+1 {
			t.Errorf("%s: answered = %v, refusal = %q", name, answered, refusal)
		}
	}
	for name, answer := range map[string]string{"empty": "", "not git": "<html>502</html>"} {
		if refusal, answered := forgeRefusal([]byte(answer)); answered || refusal != "" {
			t.Errorf("%s: answered = %v, refusal = %q, want neither", name, answered, refusal)
		}
	}
}

func TestAPushBySomeoneElseDuringTheRunIsNotTheAgents(t *testing.T) {
	const agentCommits = `
      git fetch -q origin ` + writerBranch + ` >&2 && git checkout -q -b ` + writerBranch + ` FETCH_HEAD >&2
      printf 'func main() {}\n' >> main.go && git commit -qam 'the agent was here' >&2`
	const agentPushes = `
      git push -q origin ` + writerBranch + ` >&2`
	const nothing = "someone else pushed to the open pull request while this agent worked; the agent pushed nothing"
	for name, tc := range map[string]struct {
		steps       string
		personFirst bool
		personLast  bool
		says        string
		byOther     bool
	}{
		"only a person pushes":       {personLast: true, says: nothing, byOther: true},
		"the agent keeps its commit": {steps: agentCommits, personLast: true, says: nothing + ", and left its own work behind: 1 commit(s) not on the forge", byOther: true},
		"a person pushes on top":     {steps: agentCommits + agentPushes, personLast: true, says: "Updated the pull request", byOther: true},
		"the agent pushes on top":    {steps: agentCommits + agentPushes, personFirst: true, says: "Updated the pull request"},
		"only the agent pushes":      {steps: agentCommits + agentPushes, says: "Updated the pull request"},
	} {
		t.Run(name, func(t *testing.T) {
			forge := newWriterForge(t, true, pullsForPushedBranch)
			person := `
      ( cd "$(mktemp -d)" && git clone -q -b ` + writerBranch + ` ` + forge.bare + ` . && echo theirs >> README.md && git -c user.name=Dana -c user.email=dana@example.com commit -qam 'a person was here' && git push -q origin ` + writerBranch + ` ) >&2`
			steps := editToolCall
			if tc.personFirst {
				steps += person
			}
			steps += tc.steps
			if tc.personLast {
				steps += person
			}
			report := runIsolatedWriter(t, forge, acpAgentDuringPrompt(t, steps))
			if report.Outcome != work.OutcomePRUpdated || !strings.Contains(report.Summary, tc.says) {
				t.Fatalf("report = %+v, want an updated pull request that says %q", report, tc.says)
			}
			if d := report.Delivery; d == nil || d.Observed != harness.DeliveryUpdated || d.Head != forge.branchHead() || d.HeadByOther != tc.byOther {
				t.Errorf("delivery = %+v, want head %s by someone else: %v", d, forge.branchHead(), tc.byOther)
			}
		})
	}
}
