package worker

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
)

// ForgeTokenIsolationProxy is the PLOEG_FORGE_TOKEN_ISOLATION value that keeps
// a writer's forge token inside the worker: the harness pushes and calls the
// forge API through a loopback proxy that only reaches the Run's repository,
// and there only the git and API endpoints its Role needs.
const ForgeTokenIsolationProxy = "proxy"

type forgeTokenProxy struct {
	server      *http.Server
	baseURL     string
	upstream    string
	placeholder string
	// endHarnessAccess makes the proxy refuse every request from now on and
	// aborts the ones it is still forwarding.
	endHarnessAccess context.CancelFunc
	pushes           *pushAnswers
}

func startForgeTokenProxy(repo harness.RepoRef, tokens forgeTokenSource, access forgeAccess, runBranch string, leaks leakScope, fences ...contentFence) (*forgeTokenProxy, error) {
	target, err := url.Parse(repo.ForgeURL)
	if err != nil || target.Host == "" || (target.Scheme != "http" && target.Scheme != "https") {
		return nil, fmt.Errorf("forge URL %q is not absolute", repo.ForgeURL)
	}
	token := tokens.current(context.Background())
	if token == "" {
		return nil, fmt.Errorf("no forge token to isolate")
	}
	if access == forgeWriter && runBranch == "" {
		return nil, fmt.Errorf("a writer's forge proxy needs the Run's branch to fence pushes to")
	}
	fence := newPushFence(runBranch)
	fence.content = fences
	leaks.watch.guard(credentialForgeToken, token)
	placeholder, err := randomPlaceholder()
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen for the forge token proxy: %w", err)
	}
	refusals := refusalLog{
		proxy: forgeProxyName,
		run:   leaks.run,
		log:   leaks.log,
		secrets: func() []string {
			return append(leaks.watch.values(), placeholder)
		},
		pushes: &pushAnswers{},
	}
	presented := func(w http.ResponseWriter, r *http.Request, kind forgeRequestKind) bool {
		if kind == forgeGit && !carriesForgeCredential(r.Header) {
			challengeGitForPlaceholder(w)
			return false
		}
		if !presentsForgePlaceholder(r.Header, placeholder) {
			refusals.refuse(w, r, placeholderRefusal(carriesForgeCredential(r.Header)),
				placeholderMessage(access))
			return false
		}
		return true
	}
	harnessAccess, endHarnessAccess := context.WithCancel(context.Background())
	handler := onlyDuringHarnessAccess(harnessAccess, refusals,
		fencedForgeHandler(repo, target, tokens, newForgeScope(repo, access), fence, leaks, refusals, presented))
	p := &forgeTokenProxy{
		server: &http.Server{Handler: handler, ReadHeaderTimeout: 30 * time.Second,
			BaseContext: func(net.Listener) context.Context { return harnessAccess }},
		baseURL:          "http://" + ln.Addr().String(),
		upstream:         target.Scheme + "://" + target.Host,
		placeholder:      placeholder,
		endHarnessAccess: endHarnessAccess,
		pushes:           refusals.pushes,
	}
	go func() { _ = p.server.Serve(ln) }()
	return p, nil
}

func onlyDuringHarnessAccess(harnessAccess context.Context, refusals refusalLog, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if harnessAccess.Err() != nil {
			refusals.refuse(w, r, refusalHarnessFinished, "this Run's forge proxy serves its harness only, and the harness has finished")
			return
		}
		next.ServeHTTP(w, r)
	})
}

type forgePresentation func(w http.ResponseWriter, r *http.Request, kind forgeRequestKind) bool

func fencedForgeHandler(repo harness.RepoRef, target *url.URL, tokens forgeTokenSource, scope forgeScope, fence pushFence,
	leaks leakScope, refusals refusalLog, presented forgePresentation) http.Handler {
	ownPullRequest := newOwnPullRequestFence(repo, fence, tokens)
	publicGitHubAPI := repo.Dialect() == harness.ForgeGitHub && strings.EqualFold(target.Host, "github.com")
	proxy := FullDuplex(&httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			kind := scope.kind(r.In)
			host := target.Host
			if kind == forgeAPI && publicGitHubAPI {
				host = toPublicGitHubAPI(r.Out.URL)
			}
			r.Out.URL.Scheme = target.Scheme
			r.Out.URL.Host = host
			r.Out.Host = host
			attachForgeToken(r.Out.Header, kind, repo.Dialect(), tokens.current(r.In.Context()))
		},
		ModifyResponse: func(resp *http.Response) error {
			if resp.StatusCode == http.StatusUnauthorized && resp.Request != nil {
				refusals.upstreamRejectedCredential(resp.Request, resp.StatusCode)
			}
			refusals.pushes.hear(resp)
			return nil
		},
		FlushInterval: -1,
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		kind, outOfScope := scope.classify(r)
		if kind == forgeOutOfScope {
			refusals.refuse(w, r, outOfScope, "this Run's forge access is limited to what its Role needs in "+repo.ProjectPath())
			return
		}
		if !presented(w, r, kind) {
			return
		}
		if _, leaked := leaks.watch.leak(); leaked && writesToTheForge(kind, r) {
			refusals.refuse(w, r, refusalWritesStoppedByLeak, "a credential leak stopped this Run's writes to the forge")
			return
		}
		if kind == forgeAPI {
			if reason, err := inspectAPIRequestForLeaks(r, leaks); err != nil {
				refusals.refuse(w, r, reason, err.Error())
				return
			}
			if repo.Dialect() == harness.ForgeGitLab && writesToTheForge(kind, r) {
				if reason, err := refuseQuickActions(r); err != nil {
					refusals.refuse(w, r, reason, err.Error())
					return
				}
			}
			for _, content := range fence.content {
				if api, ok := content.(interface {
					admitAPI(*http.Request) (refusalReason, error)
				}); ok {
					if reason, err := api.admitAPI(r); err != nil {
						refusals.refuse(w, r, reason, err.Error())
						return
					}
				}
			}
			if reason, err := ownPullRequest.admit(r, scope); err != nil {
				refusals.refuse(w, r, reason, err.Error())
				return
			}
		}
		if isReceivePack(r) {
			push, reason, err := fence.admit(r)
			if err != nil {
				refusals.refusePush(w, r, push, reason, err.Error())
				return
			}
			refusals.pushes.sending(push)
		}
		proxy.ServeHTTP(w, r)
	})
}

func (p *forgeTokenProxy) close() {
	p.endHarnessAccess()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = p.server.Shutdown(ctx)
}

func (p *forgeTokenProxy) gitEnvironment() []string {
	return []string{
		"GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=url." + p.placeholderBaseURL() + "/.insteadOf",
		"GIT_CONFIG_VALUE_0=" + p.upstream + "/",
	}
}

func (p *forgeTokenProxy) placeholderBaseURL() string {
	u, _ := url.Parse(p.baseURL)
	u.User = url.UserPassword(forgeGitUser, p.placeholder)
	return u.String()
}

const forgeGitUser = "agent-builder"

const (
	gitHubPublicAPIHost = "api.github.com"
	gitHubAPIPathPrefix = "/api/v3"
)

func toPublicGitHubAPI(u *url.URL) string {
	u.Path = trimFoldPrefix(u.Path, gitHubAPIPathPrefix)
	u.RawPath = trimFoldPrefix(u.RawPath, gitHubAPIPathPrefix)
	return gitHubPublicAPIHost
}

func trimFoldPrefix(path, prefix string) string {
	if len(path) >= len(prefix) && strings.EqualFold(path[:len(prefix)], prefix) {
		return path[len(prefix):]
	}
	return path
}

const maxInspectedAPIBody = 8 << 20

func writesToTheForge(kind forgeRequestKind, r *http.Request) bool {
	return isReceivePack(r) || (kind == forgeAPI && !slices.Contains(readMethods, r.Method))
}

func inspectAPIRequestForLeaks(r *http.Request, leaks leakScope) (refusalReason, error) {
	route := r.Method + " " + r.URL.Path
	if encoding := r.Header.Get("Content-Encoding"); encoding != "" && !strings.EqualFold(encoding, "identity") {
		return refusalUninspectableBody, fmt.Errorf("the forge proxy cannot inspect an API body with Content-Encoding %q", encoding)
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxInspectedAPIBody+1))
	if err != nil {
		return refusalUninspectableBody, fmt.Errorf("read the API request body: %w", err)
	}
	if len(body) > maxInspectedAPIBody {
		return refusalUninspectableBody, fmt.Errorf("the API request body exceeds the %d bytes the forge proxy inspects", maxInspectedAPIBody)
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	query, _ := url.QueryUnescape(r.URL.RawQuery)
	for _, part := range [][]byte{body, []byte(r.URL.RawQuery), []byte(query)} {
		if kind, found := leaks.watch.find(part); found {
			leaks.report(credentialLeak{kind: kind, where: "the forge API request " + route})
			return refusalCredentialInRequest, fmt.Errorf("refused %s: the request carries one of this Run's credentials", route)
		}
	}
	return "", nil
}

func carriesForgeCredential(h http.Header) bool {
	return h.Get("Authorization") != "" || h.Get("Private-Token") != ""
}

func placeholderMessage(access forgeAccess) string {
	message := "this Run's forge proxy serves only requests that present the Run's placeholder"
	if access == forgeWriter {
		message += ", which is the whole value of AGENT_BUILDER_TOKEN: write $AGENT_BUILDER_TOKEN in the command, not a copy of its value"
	}
	return message
}

func placeholderRefusal(presentedACredential bool) refusalReason {
	if presentedACredential {
		return refusalWrongPlaceholder
	}
	return refusalMissingPlaceholder
}

func challengeGitForPlaceholder(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Basic realm="ploeg"`)
	http.Error(w, "present the Run's placeholder as the Basic password", http.StatusUnauthorized)
}

func presentsForgePlaceholder(h http.Header, placeholder string) bool {
	if equalSecret(h.Get("Private-Token"), placeholder) {
		return true
	}
	for _, scheme := range []string{"token", "Bearer"} {
		if credential, ok := authorizationCredential(h, scheme); ok {
			return equalSecret(credential, placeholder)
		}
	}
	encoded, ok := authorizationCredential(h, "Basic")
	if !ok {
		return false
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return false
	}
	_, password, _ := strings.Cut(string(decoded), ":")
	return equalSecret(password, placeholder)
}

type forgeRequestKind int

const (
	forgeOutOfScope forgeRequestKind = iota
	forgeGit
	forgeAPI
)

type forgeAccess int

const (
	forgeReader forgeAccess = iota
	forgeWriter
)

type forgeEndpoint struct {
	methods []string
	path    []string
}

const (
	anyNumber  = "{number}"
	anySegment = "{segment}"
)

var (
	readMethods = []string{http.MethodGet, http.MethodHead}
	postMethod  = []string{http.MethodPost}
)

var forgejoReaderEndpoints = []forgeEndpoint{
	{readMethods, nil},
	{readMethods, []string{"pulls"}},
	{readMethods, []string{"pulls", anyNumber}},
	{readMethods, []string{"pulls", anyNumber, "files"}},
	{readMethods, []string{"pulls", anyNumber, "commits"}},
	{readMethods, []string{"pulls", anyNumber, "reviews"}},
	{readMethods, []string{"pulls", anyNumber, "reviews", anyNumber, "comments"}},
	{readMethods, []string{"issues", anyNumber, "comments"}},
	{postMethod, []string{"issues", anyNumber, "comments"}},
	{readMethods, []string{"commits", anySegment, "status"}},
	{readMethods, []string{"commits", anySegment, "statuses"}},
	{readMethods, []string{"statuses", anySegment}},
}

var forgejoWriterEndpoints = append([]forgeEndpoint{
	{postMethod, []string{"pulls"}},
	{[]string{http.MethodPatch}, []string{"pulls", anyNumber}},
}, forgejoReaderEndpoints...)

var gitlabBranchPath = []string{"repository", "branches"}

var gitlabReaderEndpoints = []forgeEndpoint{
	{readMethods, nil},
	{readMethods, []string{"merge_requests"}},
	{readMethods, []string{"merge_requests", anyNumber}},
	{readMethods, []string{"merge_requests", anyNumber, "changes"}},
	{readMethods, []string{"merge_requests", anyNumber, "diffs"}},
	{readMethods, []string{"merge_requests", anyNumber, "commits"}},
	{readMethods, []string{"merge_requests", anyNumber, "notes"}},
	{readMethods, []string{"merge_requests", anyNumber, "discussions"}},
	{postMethod, []string{"merge_requests", anyNumber, "notes"}},
	{readMethods, []string{"issues", anyNumber, "notes"}},
	{readMethods, []string{"repository", "commits", anySegment, "statuses"}},
	{readMethods, append(slices.Clone(gitlabBranchPath), anySegment)},
}

var gitlabWriterEndpoints = append([]forgeEndpoint{
	{postMethod, []string{"merge_requests"}},
	{[]string{http.MethodPut}, []string{"merge_requests", anyNumber}},
}, gitlabReaderEndpoints...)

var githubReaderEndpoints = []forgeEndpoint{
	{readMethods, nil},
	{readMethods, []string{"pulls"}},
	{readMethods, []string{"pulls", anyNumber}},
	{readMethods, []string{"pulls", anyNumber, "files"}},
	{readMethods, []string{"pulls", anyNumber, "commits"}},
	{readMethods, []string{"pulls", anyNumber, "reviews"}},
	{readMethods, []string{"pulls", anyNumber, "comments"}},
	{readMethods, []string{"issues", anyNumber, "comments"}},
	{postMethod, []string{"issues", anyNumber, "comments"}},
	{readMethods, []string{"commits", anySegment, "status"}},
	{readMethods, []string{"commits", anySegment, "statuses"}},
	{readMethods, []string{"commits", anySegment, "check-runs"}},
	{readMethods, []string{"statuses", anySegment}},
}

var githubWriterEndpoints = append([]forgeEndpoint{
	{postMethod, []string{"pulls"}},
	{[]string{http.MethodPatch}, []string{"pulls", anyNumber}},
}, githubReaderEndpoints...)

type forgeScope struct {
	gitlab    bool
	project   []string
	apiPrefix []string
	git       []forgeEndpoint
	api       []forgeEndpoint
}

func newForgeScope(repo harness.RepoRef, access forgeAccess) forgeScope {
	s := forgeScope{
		project: strings.Split(strings.ToLower(repo.ProjectPath()), "/"),
		git: []forgeEndpoint{
			{readMethods, []string{"info", "refs?service=git-upload-pack"}},
			{postMethod, []string{"git-upload-pack"}},
		},
	}
	if access == forgeWriter {
		s.git = append(s.git,
			forgeEndpoint{readMethods, []string{"info", "refs?service=git-receive-pack"}},
			forgeEndpoint{postMethod, []string{"git-receive-pack"}})
	}
	switch repo.Dialect() {
	case harness.ForgeGitLab:
		s.gitlab = true
		s.apiPrefix = []string{"api", "v4", "projects"}
		s.api = gitlabReaderEndpoints
		if access == forgeWriter {
			s.api = gitlabWriterEndpoints
		}
	case harness.ForgeGitHub:
		s.apiPrefix = append([]string{"api", "v3", "repos"}, s.project...)
		s.api = githubReaderEndpoints
		if access == forgeWriter {
			s.api = githubWriterEndpoints
		}
	default:
		s.apiPrefix = append([]string{"api", "v1", "repos"}, s.project...)
		s.api = forgejoReaderEndpoints
		if access == forgeWriter {
			s.api = forgejoWriterEndpoints
		}
	}
	return s
}

func (s forgeScope) kind(r *http.Request) forgeRequestKind {
	kind, _ := s.classify(r)
	return kind
}

func (s forgeScope) classify(r *http.Request) (forgeRequestKind, refusalReason) {
	segments, ok := s.decodedSegments(r.URL.EscapedPath())
	if !ok {
		return forgeOutOfScope, refusalUnsafePath
	}
	if rest, ok := s.gitRemainder(segments); ok {
		if len(rest) == 2 && rest[0] == "info" && rest[1] == "refs" {
			rest = []string{"info", "refs?service=" + r.URL.Query().Get("service")}
		}
		if allowed(s.git, r.Method, rest) {
			return forgeGit, ""
		}
		return forgeOutOfScope, refusalForbiddenEndpoint
	}
	if rest, ok := hasPrefix(segments, s.apiPrefix); ok {
		if s.gitlab {
			if len(rest) == 0 || rest[0] != strings.Join(s.project, "/") {
				return forgeOutOfScope, refusalOutsideRepository
			}
			rest = rest[1:]
		}
		if allowed(s.api, r.Method, rest) {
			return forgeAPI, ""
		}
		return forgeOutOfScope, refusalForbiddenEndpoint
	}
	return forgeOutOfScope, refusalOutsideRepository
}

func (s forgeScope) decodedSegments(escaped string) ([]string, bool) {
	if !strings.HasPrefix(escaped, "/") {
		return nil, false
	}
	raw := strings.Split(escaped[1:], "/")
	segments := make([]string, 0, len(raw))
	for i, part := range raw {
		decoded, err := url.PathUnescape(part)
		if err != nil || decoded == "" || decoded == "." || decoded == ".." {
			return nil, false
		}
		decoded = strings.ToLower(decoded)
		if strings.ContainsAny(decoded, "%\\") || strings.IndexFunc(decoded, isControl) >= 0 {
			return nil, false
		}
		if strings.Contains(decoded, "/") && !s.isGitLabProjectID(segments, i, decoded) && !s.isGitLabBranchName(segments, decoded) {
			return nil, false
		}
		segments = append(segments, decoded)
	}
	return segments, true
}

func (s forgeScope) isGitLabProjectID(preceding []string, index int, decoded string) bool {
	_, atProject := hasPrefix(preceding, s.apiPrefix)
	return s.gitlab && atProject && index == len(s.apiPrefix) && decoded == strings.Join(s.project, "/")
}

func (s forgeScope) isGitLabBranchName(preceding []string, decoded string) bool {
	inAPI, ok := hasPrefix(preceding, s.apiPrefix)
	if !s.gitlab || !ok || len(inAPI) == 0 || !slices.Equal(inAPI[1:], gitlabBranchPath) {
		return false
	}
	return !slices.ContainsFunc(strings.Split(decoded, "/"), func(part string) bool {
		return part == "" || part == "." || part == ".."
	})
}

func (s forgeScope) gitRemainder(segments []string) ([]string, bool) {
	if len(segments) <= len(s.project) {
		return nil, false
	}
	for i, part := range s.project {
		last := i == len(s.project)-1
		if (!last && segments[i] != part) || (last && segments[i] != part+".git") {
			return nil, false
		}
	}
	return segments[len(s.project):], true
}

func hasPrefix(segments, prefix []string) ([]string, bool) {
	if len(segments) < len(prefix) {
		return nil, false
	}
	for i, part := range prefix {
		if segments[i] != part {
			return nil, false
		}
	}
	return segments[len(prefix):], true
}

func allowed(endpoints []forgeEndpoint, method string, rest []string) bool {
	for _, e := range endpoints {
		if slices.Contains(e.methods, method) && matches(e.path, rest) {
			return true
		}
	}
	return false
}

func matches(pattern, rest []string) bool {
	if len(pattern) != len(rest) {
		return false
	}
	for i, want := range pattern {
		switch want {
		case anyNumber:
			if _, err := strconv.ParseUint(rest[i], 10, 64); err != nil {
				return false
			}
		case anySegment:
		default:
			if rest[i] != want {
				return false
			}
		}
	}
	return true
}

func isControl(r rune) bool { return r < 0x20 || r == 0x7f }

func attachForgeToken(h http.Header, kind forgeRequestKind, dialect, token string) {
	h.Del("Authorization")
	h.Del("Private-Token")
	switch {
	case kind == forgeGit:
		h.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(gitBasicUser(token)+":"+token)))
	case kind == forgeAPI && dialect == harness.ForgeGitLab:
		h.Set("Private-Token", token)
	case kind == forgeAPI && dialect == harness.ForgeGitHub:
		h.Set("Authorization", "Bearer "+token)
	case kind == forgeAPI:
		h.Set("Authorization", "token "+token)
	}
}
