package forgebroker

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/gitlabavatar"
)

type gitLabMinted struct {
	ID          int64    `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Scopes      []string `json:"scopes"`
	AccessLevel int      `json:"access_level"`
	CreatedAt   string   `json:"created_at"`
	ExpiresAt   string   `json:"expires_at"`
	Revoked     bool     `json:"revoked"`
	project     string
	family      int64
}

// projectTokensAPI answers like GitLab's /projects/:id/access_tokens for one
// service account token. Like GitLab it blocks a token's bot, and with it the
// bot's running pipelines, once the bot holds no active token, and it revokes
// the whole family when a revoked token is rotated.
type projectTokensAPI struct {
	mu           sync.Mutex
	srv          *httptest.Server
	tokens       []*gitLabMinted
	next         int64
	onList       func()
	refuse       int
	refuseRotate int
	account      string
	now          time.Time
	pictures     map[string][]byte
	refuseAvatar bool
	describes    bool
}

func (api *projectTokensAPI) find(project, id string) *gitLabMinted {
	for _, m := range api.tokens {
		if m.project == project && fmt.Sprint(m.ID) == id {
			return m
		}
	}
	return nil
}

func (api *projectTokensAPI) botIsBlocked(family int64) bool {
	for _, m := range api.tokens {
		if m.family == family && !m.Revoked {
			return false
		}
	}
	return true
}

func (api *projectTokensAPI) rotate(w http.ResponseWriter, r *http.Request, old *gitLabMinted) {
	switch {
	case api.refuseRotate != 0:
		w.WriteHeader(api.refuseRotate)
		return
	case old == nil:
		w.WriteHeader(http.StatusUnauthorized)
		return
	case old.Revoked:
		for _, m := range api.tokens {
			m.Revoked = m.Revoked || m.family == old.family
		}
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	fresh := *old
	_ = json.NewDecoder(r.Body).Decode(&fresh)
	api.next++
	fresh.ID, fresh.CreatedAt = api.next, api.now.UTC().Format(time.RFC3339)
	old.Revoked = true
	api.tokens = append(api.tokens, &fresh)
	_ = json.NewEncoder(w).Encode(map[string]any{"id": fresh.ID, "name": fresh.Name, "token": fmt.Sprintf("run-pat-%d", fresh.ID), "expires_at": fresh.ExpiresAt})
}

// avatar takes a picture from an account that may write, as GitLab does.
func (api *projectTokensAPI) avatar(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	may := slices.ContainsFunc(api.tokens, func(m *gitLabMinted) bool {
		return !m.Revoked && token == fmt.Sprintf("run-pat-%d", m.ID) && slices.Contains(m.Scopes, "api")
	})
	file, _, err := r.FormFile("avatar")
	if api.refuseAvatar || !may || err != nil {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	api.pictures[token], _ = io.ReadAll(file)
	_, _ = w.Write([]byte(`{"avatar_url":"https://gitlab.example.com/uploads/-/system/user/avatar/9/ploeg.png"}`))
}

func newProjectTokensAPI(t *testing.T) *projectTokensAPI {
	api := &projectTokensAPI{next: 900, account: "sa-pat-1", pictures: map[string][]byte{}, describes: true}
	api.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		api.mu.Lock()
		defer api.mu.Unlock()
		if r.Method == http.MethodPut && r.URL.Path == "/api/v4/user/avatar" {
			api.avatar(w, r)
			return
		}
		if r.Header.Get("PRIVATE-TOKEN") != api.account {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		path := strings.TrimPrefix(r.URL.EscapedPath(), "/api/v4")
		parts := strings.Split(strings.Trim(path, "/"), "/")
		if len(parts) < 3 || parts[0] != "projects" || parts[2] != "access_tokens" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch {
		case r.Method == http.MethodPost && len(parts) == 5 && parts[4] == "rotate":
			api.rotate(w, r, api.find(parts[1], parts[3]))
		case r.Method == http.MethodPost:
			if api.refuse != 0 {
				w.WriteHeader(api.refuse)
				_, _ = w.Write([]byte(`{"message":"403 Forbidden"}`))
				return
			}
			var m gitLabMinted
			_ = json.NewDecoder(r.Body).Decode(&m)
			if !api.describes {
				m.Description = ""
			}
			api.next++
			m.ID, m.project, m.family = api.next, parts[1], api.next
			m.CreatedAt = api.now.UTC().Format(time.RFC3339)
			api.tokens = append(api.tokens, &m)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": m.ID, "name": m.Name, "description": m.Description, "token": fmt.Sprintf("run-pat-%d", m.ID), "expires_at": m.ExpiresAt})
		case r.Method == http.MethodGet && len(parts) == 4:
			m := api.find(parts[1], parts[3])
			if m == nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(m)
		case r.Method == http.MethodGet:
			if api.onList != nil {
				api.onList()
			}
			out := []*gitLabMinted{}
			for _, m := range api.tokens {
				if m.project == parts[1] && !m.Revoked {
					out = append(out, m)
				}
			}
			_ = json.NewEncoder(w).Encode(out)
		case r.Method == http.MethodDelete && len(parts) == 4:
			if m := api.find(parts[1], parts[3]); m != nil && !m.Revoked {
				m.Revoked = true
				w.WriteHeader(http.StatusNoContent)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(api.srv.Close)
	return api
}

func (api *projectTokensAPI) broker(now time.Time) *GitLab {
	api.now = now
	return &GitLab{APIURL: api.srv.URL + "/api/v4", Token: api.account, Now: func() time.Time { return api.now }}
}

func TestAGitLabMintIsAProjectTokenOfTheRunsProjectByIdWithTheRunsRole(t *testing.T) {
	api := newProjectTokensAPI(t)
	now := time.Date(2026, 11, 19, 23, 59, 0, 0, time.UTC)
	g := api.broker(now)
	cred, err := g.Mint(context.Background(), MintRequest{RunToken: "aaaabbbbcccc1234", Owner: "acme/team", Repo: "app", RepositoryID: "500"})
	if err != nil {
		t.Fatal(err)
	}
	writer := api.tokens[0]
	if writer.project != "500" || writer.Name != "ploeg-run-aaaabbbbcccc" || writer.AccessLevel != 30 ||
		strings.Join(writer.Scopes, ",") != "api,write_repository" || writer.ExpiresAt != "2026-11-21" {
		t.Fatalf("writer token = %+v", writer)
	}
	if cred.ID != "gitlab:500/"+fmt.Sprint(writer.ID) || cred.Token == "" || !cred.ExpiresAt.Equal(time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("credential = %+v", cred)
	}
	if d := cred.ExpiresAt.Sub(now); d < 24*time.Hour || d > 48*time.Hour {
		t.Fatalf("a token minted a minute before midnight lives %v; it must live between one and two days", d)
	}
	if _, err := g.Mint(context.Background(), MintRequest{RunToken: "runreader", Owner: "acme/team", Repo: "app", RepositoryID: "500", Read: true}); err != nil {
		t.Fatal(err)
	}
	reader := api.tokens[1]
	if reader.AccessLevel != 20 || strings.Join(reader.Scopes, ",") != "read_api,read_repository" {
		t.Fatalf("reader token = %+v; a reading Run is a Reporter that only reads", reader)
	}
	if _, err := g.Mint(context.Background(), MintRequest{RunToken: "runstatic", Owner: "acme/team", Repo: "static"}); err != nil {
		t.Fatal(err)
	}
	if api.tokens[2].project != "acme%2Fteam%2Fstatic" {
		t.Fatalf("a static target without an id was minted on %q", api.tokens[2].project)
	}
	if _, err := g.Mint(context.Background(), MintRequest{RunToken: "runbad", RepositoryID: "acme"}); err == nil {
		t.Fatal("a non-numeric repository id was minted on")
	}
}

func TestAGitLabAccountOfAWritingRunCarriesItsNameAndPloegsPicture(t *testing.T) {
	api := newProjectTokensAPI(t)
	g := api.broker(time.Now())
	run := MintRequest{RunToken: "aaaabbbbcccc1234", Name: "Ploeg builder · Claude Code · run 273", RepositoryID: "500"}
	cred, err := g.Mint(context.Background(), run)
	if err != nil {
		t.Fatal(err)
	}
	if m := api.tokens[0]; m.Name != run.Name || cred.Name != run.Name {
		t.Fatalf("the account is called %q and the credential %q, want %q", m.Name, cred.Name, run.Name)
	}
	if !bytes.Equal(api.pictures[cred.Token], gitlabavatar.Picture) || len(gitlabavatar.Picture) == 0 {
		t.Fatalf("the account has a picture of %d bytes, want Ploeg's", len(api.pictures[cred.Token]))
	}
	run.Read = true
	if _, err := g.Mint(context.Background(), run); err != nil || len(api.pictures) != 1 {
		t.Fatalf("mint = %v with %d pictures; a reading Run's token cannot change its account", err, len(api.pictures))
	}
	api.refuseAvatar, run.Read = true, false
	if cred, err := g.Mint(context.Background(), run); err != nil || cred.Token == "" {
		t.Fatalf("mint = %+v, %v; a Run needs no picture to work", cred, err)
	}
}

func TestAGitLabThatKeepsNoDescriptionNamesTheAccountByItsRunToken(t *testing.T) {
	api := newProjectTokensAPI(t)
	api.describes = false
	g := api.broker(time.Now())
	cred, err := g.Mint(context.Background(), MintRequest{RunToken: strings.Repeat("a", 12), Name: "Ploeg builder · run 273", RepositoryID: "500"})
	if err != nil {
		t.Fatal(err)
	}
	if len(api.tokens) != 2 || !api.tokens[0].Revoked || api.tokens[1].Name != "ploeg-run-"+strings.Repeat("a", 12) || cred.Name != api.tokens[1].Name {
		t.Fatalf("tokens = %+v; the sweep must find the token by its name, and no second one may live", api.tokens)
	}
	if n, err := g.SweepOrphans(context.Background(), allEndedBut()); err != nil || n != 1 || !api.tokens[1].Revoked {
		t.Fatalf("sweep = %d, %v", n, err)
	}
}

func TestAGitLabMintRefusalSaysWhatTheProjectNeeds(t *testing.T) {
	api := newProjectTokensAPI(t)
	api.refuse = http.StatusForbidden
	_, err := api.broker(time.Now()).Mint(context.Background(), MintRequest{RunToken: "r", RepositoryID: "500"})
	if err == nil || !strings.Contains(err.Error(), "Maintainer") || !strings.Contains(err.Error(), "Premium") {
		t.Fatalf("err = %v", err)
	}
}

func TestAGitLabRevokeIsIdempotent(t *testing.T) {
	api := newProjectTokensAPI(t)
	g := api.broker(time.Now())
	cred, err := g.Mint(context.Background(), MintRequest{RunToken: "abc", RepositoryID: "500"})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := g.Revoke(context.Background(), cred); err != nil {
			t.Fatalf("revoke = %v", err)
		}
	}
	if !api.tokens[0].Revoked {
		t.Fatal("the token was not revoked")
	}
	if err := g.Revoke(context.Background(), Credential{}); err != nil {
		t.Fatal(err)
	}
}

func TestSettlingAGitLabWriterEndsItsPushRightAndKeepsItsPipelinesRunning(t *testing.T) {
	api := newProjectTokensAPI(t)
	g := api.broker(time.Date(2026, 12, 24, 23, 59, 0, 0, time.UTC))
	ctx := context.Background()
	writer, err := g.Mint(ctx, MintRequest{RunToken: strings.Repeat("a", 12), RepositoryID: "500"})
	if err != nil {
		t.Fatal(err)
	}
	reader, err := g.Mint(ctx, MintRequest{RunToken: strings.Repeat("b", 12), RepositoryID: "500", Read: true})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		for _, cred := range []Credential{writer, reader} {
			if err := g.Revoke(ctx, cred); err != nil {
				t.Fatal(err)
			}
		}
	}
	if !api.tokens[0].Revoked || !api.tokens[1].Revoked {
		t.Fatalf("a settled Run still holds a live token: %+v %+v", api.tokens[0], api.tokens[1])
	}
	if api.botIsBlocked(api.tokens[0].family) {
		t.Fatal("GitLab blocked the writer's bot, so it fails the pipeline the writer's push started")
	}
	if !api.botIsBlocked(api.tokens[1].family) {
		t.Fatal("a reader starts no pipeline, yet its bot was kept")
	}
	if len(api.tokens) != 3 {
		t.Fatalf("%d tokens, want the two minted and one retired", len(api.tokens))
	}
	api.now = api.now.Add(23 * time.Hour)
	if n, err := g.SweepOrphans(ctx, allEndedBut()); err != nil || n != 0 || api.botIsBlocked(api.tokens[0].family) {
		t.Fatalf("sweep = %d, %v; a retired token stays for a day, so its pipelines can finish", n, err)
	}
	api.now = api.now.Add(2 * time.Hour)
	if n, err := g.SweepOrphans(ctx, allEndedBut()); err != nil || n != 1 || !api.botIsBlocked(api.tokens[0].family) || len(api.tokens) != 3 {
		t.Fatalf("sweep = %d, %v with %d tokens; a day later the retired token goes", n, err, len(api.tokens))
	}
}

func TestARunTokenWithoutExpiryMailStaysClearOfGitLabsNoticesAndIsStillRetired(t *testing.T) {
	api := newProjectTokensAPI(t)
	g := api.broker(time.Date(2026, 12, 24, 23, 59, 0, 0, time.UTC))
	g.WithoutExpiryMail = true
	ctx := context.Background()
	cred, err := g.Mint(ctx, MintRequest{RunToken: strings.Repeat("a", 12), RepositoryID: "500"})
	if err != nil {
		t.Fatal(err)
	}
	const daysGitLabMailsAhead, longestRunDays = 60, 2
	if notice := api.now.AddDate(0, 0, longestRunDays+daysGitLabMailsAhead); !cred.ExpiresAt.After(notice) {
		t.Fatalf("expires %v; GitLab mails about it before %v", cred.ExpiresAt, notice)
	}
	if n, err := g.SweepOrphans(ctx, allEndedBut(strings.Repeat("a", 12))); err != nil || n != 0 || api.tokens[0].Revoked {
		t.Fatalf("sweep = %d, %v; the Run still works", n, err)
	}
	if err := g.Revoke(ctx, cred); err != nil || !api.tokens[0].Revoked || len(api.tokens) != 2 || api.botIsBlocked(api.tokens[0].family) {
		t.Fatalf("revoke = %v with %d tokens; the writer's token must be retired, not taken for a retired one", err, len(api.tokens))
	}
}

func TestAGitLabThatCannotRotateStillEndsTheWritersPushRight(t *testing.T) {
	api := newProjectTokensAPI(t)
	api.refuseRotate = http.StatusNotFound
	g := api.broker(time.Now())
	cred, err := g.Mint(context.Background(), MintRequest{RunToken: "abc", RepositoryID: "500"})
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Revoke(context.Background(), cred); err != nil || !api.tokens[0].Revoked {
		t.Fatalf("revoke = %v, token %+v", err, api.tokens[0])
	}
}

func TestAGitLabSweepRevokesOnlyOrphansAndListsBeforeItReadsRuns(t *testing.T) {
	api := newProjectTokensAPI(t)
	g := api.broker(time.Now())
	g.Projects = func(context.Context) ([]string, error) { return []string{"500", "acme/other"}, nil }
	ctx := context.Background()
	orphan, alive := strings.Repeat("a", 12)+"1", strings.Repeat("b", 12)+"2"
	for run, name := range map[string]string{orphan: "Ploeg builder · run 1", alive: "Ploeg builder · run 2"} {
		if _, err := g.Mint(ctx, MintRequest{RunToken: run, Name: name, RepositoryID: "500"}); err != nil {
			t.Fatal(err)
		}
	}
	api.tokens = append(api.tokens, &gitLabMinted{ID: 1, Name: "a person's deploy token", project: "500"},
		&gitLabMinted{ID: 2, Name: "ploeg-run-" + strings.Repeat("c", 12), project: "acme%2Fother"})
	listed := false
	api.onList = func() { listed = true }
	ended := func(ctx context.Context, runs []string) ([]string, error) {
		if !listed {
			t.Fatal("the sweep read the Runs before it listed the tokens")
		}
		return allEndedBut(alive)(ctx, runs)
	}
	n, err := g.SweepOrphans(ctx, ended)
	if err != nil || n != 2 {
		t.Fatalf("sweep = %d, %v", n, err)
	}
	for _, m := range api.tokens[:4] {
		want := m.Name == "Ploeg builder · run 1" || m.Name == "ploeg-run-"+strings.Repeat("c", 12)
		if m.Revoked != want {
			t.Errorf("%s on %s revoked = %v, want %v", m.Name, m.project, m.Revoked, want)
		}
	}
}

func TestARouterSendsAGitLabForgesMintAndRevocationToTheGitLabBroker(t *testing.T) {
	api := newProjectTokensAPI(t)
	g := api.broker(time.Now())
	base := &countingBroker{name: "forgejo"}
	r := &Router{Forgejo: base, ForgejoForges: []string{"forgejo"}, GitLab: g, GitLabForges: []string{"gitlab"}, DefaultForge: "forgejo"}
	cred, err := r.Mint(context.Background(), MintRequest{RunToken: "r1", Forge: "gitlab", Owner: "acme", Repo: "app"})
	if err != nil || !strings.HasPrefix(cred.ID, GitLabIDPrefix) || base.mints != 0 {
		t.Fatalf("mint = %+v, %v, forgejo mints %d", cred, err, base.mints)
	}
	if err := r.Revoke(context.Background(), cred); err != nil || !api.tokens[0].Revoked || len(base.revoked) != 0 {
		t.Fatalf("revoke = %v, forgejo revoked %v", err, base.revoked)
	}
}
