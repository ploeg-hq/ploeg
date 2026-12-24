package worker

import (
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/gatewaycontract"
)

type refusalReason string

const (
	refusalMissingPlaceholder    refusalReason = "missing_placeholder"
	refusalWrongPlaceholder      refusalReason = "wrong_placeholder"
	refusalUnsafePath            refusalReason = "unsafe_path"
	refusalOutsideRepository     refusalReason = "outside_repository"
	refusalForbiddenEndpoint     refusalReason = "forbidden_endpoint"
	refusalForbiddenRoute        refusalReason = gatewaycontract.RefusedRoute
	refusalOtherPullRequest      refusalReason = "not_the_runs_pull_request"
	refusalUnverifiedPullRequest refusalReason = "unverified_pull_request"
	refusalPushToOtherBranch     refusalReason = "push_to_other_branch"
	refusalBranchDeletion        refusalReason = "branch_deletion"
	refusalPushOptions           refusalReason = "push_options"
	refusalUninspectablePush     refusalReason = "uninspectable_push"
	refusalUninspectableBody     refusalReason = "uninspectable_body"
	refusalQuickAction           refusalReason = "quick_action"
	refusalCredentialInRequest   refusalReason = "credential_in_request"
	refusalWritesStoppedByLeak   refusalReason = "writes_stopped_by_leak"
	refusalHarnessFinished       refusalReason = "harness_finished"
)

const (
	forgeProxyName = "forge"
	modelProxyName = "llm"
)

const (
	proxyRefusalMessage         = "credential proxy refused a request"
	forgeRejectedCredentialLine = "the forge refused the Run's credential behind the proxy"
	redactedInLog               = "[redacted]"
	maxLoggedRequestField       = 512
)

type refusalLog struct {
	proxy   string
	run     string
	log     *slog.Logger
	secrets func() []string
	// pushes hears how the forge answered this Run's pushes; nil hears none.
	pushes *pushAnswers
}

// RefusalHeader names the reason on every response a credential proxy or the
// credential gateway refuses, so the gateway's audit records it.
const RefusalHeader = "X-Ploeg-Refusal"

func (l refusalLog) refuse(w http.ResponseWriter, r *http.Request, reason refusalReason, message string) {
	l.record(r, reason)
	w.Header().Set(RefusalHeader, string(reason))
	http.Error(w, message, http.StatusForbidden)
}

// refusePush refuses a push in git's own protocol. git drops the body of an
// HTTP error and ends with "Everything up-to-date", so an agent that was
// answered 403 cannot tell what to change, or that nothing was pushed.
func (l refusalLog) refusePush(w http.ResponseWriter, r *http.Request, push pushCommands, reason refusalReason, message string) {
	if !push.readsAReport() {
		l.refuse(w, r, reason, message)
		return
	}
	l.record(r, reason)
	l.pushes.settled("Ploeg refused it: " + message)
	_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, maxFencedPushBytes))
	report := pktLine("unpack ok\n")
	for _, u := range push.updates {
		report += pktLine("ng " + u.ref + " " + string(reason) + "\n")
	}
	w.Header().Set(RefusalHeader, string(reason))
	w.Header().Set("Content-Type", "application/x-git-receive-pack-result")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = io.WriteString(w, sideBandPackets(sideBandMessage, "Ploeg refused this push: "+message+"\n")+
		sideBandPackets(sideBandReport, report+flushPkt)+flushPkt)
}

func (l refusalLog) record(r *http.Request, reason refusalReason) {
	if l.log == nil {
		return
	}
	l.log.Warn(proxyRefusalMessage, l.requestAttrs(r, "reason", string(reason))...)
}

func (l refusalLog) upstreamRejectedCredential(r *http.Request, status int) {
	if l.log == nil {
		return
	}
	l.log.Warn(forgeRejectedCredentialLine, l.requestAttrs(r, "status", status)...)
}

func (l refusalLog) requestAttrs(r *http.Request, extra ...any) []any {
	attrs := []any{"proxy", l.proxy, "run", l.run, "method", l.sanitised(r.Method), "path", l.sanitised(r.URL.EscapedPath())}
	return append(attrs, extra...)
}

func (l refusalLog) sanitised(field string) string {
	if l.secrets != nil {
		for _, secret := range l.secrets() {
			if secret == "" {
				continue
			}
			field = strings.ReplaceAll(field, secret, redactedInLog)
			field = strings.ReplaceAll(field, url.PathEscape(secret), redactedInLog)
			field = strings.ReplaceAll(field, url.QueryEscape(secret), redactedInLog)
		}
	}
	if len(field) > maxLoggedRequestField {
		field = field[:maxLoggedRequestField] + "..."
	}
	return field
}
