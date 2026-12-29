package forgejo

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

var (
	_ provider.ReviewCommentReader = (*Provider)(nil)
	_ provider.ReviewRequester     = (*Provider)(nil)
)

func TestAReviewSubmittedWithoutAVerdictSaysSo(t *testing.T) {
	for kind, submitted := range map[string]bool{
		"pull_request_review_comment":  true,
		"pull_request_review_rejected": false,
		"pull_request_review_approved": false,
	} {
		events, err := post(t, &Provider{Secret: "shh"}, kind, map[string]any{
			"repository":   map[string]any{"full_name": "webgrip/ploeg"},
			"pull_request": map[string]any{"number": 12, "head": map[string]any{"ref": "agent/vik-585"}},
			"review":       map[string]any{"type": kind, "content": ""},
			"sender":       map[string]any{"login": "sam"},
		})
		if err != nil || len(events) != 1 || events[0].Submitted != submitted {
			t.Errorf("%s: events = %+v, err = %v, want submitted = %v", kind, events, err, submitted)
		}
	}
}

func TestReviewCommentsByAreTheOpenOnesOnTheNewestCommitThatPersonReviewed(t *testing.T) {
	answers := map[string]string{
		"/api/v1/repos/webgrip/example/pulls/5/reviews": `[
			{"id":1,"state":"REQUEST_CHANGES","commit_id":"h1","comments_count":1,"user":{"login":"sam"}},
			{"id":2,"state":"COMMENT","commit_id":"h2","comments_count":2,"user":{"login":"sam"}},
			{"id":3,"state":"COMMENT","commit_id":"h2","comments_count":0,"user":{"login":"sam"}},
			{"id":4,"state":"REQUEST_CHANGES","commit_id":"h2","comments_count":3,"user":{"login":"Sam"}},
			{"id":5,"state":"COMMENT","commit_id":"h3","comments_count":1,"user":{"login":"dana"}},
			{"id":6,"state":"REQUEST_REVIEW","commit_id":"","comments_count":0,"user":{"login":"sam"}},
			{"id":7,"state":"COMMENT","commit_id":"h3","comments_count":1,"dismissed":true,"user":{"login":"sam"}},
			{"id":8,"state":"REQUEST_REVIEW","commit_id":"","comments_count":0,"user":null}]`,
		"/api/v1/repos/webgrip/example/pulls/5/reviews/2/comments": `[
			{"id":22,"body":"Why did this go?","path":"b.js","position":0,"original_position":3,"user":{"login":"sam"},"resolver":null},
			{"id":21,"body":"Make this 9.50","path":"a.js","position":7,"original_position":0,"user":{"login":"sam"},"resolver":null}]`,
		"/api/v1/repos/webgrip/example/pulls/5/reviews/4/comments": `[
			{"id":41,"body":"Settled","path":"a.js","position":7,"user":{"login":"sam"},"resolver":{"login":"dana"}},
			{"id":42,"body":"Somebody's answer","path":"a.js","position":7,"user":{"login":"dana"},"resolver":null},
			{"id":43,"body":"Rename this","path":"a.js","position":9,"user":{"login":"sam"},"resolver":null}]`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer, known := answers[r.URL.Path]
		if !known {
			t.Errorf("unexpected request %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, answer)
	}))
	defer srv.Close()

	comments, err := (&Provider{BaseURL: srv.URL}).ReviewCommentsBy(context.Background(), "webgrip/example", 5, "sam")
	if err != nil {
		t.Fatal(err)
	}

	var got []string
	for _, c := range comments {
		got = append(got, fmt.Sprintf("%s %s: %s", c.ID, c.Place, c.Body))
	}
	want := []string{
		"line-21 a.js, line 7: Make this 9.50",
		"line-22 b.js, line 3 of the version before the change: Why did this go?",
		"line-43 a.js, line 9: Rename this",
	}
	if !slices.Equal(got, want) {
		t.Errorf("comments:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestEveryReviewerIsAskedAlsoWhenForgejoRefusesOne(t *testing.T) {
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		asked = append(asked, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization")+" "+string(body))
		if strings.Contains(string(body), "author") {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = io.WriteString(w, `{"message":"poster of pr can't be reviewer"}`)
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	err := (&Provider{BaseURL: srv.URL, Token: "tok"}).RequestReview(context.Background(), "webgrip/example", 5, []string{"author", "sam"})

	const to = "POST /api/v1/repos/webgrip/example/pulls/5/requested_reviewers token tok "
	if want := []string{to + `{"reviewers":["author"]}`, to + `{"reviewers":["sam"]}`}; !slices.Equal(asked, want) {
		t.Errorf("asked %q, want %q", asked, want)
	}
	if err == nil || !strings.Contains(err.Error(), "author") || strings.Contains(err.Error(), "sam") {
		t.Errorf("err = %v, want it to name only who could not be asked", err)
	}
}
