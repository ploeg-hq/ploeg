package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

const (
	firstReadLater  = 30 * time.Second
	maxReadsLater   = 6
	maxReadsWaiting = 1000
)

// laterReads holds the tracker reads that failed while acting on a webhook,
// by what they read. A tracker sends each change once: ClickUp allows a
// hundred requests a minute, so a person who hands over a whole backlog
// outruns what Ploeg may read, and without a second read their change is
// lost. The reads are kept in memory, at most maxReadsWaiting of them;
// CatchUpAssignments covers a restart and what does not fit.
type laterReads struct {
	mu      sync.Mutex
	waiting map[string]laterRead
}

type laterRead struct {
	due   time.Time
	tries int
	read  func(context.Context) error
}

// readLater has read run again soon, and reports whether it will. Asking twice
// for the same key reads once.
func (s *Server) readLater(key string, read func(context.Context) error) bool {
	s.later.mu.Lock()
	defer s.later.mu.Unlock()
	if _, waits := s.later.waiting[key]; waits {
		return true
	}
	if len(s.later.waiting) >= maxReadsWaiting {
		return false
	}
	if s.later.waiting == nil {
		s.later.waiting = map[string]laterRead{}
	}
	s.later.waiting[key] = laterRead{due: time.Now().Add(firstReadLater), read: read}
	return true
}

// ReadLater runs the reads that are due at now, the longest waiting first and
// one at a time, so that they wait for a tracker's rate limit instead of
// outrunning it. A read that fails again waits twice as long, and is given up
// after maxReadsLater tries.
func (s *Server) ReadLater(ctx context.Context, now time.Time) {
	for _, key := range s.later.dueAt(now) {
		if ctx.Err() != nil {
			return
		}
		s.later.mu.Lock()
		again := s.later.waiting[key]
		delete(s.later.waiting, key)
		s.later.mu.Unlock()
		err := again.read(ctx)
		if err == nil {
			continue
		}
		if again.tries++; again.tries == maxReadsLater {
			s.Log.Warn("tracker read given up; the next change or assignment reads it again", "read", key, "tries", again.tries, "err", err)
			continue
		}
		again.due = now.Add(firstReadLater << again.tries)
		s.later.mu.Lock()
		if _, waits := s.later.waiting[key]; !waits {
			s.later.waiting[key] = again
		}
		s.later.mu.Unlock()
	}
}

// delivery is a webhook with its body kept, so that Ploeg can act on it more
// than once.
type delivery struct {
	request *http.Request
	body    *bytes.Buffer
}

func copyOfDelivery(r *http.Request) delivery {
	kept := &bytes.Buffer{}
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.TeeReader(r.Body, kept), r.Body}
	return delivery{request: r.Clone(context.WithoutCancel(r.Context())), body: kept}
}

func (d delivery) again(ctx context.Context) *http.Request {
	r := d.request.Clone(ctx)
	r.Body = io.NopCloser(bytes.NewReader(d.body.Bytes()))
	return r
}

// actLater acts on a delivery again without the tracker sending it again, and
// reports whether it will. ClickUp repeats a refused delivery within seconds,
// while its limit still holds, and suspends a webhook after a hundred refused
// ones, so a delivery that waits here is answered as accepted. A copy may
// still arrive; the delivery's claim lets one act.
func (s *Server) actLater(name string, tp provider.TrackerProvider, d delivery) bool {
	return s.readLater(fmt.Sprintf("%s webhook %x", name, sha256.Sum256(d.body.Bytes())), func(ctx context.Context) error {
		answer := &unsentAnswer{}
		if err := s.actOnTrackerWebhook(answer, d.again(ctx), name, tp); err != nil {
			return err
		}
		if answer.status >= http.StatusInternalServerError {
			return fmt.Errorf("answered %d", answer.status)
		}
		return nil
	})
}

// unsentAnswer keeps the status of an answer that no sender waits for.
type unsentAnswer struct {
	header http.Header
	status int
}

func (a *unsentAnswer) Header() http.Header {
	if a.header == nil {
		a.header = http.Header{}
	}
	return a.header
}

func (a *unsentAnswer) Write(p []byte) (int, error) { return len(p), nil }

func (a *unsentAnswer) WriteHeader(status int) { a.status = status }

func (l *laterReads) dueAt(now time.Time) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var keys []string
	for key, r := range l.waiting {
		if !r.due.After(now) {
			keys = append(keys, key)
		}
	}
	slices.SortFunc(keys, func(a, b string) int { return l.waiting[a].due.Compare(l.waiting[b].due) })
	return keys
}
