package gitlab

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func answeringNotes(t *testing.T, status int, answer string) (*Provider, *[]string) {
	t.Helper()
	var posted []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		posted = append(posted, r.Method+" "+r.URL.EscapedPath()+" "+string(body))
		w.WriteHeader(status)
		_, _ = w.Write([]byte(answer))
	}))
	t.Cleanup(srv.Close)
	return &Provider{BaseURL: srv.URL, Token: "tok", HC: srv.Client()}, &posted
}

func TestRequestReviewAsksEveryReviewerInOneQuickAction(t *testing.T) {
	p, posted := answeringNotes(t, http.StatusAccepted, `{"commands_changes":{"reviewer_ids":[3,2]},"summary":["Requested a review from @sam and @dana.lee."]}`)

	if err := p.RequestReview(context.Background(), "acme/webshop", 73, []string{"sam", "dana.lee"}); err != nil {
		t.Fatal(err)
	}

	want := `POST /api/v4/projects/acme%2Fwebshop/merge_requests/73/notes {"body":"/request_review @sam @dana.lee"}`
	if len(*posted) != 1 || (*posted)[0] != want {
		t.Errorf("posted = %q, want %q", *posted, want)
	}
}

func TestRequestReviewReportsAnActionGitLabDidNotCarryOut(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		answer string
		says   string
	}{
		"nobody has that name":    {http.StatusAccepted, `{"commands_changes":{},"summary":["Could not apply request_review command. Failed to find users for '@sam'."]}`, "Failed to find users"},
		"the token may not do it": {http.StatusForbidden, `{"message":"403 Forbidden"}`, "HTTP 403"},
	} {
		t.Run(name, func(t *testing.T) {
			p, _ := answeringNotes(t, tc.status, tc.answer)
			if err := p.RequestReview(context.Background(), "acme/webshop", 73, []string{"sam"}); err == nil || !strings.Contains(err.Error(), tc.says) {
				t.Errorf("err = %v, want one that says %q", err, tc.says)
			}
		})
	}
}

func TestRequestReviewSendsNoNameThatIsMoreThanAName(t *testing.T) {
	for _, name := range []string{"sam\n/merge", "sam /approve", "", "@sam"} {
		p, posted := answeringNotes(t, http.StatusAccepted, `{}`)
		if err := p.RequestReview(context.Background(), "acme/webshop", 73, []string{name}); err == nil || len(*posted) != 0 {
			t.Errorf("%q: err = %v, posted %q, want a refusal before a request is spent", name, err, *posted)
		}
	}
	p, posted := answeringNotes(t, http.StatusAccepted, `{}`)
	if err := p.RequestReview(context.Background(), "acme/webshop", 73, nil); err == nil || len(*posted) != 0 {
		t.Errorf("nobody: err = %v, posted %q, want a refusal", err, *posted)
	}
}
