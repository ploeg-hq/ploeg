package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/provider/forgejo"
	"github.com/ploeg-hq/ploeg/pkg/provider/github"
)

func (g *gitlabReview) submits() {
	g.t.Helper()
	g.reviews = append(g.reviews, time.Now())
	g.deliverReview("dana", "review_started", "reviewed")
}

func (g *gitlabReview) hears() {
	g.server.HearRequestsForChanges(context.Background(), "gitlab", "webgrip/ploeg", g.branch, 7, "1111aaaa")
}

func TestASubmittedReviewWithCommentsStartsAnAgentWithoutACommand(t *testing.T) {
	g := newGitLabReview(t, "agent/vik-820")
	item := awaitingReviewItem(t, "820")
	g.writes(written{id: 61, author: "dana", text: "Make this 9.50.", line: 12})
	g.writes(written{id: 62, author: "dana", text: "Why 21%?"})
	if g.reworks(item) {
		t.Fatal("an agent started before the review was submitted")
	}

	g.submits()

	if !g.reworks(item) {
		t.Fatal("the submitted review started nobody")
	}
	briefed := fmt.Sprint(g.claimed().Briefing)
	for _, want := range []string{"dana reviewed the pull request and left comments", "On src/price.js, line 12:", "Make this 9.50.", "Why 21%?"} {
		if strings.Count(briefed, want) != 1 {
			t.Errorf("the agent is briefed with\n%s\nwant %q in it once", briefed, want)
		}
	}
	if want := []string{"62 eyes", "61 eyes"}; !slices.Equal(g.seen, want) || len(g.told) != 0 {
		t.Errorf("marked as seen = %q and told %q, want every comment marked and nothing said", g.seen, g.told)
	}
}

func TestASubmittedReviewThatSaysNothingNewStartsNobody(t *testing.T) {
	for name, review := range map[string]func(g *gitlabReview, item int64){
		"no comment at all": func(*gitlabReview, int64) {},
		"comments an agent already got": func(g *gitlabReview, item int64) {
			g.writes(written{id: 61, author: "dana", text: "Make this 9.50."})
			g.submits()
			g.finishes(item, g.claimed(), "pr_updated")
		},
		"comments of somebody else": func(g *gitlabReview, _ int64) {
			g.writes(written{id: 61, author: "kim", text: "Make this 9.50."})
		},
		"comments that were taken back": func(g *gitlabReview, _ int64) {
			g.written = append(g.written, map[string]any{"id": 61, "body": "Make this 9.50.", "resolved": true, "author": map[string]any{"username": "dana"}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGitLabReview(t, "agent/vik-821")
			item := awaitingReviewItem(t, "821")
			review(g, item)
			before := reworksCounted(t, item)

			g.submits()
			g.hears()

			if g.reworks(item) || reworksCounted(t, item) != before || len(g.told) != 0 {
				t.Errorf("agent running = %v after %d reworks, told %q, want nothing to happen", g.reworks(item), reworksCounted(t, item), g.told)
			}
		})
	}
}

func TestOneSubmittedReviewIsOneRound(t *testing.T) {
	comment := written{id: 61, author: "dana", text: "Make this 9.50."}
	call := written{id: 61, author: "dana", text: "/ploeg make this 9.50"}
	for name, after := range map[string]struct{ before, after func(g *gitlabReview) }{
		"delivered again": {func(g *gitlabReview) { g.writes(comment); g.submits() }, func(g *gitlabReview) { g.deliverReview("dana", "review_started", "reviewed") }},
		"read back later": {func(g *gitlabReview) { g.writes(comment); g.submits() }, func(g *gitlabReview) { g.hears() }},
		"calls the agent": {func(g *gitlabReview) { g.writes(call) }, func(g *gitlabReview) { g.submits() }},
		"comment is later": {func(g *gitlabReview) {
			g.written = append(g.written, map[string]any{"id": 61, "body": comment.text, "author": map[string]any{"username": "dana"}})
			g.submits()
		}, func(g *gitlabReview) { g.writes(comment) }},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGitLabReview(t, "agent/vik-822")
			item := awaitingReviewItem(t, "822")
			after.before(g)
			run := g.claimed()
			after.after(g)

			g.finishes(item, run, "pr_updated")

			if g.reworks(item) || reworksCounted(t, item) != 1 {
				t.Errorf("another agent is running = %v after %d reworks, want one round for one review", g.reworks(item), reworksCounted(t, item))
			}
		})
	}
}

func TestAReviewThatJoinsAWaitingAgentIsHandledByIt(t *testing.T) {
	g := newGitLabReview(t, "agent/vik-827")
	item := awaitingReviewItem(t, "827")
	g.writes(written{id: 61, author: "dana", text: "Make this 9.50.", line: 12})
	g.submits()
	g.writes(written{id: 62, author: "dana", text: "Round it to cents."})
	g.submits()
	claim := g.claimed()
	if briefed := fmt.Sprint(claim.Briefing); !strings.Contains(briefed, "9.50") || !strings.Contains(briefed, "cents") {
		t.Fatalf("the agent is briefed with\n%s\nwant both reviews", briefed)
	}
	g.submits()
	g.finishes(item, claim, "pr_updated")
	if g.reworks(item) {
		t.Fatal("a review without words the agent does not have yet got a round of its own")
	}

	g.writes(written{id: 63, author: "dana", text: "Rename the label."})
	g.submits()

	briefed := fmt.Sprint(g.claimed().Briefing)
	if !strings.Contains(briefed, "Rename the label.") || strings.Contains(briefed, "cents") || strings.Contains(briefed, "9.50") {
		t.Errorf("the next agent is briefed with\n%s\nwant only what no agent handled yet", briefed)
	}
}

func TestAReviewSubmittedWhileAnAgentWorksGetsARoundOfItsOwn(t *testing.T) {
	g := newGitLabReview(t, "agent/vik-823")
	item := awaitingReviewItem(t, "823")
	g.writes(written{id: 61, author: "dana", text: "Make this 9.50."})
	g.submits()
	run := g.claimed()
	g.writes(written{id: 62, author: "dana", text: "Rename this too."})
	g.submits()

	g.finishes(item, run, "pr_updated")

	if !g.reworks(item) {
		t.Fatal("the second review was lost")
	}
	if briefed := fmt.Sprint(g.claimed().Briefing); !strings.Contains(briefed, "Rename this too.") {
		t.Errorf("the next agent is briefed with\n%s\nwant the second review", briefed)
	}
}

func TestASubmittedReviewNoWebhookNamedIsHeardForADay(t *testing.T) {
	for name, tc := range map[string]struct {
		ago  time.Duration
		by   string
		want bool
	}{
		"just now":                      {time.Minute, "dana", true},
		"older than a day":              {25 * time.Hour, "dana", false},
		"by somebody who may not write": {time.Minute, "nobody listed", false},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGitLabReview(t, "agent/vik-824")
			g.server.FollowUps = reworkOnly(0, tc.by)
			item := awaitingReviewItem(t, "824")
			g.written = append(g.written, map[string]any{"id": 61, "body": "Make this 9.50.", "author": map[string]any{"username": "dana"}})
			g.reviews = append(g.reviews, time.Now().Add(-tc.ago))

			g.hears()
			g.hears()

			if g.reworks(item) != tc.want {
				t.Errorf("an agent started = %v, want %v", !tc.want, tc.want)
			}
			if heard := scalar[int](t, `SELECT count(*) FROM pull_request_reviews`); !tc.want && heard != 0 || tc.want && heard != 1 {
				t.Errorf("%d reviews recorded, want the one that counts, once", heard)
			}
		})
	}
}

func TestAReviewPastTheCapSaysWhyNobodyStarts(t *testing.T) {
	g := newGitLabReview(t, "agent/vik-825")
	item := awaitingReviewItem(t, "825")
	execSQL(t, `UPDATE work_items SET review_requeues = 3 WHERE id = $1`, item)
	g.writes(written{id: 61, author: "dana", text: "Make this 9.50."})

	g.submits()
	g.hears()

	if g.reworks(item) || len(g.told) != 1 || !strings.Contains(g.told[0], "already sent this work back 3 times") {
		t.Errorf("agent running = %v, told %q, want to hear once why nobody starts", g.reworks(item), g.told)
	}
}

type forgeWithLineComments struct {
	*forgejo.Provider
	comments []provider.ReviewComment
	err      error
}

func (f forgeWithLineComments) ReviewCommentsBy(context.Context, string, int, string) ([]provider.ReviewComment, error) {
	return f.comments, f.err
}

func TestOnAForgeThatMakesAReviewOfEveryReplyOnlyWhatAsksStartsAnAgent(t *testing.T) {
	place := &provider.CommentPlace{Path: "src/price.js", FirstLine: 12, LastLine: 12}
	for name, tc := range map[string]struct {
		summary  string
		comments []provider.ReviewComment
		err      error
		starts   bool
	}{
		"a summary":                      {summary: "Make this 9.50.", comments: []provider.ReviewComment{}, starts: true},
		"a comment on a line":            {comments: []provider.ReviewComment{{ID: "line-1", Body: "Make this 9.50.", Place: place}}, starts: true},
		"a reply to somebody":            {comments: []provider.ReviewComment{{ID: "line-1", Body: "I think so too.", Place: place, Reply: true}}},
		"a reply that calls the agent":   {comments: []provider.ReviewComment{{ID: "line-1", Body: "/ploeg make this 9.50", Place: place, Reply: true}}, starts: true},
		"nothing":                        {comments: []provider.ReviewComment{}},
		"a summary, comments unreadable": {summary: "Make this 9.50.", err: context.DeadlineExceeded, starts: true},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGitLabReview(t, "agent/vik-826")
			g.server.Forges = map[string]provider.ForgeProvider{"forgejo": forgeWithLineComments{&forgejo.Provider{Secret: followUpSecret}, tc.comments, tc.err}}
			item := awaitingReviewItem(t, "826")
			review := changesRequested(g.branch, "dana", tc.summary)
			review["review"] = map[string]any{"type": "pull_request_review_comment", "content": tc.summary}

			if code := forgeEvent(t, g.ploeg, "review-826", review); code != http.StatusAccepted {
				t.Fatalf("webhook = %d", code)
			}

			if g.reworks(item) != tc.starts {
				t.Fatalf("an agent started = %v, want %v", !tc.starts, tc.starts)
			}
			if !tc.starts {
				return
			}
			briefed := fmt.Sprint(g.claimed().Briefing)
			if !strings.Contains(briefed, "ake this 9.50") || tc.comments != nil && len(tc.comments) > 0 && !strings.Contains(briefed, "On src/price.js, line 12:") {
				t.Errorf("the agent is briefed with\n%s\nwant the words and their place", briefed)
			}
		})
	}
}

type gitHubWithoutLineComments struct{ *github.Provider }

func (gitHubWithoutLineComments) ReviewCommentsBy(context.Context, string, int, string) ([]provider.ReviewComment, error) {
	return []provider.ReviewComment{}, nil
}

func TestTheSummaryOfAGitHubReviewIsEnoughToStartAnAgent(t *testing.T) {
	for summary, starts := range map[string]bool{"Make this 9.50.": true, "": false} {
		t.Run(fmt.Sprintf("%q", summary), func(t *testing.T) {
			g := newGitLabReview(t, "agent/vik-828")
			g.server.Forges = map[string]provider.ForgeProvider{"github": gitHubWithoutLineComments{&github.Provider{Secret: followUpSecret, Log: g.server.Log}}}
			item := awaitingReviewItem(t, "828")

			code := githubPost(t, g.ploeg, followUpSecret, "review-828", map[string]any{
				"action":       "submitted",
				"repository":   map[string]any{"full_name": "webgrip/ploeg"},
				"sender":       map[string]any{"login": "dana"},
				"pull_request": map[string]any{"number": 7, "head": map[string]any{"ref": g.branch, "sha": "1111aaaa"}},
				"review":       map[string]any{"id": 900, "state": "commented", "body": summary, "user": map[string]any{"login": "dana"}},
			})

			if code != http.StatusAccepted || g.reworks(item) != starts {
				t.Fatalf("webhook = %d, an agent started = %v, want %v", code, !starts, starts)
			}
		})
	}
}
