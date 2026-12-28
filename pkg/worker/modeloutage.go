package worker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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

// modelSilence is how long the model may leave a Run waiting before it counts
// as the reason the Run ended. A model that works on a long answer needs less;
// a harness gives up on one call after ten minutes.
const modelSilence = 5 * time.Minute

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
// counts. It also remembers whether the model ever answered, and since when a
// call waits for a word from the model.
type lastModelCall struct {
	mu           sync.Mutex
	failure      modelFailure
	answeredOne  bool
	waitingSince time.Time
	now          func() time.Time
}

func newLastModelCall() *lastModelCall { return &lastModelCall{now: time.Now} }

// asked starts the wait for an answer and reports whether it did. A harness
// that asks again after it gave up on a call is still waiting for the same
// model, so the first wait counts and asking again is no sign of life.
func (l *lastModelCall) asked() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.waitingSince.IsZero() {
		return false
	}
	l.waitingSince = l.now()
	return true
}

func (l *lastModelCall) heard(moreToCome bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.waitingSince = time.Time{}
	if moreToCome {
		l.waitingSince = l.now()
	}
}

func (l *lastModelCall) set(f modelFailure) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.failure = f
}

func (l *lastModelCall) failed() modelFailure {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.failure.reason != "" || l.waitingSince.IsZero() {
		return l.failure
	}
	if silent := l.now().Sub(l.waitingSince); silent >= modelSilence {
		return modelOutageOf(fmt.Sprintf("the model gave no answer for %d minutes", int(silent.Minutes())))
	}
	return modelFailure{}
}

func (l *lastModelCall) succeeded() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.failure = modelFailure{}
	l.answeredOne = true
}

func (l *lastModelCall) anyAnswered() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.answeredOne
}

// answered records what an answer says about the gateway and gives the body
// back unread.
func (l *lastModelCall) answered(resp *http.Response) {
	l.heard(resp.StatusCode < 400)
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
	n, err := b.ReadCloser.Read(p)
	if n > 0 || errors.Is(err, io.EOF) {
		b.call.heard(!errors.Is(err, io.EOF))
	}
	if err != nil && !errors.Is(err, io.EOF) && b.ctx.Err() == nil {
		b.call.set(modelOutageOf(gatewayBrokeOff))
	}
	return n, err
}

// blameModelFailure gives a Run whose last model call failed the outcome that
// failure explains.
//
// An agent error or a time limit after an outage becomes an infrastructure
// failure: the agent and the ticket did nothing wrong, so the Run spends an
// infrastructure retry with its backoff, not an agent attempt (ADR-0021,
// ADR-0111).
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
	case report.Outcome == work.OutcomeFailed && last.reason == work.FailureInfraLLM &&
		(report.FailureReason == string(work.FailureAgentError) || report.FailureReason == string(work.FailureTimeout)):
		report.FailureReason = string(last.reason)
		report.Summary = strings.TrimSpace(report.Summary + ": " + last.cause)
	}
	return report
}

// modelOutageError is a harness that was stopped for being idle, or at its
// time limit, while the model was down.
type modelOutageError struct {
	stop  error
	cause string
}

func (e modelOutageError) Error() string { return e.stop.Error() + ": " + e.cause }
func (e modelOutageError) Unwrap() error { return e.stop }
