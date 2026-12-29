package acp

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
)

// steerableAgent answers a prompt only after it was steered twice, or after
// its first steer when refuse is set, and logs each prompt and steer it got.
func steerableAgent(log, capability, outcome string, steers int) string {
	return `
emit() { printf '%s\n' "$1"; }
steers=0
while IFS= read -r line; do
  id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
  case "$line" in
    *'"method":"initialize"'*)
      emit '{"jsonrpc":"2.0","id":'"$id"',"result":{"protocolVersion":1,"agentCapabilities":{},"authMethods":[]` + capability + `}}' ;;
    *'"method":"session/new"'*)
      emit '{"jsonrpc":"2.0","id":'"$id"',"result":{"sessionId":"s1"}}' ;;
    *'"method":"session/prompt"'*)
      printf '%s\n' "$line" >> '` + log + `'
      prompt=$id
      emit '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"I start."}}}}'
      [ "$steers" -ge ` + string(rune('0'+steers)) + ` ] && emit '{"jsonrpc":"2.0","id":'"$prompt"',"result":{"stopReason":"end_turn"}}' ;;
    *'"method":"_session/steering"'*)
      printf '%s\n' "$line" >> '` + log + `'
      steers=$((steers + 1))
      emit '{"jsonrpc":"2.0","id":'"$id"',"result":{"outcome":"` + outcome + `"}}'
      [ "$steers" -eq ` + string(rune('0'+steers)) + ` ] && emit '{"jsonrpc":"2.0","id":'"$prompt"',"result":{"stopReason":"end_turn"}}' ;;
  esac
done
`
}

const declaresSteering = `,"_meta":{"steering":{"supported":true}}`

func runSteerable(t *testing.T, script, log string, inbox *harness.Inbox) []string {
	t.Helper()
	a, err := New("custom", ProfileOverrides{Argv: []string{writeScript(t, script)}}, Options{
		PromptTimeout: 20 * time.Second, IdleTimeout: 20 * time.Second, CancelGrace: time.Second, TermGrace: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	env := testEnv(t)
	env.Inbox = inbox
	if rep, err := a.Run(context.Background(), testSpec(), env); err != nil {
		t.Fatalf("run error: %v (%s)", err, rep.StuckReason)
	}
	raw, _ := os.ReadFile(log)
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}

func waitingInbox(ids ...string) *harness.Inbox {
	inbox := harness.NewInbox()
	for _, id := range ids {
		inbox.Put(harness.Message{ID: id, Text: "message " + id})
	}
	return inbox
}

// ADR-0220: an agent that declares steering gets each message during its
// turn, oldest first, without a further prompt.
func TestRun_GivesAWorkingAgentItsMessagesDuringTheTurn(t *testing.T) {
	log := t.TempDir() + "/calls"
	inbox := waitingInbox("a", "b")
	calls := runSteerable(t, steerableAgent(log, declaresSteering, "injected", 2), log, inbox)
	if len(calls) != 3 {
		t.Fatalf("the agent got %d calls, want one prompt and two messages:\n%s", len(calls), strings.Join(calls, "\n"))
	}
	for i, id := range []string{"a", "b"} {
		call := calls[i+1]
		if !strings.Contains(call, `"text":"message `+id+`"`) || !strings.Contains(call, `"sessionId":"s1"`) || !strings.Contains(call, `"idleBehavior":"promptRequired"`) {
			t.Errorf("message %s was sent as %s", id, call)
		}
	}
	if told := inbox.TakeTold(); !slices.Equal(told, []string{"a", "b"}) {
		t.Errorf("told = %v", told)
	}
}

// ADR-0220: a message the agent did not take stays in the inbox and nothing
// more is tried during the Run, so the end of the turn can tell it.
func TestRun_AMessageTheAgentDidNotTakeWaits(t *testing.T) {
	for _, outcome := range []string{"promptRequired", "failed", "something new"} {
		t.Run(outcome, func(t *testing.T) {
			log := t.TempDir() + "/calls"
			inbox := waitingInbox("a", "b")
			calls := runSteerable(t, steerableAgent(log, declaresSteering, outcome, 1), log, inbox)
			if len(calls) != 2 {
				t.Fatalf("the agent got %d calls, want one prompt and one message:\n%s", len(calls), strings.Join(calls, "\n"))
			}
			if told, waiting := inbox.TakeTold(), inbox.Drain(); len(told) != 0 || len(waiting) != 2 || waiting[0].ID != "a" {
				t.Errorf("told %v, waiting %v; want nothing told and both waiting in order", told, waiting)
			}
		})
	}
}

func TestRun_AnAgentWithoutSteeringGetsNoMessageDuringTheTurn(t *testing.T) {
	log := t.TempDir() + "/calls"
	inbox := waitingInbox("a")
	calls := runSteerable(t, steerableAgent(log, "", "injected", 0), log, inbox)
	if len(calls) != 1 || len(inbox.Drain()) != 1 {
		t.Fatalf("the agent got %d calls:\n%s", len(calls), strings.Join(calls, "\n"))
	}
}
