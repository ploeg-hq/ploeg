package worker

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/litellm"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

const maxGatewayErrorBody = 64 << 10

const (
	gatewayUnreachable = "the model gateway could not be reached"
	gatewayBrokeOff    = "the model gateway broke off its answer"
)

var modelSilent = litellm.ErrorTimeout.Describe()

// modelPatience is how long a Run's model calls stay without an answer before
// that counts as an outage. Harnesses drop calls themselves too, a title they
// no longer need for one, and those last seconds.
var modelPatience = time.Minute

// modelFailure is why a model call failed. A cause outside the Run, a gateway
// or provider that is down, overloaded or out of quota, has the reason
// infra_llm. The zero value is a call that was answered.
type modelFailure struct {
	reason work.FailureReason
	cause  string
}

func modelOutageOf(cause string) modelFailure {
	return modelFailure{reason: work.FailureInfraLLM, cause: cause}
}

// lastModelCall remembers how the latest model call of a Run failed. A later
// call that is answered clears it, so a failure the harness got past never
// counts. It also remembers whether the model ever answered.
//
// A provider that hangs fails no call: the harness stops waiting and asks
// again. So the time without an answer runs on from the first of those calls
// until something arrives.
type lastModelCall struct {
	mu          sync.Mutex
	failure     modelFailure
	answeredOne bool
	waiting     int
	silentFrom  time.Time
	silentUntil time.Time
}

func (l *lastModelCall) set(f modelFailure) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.failure = f
	l.silentFrom = time.Time{}
}

func (l *lastModelCall) failed() modelFailure {
	if l.silent() {
		return modelOutageOf(modelSilent)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.failure
}

// explains is the failed model call behind the way a harness ended. An agent
// the system killed while it waited for a slow answer was not stopped by the
// model.
func (l *lastModelCall) explains(runErr error) modelFailure {
	if l.silent() && harness.KilledReason(runErr) != "" && !errors.Is(runErr, harness.ErrIdle) {
		return modelFailure{}
	}
	return l.failed()
}

func (l *lastModelCall) succeeded() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.failure = modelFailure{}
	l.answeredOne = true
	l.silentFrom = time.Time{}
}

func (l *lastModelCall) anyAnswered() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.answeredOne
}

// wait marks that the harness waits for the model, until the returned
// function is called.
func (l *lastModelCall) wait() (done func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.waiting++
	if l.silentFrom.IsZero() {
		l.silentFrom = time.Now()
	}
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.waiting--
		l.silentUntil = time.Now()
	}
}

func (l *lastModelCall) heard() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.silentFrom = time.Time{}
}

func (l *lastModelCall) silent() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.silentFrom.IsZero() {
		return false
	}
	until := l.silentUntil
	if l.waiting > 0 {
		until = time.Now()
	}
	return until.Sub(l.silentFrom) >= modelPatience
}

// timedTransport notes how long each model call waits for its answer.
type timedTransport struct {
	http.RoundTripper
	root string
	call *lastModelCall
}

func (t timedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if modelCall(r, t.root) {
		defer t.call.wait()()
	}
	return t.RoundTripper.RoundTrip(r)
}

// answered records what an answer says about the gateway and gives the body
// back unread.
func (l *lastModelCall) answered(resp *http.Response) {
	if resp.StatusCode < 400 {
		l.succeeded()
		resp.Body = watchedBody{ReadCloser: resp.Body, call: l, ctx: resp.Request.Context()}
		return
	}
	head, _ := io.ReadAll(io.LimitReader(resp.Body, maxGatewayErrorBody))
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(head), resp.Body), resp.Body}
	l.set(modelFailureOf(litellm.ClassifyError(resp.StatusCode, head)))
}

func modelFailureOf(refused litellm.GatewayError) modelFailure {
	switch refused.Kind {
	case litellm.ErrorProviderUnavailable, litellm.ErrorTimeout, litellm.ErrorRateLimited,
		litellm.ErrorProviderQuota, litellm.ErrorProviderAuth:
		return modelOutageOf(refused.Kind.Describe())
	}
	if refused.SharedBudgetSpent() {
		return modelFailure{reason: work.FailureSharedBudgetSpent, cause: refused.BudgetSpent()}
	}
	if refused.BudgetOwner == litellm.BudgetOfKey {
		return modelFailure{reason: work.FailureAgentError, cause: "the Run's own model budget is spent"}
	}
	return modelFailure{reason: work.FailureAgentError, cause: refused.Kind.Describe()}
}

type watchedBody struct {
	io.ReadCloser
	call *lastModelCall
	ctx  context.Context
}

func (b watchedBody) Read(p []byte) (int, error) {
	done := b.call.wait()
	n, err := b.ReadCloser.Read(p)
	done()
	if n > 0 || errors.Is(err, io.EOF) {
		b.call.heard()
	}
	if err != nil && !errors.Is(err, io.EOF) && b.ctx.Err() == nil {
		b.call.set(modelOutageOf(gatewayBrokeOff))
	}
	return n, err
}

// blameModelFailure gives a Run whose last model call failed the outcome that
// failure explains.
//
// An agent error after an outage becomes an infrastructure failure: the agent
// and the ticket did nothing wrong, so the Run spends an infrastructure retry
// with its backoff, not an agent attempt (ADR-0021, ADR-0111). So does a Run
// the idle limit stopped while the model gave no answer.
//
// Some harnesses exit cleanly when a model call fails and report nothing:
// OpenHands does. Read as a finished Run, that is a writer that found nothing
// to change, and Ploeg would close the ticket as done. So a Run without a
// report of its own failed, whatever made the call fail.
func blameModelFailure(report harness.OutcomeReport, adapterName string, last modelFailure) harness.OutcomeReport {
	switch {
	case last.reason == "":
		return report
	case report.Outcome == "":
		report.Outcome = work.OutcomeFailed
		report.FailureReason = string(last.reason)
		report.Summary = adapterName + " stopped before it was done, because its last model call failed: " + last.cause
	case report.Outcome == work.OutcomeFailed && report.FailureReason == string(work.FailureAgentError) && last.reason == work.FailureInfraLLM:
		report.FailureReason = string(last.reason)
		report.Summary = strings.TrimSpace(report.Summary + ": " + last.cause)
	}
	return report
}
