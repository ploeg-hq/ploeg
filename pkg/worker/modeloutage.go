package worker

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/litellm"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

const maxGatewayErrorBody = 64 << 10

const (
	gatewayUnreachable = "the model gateway could not be reached"
	gatewayBrokeOff    = "the model gateway broke off its answer"
)

// modelOutage remembers whether the latest model call of a Run failed for a
// reason outside the Run: a gateway or provider that is down, overloaded or
// out of quota. A later call that is answered clears it, so an outage the
// harness got past never counts.
type modelOutage struct {
	mu    sync.Mutex
	cause string
}

func (o *modelOutage) set(cause string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.cause = cause
}

func (o *modelOutage) latest() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.cause
}

// answered records what an answer says about the gateway and gives the body
// back unread.
func (o *modelOutage) answered(resp *http.Response) {
	if resp.StatusCode < 400 {
		o.set("")
		resp.Body = outageBody{ReadCloser: resp.Body, outage: o, ctx: resp.Request.Context()}
		return
	}
	head, _ := io.ReadAll(io.LimitReader(resp.Body, maxGatewayErrorBody))
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(head), resp.Body), resp.Body}
	o.set(outageCause(litellm.ClassifyError(resp.StatusCode, head).Kind))
}

func outageCause(kind litellm.ErrorKind) string {
	switch kind {
	case litellm.ErrorProviderUnavailable, litellm.ErrorTimeout, litellm.ErrorRateLimited,
		litellm.ErrorProviderQuota, litellm.ErrorProviderAuth:
		return kind.Describe()
	}
	return ""
}

type outageBody struct {
	io.ReadCloser
	outage *modelOutage
	ctx    context.Context
}

func (b outageBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && !errors.Is(err, io.EOF) && b.ctx.Err() == nil {
		b.outage.set(gatewayBrokeOff)
	}
	return n, err
}

// blameModelOutage turns an agent error into an infrastructure failure when
// the harness gave up because its last model call failed at the gateway. The
// agent and the ticket did nothing wrong, so the Run spends an infrastructure
// retry with its backoff, not an agent attempt (ADR-0021, ADR-0111).
func blameModelOutage(report harness.OutcomeReport, cause string) harness.OutcomeReport {
	if cause == "" || report.Outcome != work.OutcomeFailed || report.FailureReason != string(work.FailureAgentError) {
		return report
	}
	report.FailureReason = string(work.FailureInfraLLM)
	report.Summary = strings.TrimSpace(report.Summary + ": " + cause)
	return report
}
