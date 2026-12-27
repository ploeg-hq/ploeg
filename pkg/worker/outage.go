package worker

import (
	"bytes"
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// errModelKeyUnavailable marks a mint that got no usable answer from ploegd or
// the model gateway behind it, as opposed to a refusal a retry would repeat.
var errModelKeyUnavailable = errors.New("ploegd or the model gateway is unavailable")

const maxOutageDetail = 400

// credentialRefusalWaits are the pauses between attempts to clone while the
// forge refuses the Run's credential. ploegd mints that credential right before
// the Run, and the clone is its first use: one refusal does not show that the
// credential is wrong, and it would park the Work Item for a person.
var credentialRefusalWaits = []time.Duration{5 * time.Second, 15 * time.Second, 40 * time.Second}

func (w *Worker) clone(ctx context.Context, baseBranch, cloneURL, cloneDir, token string) ([]byte, error) {
	for attempt := 0; ; attempt++ {
		out, err := runGit(ctx, "", cloneURL, token, cloneArgs(baseBranch, cloneURL, cloneDir)...)
		if err == nil || !credentialRefused(out) || attempt == len(credentialRefusalWaits) {
			return out, err
		}
		w.Log.Warn("the forge refused the Run's credential; cloning again", "after", credentialRefusalWaits[attempt])
		select {
		case <-ctx.Done():
			return out, err
		case <-time.After(credentialRefusalWaits[attempt]):
		}
	}
}

// credentialRefused reports whether the forge answered 401. The worker hands git
// its credential as a header, so git has none of its own to fall back on, asks
// for a username and finds that prompts are off.
func credentialRefused(gitOutput []byte) bool {
	return bytes.Contains(gitOutput, []byte("could not read Username"))
}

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
