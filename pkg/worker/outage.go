package worker

import (
	"bytes"
	"errors"
	"regexp"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// errModelKeyUnavailable marks a mint that got no usable answer from ploegd or
// the model gateway behind it, as opposed to a refusal a retry would repeat.
var errModelKeyUnavailable = errors.New("ploegd or the model gateway is unavailable")

const maxOutageDetail = 400

// cloneFailedReport reports a clone that failed before the agent started. A
// forge that did not answer is infrastructure and is retried (ADR-0021); a
// forge that refused the request needs a person.
func cloneFailedReport(gitOutput []byte) harness.OutcomeReport {
	if !forgeUnavailable(gitOutput) {
		return stuckReport("git clone failed", tail(gitOutput, 2000))
	}
	return harness.OutcomeReport{
		Outcome:       work.OutcomeFailed,
		Summary:       "could not clone the repository, because the forge did not answer: " + strings.TrimSpace(tail(fatalLines(gitOutput), maxOutageDetail)),
		FailureReason: string(work.FailureInfraNode),
	}
}

// fatalLines is git's output from its first fatal message on, without the
// progress it printed before.
func fatalLines(gitOutput []byte) []byte {
	if at := bytes.Index(gitOutput, []byte("fatal: ")); at >= 0 {
		return gitOutput[at:]
	}
	return gitOutput
}

// mintFailedReport reports a Run whose model key was never issued.
func mintFailedReport(err error) harness.OutcomeReport {
	if !errors.Is(err, errModelKeyUnavailable) {
		return stuckReport("failed to mint per-run LiteLLM key", err.Error())
	}
	return harness.OutcomeReport{
		Outcome:       work.OutcomeFailed,
		Summary:       "no model key could be issued for this Run: " + err.Error(),
		FailureReason: string(work.FailureInfraLLM),
	}
}

var (
	httpStatusFromForge = regexp.MustCompile(`The requested URL returned error: (\d{3})`)
	transferBrokeOff    = [][]byte{[]byte("the remote end hung up unexpectedly"), []byte("unexpected disconnect"), []byte("RPC failed; curl")}
)

// forgeUnavailable reports whether git failed because the forge could not be
// reached or broke off while answering. git says "unable to access" for every
// transfer error and every HTTP status it has no words of its own for.
func forgeUnavailable(gitOutput []byte) bool {
	if status := httpStatusFromForge.FindSubmatch(gitOutput); status != nil {
		return status[1][0] == '5' || string(status[1]) == "429"
	}
	if bytes.Contains(gitOutput, []byte("certificate")) {
		return false
	}
	for _, broke := range transferBrokeOff {
		if bytes.Contains(gitOutput, broke) {
			return true
		}
	}
	return bytes.Contains(gitOutput, []byte("unable to access"))
}
