package httpapi

import (
	"context"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/store"
)

const (
	workerRejectionLimit      = 30
	workerRejectionTotalLimit = 20 * workerRejectionLimit
	workerRejectionWindow     = time.Minute
	limitedSourcesKept        = 1024
	otherSources              = "other addresses"
	rejectionRecordTimeout    = 10 * time.Second
)

// limitedSources counts the worker requests ploegd rejects from an address
// past its limit, so that guessing credentials leaves its size on record
// without a row and a log line for every guess.
type limitedSources struct {
	mu         sync.Mutex
	suppressed map[string]int
	after      func(time.Duration, func())
}

// count adds one rejection to source while it is limited, and reports
// whether it is.
func (l *limitedSources) count(source string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, limited := l.suppressed[source]; !limited {
		return false
	}
	l.suppressed[source]++
	return true
}

// limit counts this rejection of source, and every later one until d has
// passed; report then gets their number.
func (l *limitedSources) limit(source string, d time.Duration, report func(source string, suppressed int)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.suppressed == nil {
		l.suppressed = map[string]int{}
	}
	if _, limited := l.suppressed[source]; !limited && len(l.suppressed) >= limitedSourcesKept {
		source = otherSources
	}
	l.suppressed[source]++
	if l.suppressed[source] > 1 {
		return
	}
	after := l.after
	if after == nil {
		after = func(d time.Duration, f func()) { time.AfterFunc(d, f) }
	}
	after(d, func() {
		l.mu.Lock()
		n := l.suppressed[source]
		delete(l.suppressed, source)
		l.mu.Unlock()
		report(source, n)
	})
}

// requestSource is the address the request came from as ploegd's listener
// saw it. A forwarded header names whatever its sender wants, so it is not
// read: behind a proxy every caller shares the proxy's address.
func requestSource(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (s *Server) rejectWorker(w http.ResponseWriter, r *http.Request) {
	source := requestSource(r)
	if s.workerRejectionLimited(r.Context(), source) {
		http.Error(w, "worker request rate limited", http.StatusTooManyRequests)
		return
	}
	if s.Log != nil {
		s.Log.Warn("worker request rejected", "source", source)
	}
	http.Error(w, "worker request unauthorized", http.StatusUnauthorized)
}

func (s *Server) workerRejectionLimited(ctx context.Context, source string) bool {
	limited := &s.WorkerSecurity.limited
	if limited.count(source) {
		return true
	}
	if s.Store == nil {
		return false
	}
	verdict, err := s.Store.RecordWorkerRejection(ctx, source,
		store.WorkerRejectionLimits{PerSource: workerRejectionLimit, Total: workerRejectionTotalLimit, Window: workerRejectionWindow})
	if err != nil {
		if s.Log != nil {
			s.Log.Warn("worker rejection not recorded", "source", source, "err", err)
		}
		return false
	}
	if verdict.Limited {
		limited.limit(source, verdict.LimitedFor, s.recordSuppressedRejections)
	}
	return verdict.Limited
}

func (s *Server) recordSuppressedRejections(source string, suppressed int) {
	if s.Log != nil {
		s.Log.Warn("worker requests rejected past the limit, without a log line each", "source", source, "suppressed", suppressed)
	}
	ctx, cancel := context.WithTimeout(context.Background(), rejectionRecordTimeout)
	defer cancel()
	if err := s.Store.RecordSuppressedWorkerRejections(ctx, source, suppressed); err != nil && s.Log != nil {
		s.Log.Error("suppressed worker rejections not recorded", "source", source, "suppressed", suppressed, "err", err)
	}
}
