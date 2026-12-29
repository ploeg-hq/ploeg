package claudecode

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
)

// session is the other side of a conversation: what Claude Code reads and
// prints.
type session struct {
	t   *testing.T
	in  *bufio.Scanner
	out io.Writer
}

type toldSession struct {
	UUID    string `json:"uuid"`
	Message struct {
		Role    string `json:"role"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"message"`
}

func (s *session) reads() (toldSession, bool) {
	var m toldSession
	if !s.in.Scan() {
		return m, false
	}
	if err := json.Unmarshal(s.in.Bytes(), &m); err != nil || m.Message.Role != "user" || len(m.Message.Content) != 1 || m.UUID == "" {
		s.t.Errorf("the session was sent %s", s.in.Text())
	}
	return m, true
}

func (s *session) prints(line string) { _, _ = io.WriteString(s.out, line+"\n") }

func (s *session) takes(m toldSession) {
	s.prints(fmt.Sprintf(`{"type":"user","uuid":%q,"isReplay":true}`, m.UUID))
}

func (s *session) endsATurn(tokens int, cost float64) {
	s.prints(fmt.Sprintf(`{"type":"result","subtype":"success","num_turns":2,"total_cost_usd":%g,"usage":{"input_tokens":%d,"output_tokens":1}}`, cost, tokens))
}

// converseWith runs a conversation against a session that behaves as play
// does, and returns the envelope and what reached the log.
func converseWith(t *testing.T, c *conversation, play func(*session)) (resultEnvelope, string) {
	t.Helper()
	fromWorker, toSession := io.Pipe()
	fromSession, toWorker := io.Pipe()
	go func() {
		in := bufio.NewScanner(fromWorker)
		in.Buffer(nil, 1<<20)
		play(&session{t: t, in: in, out: toWorker})
		_ = toWorker.Close()
		_ = fromWorker.Close()
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if c.transcriber == nil {
		c.transcriber = newTranscriber(nil)
	}
	var log bytes.Buffer
	raw := c.run(ctx, toSession, fromSession, &log)
	var envelope resultEnvelope
	if raw != nil {
		if err := json.Unmarshal(raw, &envelope); err != nil {
			t.Fatal(err)
		}
	}
	return envelope, log.String()
}

// A message reaches the session while its turn runs and counts as told once
// the session says that the model got it; what the catch-up says is one more
// turn, and the usage is that of all turns.
func TestConversation_TellsAWorkingSessionAndCatchesUpBeforeItEnds(t *testing.T) {
	inbox := harness.NewInbox()
	var heard []string
	catchUps := 0
	c := &conversation{prompt: "do it", inbox: inbox, catchUp: func(context.Context) string { catchUps++; return "before you finish" }}
	envelope, log := converseWith(t, c, func(s *session) {
		prompt, _ := s.reads()
		s.prints("a warning that is not an event")
		s.takes(prompt)
		inbox.Put(harness.Message{ID: "note 7", Text: "use POST"})
		s.prints(`{"type":"assistant","message":{"content":"` + strings.Repeat("x", 100<<10) + `"}}`)
		message, _ := s.reads()
		s.takes(message)
		s.endsATurn(10, 0.1)
		last, _ := s.reads()
		s.takes(last)
		s.endsATurn(5, 0.3)
		for _, m := range []toldSession{prompt, message, last} {
			heard = append(heard, m.Message.Content[0].Text)
		}
		if _, more := s.reads(); more {
			t.Error("the session is told more after its catch-up")
		}
	})
	if !slices.Equal(heard, []string{"do it", "use POST", "before you finish"}) || catchUps != 1 {
		t.Errorf("the session heard %q after %d catch-ups", heard, catchUps)
	}
	if told := inbox.TakeTold(); !slices.Equal(told, []string{"note 7"}) {
		t.Errorf("told %v", told)
	}
	if envelope.TotalCostUSD != 0.3 || envelope.Usage.InputTokens != 15 || envelope.Usage.OutputTokens != 2 || *envelope.NumTurns != 4 {
		t.Errorf("the usage of both turns is %+v, turns %d", envelope.Usage, *envelope.NumTurns)
	}
	if !strings.HasPrefix(log, "a warning that is not an event\n{") || strings.Contains(log, "xxx") {
		t.Errorf("the worker's log gets:\n%.300s", log)
	}
}

// A message sent as the turn ends is answered in a turn of its own, before
// the session is caught up.
func TestConversation_WaitsForAMessageSentAsTheTurnEnds(t *testing.T) {
	inbox := harness.NewInbox()
	c := &conversation{prompt: "do it", inbox: inbox, catchUp: func(context.Context) string {
		if told := inbox.TakeTold(); len(told) != 1 {
			t.Errorf("caught up before the message was taken: %v", told)
		}
		return ""
	}}
	envelope, _ := converseWith(t, c, func(s *session) {
		s.reads()
		inbox.Put(harness.Message{ID: "note 7", Text: "use POST"})
		late, _ := s.reads()
		s.endsATurn(10, 0.1)
		s.takes(late)
		s.endsATurn(10, 0.2)
		s.reads()
	})
	if envelope.TotalCostUSD != 0.2 {
		t.Errorf("envelope %+v", envelope)
	}
}

// A session that dies or fails leaves its messages for whoever reads the
// inbox next, and is not asked anything more.
func TestConversation_GivesBackWhatTheModelNeverGot(t *testing.T) {
	for name, end := range map[string]func(*session){
		"dies":  func(*session) {},
		"fails": func(s *session) { s.prints(`{"type":"result","subtype":"error_max_turns","is_error":true}`); s.reads() },
	} {
		t.Run(name, func(t *testing.T) {
			inbox := harness.NewInbox()
			c := &conversation{prompt: "do it", inbox: inbox, catchUp: func(context.Context) string {
				t.Error("caught up a session that did not finish its work")
				return ""
			}}
			envelope, _ := converseWith(t, c, func(s *session) {
				s.reads()
				inbox.Put(harness.Message{ID: "note 7", Text: "use POST"})
				inbox.Put(harness.Message{ID: "note 8", Text: "use PUT"})
				s.reads()
				s.reads()
				end(s)
			})
			if envelope.IsError != (name == "fails") {
				t.Errorf("envelope %+v", envelope)
			}
			left := inbox.Drain()
			if len(left) != 2 || left[0].ID != "note 7" || left[1].ID != "note 8" || len(inbox.TakeTold()) != 0 {
				t.Errorf("left for the next reader: %+v", left)
			}
		})
	}
}
