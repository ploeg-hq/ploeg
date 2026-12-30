package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/changeproof"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
)

type artifactForge struct {
	provider.ForgeProvider
	files map[string]string
}

func (f artifactForge) FindProofJob(context.Context, string, string) (provider.ProofJob, error) {
	return provider.ProofJob{}, provider.ErrNoProofJob
}

func (f artifactForge) StartProofJob(context.Context, string, int64) (provider.ProofJob, error) {
	return provider.ProofJob{}, provider.ErrNoProofJob
}

func (f artifactForge) ProofFile(_ context.Context, repo string, job int64, path string) (io.ReadCloser, error) {
	content, ok := f.files[fmt.Sprintf("%s %d %s", repo, job, path)]
	if !ok {
		return nil, errors.New("HTTP 404")
	}
	return io.NopCloser(strings.NewReader(content)), nil
}

func provenItem(t *testing.T, s *Server) (id int64, commit string) {
	t.Helper()
	id, _ = richFactsItem(t)
	commit = strings.Repeat("a", 40)
	four := 4.0
	proof := store.ChangeProof{ShiftID: scalar[int64](t, `SELECT id FROM shifts WHERE work_item_id = $1`, id), WorkItemID: id,
		Forge: "acme", Repo: "webgrip/ploeg", PullRequest: 42, HeadSHA: commit, State: store.ChangeProofMade, JobID: 9, JobURL: "https://forge.example/jobs/9",
		Proof: changeproof.Proof{Film: "demo.webm", After: "after.png", NotChanged: "the export", Criteria: []changeproof.Criterion{
			{DoneWhen: "An order can be saved", Proof: "`saves an order`", Where: `/orders, "Order saved"`, Result: changeproof.Shown, Seconds: &four, Picture: "scenes/02.png"},
			{DoneWhen: "The export stays", Proof: "`keeps the export`", Result: changeproof.NotTried, Test: changeproof.TestPassed, Note: "no page shows it"}}}}
	if err := testStore.SaveChangeProof(context.Background(), proof); err != nil {
		t.Fatal(err)
	}
	s.Forges = map[string]provider.ForgeProvider{"acme": artifactForge{files: map[string]string{
		"webgrip/ploeg 9 change-proof/demo.webm":     "film",
		"webgrip/ploeg 9 change-proof/scenes/02.png": "picture",
		"webgrip/ploeg 9 change-proof/report.json":   "report",
	}}}
	return id, commit
}

func TestFactsCarryWhatShowsTheChange(t *testing.T) {
	s, token := factsServer(t, []string{"silver"}, false)
	id, commit := provenItem(t, s)
	w := operatorDo(t, s, token, "GET", fmt.Sprintf("/api/v1/operator/work-items/%d/facts", id), "", nil)
	if w.Code != 200 {
		t.Fatalf("facts: %d %s", w.Code, w.Body)
	}
	validateOperatorSchema(t, w.Body.Bytes())
	var body struct {
		Facts struct {
			ChangeProof *store.FactsChangeProof `json:"changeProof"`
		} `json:"facts"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	p := body.Facts.ChangeProof
	if p == nil || p.State != store.ChangeProofMade || p.Commit != commit || p.PullRequest != 42 || p.Film != "film" || p.Before != "" || p.After != "after" ||
		p.SettledAt == nil || p.NotChanged != "the export" || len(p.Criteria) != 2 {
		t.Fatalf("change proof = %+v", p)
	}
	if c := p.Criteria[0]; c.Result != changeproof.Shown || c.Seconds == nil || *c.Seconds != 4 || c.Picture != "criterion-1" {
		t.Errorf("first criterion = %+v", c)
	}
	if c := p.Criteria[1]; c.Result != changeproof.NotTried || c.Test != changeproof.TestPassed {
		t.Errorf("second criterion = %+v, want one no browser tried and its test proves", c)
	}
	if strings.Contains(w.Body.String(), "demo.webm") {
		t.Error("the facts name a file of the CI job")
	}
}

func TestFactsHaveNoChangeProofBeforeThereIsOne(t *testing.T) {
	s, token := factsServer(t, []string{"silver"}, false)
	id, _ := richFactsItem(t)
	w := operatorDo(t, s, token, "GET", fmt.Sprintf("/api/v1/operator/work-items/%d/facts", id), "", nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"changeProof":null`) {
		t.Fatalf("facts: %d %s", w.Code, w.Body)
	}
}

func TestChangeProofFileHandsOnOnlyTheFilesOfTheProof(t *testing.T) {
	s, token := factsServer(t, []string{"silver"}, false)
	id, commit := provenItem(t, s)
	for path, want := range map[string]struct {
		code      int
		mediaType string
		body      string
	}{
		commit + "/film":                  {200, "video/webm", "film"},
		commit + "/criterion-1":           {200, "image/png", "picture"},
		commit + "/after":                 {502, "", ""},
		commit + "/before":                {404, "", ""},
		commit + "/criterion-2":           {404, "", ""},
		commit + "/report.json":           {404, "", ""},
		"HEAD/film":                       {400, "", ""},
		strings.Repeat("b", 40) + "/film": {404, "", ""},
	} {
		w := operatorDo(t, s, token, "GET", fmt.Sprintf("/api/v1/operator/work-items/%d/change-proof/%s", id, path), "", nil)
		if w.Code != want.code {
			t.Errorf("%s: %d %s, want %d", path, w.Code, w.Body, want.code)
			continue
		}
		if want.code == 200 && (w.Body.String() != want.body || w.Header().Get("Content-Type") != want.mediaType ||
			!strings.Contains(w.Header().Get("Content-Security-Policy"), "default-src 'none'") || w.Header().Get("X-Content-Type-Options") != "nosniff") {
			t.Errorf("%s = %q with %v", path, w.Body, w.Header())
		}
	}
}

func TestChangeProofFileStaysInTheConsumersScope(t *testing.T) {
	s, _ := factsServer(t, []string{"silver"}, false)
	id, commit := provenItem(t, s)
	consumers, gold := operatorTestConsumers(t, []string{"gold"}, false)
	s.OperatorConfig.Consumers = consumers
	path := fmt.Sprintf("/api/v1/operator/work-items/%d/change-proof/%s/film", id, commit)
	if w := operatorDo(t, s, gold, "GET", path, "", nil); w.Code != 404 {
		t.Errorf("another team: %d %s, want 404", w.Code, w.Body)
	}
	if w := operatorDo(t, s, "wrong", "GET", path, "", nil); w.Code != 401 {
		t.Errorf("no token: %d, want 401", w.Code)
	}
}
