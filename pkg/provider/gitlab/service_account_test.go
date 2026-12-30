package gitlab

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/gitlabavatar"
	"github.com/ploeg-hq/ploeg/pkg/provider"
)

type fakeToken struct {
	id      int64
	user    int64
	scopes  []string
	revoked bool
	expires string
}

type fakeHook struct {
	ID           int64  `json:"id"`
	URL          string `json:"url"`
	Token        string `json:"-"`
	SigningToken string `json:"-"`
	Events       map[string]any
}

// serviceAccountGitLab answers like GitLab's groups, service accounts,
// members, personal access tokens and project hooks APIs, with one Owner
// token on the top-level group acme.
type serviceAccountGitLab struct {
	t                 *testing.T
	mu                sync.Mutex
	srv               *httptest.Server
	groups            map[string]int64
	accounts          map[int64]string
	members           map[string]int
	tokens            map[string]*fakeToken
	hooks             map[string][]*fakeHook
	nextID            int64
	failTokens        bool
	refuseCreate      bool
	version           string
	ofProject         map[int64]bool
	names             map[int64]string
	pictures          map[int64][]byte
	noProjectAccounts bool
}

const ownerToken = "owner-pat-1"

func fakeKey(fill string) string {
	return SigningTokenPrefix + base64.StdEncoding.EncodeToString([]byte(strings.Repeat(fill, 32)))
}

func newServiceAccountGitLab(t *testing.T) *serviceAccountGitLab {
	f := &serviceAccountGitLab{t: t, groups: map[string]int64{"acme": 10, "acme/team": 11}, accounts: map[int64]string{},
		members: map[string]int{}, tokens: map[string]*fakeToken{ownerToken: {id: 1, user: 1, scopes: []string{"api"}}},
		hooks: map[string][]*fakeHook{}, nextID: 100, ofProject: map[int64]bool{}, names: map[int64]string{}, pictures: map[int64][]byte{}, version: "19.2.0-ee"}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *serviceAccountGitLab) inst() provider.ConnectionInstance {
	return provider.ConnectionInstance{ID: "gitlab", Kind: "gitlab", URL: f.srv.URL}
}

func (f *serviceAccountGitLab) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	answer := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if v != nil {
			_ = json.NewEncoder(w).Encode(v)
		}
	}
	bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	tok, ok := f.tokens[bearer]
	if !ok || tok.revoked {
		answer(401, map[string]string{"message": "401 Unauthorized"})
		return
	}
	path := strings.TrimPrefix(r.URL.EscapedPath(), "/api/v4")
	if r.Method == "PUT" && path == "/user/avatar" {
		file, _, err := r.FormFile("avatar")
		if err != nil {
			answer(400, map[string]string{"error": "avatar is missing"})
			return
		}
		f.pictures[tok.user], _ = io.ReadAll(file)
		answer(200, map[string]string{"avatar_url": f.avatarURL(tok.user)})
		return
	}
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	parts := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case r.Method == "GET" && path == "/version":
		answer(200, map[string]string{"version": f.version})
	case r.Method == "GET" && path == "/user":
		answer(200, map[string]any{"id": tok.user, "username": f.username(tok.user), "name": f.names[tok.user], "avatar_url": f.avatarURL(tok.user)})
	case r.Method == "GET" && path == "/personal_access_tokens/self":
		answer(200, map[string]any{"id": tok.id, "scopes": tok.scopes, "active": true, "revoked": false, "user_id": tok.user, "expires_at": tok.expires})
	case r.Method == "DELETE" && path == "/personal_access_tokens/self":
		tok.revoked = true
		answer(204, nil)
	case r.Method == "POST" && path == "/personal_access_tokens/self/rotate":
		tok.revoked = true
		f.nextID++
		value := fmt.Sprintf("sa-rotated-%d", f.nextID)
		f.tokens[value] = &fakeToken{id: f.nextID, user: tok.user, scopes: tok.scopes, expires: body["expires_at"].(string)}
		answer(200, map[string]any{"id": f.nextID, "token": value, "expires_at": body["expires_at"]})
	case r.Method == "GET" && path == "/projects":
		member := "/" + strconv.FormatInt(tok.user, 10)
		if tok.user != 1 && max(f.members["11"+member], f.members["500"+member]) >= 40 {
			answer(200, []map[string]any{{"id": 500}})
			return
		}
		answer(200, []map[string]any{})
	case len(parts) == 2 && parts[0] == "groups" && r.Method == "GET":
		name := strings.ReplaceAll(parts[1], "%2F", "/")
		id, ok := f.groups[name]
		if !ok {
			answer(404, map[string]string{"message": "404 Group Not Found"})
			return
		}
		answer(200, map[string]any{"id": id, "full_path": name})
	case len(parts) == 2 && parts[0] == "projects" && r.Method == "GET":
		name := strings.ReplaceAll(parts[1], "%2F", "/")
		id, ok := map[string]int64{"acme/team/app": 500, "acme/ci": 600, "acme/tools": 601}[name]
		if !ok {
			answer(404, map[string]string{"message": "404 Project Not Found"})
			return
		}
		answer(200, map[string]any{"id": id, "path_with_namespace": name})
	case len(parts) == 3 && parts[0] == "projects" && parts[2] == "service_accounts":
		f.serveProjectAccounts(tok.user, r.Method, body, answer)
	case len(parts) == 3 && parts[0] == "groups" && parts[2] == "service_accounts":
		if tok.user != 1 || parts[1] != "10" {
			answer(403, map[string]string{"message": "403 Forbidden"})
			return
		}
		if r.Method == "GET" {
			out := []map[string]any{}
			for id, name := range f.accounts {
				out = append(out, map[string]any{"id": id, "username": name, "name": f.names[id]})
			}
			answer(200, out)
			return
		}
		if f.refuseCreate {
			answer(400, map[string]string{"message": "Username has already been taken"})
			return
		}
		f.nextID++
		f.accounts[f.nextID], f.names[f.nextID] = body["username"].(string), body["name"].(string)
		answer(201, map[string]any{"id": f.nextID, "username": body["username"], "name": body["name"]})
	case len(parts) == 4 && parts[2] == "service_accounts" && r.Method == "PATCH":
		id, _ := strconv.ParseInt(parts[3], 10, 64)
		switch owned := f.ofProject[id] == (parts[0] == "projects"); {
		case !owned:
			answer(404, map[string]string{"message": "404 Not Found"})
		case tok.user != 1 && parts[0] == "groups":
			answer(403, map[string]string{"message": "403 Forbidden"})
		default:
			f.names[id] = body["name"].(string)
			answer(200, map[string]any{"id": id, "name": f.names[id]})
		}
	case len(parts) == 4 && parts[2] == "service_accounts" && r.Method == "DELETE":
		id, _ := strconv.ParseInt(parts[3], 10, 64)
		delete(f.accounts, id)
		for k := range f.members {
			if strings.HasSuffix(k, "/"+parts[3]) {
				delete(f.members, k)
			}
		}
		answer(204, nil)
	case len(parts) == 5 && parts[2] == "service_accounts" && parts[4] == "personal_access_tokens" && r.Method == "POST":
		if f.failTokens {
			answer(400, map[string]string{"message": "expires_at must be before 2027-11-19"})
			return
		}
		user, _ := strconv.ParseInt(parts[3], 10, 64)
		f.nextID++
		value := fmt.Sprintf("sa-pat-%d", f.nextID)
		scopes := []string{}
		for _, s := range body["scopes"].([]any) {
			scopes = append(scopes, s.(string))
		}
		f.tokens[value] = &fakeToken{id: f.nextID, user: user, scopes: scopes, expires: body["expires_at"].(string)}
		answer(201, map[string]any{"id": f.nextID, "token": value, "scopes": scopes, "expires_at": body["expires_at"], "name": body["name"]})
	case len(parts) == 6 && parts[2] == "service_accounts" && parts[4] == "personal_access_tokens" && r.Method == "DELETE":
		id, _ := strconv.ParseInt(parts[5], 10, 64)
		for _, t := range f.tokens {
			if t.id == id {
				t.revoked = true
			}
		}
		answer(204, nil)
	case len(parts) == 3 && parts[2] == "members" && r.Method == "POST":
		key := parts[1] + "/" + fmt.Sprint(body["user_id"])
		if _, ok := f.members[key]; ok {
			answer(409, map[string]string{"message": "Member already exists"})
			return
		}
		f.members[key] = int(body["access_level"].(float64))
		answer(201, map[string]any{"id": body["user_id"]})
	case len(parts) == 4 && parts[2] == "members":
		key := parts[1] + "/" + parts[3]
		switch r.Method {
		case "GET":
			level, ok := f.members[key]
			if !ok {
				answer(404, map[string]string{"message": "404 Not found"})
				return
			}
			answer(200, map[string]any{"access_level": level})
		case "PUT":
			f.members[key] = int(body["access_level"].(float64))
			answer(200, map[string]any{})
		case "DELETE":
			delete(f.members, key)
			answer(204, nil)
		}
	case len(parts) >= 3 && parts[0] == "projects" && parts[2] == "hooks":
		f.serveHooks(parts, r.Method, body, answer)
	default:
		answer(404, map[string]string{"message": "404 Not Found " + r.Method + " " + path})
	}
}

func (f *serviceAccountGitLab) serveProjectAccounts(user int64, method string, body map[string]any, answer func(int, any)) {
	switch {
	case f.noProjectAccounts:
		answer(404, map[string]string{"error": "404 Not Found"})
	case user != 1:
		answer(403, map[string]string{"message": "403 Forbidden"})
	case method == "GET":
		out := []map[string]any{}
		for id, name := range f.accounts {
			if f.ofProject[id] {
				out = append(out, map[string]any{"id": id, "username": name, "name": f.names[id]})
			}
		}
		answer(200, out)
	default:
		f.nextID++
		f.accounts[f.nextID], f.names[f.nextID], f.ofProject[f.nextID] = body["username"].(string), body["name"].(string), true
		answer(201, map[string]any{"id": f.nextID, "username": body["username"]})
	}
}

func (f *serviceAccountGitLab) serveHooks(parts []string, method string, body map[string]any, answer func(int, any)) {
	project := parts[1]
	switch {
	case len(parts) == 3 && method == "GET":
		out := f.hooks[project]
		if out == nil {
			out = []*fakeHook{}
		}
		answer(200, out)
	case len(parts) == 3 && method == "POST":
		f.nextID++
		h := &fakeHook{ID: f.nextID, URL: body["url"].(string), Events: body}
		h.Token, _ = body["token"].(string)
		h.SigningToken, _ = body["signing_token"].(string)
		f.hooks[project] = append(f.hooks[project], h)
		answer(201, h)
	case len(parts) == 4 && method == "PUT":
		for _, h := range f.hooks[project] {
			if strconv.FormatInt(h.ID, 10) == parts[3] {
				h.Events = body
				h.Token, _ = body["token"].(string)
				h.SigningToken, _ = body["signing_token"].(string)
			}
		}
		answer(200, map[string]any{})
	case len(parts) == 4 && method == "DELETE":
		kept := []*fakeHook{}
		for _, h := range f.hooks[project] {
			if strconv.FormatInt(h.ID, 10) != parts[3] {
				kept = append(kept, h)
			}
		}
		f.hooks[project] = kept
		answer(204, nil)
	}
}

func (f *serviceAccountGitLab) avatarURL(id int64) string {
	if f.pictures[id] == nil {
		return "https://www.gravatar.com/avatar/0123?s=80&d=identicon"
	}
	return f.srv.URL + "/uploads/-/system/user/avatar/" + strconv.FormatInt(id, 10) + "/ploeg.png"
}

func (f *serviceAccountGitLab) username(id int64) string {
	if id == 1 {
		return "owner"
	}
	return f.accounts[id]
}

func bootstrap(t *testing.T, f *serviceAccountGitLab) (provider.ServiceAccountGrant, error) {
	t.Helper()
	return Connector{}.BootstrapServiceAccount(context.Background(), f.inst(), provider.ServiceAccountRequest{OwnerToken: ownerToken,
		Group: "acme/team", Username: "ploeg-team", Name: "Ploeg team", ExpiresAt: time.Date(2027, 11, 18, 0, 0, 0, 0, time.UTC)})
}

func TestABootstrapMakesAServiceAccountInTheTopGroupAMaintainerOfTheGroupWithItsOwnToken(t *testing.T) {
	f := newServiceAccountGitLab(t)
	grant, err := bootstrap(t, f)
	if err != nil {
		t.Fatal(err)
	}
	if !grant.CreatedUser || !grant.AddedMember || grant.TopGroup != "acme" || grant.Group != "acme/team" || grant.Account.Login != "ploeg-team" {
		t.Fatalf("grant = %+v", grant)
	}
	if level := f.members["11/"+grant.Account.ID]; level != 40 {
		t.Fatalf("membership on acme/team = %d, want Maintainer (40)", level)
	}
	if _, ok := f.members["10/"+grant.Account.ID]; ok {
		t.Fatal("the account was made a member of the top-level group; it must reach the named group alone")
	}
	tok := f.tokens[grant.Token]
	if tok == nil || strings.Join(tok.scopes, ",") != "api,self_rotate" || tok.expires != "2027-11-18" {
		t.Fatalf("service account token = %+v", tok)
	}
	if f.tokens[ownerToken].revoked {
		t.Fatal("the bootstrap revoked the Owner's token itself; the caller revokes it last")
	}
}

func bootstrapProject(f *serviceAccountGitLab, project string) (provider.ServiceAccountGrant, error) {
	return Connector{}.BootstrapServiceAccount(context.Background(), f.inst(), provider.ServiceAccountRequest{OwnerToken: ownerToken,
		Project: project, Username: "ploeg-acme-team-app-0a1b2c3d", Name: "Ploeg app", ExpiresAt: time.Date(2027, 11, 18, 0, 0, 0, 0, time.UTC)})
}

func TestAProjectsServiceAccountBelongsToThatProjectAlone(t *testing.T) {
	f := newServiceAccountGitLab(t)
	first, err := bootstrapProject(f, "acme/team/app")
	if err != nil {
		t.Fatal(err)
	}
	if !first.CreatedUser || !first.AddedMember || first.ProjectID != "500" || first.Group != "acme/team" || first.TopGroup != "acme" || first.GroupID != "" {
		t.Fatalf("grant = %+v", first)
	}
	if len(f.members) != 1 || f.members["500/"+first.Account.ID] != 40 {
		t.Fatalf("members = %v, want Maintainer of project 500 and nothing else", f.members)
	}
	if tok := f.tokens[first.Token]; tok == nil || strings.Join(tok.scopes, ",") != "api,self_rotate" {
		t.Fatalf("token = %+v", tok)
	}
	second, err := bootstrapProject(f, "acme/team/app")
	if err != nil || second.CreatedUser || second.Account.ID != first.Account.ID {
		t.Fatalf("second = %+v, %v; it must reuse the project's account", second, err)
	}
	if err := (Connector{}).UndoServiceAccount(context.Background(), f.inst(), ownerToken, first); err != nil || len(f.accounts) != 0 || len(f.members) != 0 {
		t.Fatalf("undo = %v, left accounts %v members %v", err, f.accounts, f.members)
	}
}

func bootstrapReading(f *serviceAccountGitLab, reads ...string) (provider.ServiceAccountGrant, error) {
	return Connector{}.BootstrapServiceAccount(context.Background(), f.inst(), provider.ServiceAccountRequest{OwnerToken: ownerToken,
		Project: "acme/team/app", Reads: reads, Username: "ploeg-acme-team-app-0a1b2c3d", Name: "Ploeg app", ExpiresAt: time.Date(2027, 11, 18, 0, 0, 0, 0, time.UTC)})
}

func TestAnAccountThatReadsWhatTheProjectsCIUsesIsAMaintainerOfTheProjectAlone(t *testing.T) {
	f := newServiceAccountGitLab(t)
	grant, err := bootstrapReading(f, "acme/ci", "acme/tools")
	if err != nil {
		t.Fatal(err)
	}
	id := grant.Account.ID
	want := map[string]int{"500/" + id: 40, "600/" + id: 20, "601/" + id: 20}
	if !maps.Equal(f.members, want) || len(f.ofProject) != 0 || grant.TopGroupID != "10" || grant.ProjectID != "500" {
		t.Fatalf("members = %v, want %v; grant = %+v", f.members, want, grant)
	}
	f.members["601/"+id], f.members["600/"+id] = 10, 30
	again, err := bootstrapReading(f, "acme/ci", "acme/tools")
	if err != nil || again.Account.ID != id || f.members["601/"+id] != 20 || f.members["600/"+id] != 30 {
		t.Fatalf("again = %+v, %v, members %v; a Guest is raised and a Developer kept", again, err, f.members)
	}
}

func TestAFailedBootstrapTakesBackWhatTheAccountCouldRead(t *testing.T) {
	f := newServiceAccountGitLab(t)
	if _, err := bootstrapReading(f, "acme/ci", "acme/missing"); !errors.Is(err, provider.ErrServiceAccountRefused) || !strings.Contains(err.Error(), "acme/missing") || len(f.accounts) != 0 {
		t.Fatalf("a project nobody can see = %v, accounts %v", err, f.accounts)
	}
	f.accounts[77] = "ploeg-acme-team-app-0a1b2c3d"
	f.members["500/77"], f.members["601/77"] = 40, 10
	f.failTokens = true
	if _, err := bootstrapReading(f, "acme/ci", "acme/tools"); err == nil {
		t.Fatal("the bootstrap must fail")
	}
	if want := map[string]int{"500/77": 40, "601/77": 10}; !maps.Equal(f.members, want) {
		t.Fatalf("members = %v, want %v as before", f.members, want)
	}
}

func TestAProjectBootstrapSaysWhatGitLabLacks(t *testing.T) {
	f := newServiceAccountGitLab(t)
	if _, err := bootstrapProject(f, "acme/team/missing"); !errors.Is(err, provider.ErrServiceAccountRefused) || !strings.Contains(err.Error(), "acme/team/missing") {
		t.Fatalf("missing project = %v", err)
	}
	f.noProjectAccounts = true
	if _, err := bootstrapProject(f, "acme/team/app"); !errors.Is(err, provider.ErrServiceAccountRefused) || !strings.Contains(err.Error(), "18.11") {
		t.Fatalf("an older GitLab = %v", err)
	}
	f.noProjectAccounts, f.failTokens = false, true
	if _, err := bootstrapProject(f, "acme/team/app"); err == nil || len(f.accounts) != 0 || len(f.members) != 0 {
		t.Fatalf("a failed token = %v, left accounts %v members %v", err, f.accounts, f.members)
	}
}

func TestASecondBootstrapReusesTheAccountAndItsMembership(t *testing.T) {
	f := newServiceAccountGitLab(t)
	first, err := bootstrap(t, f)
	if err != nil {
		t.Fatal(err)
	}
	second, err := bootstrap(t, f)
	if err != nil {
		t.Fatal(err)
	}
	if second.CreatedUser || second.AddedMember || second.Account.ID != first.Account.ID || len(f.accounts) != 1 {
		t.Fatalf("second = %+v, accounts %v", second, f.accounts)
	}
	if err := (Connector{}).UndoServiceAccount(context.Background(), f.inst(), ownerToken, second); err != nil {
		t.Fatal(err)
	}
	if len(f.accounts) != 1 || f.members["11/"+first.Account.ID] != 40 || !f.tokens[second.Token].revoked || f.tokens[first.Token].revoked {
		t.Fatal("undoing a reusing bootstrap removed more than the token it created")
	}
}

func TestABootstrapThatFailsAfterCreatingTheAccountDeletesIt(t *testing.T) {
	f := newServiceAccountGitLab(t)
	f.failTokens = true
	_, err := bootstrap(t, f)
	if !errors.Is(err, provider.ErrServiceAccountRefused) || !strings.Contains(err.Error(), "expires_at") {
		t.Fatalf("err = %v", err)
	}
	if len(f.accounts) != 0 || len(f.members) != 0 {
		t.Fatalf("left accounts %v members %v", f.accounts, f.members)
	}
}

func TestABootstrapNamesTheStepGitLabRefused(t *testing.T) {
	f := newServiceAccountGitLab(t)
	f.refuseCreate = true
	if _, err := bootstrap(t, f); !errors.Is(err, provider.ErrServiceAccountRefused) || !strings.Contains(err.Error(), "already been taken") {
		t.Fatalf("err = %v", err)
	}
	f.refuseCreate = false
	_, err := Connector{}.BootstrapServiceAccount(context.Background(), f.inst(), provider.ServiceAccountRequest{OwnerToken: ownerToken, Group: "acme/missing", Username: "x"})
	if !errors.Is(err, provider.ErrServiceAccountRefused) {
		t.Fatalf("missing group = %v", err)
	}
	_, err = Connector{}.BootstrapServiceAccount(context.Background(), f.inst(), provider.ServiceAccountRequest{OwnerToken: "wrong", Group: "acme/team", Username: "x"})
	if !errors.Is(err, provider.ErrCredentialRefused) {
		t.Fatalf("wrong token = %v", err)
	}
}

func TestAServiceAccountTokenRotatesAndRevokesItselfAndItsProbeCanMint(t *testing.T) {
	f := newServiceAccountGitLab(t)
	grant, err := bootstrap(t, f)
	if err != nil {
		t.Fatal(err)
	}
	probe, err := Connector{}.ProbeConnection(context.Background(), f.inst(), provider.ConnectionCredential{Method: "gitlab_service_account", Token: grant.Token})
	if err != nil || probe.CanMint == nil || !*probe.CanMint || probe.Account.ID != grant.Account.ID || len(probe.Missing) != 0 {
		t.Fatalf("probe = %+v, %v", probe, err)
	}
	owner, err := Connector{}.ProbeConnection(context.Background(), f.inst(), provider.ConnectionCredential{Method: "token", Token: ownerToken})
	if err != nil || *owner.CanMint {
		t.Fatalf("a token without Maintainer reach can mint: %+v, %v", owner, err)
	}
	rotated, err := Connector{}.RotateOwnToken(context.Background(), f.inst(), grant.Token, time.Date(2028, 1, 2, 0, 0, 0, 0, time.UTC))
	if err != nil || !f.tokens[grant.Token].revoked || rotated.ExpiresAt.Format(time.DateOnly) != "2028-01-02" || f.tokens[rotated.Token] == nil {
		t.Fatalf("rotate = %+v, %v", rotated, err)
	}
	if err := (Connector{}).RevokeOwnToken(context.Background(), f.inst(), rotated.Token); err != nil || !f.tokens[rotated.Token].revoked {
		t.Fatalf("revoke = %v", err)
	}
	if err := (Connector{}).RevokeOwnToken(context.Background(), f.inst(), rotated.Token); err != nil {
		t.Fatalf("revoking a dead token again = %v", err)
	}
}

func TestAProjectHookIsSignedOnGitLab19AndUpdatedInPlace(t *testing.T) {
	f := newServiceAccountGitLab(t)
	grant, _ := bootstrap(t, f)
	cred := provider.ConnectionCredential{Method: "gitlab_service_account", Token: grant.Token}
	hook := provider.RepositoryHook{URL: "https://ploeg.example/webhooks/forge/gitlab?connection=gl-team", Secret: fakeKey("a")}
	for range 2 {
		if err := (Connector{}).EnsureRepositoryHook(context.Background(), f.inst(), cred, "500", hook); err != nil {
			t.Fatal(err)
		}
	}
	hooks := f.hooks["500"]
	if len(hooks) != 1 || hooks[0].SigningToken != hook.Secret || hooks[0].Token != "" {
		t.Fatalf("hooks = %+v", hooks)
	}
	for _, event := range []string{"merge_requests_events", "note_events", "pipeline_events", "push_events"} {
		if hooks[0].Events[event] != true {
			t.Errorf("%s not subscribed", event)
		}
	}
	f.version = "18.11.3"
	if err := (Connector{}).EnsureRepositoryHook(context.Background(), f.inst(), cred, "500", hook); err != nil {
		t.Fatal(err)
	}
	if f.hooks["500"][0].Token != hook.Secret {
		t.Fatal("an older GitLab must get the secret as the hook's token")
	}
	if err := (Connector{}).RemoveRepositoryHook(context.Background(), f.inst(), cred, "500", hook.URL); err != nil || len(f.hooks["500"]) != 0 {
		t.Fatalf("remove = %v, left %v", err, f.hooks["500"])
	}
	if err := (Connector{}).RemoveRepositoryHook(context.Background(), f.inst(), cred, "500", hook.URL); err != nil {
		t.Fatalf("removing again = %v", err)
	}
}

func TestAServiceAccountShowsThatItIsPloeg(t *testing.T) {
	present := func(t *testing.T, f *serviceAccountGitLab, token string) {
		t.Helper()
		if err := (Connector{}).PresentAccount(context.Background(), f.inst(), token); err != nil {
			t.Fatal(err)
		}
	}
	const formerName = "The forge account of acme/team/app"
	t.Run("an account of a project gets the name and the picture", func(t *testing.T) {
		f := newServiceAccountGitLab(t)
		grant, err := bootstrapProject(f, "acme/team/app")
		if err != nil {
			t.Fatal(err)
		}
		id := f.tokens[grant.Token].user
		f.names[id] = formerName
		present(t, f, grant.Token)
		if f.names[id] != "Ploeg" || !bytes.Equal(f.pictures[id], gitlabavatar.Picture) {
			t.Fatalf("the account is called %q and has a picture of %d bytes", f.names[id], len(f.pictures[id]))
		}
	})
	t.Run("what a person chose for the account stays", func(t *testing.T) {
		f := newServiceAccountGitLab(t)
		grant, err := bootstrapProject(f, "acme/team/app")
		if err != nil {
			t.Fatal(err)
		}
		id := f.tokens[grant.Token].user
		f.names[id], f.pictures[id] = "Ploeg for the app", []byte("their own")
		present(t, f, grant.Token)
		if f.names[id] != "Ploeg for the app" || string(f.pictures[id]) != "their own" {
			t.Fatalf("the account is called %q with picture %q", f.names[id], f.pictures[id])
		}
	})
	t.Run("an account of a group gets the picture and keeps the name it may not change", func(t *testing.T) {
		f := newServiceAccountGitLab(t)
		grant, err := bootstrap(t, f)
		if err != nil {
			t.Fatal(err)
		}
		id := f.tokens[grant.Token].user
		f.names[id] = formerName
		present(t, f, grant.Token)
		if f.names[id] != formerName || f.pictures[id] == nil {
			t.Fatalf("the account is called %q and has a picture of %d bytes", f.names[id], len(f.pictures[id]))
		}
		if _, err := bootstrap(t, f); err != nil || f.names[id] != "Ploeg team" {
			t.Fatalf("connecting again with an Owner's token = %v, name %q; the Owner may rename it", err, f.names[id])
		}
	})
}

func signedDelivery(key string, body []byte, at time.Time) *http.Request {
	raw, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(key, SigningTokenPrefix))
	stamp := strconv.FormatInt(at.Unix(), 10)
	mac := hmac.New(sha256.New, raw)
	mac.Write([]byte("msg-1." + stamp + "."))
	mac.Write(body)
	r := httptest.NewRequest("POST", "/webhooks/forge/gitlab?connection=gl-team", strings.NewReader(string(body)))
	r.Header.Set("webhook-id", "msg-1")
	r.Header.Set("webhook-timestamp", stamp)
	r.Header.Set("webhook-signature", "v1,"+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
	return r
}

func TestARuntimeDeliveryIsProvedWithItsConnectionsSecret(t *testing.T) {
	key := fakeKey("k")
	static := "static-value"
	now := time.Unix(1_800_000_000, 0)
	p := &Provider{Secret: static, Now: func() time.Time { return now },
		HookSecret: func(_ context.Context, id string) (string, bool, error) { return key, id == "gl-team", nil }}
	body := []byte(`{"object_kind":"note","project":{"path_with_namespace":"acme/team/app"},"merge_request":{"iid":3},"object_attributes":{"note":"hi","id":9},"user":{"username":"project_500_bot_ab12","name":"ploeg-run-0123456789ab"}}`)
	events, err := p.ParseWebhook(signedDelivery(key, body, now))
	if err != nil || len(events) != 1 || events[0].Actor != "ploeg-run-0123456789ab" {
		t.Fatalf("signed delivery = %+v, %v", events, err)
	}
	if _, err := p.ParseWebhook(signedDelivery(key, body, now.Add(-10*time.Minute))); err == nil {
		t.Fatal("a stale signed delivery was accepted")
	}
	if _, err := p.ParseWebhook(signedDelivery(fakeKey("x"), body, now)); err == nil {
		t.Fatal("a delivery signed with another key was accepted")
	}
	withToken := func(path, token string) *http.Request {
		r := httptest.NewRequest("POST", path, strings.NewReader(string(body)))
		r.Header.Set("X-Gitlab-Token", token)
		return r
	}
	if _, err := p.ParseWebhook(withToken("/webhooks/forge/gitlab?connection=gl-team", static)); err == nil {
		t.Fatal("a runtime delivery was accepted with the static secret")
	}
	if _, err := p.ParseWebhook(withToken("/webhooks/forge/gitlab?connection=gl-team", key)); err != nil {
		t.Fatalf("an older GitLab's token delivery = %v", err)
	}
	if _, err := p.ParseWebhook(withToken("/webhooks/forge/gitlab?connection=gl-gone", key)); err == nil {
		t.Fatal("a delivery for a connection Ploeg does not hold was accepted")
	}
	if held, err := p.ForApp(withToken("/webhooks/forge/gitlab?connection=gl-team", key)); !held || err != nil {
		t.Fatalf("ForApp = %v, %v", held, err)
	}
	events, err = p.ParseWebhook(withToken("/webhooks/forge/gitlab", static))
	if err != nil || events[0].Actor != "ploeg-run-0123456789ab" {
		t.Fatalf("a static delivery = %+v, %v", events, err)
	}
	named := strings.Replace(string(body), `"name":"ploeg-run-0123456789ab"`, `"name":"Ploeg builder · Claude Code · run 273"`, 1)
	for payload, actor := range map[string]string{
		named: "ploeg-run-273",
		strings.Replace(named, `"username":"project_500_bot_ab12"`, `"username":"alice"`, 1): "alice",
		strings.Replace(named, "Ploeg builder", "Our release bot", 1):                        "project_500_bot_ab12",
	} {
		r := httptest.NewRequest("POST", "/webhooks/forge/gitlab", strings.NewReader(payload))
		r.Header.Set("X-Gitlab-Token", static)
		if events, err := p.ParseWebhook(r); err != nil || events[0].Actor != actor {
			t.Fatalf("delivery %s = %+v, %v, want actor %q", payload, events, err, actor)
		}
	}
	human := strings.Replace(string(body), `"username":"project_500_bot_ab12"`, `"username":"alice"`, 1)
	r := httptest.NewRequest("POST", "/webhooks/forge/gitlab", strings.NewReader(human))
	r.Header.Set("X-Gitlab-Token", static)
	if events, _ := p.ParseWebhook(r); events[0].Actor != "alice" {
		t.Fatalf("a person naming themselves like a Run's token was taken for Ploeg: %q", events[0].Actor)
	}
}
