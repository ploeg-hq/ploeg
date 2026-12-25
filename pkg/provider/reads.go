package provider

import (
	"context"
	"sync"
)

type readsKey struct{}

// Reads holds the answers a tracker gave while Ploeg acts on one webhook, so
// that the steps of that one action read an item once between them.
type Reads struct {
	mu      sync.Mutex
	answers map[string][]byte
}

// OneRead returns a context in which a provider may answer a repeated read
// from the first one. It suits a single short action: a write by Ploeg
// forgets every answer, a change by somebody else is not seen.
func OneRead(ctx context.Context) context.Context {
	return context.WithValue(ctx, readsKey{}, &Reads{answers: map[string][]byte{}})
}

// ReadsOf returns the answers kept in ctx, or nil when nothing keeps them.
func ReadsOf(ctx context.Context) *Reads {
	reads, _ := ctx.Value(readsKey{}).(*Reads)
	return reads
}

// Answer returns the kept answer for key.
func (r *Reads) Answer(key string) ([]byte, bool) {
	if r == nil {
		return nil, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	answer, ok := r.answers[key]
	return answer, ok
}

// Keep stores the answer for key.
func (r *Reads) Keep(key string, answer []byte) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answers[key] = answer
}

// Forget drops every answer.
func (r *Reads) Forget() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	clear(r.answers)
}
