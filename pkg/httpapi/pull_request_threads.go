package httpapi

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/boardview"
	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/transcript"
	"github.com/ploeg-hq/ploeg/pkg/untrusted"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

const pullRequestSnapshotTimeout = 15 * time.Second

// pullRequestSnapshot returns what the readers of a Shift are given of the pull
// request somebody else opened (ADR-0234). The first claim of the Shift reads
// it from the forge and keeps it. A forge that does not answer stops no Run.
func (s *Server) pullRequestSnapshot(ctx context.Context, run *store.ClaimedRun) (*store.PullRequestSnapshot, error) {
	if run.Item.Origin != work.OriginPullRequest || run.ShiftID == 0 || run.Item.Target == nil {
		return nil, nil
	}
	snap, err := s.Store.PullRequestSnapshotOfShift(ctx, run.ShiftID)
	if snap != nil || err != nil {
		return snap, err
	}
	if err := s.Store.RecordPullRequestSnapshot(ctx, run.ShiftID, s.readPullRequestNow(ctx, run.Item)); err != nil {
		return nil, err
	}
	return s.Store.PullRequestSnapshotOfShift(ctx, run.ShiftID)
}

func (s *Server) readPullRequestNow(ctx context.Context, item work.WorkItem) store.PullRequestSnapshot {
	forge := item.Target.Forge
	if forge == "" && s.ClaimForges != nil {
		forge = s.ClaimForges.Default
	}
	ctx, cancel := context.WithTimeout(ctx, pullRequestSnapshotTimeout)
	defer cancel()
	repo := item.Target.Owner + "/" + item.Target.Repo
	var snap store.PullRequestSnapshot
	var headErr, threadsErr error
	if lister, can := s.Forges[forge].(provider.PullRequestLister); can {
		var pr provider.PullRequestSummary
		pr, headErr = lister.PullRequestSummary(ctx, repo, item.SourcePR)
		snap.HeadSHA, snap.UpdatedAt = pr.HeadSHA, pr.UpdatedAt
	}
	if reader, can := s.Forges[forge].(provider.ReviewThreadReader); can {
		snap.Threads, threadsErr = reader.ReviewThreads(ctx, repo, item.SourcePR)
		snap.ThreadsUnread = threadsErr != nil
	}
	if err := errors.Join(headErr, threadsErr); err != nil {
		s.Log.Warn("pull request not fully read; its reader is told what is missing", "work_item", item.ID, "repo", repo, "pr", item.SourcePR, "err", err)
	}
	return snap
}

const (
	reviewThreadsLimit = 20 << 10
	reviewThreadLimit  = 5000
	threadCommentLimit = 1500
)

// threadsBriefing shows a reader the review threads that stood on the pull
// request when its Shift started, open ones first.
func threadsBriefing(snap store.PullRequestSnapshot, round int) []harness.Finding {
	if snap.ThreadsUnread {
		return []harness.Finding{{Role: boardview.ReviewThreadsRole, Round: round,
			Findings: "Ploeg could not read the review threads on this pull request. Say in your report that you did not see them."}}
	}
	if len(snap.Threads) == 0 {
		return nil
	}
	threads := slices.Clone(snap.Threads)
	slices.SortStableFunc(threads, func(a, b provider.ReviewThread) int {
		switch {
		case a.Resolved == b.Resolved:
			return 0
		case a.Resolved:
			return 1
		}
		return -1
	})
	var b strings.Builder
	shown := 0
	for _, t := range threads {
		text := quotedThread(shown+1, t)
		if shown > 0 && b.Len()+len(text) > reviewThreadsLimit {
			break
		}
		b.WriteString(text)
		shown++
	}
	lead := fmt.Sprintf("People and review bots left %d review thread(s) on this pull request before you. Your delivery contract says how to judge them.", len(threads))
	if left := len(threads) - shown; left > 0 {
		lead += fmt.Sprintf(" %d of them do not fit here. Say in your report that you did not see those.", left)
	}
	return []harness.Finding{{Role: boardview.ReviewThreadsRole, Round: round,
		Findings: lead + "\n\n" + untrusted.Frame(untrusted.SourceForgeReview, transcript.WithoutKeys(b.String()))}}
}

func quotedThread(number int, t provider.ReviewThread) string {
	var b strings.Builder
	state := "open"
	if t.Resolved {
		state = "resolved"
	}
	fmt.Fprintf(&b, "Thread %d, %s", number, state)
	if t.Place != "" {
		fmt.Fprintf(&b, ", on %s", t.Place)
	}
	fmt.Fprintf(&b, "\n%s\n\n", t.URL)
	for _, c := range t.Comments {
		fmt.Fprintf(&b, "%s wrote:\n%s\n\n", c.Author, cutAt(visibleText(c.Body), threadCommentLimit))
	}
	return cutAt(b.String(), reviewThreadLimit) + "\n"
}

func cutAt(text string, limit int) string {
	if runes := []rune(text); len(runes) > limit {
		return string(runes[:limit]) + "… (cut here)\n"
	}
	return text
}

var hiddenComment = regexp.MustCompile(`(?s)<!--.*?-->`)

var collapsedTag = regexp.MustCompile(`(?i)</?details\b[^>]*>`)

// visibleText is a comment as a person sees it before they open anything in it.
// Review bots collapse their search logs and proposed patches, often ahead of
// what they found.
func visibleText(body string) string {
	body = hiddenComment.ReplaceAllString(body, "")
	var b strings.Builder
	depth, from := 0, 0
	for _, tag := range collapsedTag.FindAllStringIndex(body, -1) {
		if body[tag[0]+1] != '/' {
			if depth == 0 {
				b.WriteString(body[from:tag[0]])
				from = tag[0]
			}
			depth++
			continue
		}
		if depth > 0 {
			if depth--; depth == 0 {
				from = tag[1]
			}
		}
	}
	b.WriteString(body[from:])
	if text := strings.TrimSpace(b.String()); text != "" {
		return text
	}
	return strings.TrimSpace(body)
}
