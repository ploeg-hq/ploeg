package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/connection"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/provider/gitlab"
)

const glOwnerToken = "owner-pat-7"

// fakeGroupGitLab is GitLab's group, service account, member and personal
// access token API for one Owner of the top-level group acme.
type fakeGroupGitLab struct {
	mu           sync.Mutex
	srv          *httptest.Server
	groups       map[string]int64
	accounts     map[int64]string
	members      map[string]int
	tokens       map[string]int64
	revoked      map[string]bool
	expires      map[string]string
	names        map[int64]string
	pictures     map[int64]bool
	next         int64
	failTokens   bool
	failSelfDrop bool
	failRotation bool
	rotations    int
}

func newFakeGroupGitLab(t *testing.T) *fakeGroupGitLab {
	f := &fakeGroupGitLab{groups: map[string]int64{"acme": 10, "acme/team": 11}, accounts: map[int64]string{}, members: map[string]int{}, tokens: map[string]int64{glOwnerToken: 1},
		revoked: map[string]bool{}, expires: map[string]string{}, names: map[int64]string{}, pictures: map[int64]bool{}, next: 300}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeGroupGitLab) serve(w http.ResponseWriter, r *http.Request) {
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
	user, ok := f.tokens[bearer]
	if !ok || f.revoked[bearer] {
		answer(401, map[string]string{"message": "401 Unauthorized"})
		return
	}
	if r.Method == "PUT" && r.URL.Path == "/api/v4/user/avatar" {
		_, _, err := r.FormFile("avatar")
		f.pictures[user] = err == nil
		answer(200, map[string]any{})
		return
	}
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	path := strings.TrimPrefix(r.URL.EscapedPath(), "/api/v4")
	parts := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case r.Method == "GET" && path == "/user":
		name := f.accounts[user]
		if user == 1 {
			name = "owner"
		}
		avatar := any(nil)
		if f.pictures[user] {
			avatar = f.srv.URL + "/uploads/-/system/user/avatar/1/ploeg.png"
		}
		answer(200, map[string]any{"id": user, "username": name, "name": f.names[user], "avatar_url": avatar})
	case r.Method == "GET" && path == "/personal_access_tokens/self":
		scopes := []string{"api", "self_rotate"}
		answer(200, map[string]any{"id": 9, "scopes": scopes, "active": true, "user_id": user, "expires_at": f.expires[bearer]})
	case r.Method == "DELETE" && path == "/personal_access_tokens/self":
		if f.failSelfDrop && bearer == glOwnerToken {
			answer(500, map[string]string{"message": "500 Internal Server Error"})
			return
		}
		f.revoked[bearer] = true
		answer(204, nil)
	case r.Method == "POST" && path == "/personal_access_tokens/self/rotate":
		f.rotations++
		if f.failRotation {
			answer(400, map[string]string{"message": "400 Bad request - Expiration date must be before 2027-03-25"})
			return
		}
		f.revoked[bearer] = true
		f.next++
		value := fmt.Sprintf("sa-pat-%d", f.next)
		f.tokens[value], f.expires[value] = user, body["expires_at"].(string)
		answer(200, map[string]any{"id": f.next, "token": value, "expires_at": body["expires_at"]})
	case r.Method == "GET" && path == "/projects":
		for member, level := range f.members {
			if strings.HasSuffix(member, "/"+strconv.FormatInt(user, 10)) && level >= 40 {
				answer(200, []map[string]any{{"id": 500}})
				return
			}
		}
		answer(200, []map[string]any{})
	case r.Method == "GET" && len(parts) == 2 && parts[0] == "groups":
		full := strings.ReplaceAll(parts[1], "%2F", "/")
		id, ok := f.groups[full]
		if !ok {
			answer(404, map[string]string{"message": "404 Group Not Found"})
			return
		}
		answer(200, map[string]any{"id": id, "full_path": full})
	case r.Method == "GET" && len(parts) == 2 && parts[0] == "projects":
		full := strings.ReplaceAll(parts[1], "%2F", "/")
		id, ok := map[string]int64{"acme/team/app": 500, "acme/team/site": 501, "acme/ci": 600}[full]
		if !ok {
			answer(404, map[string]string{"message": "404 Project Not Found"})
			return
		}
		answer(200, map[string]any{"id": id, "path_with_namespace": full})
	case len(parts) == 3 && (parts[1] == "10" || parts[0] == "projects") && parts[2] == "service_accounts":
		if r.Method == "GET" {
			out := []map[string]any{}
			for id, name := range f.accounts {
				out = append(out, map[string]any{"id": id, "username": name})
			}
			answer(200, out)
			return
		}
		f.next++
		f.accounts[f.next], f.names[f.next] = body["username"].(string), body["name"].(string)
		answer(201, map[string]any{"id": f.next, "username": body["username"]})
	case len(parts) == 4 && parts[2] == "service_accounts" && r.Method == "PATCH" && parts[0] == "projects":
		id, _ := strconv.ParseInt(parts[3], 10, 64)
		f.names[id] = body["name"].(string)
		answer(200, map[string]any{})
	case len(parts) == 4 && parts[2] == "service_accounts" && r.Method == "DELETE":
		id, _ := strconv.ParseInt(parts[3], 10, 64)
		delete(f.accounts, id)
		delete(f.members, "11/"+parts[3])
		answer(204, nil)
	case len(parts) == 5 && parts[4] == "personal_access_tokens" && r.Method == "POST":
		if f.failTokens {
			answer(400, map[string]string{"message": "scopes are invalid for this account"})
			return
		}
		id, _ := strconv.ParseInt(parts[3], 10, 64)
		f.next++
		value := fmt.Sprintf("sa-pat-%d", f.next)
		f.tokens[value], f.expires[value] = id, body["expires_at"].(string)
		answer(201, map[string]any{"id": f.next, "token": value, "expires_at": body["expires_at"]})
	case len(parts) == 6 && parts[4] == "personal_access_tokens" && r.Method == "DELETE":
		answer(204, nil)
	case len(parts) == 3 && parts[2] == "members" && r.Method == "POST":
		key := parts[1] + "/" + fmt.Sprint(body["user_id"])
		if _, ok := f.members[key]; ok {
			answer(409, map[string]string{"message": "Member already exists"})
			return
		}
		f.members[key] = int(body["access_level"].(float64))
		answer(201, map[string]any{})
	case len(parts) == 4 && parts[2] == "members" && r.Method == "GET":
		level, ok := f.members[parts[1]+"/"+parts[3]]
		if !ok {
			answer(404, map[string]string{"message": "404 Member Not Found"})
			return
		}
		answer(200, map[string]any{"access_level": level})
	case len(parts) == 4 && parts[2] == "members" && r.Method == "DELETE":
		delete(f.members, parts[1]+"/"+parts[3])
		answer(204, nil)
	default:
		answer(404, map[string]string{"message": "404 Not Found"})
	}
}

func (f *fakeGroupGitLab) isRevoked(token string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.revoked[token]
}

func (rig *connRig) gitlabServiceAccounts(t *testing.T) *fakeGroupGitLab {
	t.Helper()
	gl := newFakeGroupGitLab(t)
	rig.svc.Instances["gitlab-main"] = provider.ConnectionInstance{ID: "gitlab-main", Kind: "gitlab", URL: gl.srv.URL}
	rig.svc.Config.Allow = append(rig.svc.Config.Allow, connection.Allow{Port: "forge", Kind: "gitlab", Instance: "gitlab-main",
		Methods: []string{connection.MethodGitLabServiceAccount, connection.MethodToken}})
	c := gitlab.Connector{}
	rig.svc.Connectors["gitlab"] = provider.Connector{Prober: c, Repos: c, Grants: c, ServiceAccounts: c, Presenter: c, Rotator: c, Hooks: c}
	return gl
}

func (rig *connRig) startServiceAccount(t *testing.T, label string) string {
	t.Helper()
	code, out := rig.call("POST", "/api/v1/operator/connection-flows", rig.me(), map[string]any{"port": "forge", "kind": "gitlab",
		"instance": "gitlab-main", "method": "gitlab_service_account", "label": label})
	if code != 201 {
		t.Fatalf("start = %d %v", code, out)
	}
	return out["flow"].(map[string]any)["state"].(string)
}

func (rig *connRig) auditCount(t *testing.T, action string) int {
	t.Helper()
	var n int
	if err := testPool.QueryRow(context.Background(), `SELECT count(*) FROM audit_log WHERE action = $1`, action).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestAGitLabServiceAccountConnectionKeepsOnlyItsOwnTokenAndRevokesTheOwners(t *testing.T) {
	rig := newConnRig(t)
	gl := rig.gitlabServiceAccounts(t)
	state := rig.startServiceAccount(t, "Team")
	code, out := rig.call("POST", "/api/v1/operator/connection-flows/complete", rig.me(), map[string]any{"state": state, "token": glOwnerToken, "group": "acme/team"})
	if code != 201 {
		t.Fatalf("complete = %d %v", code, out)
	}
	conn := out["connection"].(map[string]any)
	sa := out["serviceAccount"].(map[string]any)
	if conn["method"] != "gitlab_service_account" || conn["canMint"] != true || conn["state"] != "active" || conn["id"] != "gitlab-ploeg-team" {
		t.Fatalf("connection = %v", conn)
	}
	if sa["username"] != "ploeg-team" || sa["group"] != "acme/team" || sa["topGroup"] != "acme" || sa["created"] != true || out["warnings"] != nil {
		t.Fatalf("serviceAccount = %v, warnings %v", sa, out["warnings"])
	}
	if !gl.isRevoked(glOwnerToken) {
		t.Fatal("the Owner's token is still alive at GitLab")
	}
	id := conn["id"].(string)
	cred, err := rig.svc.Credential(context.Background(), id)
	if err != nil || !strings.HasPrefix(cred.Token, "sa-pat-") || cred.Method != "gitlab_service_account" {
		t.Fatalf("stored credential = %v, %v", cred.Method, err)
	}
	hook, held, err := rig.svc.WebhookSecret(context.Background(), id)
	if err != nil || !held || !strings.HasPrefix(hook, gitlab.SigningTokenPrefix) {
		t.Fatalf("webhook secret held %v, %v", held, err)
	}
	validateOperatorSchema(t, rig.bodies[len(rig.bodies)-1])
	rig.assertNoSecrets(glOwnerToken, cred.Token, hook)

	rig.now = rig.now.AddDate(0, 0, 340)
	rig.svc.Reconcile(context.Background())
	rotated, err := rig.svc.Credential(context.Background(), id)
	if err != nil || rotated.Token == cred.Token || gl.rotations != 1 || !gl.isRevoked(cred.Token) {
		t.Fatalf("after the hourly pass near expiry: rotations %d, err %v", gl.rotations, err)
	}
	if again, _, _ := rig.svc.WebhookSecret(context.Background(), id); again != hook {
		t.Fatal("a rotation changed the webhook secret; every registered hook would stop verifying")
	}
	rig.svc.Reconcile(context.Background())
	if gl.rotations != 1 {
		t.Fatalf("a fresh token was rotated again: %d rotations", gl.rotations)
	}
	rig.assertNoSecrets(rotated.Token)

	code, out = rig.call("DELETE", "/api/v1/operator/forge-connections/"+id, rig.me(), nil)
	if code != 200 {
		t.Fatalf("remove = %d %v", code, out)
	}
	validateOperatorSchema(t, rig.bodies[len(rig.bodies)-1])
	left, _ := out["leftAtVendor"].([]any)
	if len(left) != 1 || left[0].(map[string]any)["kind"] != "service_account" || left[0].(map[string]any)["id"] != "ploeg-team" {
		t.Fatalf("leftAtVendor = %v; the account and its membership stay at GitLab", out["leftAtVendor"])
	}
	if !gl.isRevoked(rotated.Token) {
		t.Fatal("removing the connection left its token alive")
	}
}

func TestASecondServiceAccountFlowReusesTheAccountAndKeepsNoSecondToken(t *testing.T) {
	rig := newConnRig(t)
	gl := rig.gitlabServiceAccounts(t)
	state := rig.startServiceAccount(t, "Team")
	if code, out := rig.call("POST", "/api/v1/operator/connection-flows/complete", rig.me(), map[string]any{"state": state, "token": glOwnerToken, "group": "acme/team"}); code != 201 {
		t.Fatalf("first = %d %v", code, out)
	}
	gl.mu.Lock()
	gl.tokens["owner-pat-8"] = 1
	gl.mu.Unlock()
	state = rig.startServiceAccount(t, "Team")
	code, out := rig.call("POST", "/api/v1/operator/connection-flows/complete", rig.me(), map[string]any{"state": state, "token": "owner-pat-8", "group": "acme/team"})
	if code != 409 || errCode(out) != "already_connected" {
		t.Fatalf("second = %d %v", code, out)
	}
	if len(gl.accounts) != 1 || gl.members["11/"+strconv.FormatInt(301, 10)] != 40 {
		t.Fatalf("accounts %v members %v; the second flow must reuse the account and keep its membership", gl.accounts, gl.members)
	}
	if !gl.isRevoked("owner-pat-8") {
		t.Fatal("a refused flow left the Owner's token alive")
	}
}

func TestAServiceAccountBootstrapThatFailsUndoesItsAccountAndStoresNothing(t *testing.T) {
	rig := newConnRig(t)
	gl := rig.gitlabServiceAccounts(t)
	gl.failTokens = true
	state := rig.startServiceAccount(t, "Team")
	code, out := rig.call("POST", "/api/v1/operator/connection-flows/complete", rig.me(), map[string]any{"state": state, "token": glOwnerToken, "group": "acme/team"})
	if code != 422 || errCode(out) != "probe_failed" {
		t.Fatalf("complete = %d %v", code, out)
	}
	if len(gl.accounts) != 0 || len(gl.members) != 0 {
		t.Fatalf("left at GitLab: accounts %v members %v", gl.accounts, gl.members)
	}
	if len(rig.secrets.Values()) != 0 {
		t.Fatal("a failed bootstrap stored a value")
	}
	if !gl.isRevoked(glOwnerToken) || rig.auditCount(t, "connection.refused") != 1 {
		t.Fatal("a failed bootstrap must still revoke the Owner's token and audit the refusal")
	}
	rig.assertNoSecrets(glOwnerToken)
}

func TestAGitLabProjectGetsItsOwnAccountAndConnection(t *testing.T) {
	rig := newConnRig(t)
	gl := rig.gitlabServiceAccounts(t)
	gl.failSelfDrop = true
	usernames, connections := map[string]bool{}, map[string]bool{}
	for _, project := range []string{"acme/team/app", "acme/team/site"} {
		state := rig.startServiceAccount(t, "")
		code, out := rig.call("POST", "/api/v1/operator/connection-flows/complete", rig.me(), map[string]any{"state": state, "token": glOwnerToken, "project": project})
		if code != 201 {
			t.Fatalf("complete %s = %d %v", project, code, out)
		}
		conn, sa := out["connection"].(map[string]any), out["serviceAccount"].(map[string]any)
		if conn["canMint"] != true || sa["project"] != project || sa["group"] != "acme/team" || sa["topGroup"] != "acme" {
			t.Fatalf("connection = %v, serviceAccount = %v", conn, sa)
		}
		usernames[sa["username"].(string)], connections[conn["id"].(string)] = true, true
		validateOperatorSchema(t, rig.bodies[len(rig.bodies)-1])
	}
	if len(usernames) != 2 || len(connections) != 2 || len(gl.members) != 2 {
		t.Fatalf("accounts %v, connections %v, members %v; each project has its own", usernames, connections, gl.members)
	}
	for member := range gl.members {
		if !strings.HasPrefix(member, "500/") && !strings.HasPrefix(member, "501/") {
			t.Fatalf("members = %v; no account may reach the group", gl.members)
		}
	}
	rig.assertNoSecrets(glOwnerToken)
}

func TestTheAccountOfAConnectionShowsThatItIsPloeg(t *testing.T) {
	rig := newConnRig(t)
	gl := rig.gitlabServiceAccounts(t)
	state := rig.startServiceAccount(t, "The forge account of acme/team/app")
	if code, out := rig.call("POST", "/api/v1/operator/connection-flows/complete", rig.me(), map[string]any{"state": state, "token": glOwnerToken, "project": "acme/team/app"}); code != 201 {
		t.Fatalf("complete = %d %v", code, out)
	}
	shown := func() (int64, string, bool) {
		gl.mu.Lock()
		defer gl.mu.Unlock()
		for id := range gl.accounts {
			return id, gl.names[id], gl.pictures[id]
		}
		return 0, "", false
	}
	id, name, picture := shown()
	if name != "Ploeg" || !picture {
		t.Fatalf("a new account is called %q, with Ploeg's picture %v", name, picture)
	}
	gl.mu.Lock()
	gl.names[id], gl.pictures[id] = "The forge account of acme/team/app", false
	gl.mu.Unlock()
	rig.svc.Reconcile(context.Background())
	if _, name, picture := shown(); name != "Ploeg" || !picture {
		t.Fatalf("after the hourly pass an account an earlier release made is called %q, with Ploeg's picture %v", name, picture)
	}
}

func TestAGitLabProjectsAccountMayReadWhatItsCIUses(t *testing.T) {
	rig := newConnRig(t)
	gl := rig.gitlabServiceAccounts(t)
	complete := func(body map[string]any) (int, map[string]any) {
		body["state"], body["token"] = rig.startServiceAccount(t, ""), glOwnerToken
		return rig.call("POST", "/api/v1/operator/connection-flows/complete", rig.me(), body)
	}
	for _, refused := range []map[string]any{
		{"group": "acme/team", "reads": []string{"acme/ci"}},
		{"project": "acme/team/app", "reads": []string{"../ci"}},
		{"project": "acme/team/app", "reads": slices.Repeat([]string{"acme/ci"}, 51)},
	} {
		if code, out := complete(refused); code != 400 {
			t.Fatalf("%v = %d %v, want 400", refused, code, out)
		}
	}
	code, out := complete(map[string]any{"project": "acme/team/app", "reads": []string{"acme/ci"}})
	if code != 201 {
		t.Fatalf("complete = %d %v", code, out)
	}
	sa := out["serviceAccount"].(map[string]any)
	if reads, _ := sa["reads"].([]any); len(reads) != 1 || reads[0] != "acme/ci" || sa["project"] != "acme/team/app" {
		t.Fatalf("serviceAccount = %v", sa)
	}
	for member, level := range gl.members {
		if want := map[string]int{"500": 40, "600": 20}[strings.Split(member, "/")[0]]; level != want {
			t.Fatalf("members = %v, want Maintainer of the project and Reporter of acme/ci", gl.members)
		}
	}
	if len(gl.members) != 2 {
		t.Fatalf("members = %v, want two", gl.members)
	}
	validateOperatorSchema(t, rig.bodies[len(rig.bodies)-1])
	rig.assertNoSecrets(glOwnerToken)
}

func TestAnOwnerTokenThatCannotBeRevokedIsAWarningAndAnAuditRow(t *testing.T) {
	rig := newConnRig(t)
	gl := rig.gitlabServiceAccounts(t)
	gl.failSelfDrop = true
	state := rig.startServiceAccount(t, "Team")
	code, out := rig.call("POST", "/api/v1/operator/connection-flows/complete", rig.me(), map[string]any{"state": state, "token": glOwnerToken, "group": "acme/team"})
	if code != 201 {
		t.Fatalf("complete = %d %v", code, out)
	}
	warnings, _ := out["warnings"].([]any)
	if len(warnings) != 1 || warnings[0].(map[string]any)["code"] != "owner_token_not_revoked" {
		t.Fatalf("warnings = %v", out["warnings"])
	}
	if rig.auditCount(t, "connection.owner_token_not_revoked") != 1 {
		t.Fatal("the failed revocation was not audited")
	}
	validateOperatorSchema(t, rig.bodies[len(rig.bodies)-1])
	rig.assertNoSecrets(glOwnerToken)
}

func TestAServiceAccountFlowRefusesAMissingGroupOrAnotherMethodsBody(t *testing.T) {
	rig := newConnRig(t)
	rig.gitlabServiceAccounts(t)
	state := rig.startServiceAccount(t, "Team")
	for _, body := range []map[string]any{{"state": state, "token": glOwnerToken}, {"state": state, "code": "x", "group": "acme/team"},
		{"state": state, "token": glOwnerToken, "group": "https://gitlab.example.com/acme"},
		{"state": state, "token": glOwnerToken, "group": "acme/team", "project": "acme/team/app"},
		{"state": state, "token": glOwnerToken, "project": "app"},
		{"state": state, "code": "x", "project": "acme/team/app"}} {
		if code, out := rig.call("POST", "/api/v1/operator/connection-flows/complete", rig.me(), body); code != 400 {
			t.Fatalf("%v = %d %v", body, code, out)
		}
	}
	code, out := rig.call("POST", "/api/v1/operator/connection-flows", rig.me(), map[string]any{"port": "tracker", "kind": "clickup",
		"instance": "clickup-cloud", "method": "gitlab_service_account"})
	if code != 422 || errCode(out) != "method_not_allowed" {
		t.Fatalf("another kind = %d %v", code, out)
	}
}

const (
	northGroup = "acme/platform/websites/public/north"
	southGroup = "acme/platform/websites/public/south"
	cutAccount = "ploeg-service-account-for-acme-platform-websites-publi"
)

func (rig *connRig) connectGroup(t *testing.T, gl *fakeGroupGitLab, group string) (int, map[string]any) {
	t.Helper()
	gl.mu.Lock()
	gl.next++
	owner := fmt.Sprintf("owner-pat-%d", gl.next)
	gl.tokens[owner] = 1
	gl.mu.Unlock()
	state := rig.startServiceAccount(t, "Service account for "+group)
	return rig.call("POST", "/api/v1/operator/connection-flows/complete", rig.me(), map[string]any{"state": state, "token": owner, "group": group})
}

func TestGroupsWhoseLongNamesStartAlikeGetTheirOwnServiceAccounts(t *testing.T) {
	rig := newConnRig(t)
	gl := rig.gitlabServiceAccounts(t)
	gl.groups[northGroup], gl.groups[southGroup] = 20, 21
	usernames := map[string]bool{}
	for _, group := range []string{northGroup, southGroup} {
		code, out := rig.connectGroup(t, gl, group)
		if code != 201 {
			t.Fatalf("connect %s = %d %v", group, code, out)
		}
		username := out["serviceAccount"].(map[string]any)["username"].(string)
		if len(username) > len(cutAccount) || !strings.HasPrefix(username, "ploeg-service-account-for-acme") {
			t.Fatalf("username = %q", username)
		}
		usernames[username] = true
	}
	if len(usernames) != 2 || len(gl.accounts) != 2 {
		t.Fatalf("usernames %v, accounts %v", usernames, gl.accounts)
	}
	if code, out := rig.connectGroup(t, gl, southGroup); code != 409 || errCode(out) != "already_connected" || len(gl.accounts) != 2 {
		t.Fatalf("the same group again = %d %v, accounts %v", code, out, gl.accounts)
	}
}

func TestAnAccountAnEarlierReleaseNamedServesOnlyTheGroupItIsAMemberOf(t *testing.T) {
	rig := newConnRig(t)
	gl := rig.gitlabServiceAccounts(t)
	gl.groups[northGroup], gl.groups[southGroup] = 20, 21
	gl.accounts[200], gl.members["20/200"] = cutAccount, 40

	code, out := rig.connectGroup(t, gl, southGroup)
	if code != 201 {
		t.Fatalf("connect south = %d %v", code, out)
	}
	if sa := out["serviceAccount"].(map[string]any); sa["created"] != true || sa["username"] == cutAccount {
		t.Fatalf("south took north's account: %v", sa)
	}
	if _, ok := gl.members["21/200"]; ok {
		t.Fatal("north's account was made a member of south")
	}
	code, out = rig.connectGroup(t, gl, northGroup)
	if code != 201 {
		t.Fatalf("connect north = %d %v", code, out)
	}
	if sa := out["serviceAccount"].(map[string]any); sa["created"] != false || sa["username"] != cutAccount {
		t.Fatalf("north did not reuse its account: %v", sa)
	}
}

func TestAReconnectKeepsTheConnectionsOwnServiceAccount(t *testing.T) {
	rig := newConnRig(t)
	gl := rig.gitlabServiceAccounts(t)
	gl.groups[northGroup] = 20
	code, out := rig.connectGroup(t, gl, northGroup)
	if code != 201 {
		t.Fatalf("connect = %d %v", code, out)
	}
	id := out["connection"].(map[string]any)["id"].(string)
	username := out["serviceAccount"].(map[string]any)["username"]
	before, err := rig.svc.Credential(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	code, out = rig.call("POST", "/api/v1/operator/connection-flows", rig.me(), map[string]any{"port": "forge", "kind": "gitlab",
		"instance": "gitlab-main", "method": "gitlab_service_account", "connection": id})
	if code != 201 {
		t.Fatalf("start = %d %v", code, out)
	}
	code, out = rig.call("POST", "/api/v1/operator/connection-flows/complete", rig.me(), map[string]any{
		"state": out["flow"].(map[string]any)["state"], "token": glOwnerToken, "group": northGroup})
	if code >= 300 {
		t.Fatalf("reconnect = %d %v", code, out)
	}
	if sa := out["serviceAccount"].(map[string]any); sa["username"] != username || sa["created"] != false || len(gl.accounts) != 1 {
		t.Fatalf("reconnect acted as %v, accounts %v", sa, gl.accounts)
	}
	after, err := rig.svc.Credential(context.Background(), id)
	if err != nil || after.Token == before.Token {
		t.Fatalf("the reconnect kept the old token, err %v", err)
	}
}

func TestARecheckFollowsATokenThatGitLabRevokesAndTakesAgain(t *testing.T) {
	rig := newConnRig(t)
	gl := rig.gitlabServiceAccounts(t)
	code, out := rig.connectGroup(t, gl, "acme/team")
	if code != 201 {
		t.Fatalf("connect = %d %v", code, out)
	}
	id := out["connection"].(map[string]any)["id"].(string)
	state := func() string {
		info, _, err := rig.svc.ForgeConnection(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		return info.State
	}
	probedLongAgo := func() {
		if _, err := testPool.Exec(context.Background(), `UPDATE connections SET probe_claimed_at = now() - interval '31 seconds' WHERE id = $1`, id); err != nil {
			t.Fatal(err)
		}
	}
	if !rig.svc.Recheck(context.Background(), id) || state() != "active" {
		t.Fatalf("state = %q; a refusal that was not the token's leaves the connection active", state())
	}
	revoke := func(on bool) {
		gl.mu.Lock()
		defer gl.mu.Unlock()
		for token := range gl.tokens {
			if token != glOwnerToken {
				gl.revoked[token] = on
			}
		}
	}
	revoke(true)
	if rig.svc.Recheck(context.Background(), id) || state() != "active" {
		t.Fatal("a second check within thirty seconds asked GitLab again")
	}
	probedLongAgo()
	var changed []string
	rig.svc.OnChange = func(id string) { changed = append(changed, id) }
	if !rig.svc.Recheck(context.Background(), id) || state() != "invalid" || len(changed) != 1 {
		t.Fatalf("state = %q, changes = %v; want invalid, told once", state(), changed)
	}
	revoke(false)
	probedLongAgo()
	if !rig.svc.Recheck(context.Background(), id) || state() != "active" {
		t.Fatalf("state = %q after GitLab took the token again, want active", state())
	}
}

func (rig *connRig) connectServiceAccount(t *testing.T) string {
	t.Helper()
	code, out := rig.call("POST", "/api/v1/operator/connection-flows/complete", rig.me(),
		map[string]any{"state": rig.startServiceAccount(t, "Team"), "token": glOwnerToken, "group": "acme/team"})
	if code != 201 {
		t.Fatalf("complete = %d %v", code, out)
	}
	return out["connection"].(map[string]any)["id"].(string)
}

func TestAServiceAccountTokenIsRenewedOnceHoweverShortItLives(t *testing.T) {
	for _, days := range []int{2, 14, 60, 364} {
		t.Run(fmt.Sprintf("%d days", days), func(t *testing.T) {
			rig := newConnRig(t)
			gl := rig.gitlabServiceAccounts(t)
			rig.svc.Config.Instances = map[string]connection.Instance{"gitlab-main": {Kind: "gitlab", URL: gl.srv.URL, ServiceAccountTokenDays: days}}
			rig.now = time.Date(2027, 1, 10, 23, 50, 0, 0, time.UTC)
			id := rig.connectServiceAccount(t)
			for range 3 {
				if _, err := rig.svc.Credential(context.Background(), id); err != nil || gl.rotations != 0 {
					t.Fatalf("a new token of %d days was renewed %d times while in use, %v", days, gl.rotations, err)
				}
			}
			for range 24 * (days - 1) {
				rig.now = rig.now.Add(time.Hour)
				if _, err := rig.svc.Credential(context.Background(), id); err != nil {
					t.Fatalf("at %s: %v", rig.now, err)
				}
			}
			row, err := testStore.Connection(context.Background(), connection.DefaultTenant, id)
			if err != nil || !row.ExpiresAt.After(rig.now) || gl.rotations < 1 || gl.rotations > 2 {
				t.Fatalf("after %d days: expires %v, now %v, %d renewals, %v", days-1, row.ExpiresAt, rig.now, gl.rotations, err)
			}
		})
	}
}

func TestATokenGitLabWillNotRenewStaysInUseUntilItExpires(t *testing.T) {
	rig := newConnRig(t)
	gl := rig.gitlabServiceAccounts(t)
	id := rig.connectServiceAccount(t)
	first, err := rig.svc.Credential(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	gl.failRotation = true
	rig.now = rig.now.AddDate(0, 0, 340)
	for range 3 {
		cred, err := rig.svc.Credential(context.Background(), id)
		if err != nil || cred.Token != first.Token {
			t.Fatalf("a token with days left was not used: %v", err)
		}
	}
	if gl.rotations != 1 {
		t.Fatalf("a failed renewal was tried %d times in a row, want once", gl.rotations)
	}
	rig.now = rig.now.Add(time.Hour)
	gl.failRotation = false
	renewed, err := rig.svc.Credential(context.Background(), id)
	if err != nil || renewed.Token == first.Token || gl.rotations != 2 {
		t.Fatalf("an hour later: %d renewals, %v", gl.rotations, err)
	}
	gl.failRotation = true
	rig.now = rig.now.AddDate(0, 0, 365)
	if _, err := rig.svc.Credential(context.Background(), id); err == nil {
		t.Fatal("an expired token was used")
	}
}
