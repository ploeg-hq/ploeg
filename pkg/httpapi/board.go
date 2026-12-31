package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/activework"
	"github.com/ploeg-hq/ploeg/pkg/boardview"
	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/notes"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// recordBoardClaim records the Ploeg sequence and tracker revision a Run's
// briefing is read at (ADR-0124). A failure is logged and the claim goes
// ahead without them: the Run then neither reports its briefing nor catches
// up.
func (s *Server) recordBoardClaim(ctx context.Context, runToken string) *work.BoardVersions {
	v, err := s.Store.RecordBoardClaim(ctx, runToken)
	if err != nil {
		s.logger().Warn("board versions not recorded at the claim; the Run is not caught up", "err", err)
		return nil
	}
	return &v
}

// activeWork renders the other active work in the Work Item's repository
// within its section's budget (ADR-0123, ADR-0124); "" when there is none
// or it cannot be read, which never stops a claim.
func (s *Server) activeWork(ctx context.Context, workItemID string) string {
	id, err := strconv.ParseInt(workItemID, 10, 64)
	if err != nil {
		return ""
	}
	report, err := activework.For(ctx, s.Store, id)
	if err != nil {
		s.logger().Warn("active work not read; the Run is briefed without it", "work_item", id, "err", err)
		return ""
	}
	return report.Markdown(boardview.ActiveWorkBudget)
}

// settledBriefing tells a Run that its Work Item came back after a person
// merged or closed its pull request. Finding a merged change on the base
// branch must not read as a finished task, and commits a person turned down
// must not come back as a new pull request.
func settledBriefing(settled []store.SettledPullRequest) harness.Finding {
	var text strings.Builder
	for _, p := range settled {
		at := p.At.UTC().Format("2006-01-02 15:04 UTC")
		if p.Elsewhere != "" {
			became := "closed without merging"
			if p.Merged {
				became = "merged"
			}
			fmt.Fprintf(&text, "Pull request %d of this Work Item was %s on %s in %s, which is not the repository you stand in.\n", p.Number, became, at, p.Elsewhere)
			continue
		}
		if p.RevertedBy != 0 {
			fmt.Fprintf(&text, "Pull request %d of this Work Item was merged into the base branch on %s, and pull request %d took it out again.\n", p.Number, at, p.RevertedBy)
		} else if p.Merged {
			fmt.Fprintf(&text, "Pull request %d of this Work Item was merged into the base branch on %s. It may have been changed or reverted there since.\n", p.Number, at)
		} else {
			fmt.Fprintf(&text, "Pull request %d of this Work Item was closed without merging on %s. Its branch may still hold those commits.\n", p.Number, at)
		}
	}
	if settled[len(settled)-1].Elsewhere != "" {
		text.WriteString("A person sent the Work Item to this repository after that. Do what the task still asks of this repository, comments included. What the other repository holds is not yours to change or to look for here.")
		return harness.Finding{Role: "work in another repository", Findings: text.String()}
	}
	if last := settled[len(settled)-1]; last.RevertedBy != 0 {
		fmt.Fprintf(&text, "A person handed the Work Item over again after that. Read the title, description and comments of pull request %d for the reason, and do not offer the same change again. Git counts the old commits as merged, so make the change in new commits on the base branch.", last.RevertedBy)
		return harness.Finding{Role: "reverted earlier", Findings: text.String()}
	}
	if settled[len(settled)-1].Merged {
		text.WriteString("A person handed the Work Item over again after that. Compare the task as it reads now, comments included, with what is on the base branch and look for what is still missing or wrong.")
		return harness.Finding{Role: "merged earlier", Findings: text.String()}
	}
	text.WriteString("A person handed the Work Item over again after that. The change was not taken as it was, so do not offer the same one again. Read the task and the comments on the pull request for the reason before you build on those commits.")
	return harness.Finding{Role: "closed earlier", Findings: text.String()}
}

// shiftBriefing assembles a Shift Run's findings briefing from what the
// Shift recorded: the restart and earlier pull requests first, then earlier Rounds'
// findings, the reviews, the review threads on a pull request somebody else
// opened, and what changed on the board while earlier Runs worked (ADR-0124).
// The newest writing Run's account of its change stands ahead of its findings.
// Prior Rounds only: Runs in one Round never observe each other (ADR-0010).
// The claim and the replay both build it here, so they agree.
func shiftBriefing(in store.ReplayInputs, round int) []harness.Finding {
	var out []harness.Finding
	if in.Restart != nil {
		out = append(out, restartBriefing(*in.Restart))
	}
	if len(in.Settled) > 0 {
		out = append(out, settledBriefing(in.Settled))
	}
	newest := newestAccount(in.Reports, round)
	for _, rep := range in.Reports {
		if rep.HandedOver && rep.Round == round && rep.Role == in.Role {
			out = append(out, takeOverBriefing(rep))
		}
		if rep.Round >= round || rep.Shadow || rep.HandedOver {
			continue
		}
		findings := rep.Findings
		if newest != nil && rep.RunID == newest.RunID {
			findings = strings.TrimSpace(writerAccount(*newest) + "\n\n" + findings)
		}
		if findings != "" {
			out = append(out, harness.Finding{Role: rep.Role, Round: rep.Round, Findings: findings})
		}
	}
	out = append(out, reviewBriefing(in.Reviews)...)
	if in.Reading != nil {
		out = append(out, threadsBriefing(*in.Reading, round)...)
	}
	for _, c := range in.CatchUps {
		out = append(out, boardview.NextRoundFinding(c.Role, c.Round, c.Changes))
	}
	return out
}

// takeOverBriefing tells an agent why the one before it on the same step
// stopped (ADR-0222), and what that one found and left behind.
func takeOverBriefing(rep store.RunReport) harness.Finding {
	var b strings.Builder
	b.WriteString("Another agent worked on this step before you and stopped. You take over.")
	if rep.Writes {
		b.WriteString(" What it pushed is on your branch. Check it, and keep only what is right.")
	}
	for _, part := range []struct{ title, text string }{{"Why it stopped", rep.StuckReason}, {"What it says it did", rep.Summary}, {"What it found", rep.Findings}} {
		if text := []rune(strings.TrimSpace(part.text)); len(text) > 0 {
			if len(text) > takeOverLimit {
				text = append(text[:takeOverLimit], '…')
			}
			fmt.Fprintf(&b, "\n\n**%s**\n\n%s", part.title, string(text))
		}
	}
	return harness.Finding{Role: rep.Role, Round: rep.Round, Findings: b.String()}
}

// takeOverLimit bounds each part of what an agent that stopped left for the
// next one, in characters.
const takeOverLimit = 3000

// newestAccount is the report of the last writing Run before round that said
// what it changed, or nil. A fix Round replaces the account (ADR-0042).
func newestAccount(reports []store.RunReport, round int) *store.RunReport {
	var newest *store.RunReport
	for i, rep := range reports {
		if rep.Writes && rep.Round < round && (rep.Problem != "" || rep.Solution != "") {
			newest = &reports[i]
		}
	}
	return newest
}

// writerAccountLimit bounds each half of a writer's account in a briefing, in
// characters, so that it never crowds out what other agents and people found.
const writerAccountLimit = 1500

// writerAccount quotes what a writing Run says it changed, for the agent that
// reads its branch next. That agent holds no forge credentials, so it cannot
// open the description of a pull request that is not public.
func writerAccount(rep store.RunReport) string {
	var b strings.Builder
	b.WriteString("The writer's own account of its change. Check it against the diff.")
	for _, part := range []struct{ title, text string }{{"Problem", rep.Problem}, {"Solution", rep.Solution}} {
		if part.text != "" {
			text := []rune(strings.TrimSpace(part.text))
			if len(text) > writerAccountLimit {
				text = append(text[:writerAccountLimit], '…')
			}
			fmt.Fprintf(&b, "\n\n**%s**\n\n%s", part.title, string(text))
		}
	}
	return b.String()
}

const boardRequestLimit = 4 << 10

// handleRunBoard answers a running Run what changed on the board since its
// briefing (ADR-0124). The Run's versions come from its record, never from
// the request; 409 answers a Run claimed before its versions were recorded.
func (s *Server) handleRunBoard(w http.ResponseWriter, r *http.Request) {
	var req work.BoardChangesRequest
	if err := decodeBounded(w, r, boardRequestLimit, &req); err != nil {
		if refuseOversizedBody(w, err) {
			return
		}
		http.Error(w, "body must be a JSON boardChangesRequest", http.StatusBadRequest)
		return
	}
	switch req.Checkpoint {
	case work.CatchUpRefresh, work.CatchUpBeforeFinish:
	default:
		http.Error(w, "checkpoint must be refresh or before_finish", http.StatusBadRequest)
		return
	}
	switch req.Delivery {
	case work.DeliveryFile, work.DeliveryPrompt, work.DeliveryNextRound:
	default:
		http.Error(w, "delivery must be file, prompt or next_round", http.StatusBadRequest)
		return
	}
	concepts := ""
	if s.Knowledge != nil {
		if scope, err := s.Store.KnowledgeScopeFor(r.Context(), r.PathValue("token")); err == nil {
			ctx, cancel := context.WithTimeout(r.Context(), notesReadTimeout)
			if _, commit, err := s.Knowledge.Concepts(ctx, scope.Client, scope.Repository); err == nil {
				concepts = commit
			}
			cancel()
		}
	}
	resp, err := s.Store.BoardChanges(r.Context(), r.PathValue("token"), req, concepts)
	switch {
	case errors.Is(err, store.ErrNoBoardVersions):
		http.Error(w, "this Run recorded no board versions", http.StatusConflict)
		return
	case err != nil:
		s.runError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

type briefingFindings struct {
	Items          int    `json:"items"`
	Digest         string `json:"digest"`
	RecordedDigest string `json:"recordedDigest,omitempty"`
	Matches        *bool  `json:"matches,omitempty"`
	Untrusted      struct {
		Text string `json:"text"`
	} `json:"untrusted"`
}

// replayedSection is a board view section rebuilt from what Ploeg holds
// now: review findings and questions from the Shift's findings ledger, active
// work from the live Shifts. Active work is live state, so it matches only
// while nothing changed.
type replayedSection struct {
	Name           string `json:"name"`
	Items          int    `json:"items"`
	Digest         string `json:"digest"`
	RecordedDigest string `json:"recordedDigest,omitempty"`
	Matches        *bool  `json:"matches,omitempty"`
	Untrusted      struct {
		Text string `json:"text"`
	} `json:"untrusted"`
}

type briefingNote struct {
	Key        string    `json:"key"`
	Type       string    `json:"type"`
	Level      string    `json:"level,omitempty"`
	Trust      string    `json:"trust,omitempty"`
	AuthorKind string    `json:"authorKind,omitempty"`
	Provenance string    `json:"provenance,omitempty"`
	WrittenBy  string    `json:"writtenBy,omitempty"`
	WrittenAt  time.Time `json:"writtenAt,omitzero"`
	Untrusted  struct {
		Title       string `json:"title"`
		Description string `json:"description,omitempty"`
		Body        string `json:"body"`
	} `json:"untrusted"`
}

type briefingResponse struct {
	SchemaVersion string                 `json:"schemaVersion"`
	RunID         string                 `json:"runId"`
	Recorded      bool                   `json:"recorded"`
	ClaimedAt     *time.Time             `json:"claimedAt,omitempty"`
	BriefedAt     *time.Time             `json:"briefedAt,omitempty"`
	Versions      *work.BoardVersions    `json:"versions,omitempty"`
	Sections      []work.BriefingSection `json:"sections"`
	Findings      *briefingFindings      `json:"findings,omitempty"`
	Replayed      []replayedSection      `json:"replayed"`
	Notes         []briefingNote         `json:"notes"`
	MissingNotes  []string               `json:"missingNotes"`
	Concepts      []string               `json:"concepts"`
	CatchUps      []store.CatchUpRecord  `json:"catchUps"`
}

// handleOperatorRunBriefing replays a Run's briefing from what it recorded
// (ADR-0124): its version vector, its findings section rebuilt from the
// records its claim read and checked against the digest the worker
// reported, the Work Item Notes it showed read back by key, the concepts it
// showed as pointers at their graph commit, and every catch-up it was given.
// A Run recorded before ADR-0124 answers with recorded false.
func (s *Server) handleOperatorRunBriefing(w http.ResponseWriter, r *http.Request) {
	if !operatorGET(w, r) {
		return
	}
	id, err := store.OperatorCursor(r.PathValue("id"))
	if err != nil || id == 0 || r.URL.RawQuery != "" {
		operatorError(w, 400, "invalid_request", "Invalid resource identifier or unknown query parameter.")
		return
	}
	principal, ok := contentReader(w, r)
	if !ok {
		return
	}
	rec, err := s.Store.OperatorBriefing(r.Context(), id, principal.Teams)
	if err != nil {
		s.operatorReadError(w, err)
		return
	}
	resp := briefingResponse{SchemaVersion: "1.0", RunID: strconv.FormatInt(id, 10), Recorded: rec.ClaimedAt != nil,
		ClaimedAt: utcPtr(rec.ClaimedAt), BriefedAt: utcPtr(rec.BriefedAt), Sections: rec.Sections, Notes: []briefingNote{},
		MissingNotes: []string{}, Concepts: rec.Concepts, CatchUps: rec.CatchUps, Replayed: []replayedSection{}}
	if resp.Sections == nil {
		resp.Sections = []work.BriefingSection{}
	}
	if resp.CatchUps == nil {
		resp.CatchUps = []store.CatchUpRecord{}
	}
	if !resp.Recorded {
		resp.Concepts = []string{}
		operatorJSON(w, 200, resp)
		return
	}
	resp.Versions = &rec.Versions
	in, err := s.Store.BriefingReplayInputs(r.Context(), rec)
	if err != nil {
		s.operatorReadError(w, err)
		return
	}
	in.Reviews = s.answerableOnly(in.Reviews)
	findings := shiftBriefing(in, rec.Round)
	if rec.Role != work.AskRole {
		for _, n := range in.Operator {
			findings = append(findings, operatorNoteBriefing(n, rec.Round))
		}
	}
	text, section := boardview.Findings(findings)
	f := &briefingFindings{Items: section.Items, Digest: section.Digest}
	f.Untrusted.Text = text
	for _, sec := range rec.Sections {
		if sec.Name == work.SectionFindings {
			f.RecordedDigest = sec.Digest
			matches := sec.Digest == section.Digest
			f.Matches = &matches
		}
	}
	resp.Findings = f
	var review, questions string
	var reviewSec, questionsSec work.BriefingSection
	if rec.ShiftID != 0 {
		rf, qs, err := s.Store.FindingsBrief(r.Context(), rec.ShiftID, rec.Round, rec.Writes)
		if err != nil {
			s.operatorReadError(w, err)
			return
		}
		review, reviewSec = boardview.ReviewFindings(rf, rec.Writes)
		questions, questionsSec = boardview.Questions(qs, rec.Writes)
	} else {
		review, reviewSec = boardview.ReviewFindings(nil, rec.Writes)
		questions, questionsSec = boardview.Questions(nil, rec.Writes)
	}
	active, activeSec := boardview.ActiveWork(s.activeWork(r.Context(), strconv.FormatInt(rec.WorkItemID, 10)))
	for _, rs := range []struct {
		text string
		sec  work.BriefingSection
	}{{review, reviewSec}, {questions, questionsSec}, {active, activeSec}} {
		out := replayedSection{Name: rs.sec.Name, Items: rs.sec.Items, Digest: rs.sec.Digest}
		out.Untrusted.Text = rs.text
		for _, recorded := range rec.Sections {
			if recorded.Name == rs.sec.Name {
				out.RecordedDigest = recorded.Digest
				matches := recorded.Digest == rs.sec.Digest
				out.Matches = &matches
			}
		}
		resp.Replayed = append(resp.Replayed, out)
	}
	notes, err := s.Store.NotesByKey(r.Context(), rec.Notes)
	if err != nil {
		s.operatorReadError(w, err)
		return
	}
	found := map[string]bool{}
	for _, n := range notes {
		found[n.Key] = true
		b := briefingNote{Key: n.Key, Type: n.Type, Level: string(n.Level), Trust: string(n.Trust), AuthorKind: string(n.AuthorKind),
			Provenance: noteProvenance(n), WrittenBy: n.WrittenBy(), WrittenAt: n.WrittenAt.UTC()}
		b.Untrusted.Title, b.Untrusted.Description, b.Untrusted.Body = n.Title, n.Description, n.Body
		resp.Notes = append(resp.Notes, b)
	}
	for _, k := range rec.Notes {
		if !found[k] {
			resp.MissingNotes = append(resp.MissingNotes, k)
		}
	}
	operatorJSON(w, 200, resp)
}

func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

func noteProvenance(n notes.Note) string { return notes.Provenance(n) }
