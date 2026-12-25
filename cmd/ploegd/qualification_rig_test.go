package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/httpapi"
	"github.com/ploeg-hq/ploeg/pkg/llmbroker"
	"github.com/ploeg-hq/ploeg/pkg/secretstore"
	"github.com/ploeg-hq/ploeg/pkg/secretstore/secretstoretest"
	"github.com/ploeg-hq/ploeg/pkg/work"
	"github.com/ploeg-hq/ploeg/pkg/worker"
)

const (
	qualificationTeam     = "builders"
	qualificationRole     = "builder"
	qualificationTarget   = "qualification"
	qualificationAudience = "ploeg-operator"
	qualificationClient   = "qualification-console"
)

func trustTestServerCertificate() {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()
	pool, err := x509.SystemCertPool()
	if err != nil {
		pool = x509.NewCertPool()
	}
	pool.AddCert(srv.Certificate())
	http.DefaultTransport.(*http.Transport).TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
}

type lockedLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

type provenPersonIssuer struct {
	key *ecdsa.PrivateKey
	url string
}

func startProvenPersonIssuer(t *testing.T) *provenPersonIssuer {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := key.PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	encode := base64.RawURLEncoding.EncodeToString
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		answerJSON(w, 200, map[string]any{"keys": []map[string]string{{"kty": "EC", "kid": "k1", "use": "sig", "crv": "P-256", "x": encode(raw[1:33]), "y": encode(raw[33:])}}})
	}))
	t.Cleanup(srv.Close)
	return &provenPersonIssuer{key: key, url: srv.URL}
}

func (is *provenPersonIssuer) token(t *testing.T) string {
	t.Helper()
	now := time.Now()
	tok := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{"iss": is.url, "sub": "qualification-operator", "aud": qualificationAudience,
		"azp": qualificationClient, "iat": now.Unix(), "exp": now.Add(4 * time.Minute).Unix(), "scope": "ploeg:act"})
	tok.Header["kid"] = "k1"
	signed, err := tok.SignedString(is.key)
	if err != nil {
		t.Fatal(err)
	}
	return signed
}

type operatorAnswer struct {
	Status int
	Body   map[string]any
}

func (a operatorAnswer) at(path string) any {
	var v any = a.Body
	for _, key := range strings.Split(path, ".") {
		m, _ := v.(map[string]any)
		v = m[key]
	}
	return v
}

func (a operatorAnswer) text(path string) string {
	s, _ := a.at(path).(string)
	return s
}

type staleableSecrets struct {
	*secretstoretest.Fake
	mu    sync.Mutex
	stale map[string]string
	held  []string
}

func (s *staleableSecrets) everHeld() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.held)
}

func (s *staleableSecrets) goStale(path, token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stale[path] = token
}

func (s *staleableSecrets) recover(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.stale, path)
}

func (s *staleableSecrets) Put(ctx context.Context, path string, values map[string]string) (secretstore.Ref, error) {
	s.recover(path)
	s.mu.Lock()
	s.held = slices.AppendSeq(s.held, maps.Values(values))
	s.mu.Unlock()
	return s.Fake.Put(ctx, path, values)
}

func (s *staleableSecrets) Get(ctx context.Context, ref secretstore.Ref) (map[string]string, error) {
	values, err := s.Fake.Get(ctx, ref)
	s.mu.Lock()
	defer s.mu.Unlock()
	if token, ok := s.stale[ref.Path]; ok && err == nil {
		values["access_token"] = token
	}
	return values, err
}

type handOverDelivery struct {
	Ticket string
	Status int
}

type pairInstallation struct {
	t         *testing.T
	accounts  pairAccounts
	addr      string
	workerURL string
	consumer  string
	issuer    *provenPersonIssuer
	secrets   *staleableSecrets
	log       lockedLog
	db        *pgx.Conn

	mu        sync.Mutex
	answers   []string
	minted    []string
	handOvers []handOverDelivery
}

func startPairInstallation(t *testing.T, accounts pairAccounts) *pairInstallation {
	t.Helper()
	in := &pairInstallation{t: t, accounts: accounts, secrets: &staleableSecrets{Fake: secretstoretest.NewFake(), stale: map[string]string{}}, issuer: startProvenPersonIssuer(t)}
	in.addr = freeAddr(t)
	in.openPublicFront()
	in.workerURL = in.workerFront()
	random := make([]byte, 24)
	_, _ = rand.Read(random)
	in.consumer = hex.EncodeToString(random)
	dbURL := startEmbeddedPostgres(t)
	in.configure(dbURL)
	in.boot()
	conn, err := pgx.Connect(context.Background(), dbURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	in.db = conn
	return in
}

func (in *pairInstallation) openPublicFront() {
	in.t.Helper()
	webhooks := &httputil.ReverseProxy{ErrorLog: slog.NewLogLogger(slog.DiscardHandler, slog.LevelError),
		Rewrite: func(r *httputil.ProxyRequest) {
			raw, _ := io.ReadAll(r.In.Body)
			r.Out.Body = io.NopCloser(bytes.NewReader(raw))
			var hook struct {
				Event string `json:"event"`
				Task  string `json:"task_id"`
			}
			if json.Unmarshal(raw, &hook) == nil && hook.Event == "taskAssigneeUpdated" {
				r.Out = r.Out.WithContext(context.WithValue(r.Out.Context(), handedTicket{}, hook.Task))
			}
			r.SetURL(&url.URL{Scheme: "http", Host: in.addr})
		},
		ModifyResponse: func(resp *http.Response) error {
			if ticket, ok := resp.Request.Context().Value(handedTicket{}).(string); ok {
				in.mu.Lock()
				in.handOvers = append(in.handOvers, handOverDelivery{ticket, resp.StatusCode})
				in.mu.Unlock()
			}
			return nil
		}}
	onlyWebhooks := http.NewServeMux()
	onlyWebhooks.Handle("/webhooks/", webhooks)
	front := httptest.NewUnstartedServer(onlyWebhooks)
	in.t.Cleanup(front.Close)
	if in.accounts.publicURL == "" {
		front.StartTLS()
		in.accounts.publicURL = front.URL
		return
	}
	listener, err := net.Listen("tcp", in.accounts.listen)
	if err != nil {
		in.t.Fatal(err)
	}
	_ = front.Listener.Close()
	front.Listener = listener
	front.Start()
}

type handedTicket struct{}

func (in *pairInstallation) handOverAnswers(ticket string) []int {
	in.mu.Lock()
	defer in.mu.Unlock()
	var out []int
	for _, d := range in.handOvers {
		if d.Ticket == ticket {
			out = append(out, d.Status)
		}
	}
	return out
}

func (in *pairInstallation) workerFront() string {
	front := httptest.NewServer(&httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(&url.URL{Scheme: "http", Host: in.addr}) },
		ModifyResponse: func(resp *http.Response) error {
			if !strings.HasSuffix(resp.Request.URL.Path, "/claim") || resp.StatusCode != http.StatusOK {
				return nil
			}
			raw, err := io.ReadAll(resp.Body)
			if err != nil {
				return err
			}
			resp.Body = io.NopCloser(bytes.NewReader(raw))
			var claim struct {
				ForgeToken string `json:"forgeToken"`
			}
			if json.Unmarshal(raw, &claim) == nil && claim.ForgeToken != "" {
				in.mu.Lock()
				in.minted = append(in.minted, claim.ForgeToken)
				in.mu.Unlock()
			}
			return nil
		}})
	in.t.Cleanup(front.Close)
	return front.URL
}

func (in *pairInstallation) configure(dbURL string) {
	t := in.t
	cfg := filepath.Join(t.TempDir(), "ploeg.yaml")
	if err := os.WriteFile(cfg, []byte(fmt.Sprintf(`teams:
  %s:
    trackerBindings:
      connections: ["*:clickup"]
    plan:
      pool: 5
      rounds:
        - roles:
            - {name: %s, writes: true, cap: 1}
connections:
  enabled: true
  allow:
    - {port: tracker, kind: clickup, instance: clickup, methods: [token]}
    - {port: forge, kind: gitlab, instance: gitlab, methods: [gitlab_service_account]}
  instances:
    clickup:
      kind: clickup
      apiUrl: %s
    gitlab:
      kind: gitlab
      url: %s
targetRegistration:
  enabled: true
  connections: ["*"]
`, qualificationTeam, qualificationRole, in.accounts.clickUpAPI, in.accounts.gitLabURL)), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range os.Environ() {
		if key, _, _ := strings.Cut(name, "="); strings.HasPrefix(key, "PLOEG_") && !strings.HasPrefix(key, pairSettingPrefix) || strings.HasPrefix(key, "LITELLM_") {
			t.Setenv(key, "")
			_ = os.Unsetenv(key)
		}
	}
	consumers, _ := json.Marshal([]map[string]any{{"name": "qualification", "tokenEnv": "QUALIFICATION_CONSUMER", "teams": []string{qualificationTeam},
		"clientIds": []string{qualificationClient}, "execute": true, "manageConnections": true, "bindScopes": true, "registerTargets": true}})
	for key, value := range map[string]string{
		"PLOEG_LISTEN": in.addr, "PLOEG_DATABASE_URL": dbURL, "PLOEG_CONFIG": cfg, "PLOEG_WORKER_AUTH_MODE": "legacy", "PLOEG_SWEEP_INTERVAL": "1s",
		"PLOEG_WORKER_FORGE_TOKEN_ISOLATION": worker.ForgeTokenIsolationProxy, "PLOEG_PUBLIC_WEBHOOK_BASE": in.accounts.publicURL, "PLOEG_TRACKER_DONE_ON_MERGE": "true",
		"PLOEG_OPERATOR_CONSUMERS":   string(consumers),
		"QUALIFICATION_CONSUMER":     in.consumer,
		"PLOEG_OPERATOR_ATTRIBUTION": "proven", "PLOEG_OPERATOR_PERSON_ISSUER": in.issuer.url, "PLOEG_OPERATOR_PERSON_JWKS_URL": in.issuer.url,
		"PLOEG_OPERATOR_PERSON_AUDIENCE": qualificationAudience,
	} {
		t.Setenv(key, value)
	}
}

func (in *pairInstallation) boot() {
	t := in.t
	ctx, cancel := context.WithCancel(context.Background())
	log := slog.New(slog.NewJSONHandler(&in.log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	d := &runningDaemon{stopped: make(chan struct{})}
	go func() {
		d.err = runWithSecretStore(ctx, log, func(*slog.Logger, secretStoreEnv) (secretstore.Store, error) { return in.secrets, nil })
		close(d.stopped)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-d.stopped:
		case <-time.After(15 * time.Second):
			t.Error("ploegd did not stop after its context was cancelled")
		}
	})
	eventually(t, time.Minute, "ploegd never became ready", func() error {
		select {
		case <-d.stopped:
			t.Fatalf("ploegd stopped: %v", d.err)
		default:
		}
		code, body, _, err := get(in.addr, "/readyz")
		if err != nil || code != http.StatusOK {
			return fmt.Errorf("status %d %s: %v", code, body, err)
		}
		return nil
	})
}

func eventually(t *testing.T, within time.Duration, what string, check func() error) {
	t.Helper()
	deadline := time.Now().Add(within)
	pause := 50 * time.Millisecond
	for {
		err := check()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s within %s: %v", what, within, err)
		}
		time.Sleep(pause)
		pause = min(pause*2, within/100)
	}
}

func (in *pairInstallation) operator(method, path string, body any) operatorAnswer {
	in.t.Helper()
	var payload io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			in.t.Fatal(err)
		}
		payload = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, "http://"+in.addr+"/api/v1/operator"+path, payload)
	if err != nil {
		in.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+in.consumer)
	req.Header.Set(httpapi.PersonTokenHeader, in.issuer.token(in.t))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := (&http.Client{Timeout: 90 * time.Second}).Do(req)
	if err != nil {
		in.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	in.mu.Lock()
	in.answers = append(in.answers, string(raw))
	in.mu.Unlock()
	out := operatorAnswer{Status: resp.StatusCode}
	_ = json.Unmarshal(raw, &out.Body)
	return out
}

func (in *pairInstallation) connect(start map[string]any, complete map[string]any) operatorAnswer {
	in.t.Helper()
	started := in.operator(http.MethodPost, "/connection-flows", start)
	if started.Status != http.StatusCreated {
		in.t.Fatalf("starting a connection flow = %d %v", started.Status, started.Body)
	}
	complete["state"] = started.text("flow.state")
	return in.operator(http.MethodPost, "/connection-flows/complete", complete)
}

func (in *pairInstallation) connectClickUp(token, reconnect string) operatorAnswer {
	in.t.Helper()
	start := map[string]any{"port": "tracker", "kind": "clickup", "instance": "clickup", "method": "token"}
	if reconnect != "" {
		start["connection"] = reconnect
	}
	return in.connect(start, map[string]any{"token": token})
}

func (in *pairInstallation) connectGitLab(ownerToken, group, reconnect string) operatorAnswer {
	in.t.Helper()
	start := map[string]any{"port": "forge", "kind": "gitlab", "instance": "gitlab", "method": "gitlab_service_account"}
	if reconnect != "" {
		start["connection"] = reconnect
	} else {
		start["label"] = "Ploeg qualification service account for the group " + group
	}
	return in.connect(start, map[string]any{"token": ownerToken, "group": group})
}

func (in *pairInstallation) probedState(port, connection string) string {
	in.t.Helper()
	path := "/" + port + "-connections/" + connection
	var state string
	eventually(in.t, 45*time.Second, "the "+port+" connection could not be probed", func() error {
		probe := in.operator(http.MethodPost, path+"/probe", nil)
		if probe.Status == http.StatusTooManyRequests {
			return errors.New("a connection is probed at most once in 30 seconds")
		}
		state = probe.text("connection.state")
		return nil
	})
	return state
}

func (in *pairInstallation) storedToken(connection string) string {
	in.t.Helper()
	token := ""
	for version := 1; ; version++ {
		values, err := in.secrets.Get(context.Background(), secretstore.Ref{Store: in.secrets.Name(), Path: credentialPath(connection), Version: version})
		if errors.Is(err, secretstore.ErrNotFound) && token != "" {
			return token
		}
		if err != nil {
			in.t.Fatalf("reading the credential of connection %s: %v", connection, err)
		}
		token = values["access_token"]
	}
}

func credentialPath(connection string) string { return "connections/" + connection }

func (in *pairInstallation) itemState(ticket string) (string, error) {
	var state string
	err := in.db.QueryRow(context.Background(), `SELECT state FROM work_items WHERE provider = 'clickup' AND external_id = $1`, ticket).Scan(&state)
	return state, err
}

func (in *pairInstallation) assignmentsRead(list string) error {
	var at time.Time
	return in.db.QueryRow(context.Background(), `SELECT read_at FROM tracker_assignment_reads WHERE provider = 'clickup' AND scope_id = $1`, list).Scan(&at)
}

func (in *pairInstallation) itemTeam(ticket string) (string, error) {
	var team string
	err := in.db.QueryRow(context.Background(), `SELECT team FROM work_items WHERE provider = 'clickup' AND external_id = $1 AND target_repo <> ''`, ticket).Scan(&team)
	return team, err
}

func (in *pairInstallation) mintedTokens() []string {
	in.mu.Lock()
	defer in.mu.Unlock()
	return slices.Clone(in.minted)
}

func (in *pairInstallation) work(act func(context.Context, harness.TaskSpec, harness.RunEnv) (harness.OutcomeReport, error)) error {
	in.t.Helper()
	log := slog.New(slog.NewJSONHandler(&in.log, nil))
	w := worker.New(worker.Config{APIURL: in.workerURL, WorkerID: "qualification", Team: qualificationTeam, Role: qualificationRole, WorkDir: in.t.TempDir(),
		ForgeTokenIsolation: worker.ForgeTokenIsolationProxy, LLMKeyIsolation: worker.KeyIsolationProxy, HarnessTimeout: 5 * time.Minute}, scriptedHarness{act}, llmbroker.Static{}, log)
	return w.RunContext(context.Background())
}

type scriptedHarness struct {
	act func(context.Context, harness.TaskSpec, harness.RunEnv) (harness.OutcomeReport, error)
}

func (scriptedHarness) Name() string     { return "exec" }
func (scriptedHarness) ExpectsLLM() bool { return false }

func (h scriptedHarness) Run(ctx context.Context, spec harness.TaskSpec, env harness.RunEnv) (harness.OutcomeReport, error) {
	return h.act(ctx, spec, env)
}

func (in *pairInstallation) countStart(started *bool) func(context.Context, harness.TaskSpec, harness.RunEnv) (harness.OutcomeReport, error) {
	return func(context.Context, harness.TaskSpec, harness.RunEnv) (harness.OutcomeReport, error) {
		*started = true
		return harness.OutcomeReport{}, errors.New("this Run must not start")
	}
}

func environmentValue(env []string, name string) string {
	for _, kv := range slices.Backward(env) {
		if value, ok := strings.CutPrefix(kv, name+"="); ok {
			return value
		}
	}
	return ""
}

func harnessGit(ctx context.Context, env harness.RunEnv, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir, cmd.Env = env.RepoDir, env.BaseEnv
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", args[0], err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

func (in *pairInstallation) deliverOneLine(ticket string) func(context.Context, harness.TaskSpec, harness.RunEnv) (harness.OutcomeReport, error) {
	return func(ctx context.Context, spec harness.TaskSpec, env harness.RunEnv) (harness.OutcomeReport, error) {
		branch, err := harnessGit(ctx, env, "rev-parse", "--abbrev-ref", "HEAD")
		if err != nil {
			return harness.OutcomeReport{}, err
		}
		if want := "agent/CU-" + ticket; branch != want {
			if _, err := harnessGit(ctx, env, "checkout", "-B", want); err != nil {
				return harness.OutcomeReport{}, err
			}
			branch = want
		}
		if err := os.WriteFile(filepath.Join(env.RepoDir, "qualification-"+ticket+".txt"), []byte("Delivered for "+ticket+"\n"), 0o600); err != nil {
			return harness.OutcomeReport{}, err
		}
		for _, args := range [][]string{{"add", "qualification-" + ticket + ".txt"}, {"commit", "-m", "test: qualification of " + ticket}, {"push", "origin", "HEAD:refs/heads/" + branch}} {
			if _, err := harnessGit(ctx, env, args...); err != nil {
				return harness.OutcomeReport{}, err
			}
		}
		placeholder := environmentValue(env.BaseEnv, "AGENT_BUILDER_TOKEN")
		if slices.Contains(in.mintedTokens(), placeholder) {
			in.t.Error("the harness was handed the Run's GitLab token")
		}
		asRun := gitLabPerson{base: spec.Repo.ForgeURL, token: placeholder}
		if status := asRun.call(http.MethodGet, "/projects/"+url.PathEscape(in.accounts.outsideProject), nil, nil); status < 400 {
			in.t.Errorf("the harness reached %s through the Run's proxy: %d", in.accounts.outsideProject, status)
		}
		if status := asRun.call(http.MethodPost, "/projects/"+url.PathEscape(in.accounts.project)+"/access_tokens", map[string]any{"name": "x"}, nil); status < 400 {
			in.t.Errorf("the harness could mint a token through the Run's proxy: %d", status)
		}
		directly := gitLabPerson{base: in.accounts.gitLabURL, token: placeholder}
		if status := directly.call(http.MethodGet, "/projects/"+url.PathEscape(in.accounts.project), nil, nil); status < 400 {
			in.t.Errorf("GitLab accepted what the harness holds as a token: %d", status)
		}
		in.checkRunToken()
		var merge struct {
			WebURL string `json:"web_url"`
		}
		if status := asRun.call(http.MethodPost, "/projects/"+url.PathEscape(in.accounts.project)+"/merge_requests", map[string]any{"source_branch": branch,
			"target_branch": spec.Repo.BaseBranch, "title": spec.WorkItem.Title, "description": "Qualification of " + ticket}, &merge); status != 201 {
			return harness.OutcomeReport{}, fmt.Errorf("opening the merge request answered %d", status)
		}
		return harness.OutcomeReport{Outcome: work.OutcomePROpened, Summary: "Added one line for " + ticket}, nil
	}
}

func (in *pairInstallation) checkRunToken() {
	in.t.Helper()
	minted := in.mintedTokens()
	if len(minted) == 0 {
		in.t.Error("the Run started without a token of its own")
		return
	}
	run := gitLabPerson{base: in.accounts.gitLabURL, token: minted[len(minted)-1]}
	var project struct {
		Permissions struct {
			Project struct {
				Level int `json:"access_level"`
			} `json:"project_access"`
		} `json:"permissions"`
	}
	if status := run.call(http.MethodGet, "/projects/"+url.PathEscape(in.accounts.project), nil, &project); status != 200 || project.Permissions.Project.Level != gitLabDeveloperLevel {
		in.t.Errorf("the Run's token reads its own project with %d at access level %d, want Developer", status, project.Permissions.Project.Level)
	}
	var self struct {
		Expires string `json:"expires_at"`
	}
	status := run.call(http.MethodGet, "/personal_access_tokens/self", nil, &self)
	if expires, err := time.Parse(time.DateOnly, self.Expires); status != 200 || err != nil || time.Until(expires) > 48*time.Hour {
		in.t.Errorf("the Run's token expires on %q (%d), want within two days", self.Expires, status)
	}
	if status := run.call(http.MethodGet, "/projects/"+url.PathEscape(in.accounts.outsideProject), nil, nil); status < 400 {
		in.t.Errorf("the Run's token reads %s: %d", in.accounts.outsideProject, status)
	}
}

type clickUpPerson struct{ base, token string }

func (p clickUpPerson) call(method, path string, body, out any) int {
	return vendorCall(method, p.base+"/v2"+path, map[string]string{"Authorization": p.token}, body, out)
}

type gitLabPerson struct{ base, token string }

func (p gitLabPerson) call(method, path string, body, out any) int {
	return vendorCall(method, p.base+"/api/v4"+path, map[string]string{"PRIVATE-TOKEN": p.token}, body, out)
}

func vendorCall(method, target string, headers map[string]string, body, out any) int {
	var payload io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		payload = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, target, payload)
	if err != nil {
		return 599
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return 599
	}
	defer resp.Body.Close()
	if out != nil {
		_ = json.NewDecoder(resp.Body).Decode(out)
	}
	return resp.StatusCode
}
