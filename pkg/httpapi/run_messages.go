package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/activework"
	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

const (
	runMessagesBodyLimit = 256 << 10
	maxToldPerRequest    = 50
	maxCiteLength        = 200
	maxSharedShown       = 20
	maxPathLength        = 1000
)

// handleRunMessages takes what the agent of a running Run says to other
// agents and which files it plans to change, and answers what the agent should
// be told at its next step (ADR-0220). ploegd passes nothing on by itself: an
// operator consumer reads the messages and decides who gets them.
func (s *Server) handleRunMessages(w http.ResponseWriter, r *http.Request) {
	var req work.RunMessagesRequest
	if err := decodeBounded(w, r, runMessagesBodyLimit, &req); err != nil {
		if refuseOversizedBody(w, err) {
			return
		}
		http.Error(w, "body must be a JSON runMessagesRequest", http.StatusBadRequest)
		return
	}
	if reason := refuseRunMessages(req); reason != "" {
		http.Error(w, reason, http.StatusBadRequest)
		return
	}
	token := r.PathValue("token")
	workItemID, team, writes, err := s.Store.WorkItemOfRun(r.Context(), token)
	if err != nil {
		s.runError(w, err)
		return
	}
	if !s.talksWhileWorking(team) {
		http.NotFound(w, r)
		return
	}
	if len(req.Said) > 0 {
		if _, err := s.Store.RecordRunMessages(r.Context(), token, req.Said); err != nil {
			s.runError(w, err)
			return
		}
	}
	var beside []work.BoardChange
	var editsOf []string
	if writes {
		if req.PlannedPaths != nil {
			if _, err := s.Store.RecordPlannedPaths(r.Context(), token, req.PlannedPaths); err != nil {
				s.runError(w, err)
				return
			}
		}
		if len(req.Edits) > 0 {
			if err := s.Store.RecordFileEdits(r.Context(), token, req.Edits); err != nil {
				s.runError(w, err)
				return
			}
		}
		beside, editsOf = s.overlaps(r.Context(), workItemID)
		if req.Changed {
			beside = append(beside, s.tellOthers(r.Context(), token)...)
		}
	}
	changes, err := s.Store.WhileWorking(r.Context(), token, req.Told, beside)
	switch {
	case errors.Is(err, store.ErrNoBoardVersions):
		http.Error(w, "this Run recorded no board versions", http.StatusConflict)
		return
	case err != nil:
		s.runError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, work.RunMessagesResponse{Changes: append([]work.BoardChange{}, changes...), EditsOf: editsOf})
}

// talksWhileWorking is whether the agents of a Team talk with others while
// they work: what the Team says itself, or else what the installation says.
func (s *Server) talksWhileWorking(team string) bool {
	if talks, says := s.TeamLiveMessages[team]; says {
		return talks
	}
	return s.LiveMessages
}

func refuseRunMessages(req work.RunMessagesRequest) string {
	if len(req.Said) > work.MaxRunMessages {
		return fmt.Sprintf("a Run says at most %d messages", work.MaxRunMessages)
	}
	for _, m := range req.Said {
		if !liveNoteKey.MatchString(m.Key) || strings.TrimSpace(m.Text) == "" {
			return "each message needs a key and a text"
		}
	}
	if len(req.PlannedPaths) > store.MaxPlannedPaths {
		return fmt.Sprintf("plannedPaths takes at most %d paths", store.MaxPlannedPaths)
	}
	if len(req.Edits) > work.MaxFileEdits {
		return fmt.Sprintf("edits takes at most %d files", work.MaxFileEdits)
	}
	for _, e := range req.Edits {
		if e.Path == "" || len(e.Path) > maxPathLength {
			return "each edit names a path of 1 to 1000 bytes"
		}
	}
	if len(req.Told) > maxToldPerRequest {
		return fmt.Sprintf("told takes at most %d cites", maxToldPerRequest)
	}
	for _, cite := range req.Told {
		if cite == "" || len(cite) > maxCiteLength {
			return "each told cite is 1 to 200 bytes"
		}
	}
	return ""
}

// overlaps are the other active Shifts in the Work Item's repository that
// change, or plan to change, a file this one does too, with how they changed
// it as far as they showed. Each is cited by the files they share and those
// edits, so that a wider overlap and a newer edit are told again. editsOf are
// the files whose edits this Run should show in turn. Failing to read them
// never fails the exchange.
func (s *Server) overlaps(ctx context.Context, workItemID int64) (changes []work.BoardChange, editsOf []string) {
	report, err := activework.For(ctx, s.Store, workItemID)
	if err != nil {
		s.logger().Warn("active work not read; the agent is not told of shared files", "work_item", workItemID, "err", err)
		return nil, nil
	}
	for _, other := range report.Overlapping() {
		edits, err := s.Store.FileEditsOfShift(ctx, other.ShiftID)
		if err != nil {
			s.logger().Warn("edits not read; the agent is told of the shared files alone", "work_item", workItemID, "err", err)
		}
		edits = slices.DeleteFunc(edits, func(e work.FileEdit) bool {
			return !slices.ContainsFunc(other.Shared, func(p string) bool { return activework.Covers(p, e.Path) })
		})
		changes = append(changes, overlapChange(other, edits, time.Now().UTC()))
		for _, p := range other.Shared {
			if !strings.HasSuffix(p, "/") && len(editsOf) < maxSharedShown && !slices.Contains(editsOf, p) {
				editsOf = append(editsOf, p)
			}
		}
	}
	return changes, editsOf
}

// tellOthers asks the agent of a Run that has changes and said nothing yet to
// say what the agents beside it need to know. Prompts ask for it before the
// work starts, when an agent has nothing to say yet; the first change is when
// it chose a name or a format that others wait for. Failing to read who else
// is at work never fails the exchange.
func (s *Server) tellOthers(ctx context.Context, runToken string) []work.BoardChange {
	others, err := s.Store.OthersBesideSilentRun(ctx, runToken)
	if err != nil {
		s.logger().Warn("other work not read; the agent is not asked to say what others need", "err", err)
		return nil
	}
	if len(others) == 0 {
		return nil
	}
	names := make([]string, 0, len(others))
	for _, other := range others {
		names = append(names, work.Reference(other)+" "+strings.Join(strings.Fields(other.Title), " "))
	}
	return []work.BoardChange{{Source: work.SourcePloeg, Kind: work.BoardTellOthers, Cite: store.TellOthersCite,
		Summary:   "Other agents work on the Work Items below right now and cannot see your checkout. Did you choose a name, a format or an interface that one of them may need or may choose differently? Then say now what it is, with an example, in one command: printf '%s\n' '{\"text\":\"<what they need to know>\"}' >> \"$" + work.OutboxFileEnv + "\"",
		Untrusted: strings.Join(names, "\n")}}
}

func overlapChange(other activework.Shift, edits []work.FileEdit, now time.Time) work.BoardChange {
	shows := strings.Join(other.Shared, "\x00")
	for _, e := range edits {
		shows += "\x00" + e.Patch
	}
	sum := sha256.Sum256([]byte(shows))
	summary := other.Ref + " (Team " + other.Team + ", branch " + other.Branch
	if other.PullRequest > 0 {
		summary += ", pull request #" + strconv.Itoa(other.PullRequest)
	}
	summary += ") is being worked on now and changes, or plans to change, files you do too."
	if len(edits) > 0 {
		summary += " Its changes are not in your checkout. Below is what it changed in them so far, so there is nothing to fetch. Do not write again what it already wrote, and use the same names and formats where your work has to fit it."
	}
	summary += " Keep your change to them small and expect a conflict. The files:"
	shown := other.Shared
	if len(shown) > maxSharedShown {
		shown = append(append([]string{}, shown[:maxSharedShown]...), fmt.Sprintf("and %d more", len(other.Shared)-maxSharedShown))
	}
	return work.BoardChange{Source: work.SourcePloeg, Kind: work.BoardOverlap, At: now,
		Cite: "shared files with " + other.Ref + " " + hex.EncodeToString(sum[:4]), Summary: summary, Untrusted: strings.Join(shown, "\n"), Edits: edits}
}
