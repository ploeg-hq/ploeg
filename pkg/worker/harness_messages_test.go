package worker

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/harness/adapters/agentserver"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// toldBetweenTwoSteps are the agents an Adapter can tell something while they
// work. The others read it in the board file.
var toldBetweenTwoSteps = []string{claudeCodeProfile, agentserver.Name, "codex", "pi"}

const (
	saidByTheAgent = "The endpoint is POST /orders and answers 202."
	toldTheAgent   = "Call the table order_lines, not items."
)

// waitOnPurpose is a wait that Qwen Code runs too: it blocks one that is part
// of a longer command or gives no reason.
const waitOnPurpose = "sleep 4 # intentional-sleep: another agent may answer"

// neighbour answers the worker as ploegd does: it keeps what the agent said,
// and has something to tell the agent from the moment it heard it.
type neighbour struct {
	mu    sync.Mutex
	said  []work.RunMessage
	plans [][]string
	told  []string
}

func (n *neighbour) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req work.RunMessagesRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.said = append(n.said, req.Said...)
	n.told = append(n.told, req.Told...)
	if req.PlannedPaths != nil {
		n.plans = append(n.plans, req.PlannedPaths)
	}
	resp := work.RunMessagesResponse{Changes: []work.BoardChange{}}
	if len(n.said) > 0 && len(n.told) == 0 {
		resp.Changes = append(resp.Changes, work.BoardChange{Source: work.SourcePloeg, Kind: work.BoardOperatorNote,
			Cite: "operator note 7", Summary: "A person left an instruction.", Untrusted: toldTheAgent})
	}
	_ = json.NewEncoder(w).Encode(resp)
}

// The model says something, goes on with small steps, and delivers only once
// it has read the answer: an agent that is told nothing before its turn ends
// never delivers.
func TestHarnessDelivery_AWorkingAgentTalksWithOthers(t *testing.T) {
	const mostSteps = 16
	for _, profile := range scriptedDeliveryProfiles(t) {
		t.Run(profile, func(t *testing.T) {
			between := slices.Contains(toldBetweenTwoSteps, profile)
			model, others := modelThatRuns(t, writerCommand), &neighbour{}
			steps, delivered := 0, false
			model.script.next = func(call deliveryCall) (string, bool) {
				steps++
				switch {
				case delivered || steps > mostSteps:
					return "", false
				case steps == 1:
					return `printf '%s\n' '{"plan":["DELIVERED.md"]}' '{"to":"#41","text":"` + saidByTheAgent + `"}' >> "$PLOEG_OUTBOX_FILE"`, true
				case strings.Contains(call.received, toldTheAgent):
					delivered = true
					return writerCommand(call.prompt), true
				case between:
					return "sleep 3", true
				case steps%2 == 0:
					return waitOnPurpose, true
				}
				return `cat "$PLOEG_BOARD_FILE"`, true
			}
			run := runProfileBeside(t, profile, claimThatTalks(), model, scriptedModelLimits, nil, others)
			defer run.diagnose(t)
			run.assertNothingEscapedTheWorker(t)
			run.assertTranscriptShowsTheWork(t)
			run.assertPullRequestDelivered(t)
			run.assertModelGotTheRepositorysInstructions(t)
			run.assertEveryModelCallWasForTheWork(t)
			run.assertNoToolOutlivesTheRun(t)
			t.Logf("the agent read the answer after %d steps", steps)
			others.mu.Lock()
			defer others.mu.Unlock()
			if len(others.said) != 1 || others.said[0].To != "#41" || others.said[0].Text != saidByTheAgent {
				t.Errorf("the others heard %+v", others.said)
			}
			if len(others.plans) != 1 || !slices.Equal(others.plans[0], []string{"DELIVERED.md"}) {
				t.Errorf("the others heard the plans %v", others.plans)
			}
			if between && (len(others.told) != 1 || !strings.Contains(run.transcripts, "Told the agent while it worked")) {
				t.Errorf("ploegd heard that the agent was told %v; the transcript says so: %v", others.told, strings.Contains(run.transcripts, "Told the agent while it worked"))
			}
			if times := strings.Count(lastCall(model.script.received.String()), toldTheAgent); between && times != 1 {
				t.Errorf("the model reads the same message %d times in one call", times)
			}
		})
	}
}

// Claude Code is started another way when it can be told something: with its
// prompt and every message on its standard input.
func TestHarnessDelivery_AnAgentThatTalksStillGetsTheRepositorysSkillsAndRules(t *testing.T) {
	if !slices.Contains(scriptedDeliveryProfiles(t), claudeCodeProfile) {
		t.Skip("only Claude Code is started differently")
	}
	assertSkillsAndRulesReachTheModel(t, claudeCodeProfile, claimThatTalks())
}

func claimThatTalks() *ClaimResponse {
	claimed := claimForDeliveredFile()
	claimed.LiveMessages, claimed.Board = true, &work.BoardVersions{PloegSequence: 1}
	return claimed
}

func lastCall(received string) string {
	calls := strings.Split(strings.TrimSpace(received), "\n")
	return calls[len(calls)-1]
}
