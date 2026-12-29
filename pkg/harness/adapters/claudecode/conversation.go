package claudecode

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
)

// narrates are the flags of a session that prints each step on stdout as it
// takes it, which the Run's transcript is made of (ADR-0090).
var narrates = []string{"--output-format", "stream-json", "--verbose"}

// converses are the flags of a session that also takes messages on stdin
// while it works and repeats each one on stdout once the model gets it
// (ADR-0220).
var converses = append([]string{"--input-format", "stream-json", "--replay-user-messages"}, narrates...)

const (
	// maxEventBytes bounds one line of the session's output; a longer one is
	// skipped.
	maxEventBytes = 16 << 20
	// eventBacklog is how many lines wait while the catch-up is asked for.
	eventBacklog = 256
	// takeUpDelay is how long a finished session gets to start a turn of its
	// own for a message it was sent just before it finished.
	takeUpDelay = 30 * time.Second
)

// conversation is one session that is followed and, when it has an inbox, told
// things while it works. Without one the session has its prompt already and is
// told nothing.
type conversation struct {
	prompt      string
	inbox       *harness.Inbox
	catchUp     func(context.Context) string
	transcriber *transcriber

	stdin   io.WriteCloser
	untaken []sentMessage
	closed  bool
	result  resultEnvelope
}

type sentMessage struct {
	uuid    string
	message harness.Message
}

// sessionEvent is the part of a line of the session's output that the
// conversation follows.
type sessionEvent struct {
	Type     string `json:"type"`
	UUID     string `json:"uuid"`
	IsReplay bool   `json:"isReplay"`
}

// run holds the conversation until the session ends and returns its result
// envelope, over all its turns. What the session prints that is not an event
// goes to log.
func (c *conversation) run(ctx context.Context, stdin io.WriteCloser, stdout io.Reader, log io.Writer) []byte {
	c.stdin = stdin
	defer c.close()
	defer c.giveBack()
	lines := make(chan []byte, eventBacklog)
	go func() {
		defer close(lines)
		readLines(stdout, func(line []byte) { lines <- line })
	}()
	if c.inbox == nil {
		c.close()
	} else {
		c.send(harness.Message{Text: c.prompt})
	}
	var takeUp <-chan time.Time
	for {
		select {
		case <-c.inbox.Arrived():
			if !c.closed {
				c.pass()
			}
		case <-takeUp:
			c.close()
		case line, more := <-lines:
			if !more {
				return c.envelope(log)
			}
			var event sessionEvent
			if err := json.Unmarshal(line, &event); err != nil {
				_, _ = log.Write(append(line, '\n'))
				continue
			}
			c.transcriber.record(line)
			switch {
			case event.Type == "user" && event.IsReplay:
				c.taken(event.UUID)
				takeUp = nil
			case event.Type == "result":
				takeUp = c.turnEnded(ctx, line)
			}
		}
	}
}

// turnEnded adds a turn's result. The session goes on when a message still
// waits for the model or the catch-up has something to say; otherwise it ends.
func (c *conversation) turnEnded(ctx context.Context, line []byte) <-chan time.Time {
	c.add(line)
	switch {
	case c.closed:
		return nil
	case c.result.IsError:
		c.close()
		return nil
	case len(c.untaken) > 0:
		return time.After(takeUpDelay)
	}
	if c.catchUp != nil {
		text := c.catchUp(ctx)
		c.catchUp = nil
		if text != "" {
			c.send(harness.Message{Text: text})
			return nil
		}
	}
	c.close()
	return nil
}

// pass hands every message that waits to the session.
func (c *conversation) pass() {
	for {
		m, ok := c.inbox.Take()
		if !ok {
			return
		}
		if !c.send(m) {
			c.inbox.Return(m)
			return
		}
	}
}

func (c *conversation) send(m harness.Message) bool {
	id := newUUID()
	line, err := json.Marshal(map[string]any{"type": "user", "uuid": id,
		"message": map[string]any{"role": "user", "content": []map[string]string{{"type": "text", "text": m.Text}}}})
	if err != nil {
		return false
	}
	if _, err := c.stdin.Write(append(line, '\n')); err != nil {
		return false
	}
	if m.ID != "" {
		c.untaken = append(c.untaken, sentMessage{uuid: id, message: m})
	}
	return true
}

func (c *conversation) taken(uuid string) {
	i := slices.IndexFunc(c.untaken, func(s sentMessage) bool { return s.uuid == uuid })
	if i < 0 {
		return
	}
	c.inbox.Told(c.untaken[i].message)
	c.untaken = slices.Delete(c.untaken, i, i+1)
}

func (c *conversation) giveBack() {
	for _, s := range slices.Backward(c.untaken) {
		c.inbox.Return(s.message)
	}
	c.untaken = nil
}

func (c *conversation) close() {
	if !c.closed {
		c.closed = true
		_ = c.stdin.Close()
	}
}

// add folds one turn's envelope into the session's. Claude Code counts cost,
// time at the model and usage per model over the whole session, and tokens,
// turns and duration over one turn.
func (c *conversation) add(line []byte) {
	var turn resultEnvelope
	if err := json.Unmarshal(line, &turn); err != nil {
		return
	}
	before := c.result
	turn.Usage.InputTokens += before.Usage.InputTokens
	turn.Usage.OutputTokens += before.Usage.OutputTokens
	turn.Usage.CacheReadInputTokens = sum(turn.Usage.CacheReadInputTokens, before.Usage.CacheReadInputTokens)
	turn.Usage.CacheCreationInputTokens = sum(turn.Usage.CacheCreationInputTokens, before.Usage.CacheCreationInputTokens)
	turn.NumTurns = sum(turn.NumTurns, before.NumTurns)
	turn.DurationMs = sum(turn.DurationMs, before.DurationMs)
	c.result = turn
}

func sum(a, b *int64) *int64 {
	if a == nil || b == nil {
		return cmp.Or(a, b)
	}
	total := *a + *b
	return &total
}

func (c *conversation) envelope(log io.Writer) []byte {
	if c.result.Type == "" {
		return nil
	}
	c.result.ToolCalls, c.result.ToolCallsByKind = c.transcriber.toolCalls(), c.transcriber.toolsByKind
	raw, err := json.Marshal(c.result)
	if err != nil {
		return nil
	}
	_, _ = log.Write(append(raw, '\n'))
	return raw
}

// readLines calls each with every line of r that fits in maxEventBytes, until
// r ends.
func readLines(r io.Reader, each func([]byte)) {
	in := bufio.NewReaderSize(r, 64<<10)
	var line []byte
	tooLong := false
	for {
		part, err := in.ReadSlice('\n')
		if tooLong = tooLong || len(line)+len(part) > maxEventBytes; !tooLong {
			line = append(line, part...)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if text := bytes.TrimSpace(line); !tooLong && len(text) > 0 {
			each(bytes.Clone(text))
		}
		if err != nil {
			return
		}
		line, tooLong = line[:0], false
	}
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}
