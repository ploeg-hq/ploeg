package github

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

var (
	_ provider.ReviewCommentReader = (*Provider)(nil)
	_ provider.ReviewRequester     = (*Provider)(nil)
)

func TestAReviewAPersonSubmittedWithoutAVerdictSaysSo(t *testing.T) {
	_, p := newFake(t)
	for _, tc := range []struct {
		state, by string
		submitted bool
	}{
		{"commented", "sam", true},
		{"changes_requested", "sam", false},
		{"approved", "sam", false},
		{"commented", "helper[bot]", false},
	} {
		payload := pullPayload("submitted", map[string]any{"number": 7, "state": "open", "head": map[string]any{"ref": "agent/vik-1", "sha": "h1"}})
		payload["review"], payload["sender"] = map[string]any{"id": 80123, "state": tc.state}, map[string]any{"login": tc.by}
		events, err := p.ParseWebhook(signed(t, p, "pull_request_review", "d", payload))
		if err != nil || len(events) != 1 || events[0].Submitted != tc.submitted || events[0].Actor != tc.by {
			t.Errorf("%s by %s: events %+v err %v, want submitted = %v", tc.state, tc.by, events, err, tc.submitted)
		}
	}
}

func TestReviewCommentsByAreTheOnesOnTheNewestCommitThatPersonReviewed(t *testing.T) {
	f, p := newFake(t)
	f.on("GET /repos/acme/app/pulls/7/comments", func(w http.ResponseWriter, r *http.Request) {
		if q := r.URL.Query(); q.Get("sort") != "created" || q.Get("direction") != "desc" {
			t.Errorf("asked %s, want the newest comments first", r.URL.RawQuery)
		}
		_, _ = io.WriteString(w, `[
			{"id":18,"in_reply_to_id":12,"body":"Yes, that one","path":"a.js","original_commit_id":"h2","line":7,"side":"RIGHT","user":{"login":"Sam"}},
			{"id":17,"body":"Someone else's remark","path":"a.js","original_commit_id":"h3","line":1,"side":"RIGHT","user":{"login":"dana"}},
			{"id":16,"body":"This block can go","path":"a.js","original_commit_id":"h2","start_line":10,"line":14,"side":"RIGHT","user":{"login":"sam"}},
			{"id":15,"body":"Why did this go?","path":"b.js","original_commit_id":"h2","line":3,"side":"LEFT","user":{"login":"sam"}},
			{"id":14,"body":"Outdated by now","path":"a.js","original_commit_id":"h2","line":null,"original_line":9,"side":"RIGHT","user":{"login":"sam"}},
			{"id":13,"body":"On the whole file","path":"logo.png","original_commit_id":"h2","line":1,"subject_type":"file","side":"RIGHT","user":{"login":"sam"}},
			{"id":12,"body":"On an earlier commit","path":"a.js","original_commit_id":"h1","line":7,"side":"RIGHT","user":{"login":"sam"}}]`)
	})

	comments, err := p.ReviewCommentsBy(context.Background(), "acme/app", 7, "sam")
	if err != nil {
		t.Fatal(err)
	}

	var got []string
	for _, c := range comments {
		got = append(got, fmt.Sprintf("%s %s: %s (%v)", c.ID, c.Place, c.Body, c.Reply))
	}
	want := []string{
		"line-13 logo.png: On the whole file (false)",
		"line-14 a.js, line 9: Outdated by now (false)",
		"line-15 b.js, line 3 of the version before the change: Why did this go? (false)",
		"line-16 a.js, lines 10 to 14: This block can go (false)",
		"line-18 a.js, line 7: Yes, that one (true)",
	}
	if !slices.Equal(got, want) {
		t.Errorf("comments:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestReviewCommentsByAPersonWhoWroteNoneIsKnownToBeEmpty(t *testing.T) {
	f, p := newFake(t)
	f.json("GET /repos/acme/app/pulls/7/comments", http.StatusOK, `[]`)
	comments, err := p.ReviewCommentsBy(context.Background(), "acme/app", 7, "sam")
	if err != nil || comments == nil || len(comments) != 0 {
		t.Errorf("comments = %#v, err = %v, want a list that is empty and not unknown", comments, err)
	}
}

func TestEveryReviewerIsAskedAlsoWhenGitHubRefusesOne(t *testing.T) {
	f, p := newFake(t)
	var asked []string
	f.on("POST /repos/acme/app/pulls/7/requested_reviewers", func(w http.ResponseWriter, _ *http.Request) {
		body := f.bodies[len(f.bodies)-1]
		asked = append(asked, body)
		if strings.Contains(body, "author") {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = io.WriteString(w, `{"message":"Review cannot be requested from pull request author."}`)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{}`)
	})

	err := p.RequestReview(context.Background(), "acme/app", 7, []string{"author", "sam"})

	if want := []string{`{"reviewers":["author"]}`, `{"reviewers":["sam"]}`}; !slices.Equal(asked, want) {
		t.Errorf("asked %q, want %q", asked, want)
	}
	if err == nil || !strings.Contains(err.Error(), "author") || strings.Contains(err.Error(), "sam") {
		t.Errorf("err = %v, want it to name only who could not be asked", err)
	}
}
