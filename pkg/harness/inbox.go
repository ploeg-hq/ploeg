package harness

import "sync"

// Message is something the worker wants an agent to read while it works
// (ADR-0220). ID names it for the worker; the agent sees Text only.
type Message struct {
	ID   string
	Text string
}

// Inbox holds the messages for an agent that is working. The worker puts
// them in; an Adapter takes the oldest one, hands it to its agent and says so
// with Told, or gives it back with Return when the agent did not take it. A
// message nobody took is still there when the Run ends its turn, for the
// catch-up before it finishes. It is safe for concurrent use, and a nil Inbox
// never holds a message.
type Inbox struct {
	arrived chan struct{}

	mu      sync.Mutex
	waiting []Message
	told    []string
}

// NewInbox returns an empty Inbox.
func NewInbox() *Inbox { return &Inbox{arrived: make(chan struct{}, 1)} }

// Put adds a message for the agent.
func (b *Inbox) Put(m Message) {
	b.mu.Lock()
	b.waiting = append(b.waiting, m)
	b.mu.Unlock()
	b.signal()
}

// Arrived receives after a Put, and again while messages wait after a Told.
func (b *Inbox) Arrived() <-chan struct{} {
	if b == nil {
		return nil
	}
	return b.arrived
}

func (b *Inbox) signal() {
	select {
	case b.arrived <- struct{}{}:
	default:
	}
}

// Take removes and returns the oldest waiting message.
func (b *Inbox) Take() (Message, bool) {
	if b == nil {
		return Message{}, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.waiting) == 0 {
		return Message{}, false
	}
	m := b.waiting[0]
	b.waiting = b.waiting[1:]
	return m, true
}

// Return gives back a message Take returned that the agent did not get.
func (b *Inbox) Return(m Message) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.waiting = append([]Message{m}, b.waiting...)
}

// Told records that the agent got m.
func (b *Inbox) Told(m Message) {
	b.mu.Lock()
	b.told = append(b.told, m.ID)
	more := len(b.waiting) > 0
	b.mu.Unlock()
	if more {
		b.signal()
	}
}

// TakeTold removes and returns the ids of the messages the agent got since
// the last call, in the order it got them.
func (b *Inbox) TakeTold() []string {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	told := b.told
	b.told = nil
	return told
}

// Drain removes and returns every waiting message.
func (b *Inbox) Drain() []Message {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	waiting := b.waiting
	b.waiting = nil
	return waiting
}
