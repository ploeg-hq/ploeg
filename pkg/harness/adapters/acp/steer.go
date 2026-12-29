package acp

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	sdk "github.com/coder/acp-go-sdk"

	"github.com/ploeg-hq/ploeg/pkg/harness"
)

// steerMethod is the extension an agent that says "steering": {"supported":
// true} in its initialize _meta takes a message with while a prompt turn runs.
// It is not part of ACP v1 yet
// (https://github.com/agentclientprotocol/agent-client-protocol/pull/1261).
const (
	steerMethod  = "_session/steering"
	steerTimeout = 30 * time.Second
	steerSettle  = 5 * time.Second
	steerRetry   = 100 * time.Millisecond
)

// The outcomes an agent answers a steer with. Any other outcome means the
// agent did not get the message.
const (
	steerInjected    = "injected"
	steerStartedTurn = "startedNewTurn"
)

type steerRequest struct {
	SessionID sdk.SessionId      `json:"sessionId"`
	Prompt    []sdk.ContentBlock `json:"prompt"`
	Meta      map[string]any     `json:"_meta"`
}

// steering hands an agent the worker's messages during a prompt turn, one at a
// time. A nil steering hands over nothing.
type steering struct {
	conn    *sdk.ClientSideConnection
	session sdk.SessionId
	inbox   *harness.Inbox
	log     *slog.Logger
	events  func() int

	answers chan steerAnswer
	before  int
	later   <-chan time.Time
	sent    *harness.Message
	off     bool
}

type steerAnswer struct {
	outcome string
	err     error
}

func supportsSteering(resp sdk.InitializeResponse) bool {
	declared, _ := resp.Meta["steering"].(map[string]any)
	supported, _ := declared["supported"].(bool)
	return supported
}

func newSteering(resp sdk.InitializeResponse, conn *sdk.ClientSideConnection, session sdk.SessionId, inbox *harness.Inbox, events func() int, log *slog.Logger) *steering {
	if inbox == nil || !supportsSteering(resp) {
		return nil
	}
	return &steering{conn: conn, session: session, inbox: inbox, events: events, log: log, answers: make(chan steerAnswer, 1)}
}

// turnBegins is called right before a prompt is sent. A message that waited
// through the end of the turn before is tried again in this one.
func (s *steering) turnBegins() {
	if s != nil {
		s.before, s.later = s.events(), time.After(steerRetry)
	}
}

func (s *steering) arrived() <-chan struct{} {
	if s == nil || s.off || s.sent != nil || s.later != nil {
		return nil
	}
	return s.inbox.Arrived()
}

func (s *steering) again() <-chan time.Time {
	if s == nil {
		return nil
	}
	return s.later
}

func (s *steering) answered() <-chan steerAnswer {
	if s == nil {
		return nil
	}
	return s.answers
}

// send hands the agent the oldest waiting message without waiting for its
// answer. An agent that has shown nothing of this turn yet may not have its
// prompt either, so the message waits for its first event. promptRequired
// keeps an agent whose turn just ended from starting a turn the adapter does
// not follow.
func (s *steering) send(ctx context.Context) {
	s.later = nil
	if s.events() == s.before {
		s.later = time.After(steerRetry)
		return
	}
	m, waiting := s.inbox.Take()
	if !waiting {
		return
	}
	s.sent = &m
	go func() {
		ctx, cancel := context.WithTimeout(ctx, steerTimeout)
		defer cancel()
		raw, err := s.conn.CallExtension(ctx, steerMethod, steerRequest{
			SessionID: s.session,
			Prompt:    []sdk.ContentBlock{{Text: &sdk.ContentBlockText{Text: m.Text}}},
			Meta:      map[string]any{"steering": map[string]any{"idleBehavior": "promptRequired"}},
		})
		var answer struct {
			Outcome string `json:"outcome"`
		}
		if err == nil {
			err = json.Unmarshal(raw, &answer)
		}
		s.answers <- steerAnswer{answer.Outcome, err}
	}()
}

// settle records whether the agent got the message that was sent. After a
// refusal the rest waits for the end of the turn, where the agent is told
// everything at once.
func (s *steering) settle(answer steerAnswer) {
	m := s.sent
	s.sent = nil
	if m == nil {
		return
	}
	if answer.err == nil && (answer.outcome == steerInjected || answer.outcome == steerStartedTurn) {
		s.inbox.Told(*m)
		return
	}
	s.log.Info("the agent did not take a message during its turn; it waits for the end of the turn", "message", m.ID, "outcome", answer.outcome, "err", answer.err)
	s.inbox.Return(*m)
	s.off = true
}

// finish waits a moment for the answer to a message still on its way when the
// turn ended, so that it is known whether the agent got it.
func (s *steering) finish() {
	if s == nil || s.sent == nil {
		return
	}
	select {
	case answer := <-s.answers:
		s.settle(answer)
	case <-time.After(steerSettle):
		s.settle(steerAnswer{err: errors.New("no answer before the turn ended")})
	}
}
