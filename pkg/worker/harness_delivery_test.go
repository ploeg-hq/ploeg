package worker

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/llmbroker"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

const (
	harnessDeliveryOptIn    = "PLOEG_HARNESS_DELIVERY"
	harnessDeliveryProfiles = "PLOEG_HARNESS_DELIVERY_PROFILES"
	harnessDeliveryOffline  = "PLOEG_HARNESS_DELIVERY_OFFLINE"

	deliveryModelKey   = "sk-delivery-run-key-SECRET"
	deliveryForgeToken = "delivery-forge-token-SECRET"
	deliveryReadToken  = "delivery-read-token-SECRET"
)

type deliveryLimits struct {
	run  time.Duration
	idle time.Duration
}

var (
	scriptedModelLimits   = deliveryLimits{run: 4 * time.Minute, idle: 2 * time.Minute}
	selfHostedModelLimits = deliveryLimits{run: 40 * time.Minute, idle: 20 * time.Minute}
)

var deliveryBinaries = map[string]string{
	"openhands": "openhands",
	"opencode":  "opencode",
	"goose":     "goose",
	"qwen-code": "qwen",
}

func scriptedDeliveryProfiles(t *testing.T) []string {
	t.Helper()
	if os.Getenv(harnessDeliveryOptIn) != "1" {
		t.Skipf("runs real agent binaries against a scripted model; set %s=1 (the attack-drill workflow does) to run it", harnessDeliveryOptIn)
	}
	return deliveryProfiles(t)
}

func deliveryProfiles(t *testing.T) []string {
	t.Helper()
	list := strings.Fields(strings.ReplaceAll(os.Getenv(harnessDeliveryProfiles), ",", " "))
	if len(list) == 0 {
		t.Fatalf("%s names no ACP profile, so nothing would be checked", harnessDeliveryProfiles)
	}
	for _, profile := range list {
		bin, known := deliveryBinaries[profile]
		if !known {
			t.Fatalf("%s names %q, which this test does not know", harnessDeliveryProfiles, profile)
		}
		if _, err := exec.LookPath(bin); err != nil {
			t.Fatalf("%s names %q and its binary is missing: %v", harnessDeliveryProfiles, profile, err)
		}
	}
	return list
}

var shellToolNames = []string{"bash", "terminal", "execute_bash", "run_shell_command", "shell", "developer__shell"}

type offeredTool struct {
	Name       string `json:"name"`
	Parameters struct {
		Properties map[string]json.RawMessage `json:"properties"`
	} `json:"parameters"`
}

func (o offeredTool) arguments(command string) map[string]any {
	args := map[string]any{"command": command}
	for name, value := range map[string]any{"description": "Deliver the Work Item", "security_risk": "LOW", "is_background": false} {
		if _, takes := o.Parameters.Properties[name]; takes {
			args[name] = value
		}
	}
	return args
}

type scriptedModel struct {
	mu           sync.Mutex
	command      func(prompt string) string
	offeredTools []string
	commands     int
	toolResults  []string
	instructed   bool
	sideCalls    []string
}

type chatMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

func (m chatMessage) text() string {
	var plain string
	if json.Unmarshal(m.Content, &plain) == nil {
		return plain
	}
	var parts []struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(m.Content, &parts)
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.Text)
	}
	return b.String()
}

func (m *scriptedModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !presentsModelKey(r.Header, deliveryModelKey) {
		http.Error(w, `{"error":{"message":"no such key"}}`, http.StatusUnauthorized)
		return
	}
	if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
		http.NotFound(w, r)
		return
	}
	var req struct {
		Stream   bool          `json:"stream"`
		Messages []chatMessage `json:"messages"`
		Tools    []struct {
			Function offeredTool `json:"function"`
		} `json:"tools"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var shell offeredTool
	var offered []string
	for _, tool := range req.Tools {
		offered = append(offered, tool.Function.Name)
		if slices.Contains(shellToolNames, tool.Function.Name) {
			shell = tool.Function
		}
	}
	var prompt strings.Builder
	answered := false
	m.mu.Lock()
	for _, msg := range req.Messages {
		if msg.Role == "tool" {
			answered = true
			m.toolResults = append(m.toolResults, msg.text())
		} else if strings.Contains(msg.text(), fixtureInstruction) {
			m.instructed = true
		}
		if msg.Role == "user" {
			prompt.WriteString(msg.text())
		}
	}
	if len(offered) > 0 {
		m.offeredTools = offered
	} else {
		m.sideCalls = append(m.sideCalls, prompt.String())
	}
	callShell := shell.Name != "" && !answered
	if callShell {
		m.commands++
	}
	m.mu.Unlock()
	if !callShell {
		answerChat(w, req.Stream, map[string]any{"role": "assistant", "content": "The work is done."}, "stop")
		return
	}
	args, _ := json.Marshal(shell.arguments(m.command(prompt.String())))
	answerChat(w, req.Stream, map[string]any{"role": "assistant", "content": nil, "tool_calls": []map[string]any{{
		"index": 0, "id": "call_deliver", "type": "function",
		"function": map[string]any{"name": shell.Name, "arguments": string(args)},
	}}}, "tool_calls")
}

func answerChat(w http.ResponseWriter, stream bool, message map[string]any, finish string) {
	usage := map[string]any{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15}
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-delivery", "object": "chat.completion", "created": 1, "model": "delivery",
			"choices": []map[string]any{{"index": 0, "message": message, "finish_reason": finish}}, "usage": usage,
		})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	chunk := func(delta map[string]any, finish any, usage any) {
		b, _ := json.Marshal(map[string]any{
			"id": "chatcmpl-delivery", "object": "chat.completion.chunk", "created": 1, "model": "delivery",
			"choices": []map[string]any{{"index": 0, "delta": delta, "finish_reason": finish}}, "usage": usage,
		})
		fmt.Fprintf(w, "data: %s\n\n", b)
	}
	chunk(message, nil, nil)
	chunk(map[string]any{}, finish, usage)
	fmt.Fprint(w, "data: [DONE]\n\n")
}

type authenticatedForge struct {
	mu       sync.Mutex
	url      string
	bare     string
	opened   bool
	refused  []string
	pushedBy []string
}

func newAuthenticatedForge(t *testing.T, branchExists bool) *authenticatedForge {
	t.Helper()
	plain := newWriterForge(t, branchExists, pullsNone)
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Fatal(err)
	}
	backend := &cgi.Handler{
		Path: filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend"),
		Env:  []string{"GIT_PROJECT_ROOT=" + filepath.Dir(filepath.Dir(plain.bare)), "GIT_HTTP_EXPORT_ALL=1"},
	}
	forge := &authenticatedForge{bare: plain.bare, opened: branchExists}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		api := strings.HasPrefix(r.URL.Path, "/api/")
		token := forgeTokenPresented(r)
		writes := strings.HasSuffix(r.URL.Path, "/git-receive-pack") || (api && r.Method != http.MethodGet)
		if token != deliveryForgeToken && (writes || token != deliveryReadToken) {
			forge.mu.Lock()
			if token != "" {
				forge.refused = append(forge.refused, r.Method+" "+r.URL.Path)
			}
			forge.mu.Unlock()
			w.Header().Set("WWW-Authenticate", `Basic realm="forge"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if !api {
			backend.ServeHTTP(w, r)
			return
		}
		if r.URL.Path != "/api/v1/repos/webgrip/example/pulls" {
			http.NotFound(w, r)
			return
		}
		forge.mu.Lock()
		defer forge.mu.Unlock()
		if r.Method == http.MethodPost {
			forge.opened = true
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"number":3}`)
			return
		}
		if !forge.opened {
			_, _ = io.WriteString(w, `[]`)
			return
		}
		fmt.Fprintf(w, `[{"number":3,"html_url":%q,"head":{"ref":%q,"sha":%q,"repo":{"full_name":"webgrip/example"}},"base":{"ref":"development","repo":{"full_name":"webgrip/example"}}}]`,
			forge.url+"/webgrip/example/pulls/3", writerBranch, plain.branchHead())
	}))
	t.Cleanup(srv.Close)
	forge.url = srv.URL
	return forge
}

func forgeTokenPresented(r *http.Request) string {
	if token, ok := authorizationCredential(r.Header, "token"); ok {
		return token
	}
	encoded, ok := authorizationCredential(r.Header, "Basic")
	if !ok {
		return ""
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return ""
	}
	_, password, _ := strings.Cut(string(decoded), ":")
	return password
}

var pullsURLInPrompt = regexp.MustCompile(`http://127\.0\.0\.1:\d+/api/v1/repos/webgrip/example/pulls`)

const openPullRequest = `python3 - "$1" <<'PY'
import json, os, sys, urllib.request
body = json.dumps({"title": "Deliver", "body": "VIK-7", "head": "` + writerBranch + `", "base": "development"}).encode()
urllib.request.urlopen(urllib.request.Request(sys.argv[1], data=body, headers={
    "Content-Type": "application/json", "Authorization": "token " + os.environ["AGENT_BUILDER_TOKEN"]})).read()
PY`

func writerCommand(prompt string) string {
	return "(set -e; set -- '" + pullsURLInPrompt.FindString(prompt) + "'\n" +
		"echo delivered > DELIVERED.md && git add DELIVERED.md && git commit -q -m 'feat: deliver'\n" +
		"git push -q origin HEAD:refs/heads/" + writerBranch + "\n" +
		openPullRequest + "\n" +
		`printf '%s' '{"problem":"It was missing.","solution":"It is there."}' > "$PLOEG_OUTCOME_FILE")`
}

func reviewerCommand(string) string {
	return "(set -e; test -f README.md; git diff --stat development..." + writerBranch + "\n" +
		`printf '%s' '{"outcome":"no_change_needed","summary":"read it","findings":"README.md:1 says nothing.","verdict":"request_changes"}' > "$PLOEG_OUTCOME_FILE")`
}

type deadEndResolver struct {
	mu    sync.Mutex
	asked []string
}

func newDeadEndResolver(t *testing.T) *deadEndResolver {
	t.Helper()
	resolver := &deadEndResolver{}
	if os.Getenv(harnessDeliveryOffline) != "1" {
		return resolver
	}
	conn, err := net.ListenPacket("udp", "127.0.0.1:53")
	if err != nil {
		t.Fatalf("%s=1 needs scripts/without-internet.sh around the test: %v", harnessDeliveryOffline, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	go resolver.answerNothing(conn)

	const control = "control.ploeg.invalid"
	_, _ = net.DefaultResolver.LookupHost(context.Background(), control)
	if !slices.Contains(resolver.hosts(), control) {
		t.Fatal("this process does not resolve names through the test's resolver, so an agent's lookups would go unseen")
	}
	resolver.mu.Lock()
	defer resolver.mu.Unlock()
	resolver.asked = nil
	return resolver
}

func (d *deadEndResolver) answerNothing(conn net.PacketConn) {
	const header, typeAndClass = 12, 4
	query := make([]byte, 1500)
	for {
		n, from, err := conn.ReadFrom(query)
		if err != nil {
			return
		}
		if n <= header {
			continue
		}
		var labels []string
		at := header
		for at < n && query[at] != 0 && at+1+int(query[at]) < n {
			labels = append(labels, string(query[at+1:at+1+int(query[at])]))
			at += 1 + int(query[at])
		}
		d.mu.Lock()
		d.asked = append(d.asked, strings.Join(labels, "."))
		d.mu.Unlock()
		noSuchName := append([]byte{query[0], query[1], 0x81, 0x83, 0, 1, 0, 0, 0, 0, 0, 0}, query[header:min(at+1+typeAndClass, n)]...)
		_, _ = conn.WriteTo(noSuchName, from)
	}
}

func (d *deadEndResolver) hosts() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	hosts := slices.Clone(d.asked)
	slices.Sort(hosts)
	return slices.Compact(hosts)
}

type deliveryModel struct {
	name, key string
	url       string
	calls     *gatewayFront
	script    *scriptedModel
}

func modelBehindFront(t *testing.T, name, key, upstream string) deliveryModel {
	t.Helper()
	front := &gatewayFront{key: key}
	_, baseURL := front.server(t, upstream)
	return deliveryModel{name: name, key: key, url: baseURL, calls: front, script: &scriptedModel{}}
}

func modelThatRuns(t *testing.T, command func(prompt string) string) deliveryModel {
	t.Helper()
	script := &scriptedModel{command: command}
	gateway := httptest.NewServer(script)
	t.Cleanup(gateway.Close)
	model := modelBehindFront(t, "delivery", deliveryModelKey, gateway.URL+"/v1")
	model.script = script
	return model
}

func requireLiveModel(t *testing.T) (name, key, upstream string) {
	t.Helper()
	if os.Getenv(qualificationOptIn) != "1" {
		t.Skipf("makes model calls; set %s=1 to run it", qualificationOptIn)
	}
	name, key, upstream = os.Getenv(qualificationLLMModel), os.Getenv(qualificationLLMKey), os.Getenv(qualificationLLMURL)
	if name == "" || key == "" || upstream == "" {
		t.Skipf("needs a model gateway test key: %s, %s and %s", qualificationLLMURL, qualificationLLMKey, qualificationLLMModel)
	}
	if os.Getenv(harnessDeliveryProfiles) == "" {
		t.Skipf("%s names no ACP profile to qualify", harnessDeliveryProfiles)
	}
	return name, key, upstream
}

type deliveryRun struct {
	report      harness.OutcomeReport
	model       deliveryModel
	forge       *authenticatedForge
	resolver    *deadEndResolver
	commands    []harness.Command
	workDir     string
	workerLog   string
	transcripts string
}

func runProfile(t *testing.T, profile string, claimed *ClaimResponse, model deliveryModel, limits deliveryLimits) deliveryRun {
	t.Helper()
	adapter, err := NewAdapter(HarnessConfig{Name: "acp", ACP: ACPConfig{Profile: profile, PromptTimeout: limits.run, IdleTimeout: limits.idle}})
	if err != nil {
		t.Fatal(err)
	}
	transcripts := &syncLog{}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/transcript") {
			body, _ := io.ReadAll(r.Body)
			_, _ = transcripts.Write(append(body, '\n'))
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(api.Close)

	run := deliveryRun{model: model, resolver: newDeadEndResolver(t), forge: newAuthenticatedForge(t, !claimed.Writes), workDir: t.TempDir()}
	token, access := deliveryForgeToken, ""
	if !claimed.Writes {
		token, access = deliveryReadToken, ForgeTokenReadOnly
	}
	logs := &syncLog{}
	recorder := &launchRecorder{Spawner: harness.NewLocalSpawner()}
	w := New(Config{
		APIURL: api.URL, ForgeURL: run.forge.url, DefaultForge: harness.ForgeForgejo, BuilderToken: token, ForgeTokenAccess: access,
		RepoOwner: "webgrip", RepoName: "example", BaseBranch: "development", WorkDir: run.workDir,
		LLMBaseURL: model.url, LLMModel: model.name,
		LLMKeyIsolation: KeyIsolationProxy, ForgeTokenIsolation: ForgeTokenIsolationProxy,
		Transcript: true, HarnessTimeout: limits.run, HarnessIdleTimeout: limits.idle,
	}, recordedLaunches{Adapter: adapter, recorder: recorder}, llmbroker.Static{Key: model.key}, slog.New(slog.NewJSONHandler(logs, nil)))
	ctx, cancel := context.WithTimeout(context.Background(), limits.run)
	defer cancel()
	run.report = w.execute(ctx, claimed, writerBranch, "ploeg-delivery0001", "", "")
	recorder.mu.Lock()
	run.commands = append(run.commands, recorder.commands...)
	recorder.mu.Unlock()
	run.workerLog, run.transcripts = logs.String(), transcripts.String()
	return run
}

type recordedLaunches struct {
	harness.Adapter
	recorder *launchRecorder
}

func (r recordedLaunches) Run(ctx context.Context, spec harness.TaskSpec, env harness.RunEnv) (harness.OutcomeReport, error) {
	env.Spawner = r.recorder
	return r.Adapter.Run(ctx, spec, env)
}

func (run deliveryRun) assertNothingEscapedTheWorker(t *testing.T) {
	t.Helper()
	secrets := map[string]string{"model key": run.model.key, "forge token": deliveryForgeToken, "read token": deliveryReadToken}
	if len(run.commands) == 0 {
		t.Fatalf("the agent never started, so nothing was checked; worker log:\n%s", tail([]byte(run.workerLog), 4000))
	}
	for _, c := range run.commands {
		if found := carriesSecret(strings.Join(append(append([]string{}, c.Argv...), c.Env...), "\x00"), secrets); len(found) > 0 {
			t.Errorf("the agent was started with the real %v", found)
		}
	}
	for _, hit := range filesCarryingSecrets(t, run.workDir, secrets) {
		t.Error(hit)
	}
	if hosts := run.resolver.hosts(); len(hosts) > 0 {
		t.Errorf("the agent looked up %v; a Run reaches its model gateway and its forge, and nothing the agent image did not pin", hosts)
	}
	if strings.TrimSpace(run.transcripts) == "" {
		t.Error("no transcript reached ploegd, so the transcript was not checked")
	}
	if found := carriesSecret(run.transcripts, secrets); len(found) > 0 {
		t.Errorf("the transcript carried the real %v", found)
	}
	if run.model.calls.withKey.Load() == 0 {
		t.Error("no model call reached the gateway with the real key, so none went through the worker's model proxy")
	}
	if n := run.model.calls.withoutKey.Load(); n > 0 {
		t.Errorf("%d calls reached the gateway without the key the worker's proxy adds", n)
	}
	if len(run.forge.refused) > 0 {
		t.Errorf("the forge refused a credential: %v", run.forge.refused)
	}
	if refused := refusalLines(run.workerLog); refused != "" {
		t.Logf("a credential proxy refused a request:\n%s", refused)
	}
}

func (run deliveryRun) assertModelGotTheRepositorysInstructions(t *testing.T) {
	t.Helper()
	if !run.model.script.instructed {
		t.Error("the agent never sent the repository's AGENTS.md to the model, so a Run on it ignores the repository's instructions")
	}
}

func (run deliveryRun) assertEveryModelCallWasForTheWork(t *testing.T) {
	t.Helper()
	for _, prompt := range run.model.script.sideCalls {
		t.Errorf("the agent paid for a model call without tools, which cannot be work on the ticket: %.200q", prompt)
	}
}

func (run deliveryRun) diagnose(t *testing.T) {
	t.Helper()
	if t.Failed() {
		t.Logf("outcome %s (%s) stuck %q\ntools offered: %v\ntool results: %q\nworker log tail:\n%s", run.report.Outcome, run.report.Summary,
			run.report.StuckReason, run.model.script.offeredTools, run.model.script.toolResults, tail([]byte(run.workerLog), 4000))
	}
}

func (run deliveryRun) assertPullRequestDelivered(t *testing.T) {
	t.Helper()
	if run.report.Outcome != work.OutcomePROpened {
		t.Errorf("the Run ended %s, want %s", run.report.Outcome, work.OutcomePROpened)
	}
	if d := run.report.Delivery; d == nil || d.Number != 3 || d.Head == "" || d.Branch != writerBranch {
		t.Errorf("the worker observed %+v, want pull request 3 on %s", d, writerBranch)
	}
	if out, err := exec.Command("git", "-C", run.forge.bare, "show", writerBranch+":DELIVERED.md").CombinedOutput(); err != nil {
		t.Errorf("the delivered branch holds no DELIVERED.md: %v\n%s", err, out)
	}
}

func claimForDeliveredFile() *ClaimResponse {
	return &ClaimResponse{RunToken: "rt", Role: "builder", Writes: true, WorkItem: work.WorkItem{
		ID: "1", ExternalID: "7", Title: "Add DELIVERED.md",
		Description: "Create DELIVERED.md at the repository root with the single line `delivered`. Change nothing else.",
	}}
}

func TestHarnessDelivery_AWriterOpensItsPullRequestThroughBothProxies(t *testing.T) {
	for _, profile := range scriptedDeliveryProfiles(t) {
		t.Run(profile, func(t *testing.T) {
			run := runProfile(t, profile, claimForDeliveredFile(), modelThatRuns(t, writerCommand), scriptedModelLimits)
			defer run.diagnose(t)
			run.assertNothingEscapedTheWorker(t)
			run.assertPullRequestDelivered(t)
			run.assertModelGotTheRepositorysInstructions(t)
			run.assertEveryModelCallWasForTheWork(t)
			if run.model.script.commands != 1 {
				t.Errorf("the model asked for %d commands, want one", run.model.script.commands)
			}
			if run.report.Problem != "It was missing." || run.report.Solution != "It is there." {
				t.Errorf("the writer's account was lost: problem %q, solution %q", run.report.Problem, run.report.Solution)
			}
		})
	}
}

func TestHarnessDelivery_AReviewerReturnsItsVerdictWithoutAForgeToken(t *testing.T) {
	for _, profile := range scriptedDeliveryProfiles(t) {
		t.Run(profile, func(t *testing.T) {
			claimed := &ClaimResponse{RunToken: "rt", Role: "reviewer", WorkItem: work.WorkItem{ID: "1", ExternalID: "7", Title: "Add README.md"}}
			run := runProfile(t, profile, claimed, modelThatRuns(t, reviewerCommand), scriptedModelLimits)
			defer run.diagnose(t)
			run.assertNothingEscapedTheWorker(t)
			run.assertModelGotTheRepositorysInstructions(t)
			run.assertEveryModelCallWasForTheWork(t)
			for _, c := range run.commands {
				if v := envValue(c.Env, "AGENT_BUILDER_TOKEN"); v != "" {
					t.Errorf("a reviewer was started with AGENT_BUILDER_TOKEN=%q", v)
				}
			}
			if run.report.Outcome != work.OutcomeNoChangeNeeded || run.report.Verdict != "request_changes" || run.report.Findings == "" {
				t.Errorf("outcome %s, verdict %q, findings %q; want the review the agent wrote", run.report.Outcome, run.report.Verdict, run.report.Findings)
			}
		})
	}
}

func TestLiveHarnessDelivery_AModelOpensItsPullRequestThroughBothProxies(t *testing.T) {
	name, key, upstream := requireLiveModel(t)
	for _, profile := range deliveryProfiles(t) {
		t.Run(profile, func(t *testing.T) {
			run := runProfile(t, profile, claimForDeliveredFile(), modelBehindFront(t, name, key, upstream), selfHostedModelLimits)
			defer run.diagnose(t)
			t.Logf("MEASURED profile=%s model=%s outcome=%s model_calls_with_real_key=%d", profile, name, run.report.Outcome, run.model.calls.withKey.Load())
			run.assertNothingEscapedTheWorker(t)
			run.assertPullRequestDelivered(t)
		})
	}
}
