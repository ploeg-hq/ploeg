package store

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"
)

func reviewRows(t *testing.T, item int64) int {
	t.Helper()
	var n int
	if err := testStore.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM work_item_reviews WHERE work_item_id = $1`, item).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func reviewRequeues(t *testing.T, item int64) int {
	t.Helper()
	var n int
	if err := testStore.pool.QueryRow(context.Background(),
		`SELECT review_requeues FROM work_items WHERE id = $1`, item).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func awaitingReviewItem(t *testing.T) int64 {
	t.Helper()
	resetTables(t)
	id, _ := ingestItem(t)
	forceItemState(t, id, "awaiting_review", 0)
	return id
}

func TestRecordChangesRequested_ARedeliveredReviewIsNotASecondFixRound(t *testing.T) {
	ctx := context.Background()
	item := awaitingReviewItem(t)
	review := ChangesRequested{WorkItemID: item, Provider: "github", Repo: "o/r", PR: 7, Reviewer: "ryan",
		Body: "rename it", HeadSHA: "abc", ReviewID: "9001"}
	first, err := testStore.RecordChangesRequested(ctx, review)
	if err != nil || first != ReviewRequeued {
		t.Fatalf("first review = %q, %v; want requeued", first, err)
	}
	forceItemState(t, item, "awaiting_review", 0)
	again, err := testStore.RecordChangesRequested(ctx, review)
	if err != nil || again != ReviewDuplicate {
		t.Fatalf("redelivered review = %q, %v; want duplicate", again, err)
	}
	if n := reviewRows(t, item); n != 1 {
		t.Fatalf("work_item_reviews rows = %d, want 1", n)
	}
	if n := reviewRequeues(t, item); n != 1 {
		t.Fatalf("review requeues = %d, want 1", n)
	}
	if state, _ := itemStateAttempts(t, item); state != "awaiting_review" {
		t.Fatalf("state after the redelivered review = %q; it must not queue the Work Item again", state)
	}
}

func TestRecordChangesRequested_AReviewWithoutAForgeIDIsStoredOncePerContent(t *testing.T) {
	ctx := context.Background()
	item := awaitingReviewItem(t)
	review := ChangesRequested{WorkItemID: item, Provider: "forgejo", Repo: "o/r", PR: 7, Reviewer: "ryan",
		Body: "rename it", HeadSHA: "abc"}
	if _, err := testStore.RecordChangesRequested(ctx, review); err != nil {
		t.Fatal(err)
	}
	if again, err := testStore.RecordChangesRequested(ctx, review); err != nil || again != ReviewDuplicate {
		t.Fatalf("the same review again = %q, %v; want duplicate", again, err)
	}
	review.HeadSHA = "def"
	if later, err := testStore.RecordChangesRequested(ctx, review); err != nil || later == ReviewDuplicate {
		t.Fatalf("the same words on a new head = %q, %v; that is a new review", later, err)
	}
	if n := reviewRows(t, item); n != 2 {
		t.Fatalf("work_item_reviews rows = %d, want 2", n)
	}
}

func TestRecordChangesRequested_DistinctForgeReviewsAreBothStored(t *testing.T) {
	ctx := context.Background()
	item := awaitingReviewItem(t)
	for _, id := range []string{"1", "2"} {
		if action, err := testStore.RecordChangesRequested(ctx, ChangesRequested{WorkItemID: item, Provider: "github",
			Repo: "o/r", PR: 7, Reviewer: "ryan", Body: "rename it", HeadSHA: "abc", ReviewID: id}); err != nil || action == ReviewDuplicate {
			t.Fatalf("review %s = %q, %v", id, action, err)
		}
	}
	if n := reviewRows(t, item); n != 2 {
		t.Fatalf("work_item_reviews rows = %d, want 2", n)
	}
}

func TestRecordChangesRequested_ConcurrentDuplicatesStoreOneReview(t *testing.T) {
	ctx := context.Background()
	item := awaitingReviewItem(t)
	review := ChangesRequested{WorkItemID: item, Provider: "github", Repo: "o/r", PR: 7, Reviewer: "ryan",
		Body: "rename it", ReviewID: "77"}
	const deliveries = 8
	actions := make(chan ReviewAction, deliveries)
	var wg sync.WaitGroup
	for range deliveries {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a, err := testStore.RecordChangesRequested(ctx, review)
			if err != nil {
				t.Error(err)
				return
			}
			actions <- a
		}()
	}
	wg.Wait()
	close(actions)
	duplicates := 0
	for a := range actions {
		if a == ReviewDuplicate {
			duplicates++
		}
	}
	if duplicates != deliveries-1 || reviewRows(t, item) != 1 || reviewRequeues(t, item) != 1 {
		t.Fatalf("duplicates = %d, rows = %d, requeues = %d; want %d, 1, 1",
			duplicates, reviewRows(t, item), reviewRequeues(t, item), deliveries-1)
	}
}

func TestACommentTakenBackStaysInTheBriefingOfEarlierRunsOnly(t *testing.T) {
	ctx := context.Background()
	item, shift := pullRequestItem(t, "agent/vik-taken-back")
	record := func(body string) {
		t.Helper()
		if err := testStore.RecordReviewComment(ctx, ReviewComment{WorkItemID: item, Provider: "gitlab", Repo: "acme/webshop", PR: 7,
			Author: "dana", Body: body, CommentID: "41", Edited: true}); err != nil {
			t.Fatal(err)
		}
	}
	briefed := func(by *time.Time) []ReviewNote {
		t.Helper()
		notes, err := testStore.reviewsBriefedToRun(ctx, shift, 1, by)
		if err != nil {
			t.Fatal(err)
		}
		return notes
	}

	record("round up")
	stored := briefed(nil)
	if len(stored) != 1 || stored[0].CommentID != "41" || stored[0].Provider != "gitlab" || stored[0].Repo != "acme/webshop" {
		t.Fatalf("briefed with %+v, want the comment and where it stands", stored)
	}
	var before time.Time
	if err := testStore.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := testStore.TakeBackComment(ctx, stored[0].ID); err != nil {
			t.Fatal(err)
		}
	}
	if left := briefed(nil); len(left) != 0 {
		t.Errorf("briefed with %+v after the comment was taken back", left)
	}
	if earlier := briefed(&before); len(earlier) != 1 || earlier[0].Body != "round up" {
		t.Errorf("a Run claimed before is replayed with %+v, want the comment it read", earlier)
	}
	record("round up")
	if again := briefed(nil); len(again) != 1 || again[0].Body != "round up" {
		t.Errorf("briefed with %+v after the comment stood again, want it back", again)
	}
}

func TestAnEditedCommentReplacesItsEarlierTextFromThenOn(t *testing.T) {
	ctx := context.Background()
	item, shift := pullRequestItem(t, "agent/vik-edited-comment")
	record := func(id, body string, edited bool) {
		t.Helper()
		if err := testStore.RecordReviewComment(ctx, ReviewComment{WorkItemID: item, Provider: "gitlab", Repo: "acme/webshop", PR: 7,
			Author: "dana", Body: body, CommentID: id, Edited: edited}); err != nil {
			t.Fatal(err)
		}
	}
	briefed := func(by *time.Time) []string {
		t.Helper()
		notes, err := testStore.reviewsBriefedToRun(ctx, shift, 1, by)
		if err != nil {
			t.Fatal(err)
		}
		var texts []string
		for _, n := range notes {
			texts = append(texts, n.Body)
		}
		return texts
	}
	expect := func(when string, by *time.Time, want ...string) {
		t.Helper()
		if got := briefed(by); !slices.Equal(got, want) {
			t.Errorf("%s a Run is briefed with %q, want %q", when, got, want)
		}
	}

	record("40", "in capitals", false)
	record("404", "a comment of its own", false)
	var beforeEdit time.Time
	if err := testStore.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&beforeEdit); err != nil {
		t.Fatal(err)
	}
	record("40", "in capitals", true)
	expect("after an edit that changed nothing", nil, "in capitals", "a comment of its own")
	record("40", "not in capitals", true)
	record("40", "not in capitals", true)
	expect("after the edit", nil, "a comment of its own", "not in capitals")
	record("40", "in capitals", false)
	expect("after the first text was delivered late", nil, "a comment of its own", "not in capitals")
	record("40", "in capitals", true)
	expect("after the edit was taken back", nil, "a comment of its own", "in capitals")
	expect("before the edit", &beforeEdit, "in capitals", "a comment of its own")
}
