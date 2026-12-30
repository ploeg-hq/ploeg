package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	gitLabReporterLevel   = 20
	gitLabDeveloperLevel  = 30
	gitLabMaintainerLevel = 40
	gitLabOwnerLevel      = 50

	standInGroup          = "acme/platform/websites/north"
	standInTwinGroup      = "acme/platform/websites/south"
	standInProject        = standInGroup + "/app"
	standInOutsideProject = "acme/internal/secrets"
)

type gitLabAccount struct {
	id             int64
	username, name string
	service        bool
	picture        []byte
}

type gitLabAccess struct {
	id, user int64
	value    string
	name     string
	about    string
	scopes   []string
	created  time.Time
	expires  string
	project  int64
	level    int
	revoked  bool
	expired  bool
}

type gitLabGroupRecord struct {
	id   int64
	path string
}

type gitLabProjectRecord struct {
	id     int64
	path   string
	bare   string
	hooks  map[int64]map[string]any
	merges []*gitLabMerge
}

type gitLabMerge struct {
	iid                  int
	title, description   string
	source, target       string
	state, mergeCommit   string
	author               gitLabAccount
	mergedBy             *gitLabAccount
	created              time.Time
	mergedAt, closedAt   string
	notes                []map[string]any
	headAtMerge, baseSHA string
}

type standInGitLab struct {
	t        *testing.T
	mu       sync.Mutex
	srv      *httptest.Server
	git      http.Handler
	accounts map[int64]*gitLabAccount
	access   []*gitLabAccess
	groups   []gitLabGroupRecord
	projects []*gitLabProjectRecord
	members  map[string]int
	hookLog  []string
	unserved []string
	next     int64
	sending  sync.WaitGroup
}

func newStandInGitLab(t *testing.T) *standInGitLab {
	t.Helper()
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Skip("git is not available")
	}
	backend := filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("git-http-backend is not available, so CI would not run the qualification")
		}
		t.Skip("git-http-backend is not available")
	}
	root := t.TempDir()
	g := &standInGitLab{t: t, next: 500, members: map[string]int{}, accounts: map[int64]*gitLabAccount{
		1: {id: 1, username: "owner", name: "Olu Owner"}, 2: {id: 2, username: "reviewer", name: "Remi Reviewer"}},
		git: &cgi.Handler{Path: backend, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "REMOTE_USER=standin"}}}
	for i, path := range []string{"acme", "acme/platform", "acme/platform/websites", standInGroup, standInTwinGroup, "acme/internal"} {
		g.groups = append(g.groups, gitLabGroupRecord{id: int64(10 + i), path: path})
	}
	g.members["group/10/1"] = gitLabOwnerLevel
	g.members["group/13/2"] = gitLabMaintainerLevel
	for i, path := range []string{standInProject, standInOutsideProject} {
		p := &gitLabProjectRecord{id: int64(300 + i), path: path, bare: filepath.Join(root, path+".git"), hooks: map[int64]map[string]any{}}
		g.seed(p)
		g.projects = append(g.projects, p)
	}
	for i := range 4 {
		g.access = append(g.access, &gitLabAccess{id: int64(400 + i), user: 1, value: fmt.Sprintf("glpat-owner-standin-%d", i+1), scopes: []string{"api"}})
	}
	g.access = append(g.access, &gitLabAccess{id: 410, user: 2, value: "glpat-reviewer-standin", scopes: []string{"api"}})
	g.srv = httptest.NewServer(g)
	t.Cleanup(func() {
		g.sending.Wait()
		g.srv.Close()
	})
	return g
}

func (g *standInGitLab) seed(p *gitLabProjectRecord) {
	g.t.Helper()
	g.command("", "init", "--quiet", "--bare", "--initial-branch=main", p.bare)
	g.command(p.bare, "config", "http.receivepack", "true")
	seed := g.t.TempDir()
	for name, content := range map[string]string{"AGENTS.md": "# Qualification\n\nKeep every change to one line.\n", "greeting.txt": "Hello\n"} {
		if err := os.WriteFile(filepath.Join(seed, name), []byte(content), 0o600); err != nil {
			g.t.Fatal(err)
		}
	}
	g.command(seed, "init", "--quiet", "--initial-branch=main")
	g.command(seed, "add", ".")
	g.command(seed, "-c", "user.name=Seed", "-c", "user.email=seed@example.test", "commit", "--quiet", "-m", "base")
	g.command(seed, "push", "--quiet", p.bare, "HEAD:refs/heads/main")
}

func (g *standInGitLab) command(dir string, args ...string) string {
	g.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		g.t.Errorf("git %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func (g *standInGitLab) head(p *gitLabProjectRecord, branch string) string {
	out, err := exec.Command("git", "-C", p.bare, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func presentedGitLabToken(r *http.Request) string {
	if t := r.Header.Get("PRIVATE-TOKEN"); t != "" {
		return t
	}
	if t, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		return t
	}
	_, password, _ := r.BasicAuth()
	return password
}

func (g *standInGitLab) accessOf(r *http.Request) (*gitLabAccess, map[string]string) {
	value := presentedGitLabToken(r)
	for _, a := range g.access {
		switch {
		case a.value != value:
		case a.revoked:
			return nil, map[string]string{"error": "invalid_token", "error_description": "Token was revoked. You have to re-authorize from the user."}
		case a.expired:
			return nil, map[string]string{"error": "invalid_token", "error_description": "Token is expired. You can either do re-authorization or token refresh."}
		default:
			return a, nil
		}
	}
	return nil, map[string]string{"message": "401 Unauthorized"}
}

func (g *standInGitLab) groupLevel(user int64, path string) int {
	level := 0
	for _, group := range g.groups {
		if path == group.path || strings.HasPrefix(path, group.path+"/") {
			level = max(level, g.members[fmt.Sprintf("group/%d/%d", group.id, user)])
		}
	}
	return level
}

func (g *standInGitLab) projectLevel(a *gitLabAccess, p *gitLabProjectRecord) int {
	if a.project != 0 {
		if a.project == p.id {
			return a.level
		}
		return 0
	}
	return g.groupLevel(a.user, p.path)
}

func (g *standInGitLab) projectAt(raw string) *gitLabProjectRecord {
	for _, p := range g.projects {
		if raw == p.path || raw == strconv.FormatInt(p.id, 10) {
			return p
		}
	}
	return nil
}

func (g *standInGitLab) groupAt(raw string) *gitLabGroupRecord {
	for i, group := range g.groups {
		if raw == group.path || raw == strconv.FormatInt(group.id, 10) {
			return &g.groups[i]
		}
	}
	return nil
}

func (g *standInGitLab) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.URL.Path, "/api/v4/") {
		g.serveGit(w, r)
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	access, refusal := g.accessOf(r)
	if access == nil {
		answerJSON(w, 401, refusal)
		return
	}
	var body map[string]any
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body)
	}
	var parts []string
	for _, raw := range strings.Split(strings.TrimPrefix(r.URL.EscapedPath(), "/api/v4/"), "/") {
		part, _ := url.PathUnescape(raw)
		parts = append(parts, part)
	}
	if !slices.Contains(access.scopes, "api") && (r.Method != http.MethodGet || !slices.Contains(access.scopes, "read_api")) {
		answerJSON(w, 403, map[string]string{"error": "insufficient_scope", "error_description": "The request requires higher privileges than provided by the access token."})
		return
	}
	served := false
	switch parts[0] {
	case "version", "user", "personal_access_tokens":
		served = g.serveSelf(w, r, parts, access, body)
	case "groups":
		served = g.serveGroup(w, r, parts, access, body)
	case "projects":
		served = g.serveProjects(w, r, parts, access, body)
	}
	if !served {
		g.unserved = append(g.unserved, r.Method+" "+r.URL.Path)
		answerJSON(w, 404, map[string]string{"error": "404 Not Found"})
	}
}

func (g *standInGitLab) serveSelf(w http.ResponseWriter, r *http.Request, parts []string, access *gitLabAccess, body map[string]any) bool {
	account := g.accounts[access.user]
	switch r.Method + " " + strings.Join(parts, "/") {
	case "GET version":
		answerJSON(w, 200, map[string]string{"version": "19.1.0-ee"})
	case "GET user":
		answerJSON(w, 200, map[string]any{"id": account.id, "username": account.username, "name": account.name, "avatar_url": g.avatarOf(*account)})
	case "PUT user/avatar":
		file, _, err := r.FormFile("avatar")
		if err != nil {
			answerJSON(w, 400, map[string]string{"error": "avatar is missing"})
			return true
		}
		account.picture, _ = io.ReadAll(file)
		answerJSON(w, 200, map[string]string{"avatar_url": g.avatarOf(*account)})
	case "GET personal_access_tokens/self":
		answerJSON(w, 200, access.json())
	case "DELETE personal_access_tokens/self":
		access.revoked = true
		w.WriteHeader(204)
	case "POST personal_access_tokens/self/rotate":
		if !slices.Contains(access.scopes, "self_rotate") && !slices.Contains(access.scopes, "api") {
			answerJSON(w, 403, map[string]string{"message": "403 Forbidden"})
			return true
		}
		access.revoked = true
		fresh := g.issue(gitLabAccess{user: access.user, name: access.name, about: access.about, scopes: access.scopes, expires: fmt.Sprint(body["expires_at"])})
		answerJSON(w, 200, fresh.jsonWithToken())
	default:
		return false
	}
	return true
}

func (g *standInGitLab) avatarOf(a gitLabAccount) string {
	if len(a.picture) == 0 {
		return "https://gravatar.example/" + a.username
	}
	return fmt.Sprintf("%s/uploads/-/system/user/avatar/%d/ploeg.png", g.srv.URL, a.id)
}

func (g *standInGitLab) issue(a gitLabAccess) *gitLabAccess {
	g.next++
	a.id = g.next
	a.created = time.Now().UTC()
	a.value = fmt.Sprintf("glpat-issued-standin-%d", g.next)
	g.access = append(g.access, &a)
	return &a
}

func (a *gitLabAccess) json() map[string]any {
	return map[string]any{"id": a.id, "name": a.name, "description": a.about, "scopes": a.scopes, "user_id": a.user, "created_at": a.created.Format(time.RFC3339), "expires_at": a.expires, "active": !a.revoked && !a.expired,
		"revoked": a.revoked, "access_level": a.level}
}

func (a *gitLabAccess) jsonWithToken() map[string]any {
	out := a.json()
	out["token"] = a.value
	return out
}

func stringsOf(v any) []string {
	var out []string
	for _, s := range anyList(v) {
		out = append(out, fmt.Sprint(s))
	}
	return out
}

func (g *standInGitLab) serveGroup(w http.ResponseWriter, r *http.Request, parts []string, access *gitLabAccess, body map[string]any) bool {
	if len(parts) < 2 {
		return false
	}
	group := g.groupAt(parts[1])
	if group == nil || access.project != 0 || (g.groupLevel(access.user, group.path) == 0 && !g.seesBelow(access.user, group.path)) {
		answerJSON(w, 404, map[string]string{"message": "404 Group Not Found"})
		return true
	}
	if len(parts) == 2 && r.Method == http.MethodGet {
		answerJSON(w, 200, map[string]any{"id": group.id, "full_path": group.path})
		return true
	}
	if len(parts) < 3 {
		return false
	}
	if g.groupLevel(access.user, group.path) < gitLabOwnerLevel {
		answerJSON(w, 403, map[string]string{"message": "403 Forbidden"})
		return true
	}
	switch parts[2] {
	case "service_accounts":
		return g.serveServiceAccounts(w, r, parts[3:], *group, body)
	case "members":
		return g.serveMembers(w, r, parts[3:], *group, body)
	}
	return false
}

func (g *standInGitLab) seesBelow(user int64, path string) bool {
	return slices.ContainsFunc(g.groups, func(below gitLabGroupRecord) bool {
		return strings.HasPrefix(below.path, path+"/") && g.members[fmt.Sprintf("group/%d/%d", below.id, user)] > 0
	})
}

func (g *standInGitLab) serveServiceAccounts(w http.ResponseWriter, r *http.Request, rest []string, group gitLabGroupRecord, body map[string]any) bool {
	if strings.Contains(group.path, "/") {
		answerJSON(w, 400, map[string]string{"message": "the group is no top-level group"})
		return true
	}
	if len(rest) == 0 {
		if r.Method == http.MethodGet {
			out := []map[string]any{}
			for _, a := range g.accounts {
				if a.service {
					out = append(out, map[string]any{"id": a.id, "username": a.username, "name": a.name})
				}
			}
			answerJSON(w, 200, out)
			return true
		}
		username := fmt.Sprint(body["username"])
		for _, a := range g.accounts {
			if a.username == username {
				answerJSON(w, 400, map[string]any{"message": map[string]any{"username": []string{"has already been taken"}}})
				return true
			}
		}
		g.next++
		a := &gitLabAccount{id: g.next, username: username, name: fmt.Sprint(body["name"]), service: true}
		g.accounts[a.id] = a
		answerJSON(w, 201, map[string]any{"id": a.id, "username": a.username, "name": a.name})
		return true
	}
	id, _ := strconv.ParseInt(rest[0], 10, 64)
	switch {
	case len(rest) == 1 && r.Method == http.MethodDelete:
		delete(g.accounts, id)
		for key := range g.members {
			if strings.HasSuffix(key, "/"+rest[0]) {
				delete(g.members, key)
			}
		}
		w.WriteHeader(204)
	case len(rest) == 2 && rest[1] == "personal_access_tokens" && r.Method == http.MethodPost:
		fresh := g.issue(gitLabAccess{user: id, name: fmt.Sprint(body["name"]), scopes: stringsOf(body["scopes"]), expires: fmt.Sprint(body["expires_at"])})
		answerJSON(w, 201, fresh.jsonWithToken())
	case len(rest) == 3 && rest[1] == "personal_access_tokens" && r.Method == http.MethodDelete:
		for _, a := range g.access {
			if strconv.FormatInt(a.id, 10) == rest[2] {
				a.revoked = true
			}
		}
		w.WriteHeader(204)
	default:
		return false
	}
	return true
}

func (g *standInGitLab) serveMembers(w http.ResponseWriter, r *http.Request, rest []string, group gitLabGroupRecord, body map[string]any) bool {
	key := func(user string) string { return fmt.Sprintf("group/%d/%s", group.id, user) }
	level, _ := body["access_level"].(float64)
	switch {
	case len(rest) == 0 && r.Method == http.MethodPost:
		user := fmt.Sprint(body["user_id"])
		if g.members[key(user)] != 0 {
			answerJSON(w, 409, map[string]string{"message": "Member already exists"})
			return true
		}
		g.members[key(user)] = int(level)
		answerJSON(w, 201, map[string]any{"id": user, "access_level": level})
	case len(rest) == 1 && g.members[key(rest[0])] == 0:
		answerJSON(w, 404, map[string]string{"message": "404 Not found"})
	case len(rest) == 1 && r.Method == http.MethodGet:
		answerJSON(w, 200, map[string]any{"id": rest[0], "access_level": g.members[key(rest[0])]})
	case len(rest) == 1 && r.Method == http.MethodPut:
		g.members[key(rest[0])] = int(level)
		answerJSON(w, 200, map[string]any{"id": rest[0], "access_level": level})
	case len(rest) == 1 && r.Method == http.MethodDelete:
		delete(g.members, key(rest[0]))
		w.WriteHeader(204)
	default:
		return false
	}
	return true
}

func (g *standInGitLab) serveProjects(w http.ResponseWriter, r *http.Request, parts []string, access *gitLabAccess, body map[string]any) bool {
	if len(parts) == 1 {
		least, _ := strconv.Atoi(r.URL.Query().Get("min_access_level"))
		out := []map[string]any{}
		for _, p := range g.projects {
			if level := g.projectLevel(access, p); level > 0 && level >= least {
				out = append(out, p.json(level, access.project == p.id))
			}
		}
		answerJSON(w, 200, out)
		return true
	}
	p := g.projectAt(parts[1])
	level := 0
	if p != nil {
		level = g.projectLevel(access, p)
	}
	if level == 0 {
		answerJSON(w, 404, map[string]string{"message": "404 Project Not Found"})
		return true
	}
	if len(parts) == 2 {
		answerJSON(w, 200, p.json(level, access.project == p.id))
		return true
	}
	switch parts[2] {
	case "hooks", "access_tokens":
		if level < gitLabMaintainerLevel {
			answerJSON(w, 403, map[string]string{"message": "403 Forbidden"})
			return true
		}
		if parts[2] == "hooks" {
			return g.serveProjectHooks(w, r, parts[3:], p, body)
		}
		return g.serveProjectTokens(w, r, parts[3:], p, body)
	case "merge_requests":
		return g.serveMerges(w, r, parts[3:], p, access, level, body)
	case "repository":
		return g.serveRepository(w, r, parts[3:], p)
	case "pipelines":
		if len(parts) != 3 || r.Method != http.MethodGet {
			return false
		}
		answerJSON(w, 200, []any{})
		return true
	}
	return false
}

func (p *gitLabProjectRecord) json(level int, ofProject bool) map[string]any {
	through := map[string]any{"project_access": nil, "group_access": nil}
	if ofProject {
		through["project_access"] = map[string]int{"access_level": level}
	} else {
		through["group_access"] = map[string]int{"access_level": level}
	}
	return map[string]any{"id": p.id, "path_with_namespace": p.path, "default_branch": "main", "archived": false, "mirror": false, "visibility": "private",
		"permissions": through}
}

func (g *standInGitLab) serveProjectHooks(w http.ResponseWriter, r *http.Request, rest []string, p *gitLabProjectRecord, body map[string]any) bool {
	switch {
	case len(rest) == 0 && r.Method == http.MethodGet:
		out := []map[string]any{}
		for id, h := range p.hooks {
			out = append(out, map[string]any{"id": id, "url": h["url"]})
		}
		answerJSON(w, 200, out)
	case len(rest) == 0 && r.Method == http.MethodPost:
		g.next++
		p.hooks[g.next] = body
		answerJSON(w, 201, map[string]any{"id": g.next, "url": body["url"]})
	case len(rest) == 1:
		id, _ := strconv.ParseInt(rest[0], 10, 64)
		if r.Method == http.MethodDelete {
			delete(p.hooks, id)
			w.WriteHeader(204)
			return true
		}
		p.hooks[id] = body
		answerJSON(w, 200, map[string]any{"id": id, "url": body["url"]})
	default:
		return false
	}
	return true
}

func (g *standInGitLab) serveProjectTokens(w http.ResponseWriter, r *http.Request, rest []string, p *gitLabProjectRecord, body map[string]any) bool {
	switch {
	case len(rest) == 0 && r.Method == http.MethodGet:
		out := []map[string]any{}
		for _, a := range g.access {
			if a.project == p.id && (r.URL.Query().Get("state") != "active" || !a.revoked) {
				out = append(out, a.json())
			}
		}
		answerJSON(w, 200, out)
	case len(rest) == 0 && r.Method == http.MethodPost:
		g.next++
		bot := &gitLabAccount{id: g.next, username: fmt.Sprintf("project_%d_bot_%d", p.id, g.next), name: fmt.Sprint(body["name"])}
		g.accounts[bot.id] = bot
		level, _ := body["access_level"].(float64)
		fresh := g.issue(gitLabAccess{user: bot.id, name: bot.name, about: fmt.Sprint(body["description"]), scopes: stringsOf(body["scopes"]), expires: fmt.Sprint(body["expires_at"]), project: p.id, level: int(level)})
		answerJSON(w, 201, fresh.jsonWithToken())
	case len(rest) > 0:
		held := g.projectToken(p, rest[0])
		if held == nil {
			answerJSON(w, 404, map[string]string{"message": "404 Could not find project access token"})
			return true
		}
		return g.serveProjectToken(w, r, rest[1:], held, body)
	default:
		return false
	}
	return true
}

func (g *standInGitLab) projectToken(p *gitLabProjectRecord, id string) *gitLabAccess {
	for _, a := range g.access {
		if a.project == p.id && strconv.FormatInt(a.id, 10) == id {
			return a
		}
	}
	return nil
}

func (g *standInGitLab) serveProjectToken(w http.ResponseWriter, r *http.Request, rest []string, held *gitLabAccess, body map[string]any) bool {
	switch r.Method + " " + strings.Join(rest, "/") {
	case "GET ":
		answerJSON(w, 200, held.json())
	case "DELETE ":
		held.revoked = true
		w.WriteHeader(204)
	case "POST rotate":
		if held.revoked {
			for _, a := range g.access {
				a.revoked = a.revoked || a.user == held.user
			}
			answerJSON(w, 400, map[string]string{"message": "400 Bad request - Token already revoked"})
			return true
		}
		held.revoked = true
		fresh := *held
		fresh.revoked, fresh.expires = false, fmt.Sprint(body["expires_at"])
		answerJSON(w, 200, g.issue(fresh).jsonWithToken())
	default:
		return false
	}
	return true
}

func (g *standInGitLab) stateOf(account gitLabAccount) string {
	bot := false
	for _, a := range g.access {
		if a.user != account.id || a.project == 0 {
			continue
		}
		if !a.revoked {
			return "active"
		}
		bot = true
	}
	if bot {
		return "blocked"
	}
	return "active"
}

func (g *standInGitLab) serveRepository(w http.ResponseWriter, r *http.Request, rest []string, p *gitLabProjectRecord) bool {
	switch {
	case len(rest) == 2 && rest[0] == "files":
		if err := exec.Command("git", "-C", p.bare, "cat-file", "-e", r.URL.Query().Get("ref")+":"+rest[1]).Run(); err != nil {
			answerJSON(w, 404, map[string]string{"message": "404 File Not Found"})
			return true
		}
		answerJSON(w, 200, map[string]string{"file_path": rest[1]})
	case len(rest) == 3 && rest[0] == "commits" && rest[2] == "statuses":
		answerJSON(w, 200, []any{})
	case len(rest) == 3 && rest[0] == "commits" && rest[2] == "merge_requests":
		of := []map[string]any{}
		for _, m := range p.merges {
			if answer := g.mergeJSON(p, m); answer["sha"] == rest[1] {
				of = append(of, answer)
			}
		}
		answerJSON(w, 200, of)
	case len(rest) == 1 && rest[0] == "compare":
		answerJSON(w, 200, map[string]any{"commits": []any{}, "diffs": []any{}})
	case len(rest) == 2 && rest[0] == "branches" && r.Method == http.MethodGet:
		if sha := g.head(p, rest[1]); sha != "" {
			answerJSON(w, 200, map[string]any{"name": rest[1], "commit": map[string]string{"id": sha}})
			return true
		}
		answerJSON(w, 404, map[string]string{"message": "404 Branch Not Found"})
	default:
		return false
	}
	return true
}

func (g *standInGitLab) mergeJSON(p *gitLabProjectRecord, m *gitLabMerge) map[string]any {
	sha := m.headAtMerge
	if sha == "" {
		sha = g.head(p, m.source)
	}
	out := map[string]any{"id": 7000 + m.iid, "iid": m.iid, "title": m.title, "description": m.description, "state": m.state, "source_branch": m.source,
		"target_branch": m.target, "sha": sha, "web_url": g.srv.URL + "/" + p.path + "/-/merge_requests/" + strconv.Itoa(m.iid), "source_project_id": p.id,
		"target_project_id": p.id, "project_id": p.id, "draft": false, "created_at": m.created.UTC().Format(time.RFC3339), "changes_count": "1",
		"merge_status": "can_be_merged", "detailed_merge_status": "mergeable", "merge_commit_sha": nil, "merged_at": nil, "closed_at": nil,
		"author": map[string]any{"username": m.author.username, "name": m.author.name, "avatar_url": g.avatarOf(m.author), "state": g.stateOf(m.author)}, "diff_refs": map[string]string{"base_sha": m.baseSHA, "head_sha": sha, "start_sha": m.baseSHA}}
	if m.state == "merged" {
		out["merge_commit_sha"], out["merged_at"] = m.mergeCommit, m.mergedAt
		out["merge_user"] = map[string]any{"username": m.mergedBy.username}
	}
	if m.state == "closed" {
		out["closed_at"] = m.closedAt
	}
	return out
}

func (g *standInGitLab) serveMerges(w http.ResponseWriter, r *http.Request, rest []string, p *gitLabProjectRecord, access *gitLabAccess, level int, body map[string]any) bool {
	by := *g.accounts[access.user]
	if len(rest) == 0 && r.Method == http.MethodGet {
		out := []map[string]any{}
		for _, m := range p.merges {
			q := r.URL.Query()
			if (q.Get("state") == "" || q.Get("state") == "all" || q.Get("state") == m.state) && (q.Get("source_branch") == "" || q.Get("source_branch") == m.source) {
				out = append(out, g.mergeJSON(p, m))
			}
		}
		answerJSON(w, 200, out)
		return true
	}
	if r.Method != http.MethodGet && level < gitLabDeveloperLevel {
		answerJSON(w, 403, map[string]string{"message": "403 Forbidden"})
		return true
	}
	if len(rest) == 0 && r.Method == http.MethodPost {
		source, target := fmt.Sprint(body["source_branch"]), fmt.Sprint(body["target_branch"])
		if g.head(p, source) == "" {
			answerJSON(w, 400, map[string]any{"message": []string{"Source branch \"" + source + "\" does not exist"}})
			return true
		}
		for _, other := range p.merges {
			if other.state == "opened" && other.source == source && other.target == target {
				answerJSON(w, 409, map[string]any{"message": []string{fmt.Sprintf("Another open merge request already exists for this source branch: !%d", other.iid)}})
				return true
			}
		}
		m := &gitLabMerge{iid: len(p.merges) + 1, title: fmt.Sprint(body["title"]), description: fmt.Sprint(body["description"]), source: source, target: target,
			state: "opened", author: by, created: time.Now(), baseSHA: g.head(p, target)}
		p.merges = append(p.merges, m)
		g.announce(p, m, by, "open")
		answerJSON(w, 201, g.mergeJSON(p, m))
		return true
	}
	iid, _ := strconv.Atoi(rest[0])
	if iid < 1 || iid > len(p.merges) {
		answerJSON(w, 404, map[string]string{"message": "404 Not found"})
		return true
	}
	m := p.merges[iid-1]
	switch r.Method + " " + strings.Join(rest[1:], "/") {
	case "GET ":
		answerJSON(w, 200, g.mergeJSON(p, m))
	case "PUT ":
		if t, ok := body["title"].(string); ok && t != "" {
			m.title = t
		}
		if d, ok := body["description"].(string); ok {
			m.description = d
		}
		if body["state_event"] == "close" {
			m.state, m.closedAt, m.headAtMerge = "closed", time.Now().UTC().Format(time.RFC3339), g.head(p, m.source)
			g.announce(p, m, by, "close")
		}
		answerJSON(w, 200, g.mergeJSON(p, m))
	case "PUT merge":
		m.headAtMerge = g.head(p, m.source)
		g.command(p.bare, "update-ref", "refs/heads/"+m.target, m.headAtMerge)
		m.state, m.mergeCommit, m.mergedAt, m.mergedBy = "merged", m.headAtMerge, time.Now().UTC().Format(time.RFC3339), &by
		g.announce(p, m, by, "merge")
		answerJSON(w, 200, g.mergeJSON(p, m))
	case "GET notes":
		answerJSON(w, 200, m.notes)
	case "POST notes":
		g.next++
		note := map[string]any{"id": g.next, "body": body["body"], "system": false, "author": map[string]any{"username": by.username, "name": by.name},
			"created_at": time.Now().UTC().Format(time.RFC3339), "updated_at": time.Now().UTC().Format(time.RFC3339)}
		m.notes = append(m.notes, note)
		answerJSON(w, 201, note)
	case "GET versions", "GET commits", "GET pipelines", "GET diffs", "GET resource_state_events", "GET reviewers":
		answerJSON(w, 200, []any{})
	case "GET approvals":
		answerJSON(w, 200, map[string]any{"approved_by": []any{}})
	default:
		if len(rest) == 3 && rest[1] == "notes" && r.Method == http.MethodPut {
			for _, note := range m.notes {
				if fmt.Sprint(note["id"]) == rest[2] {
					note["body"] = body["body"]
					answerJSON(w, 200, note)
					return true
				}
			}
		}
		return false
	}
	return true
}

func (g *standInGitLab) announce(p *gitLabProjectRecord, m *gitLabMerge, by gitLabAccount, action string) {
	attributes := map[string]any{"id": 7000 + m.iid, "iid": m.iid, "action": action, "state": m.state, "source_branch": m.source, "target_branch": m.target,
		"merge_status": "can_be_merged", "merge_commit_sha": m.mergeCommit, "merged_at": m.mergedAt, "closed_at": m.closedAt,
		"updated_at": time.Now().UTC().Format("2006-01-02 15:04:05 UTC"), "last_commit": map[string]string{"id": g.head(p, m.source)}}
	payload, _ := json.Marshal(map[string]any{"object_kind": "merge_request", "event_type": "merge_request", "object_attributes": attributes,
		"project": map[string]any{"id": p.id, "path_with_namespace": p.path}, "user": map[string]any{"username": by.username, "name": by.name}})
	for id, h := range p.hooks {
		if h["merge_requests_events"] != true {
			continue
		}
		g.next++
		g.sending.Add(1)
		go g.deliver(fmt.Sprintf("%d-%d", id, g.next), h, action, payload)
	}
}

func (g *standInGitLab) deliver(id string, hook map[string]any, action string, payload []byte) {
	defer g.sending.Done()
	req, err := http.NewRequest(http.MethodPost, fmt.Sprint(hook["url"]), bytes.NewReader(payload))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Gitlab-Event", "Merge Request Hook")
	req.Header.Set("Idempotency-Key", id)
	if token, ok := hook["token"].(string); ok && token != "" {
		req.Header.Set("X-Gitlab-Token", token)
	}
	if signing, ok := hook["signing_token"].(string); ok && signing != "" {
		stamp := strconv.FormatInt(time.Now().Unix(), 10)
		key, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(signing, "whsec_"))
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte(id + "." + stamp + "." + string(payload)))
		req.Header.Set("webhook-id", id)
		req.Header.Set("webhook-timestamp", stamp)
		req.Header.Set("webhook-signature", "v1,"+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
	}
	status := 0
	if resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req); err == nil {
		_ = resp.Body.Close()
		status = resp.StatusCode
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.hookLog = append(g.hookLog, fmt.Sprintf("%s %d", action, status))
}

func (g *standInGitLab) serveGit(w http.ResponseWriter, r *http.Request) {
	path, _, found := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), ".git/")
	writes := strings.HasSuffix(r.URL.Path, "/git-receive-pack") || r.URL.Query().Get("service") == "git-receive-pack"
	g.mu.Lock()
	access, _ := g.accessOf(r)
	p := g.projectAt(path)
	allowed := false
	if found && access != nil && p != nil {
		level := g.projectLevel(access, p)
		read := slices.Contains(access.scopes, "read_repository") || slices.Contains(access.scopes, "write_repository") || slices.Contains(access.scopes, "api")
		write := slices.Contains(access.scopes, "write_repository") || slices.Contains(access.scopes, "api")
		allowed = (!writes && read && level >= gitLabReporterLevel) || (writes && write && level >= gitLabDeveloperLevel)
	}
	g.mu.Unlock()
	switch {
	case access == nil:
		w.Header().Set("WWW-Authenticate", `Basic realm="GitLab"`)
		http.Error(w, "HTTP Basic: Access denied.", http.StatusUnauthorized)
	case !allowed:
		http.Error(w, "The project you were looking for could not be found or you don't have permission to view it.", http.StatusNotFound)
	default:
		g.git.ServeHTTP(w, r)
	}
}
