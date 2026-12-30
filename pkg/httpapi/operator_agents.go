package httpapi

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/transcript"
)

const (
	defaultToolCallPage = 100
	maxToolCallPage     = 500
)

func operatorQuery(w http.ResponseWriter, r *http.Request, allowed ...string) (url.Values, bool) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		operatorError(w, 400, "invalid_request", "Malformed query parameters.")
		return nil, false
	}
	for key, values := range q {
		if !slices.Contains(allowed, key) || len(values) != 1 || values[0] == "" {
			operatorError(w, 400, "invalid_request", "Unknown, empty or repeated query parameter.")
			return nil, false
		}
	}
	return q, true
}

type toolCallsResponse struct {
	SchemaVersion string                   `json:"schemaVersion"`
	RunID         string                   `json:"runId"`
	ToolCalls     []store.OperatorToolCall `json:"toolCalls"`
	NextAfter     int64                    `json:"nextAfter"`
	HasMore       bool                     `json:"hasMore"`
	UpToDate      bool                     `json:"upToDate"`
}

// handleOperatorToolCalls serves a Run's tool calls without their text, so a
// consumer without readContent may read them.
func (s *Server) handleOperatorToolCalls(w http.ResponseWriter, r *http.Request) {
	if !operatorGET(w, r) {
		return
	}
	id, ok := operatorPathID(w, r)
	if !ok {
		return
	}
	q, ok := operatorQuery(w, r, "show", "after", "limit")
	if !ok {
		return
	}
	shown := store.ToolCallsAll
	if q.Has("show") {
		shown = store.ToolCallsShown(q.Get("show"))
	}
	if !slices.Contains([]store.ToolCallsShown{store.ToolCallsAll, store.ToolCallsFailed, store.ToolCallsSkills}, shown) {
		operatorError(w, 400, "invalid_request", "show must be all, failed or skills.")
		return
	}
	after, err := store.OperatorCursor(q.Get("after"))
	if err != nil || after > transcript.MaxSeq {
		operatorError(w, 400, "invalid_request", "after must be a sequence number.")
		return
	}
	limit := defaultToolCallPage
	if q.Has("limit") {
		if limit, err = strconv.Atoi(q.Get("limit")); err != nil || limit < 1 || limit > maxToolCallPage {
			operatorError(w, 400, "invalid_request", "Limit must be between 1 and "+strconv.Itoa(maxToolCallPage)+".")
			return
		}
	}
	principal, _ := OperatorPrincipalFromContext(r.Context())
	page, err := s.Store.OperatorToolCalls(r.Context(), id, principal.Teams, shown, after, limit)
	if err != nil {
		s.operatorReadError(w, err)
		return
	}
	next := after
	if n := len(page.Calls); n > 0 {
		next = page.Calls[n-1].Seq
	}
	operatorJSON(w, 200, toolCallsResponse{SchemaVersion: "1.0", RunID: strconv.FormatInt(id, 10), ToolCalls: page.Calls,
		NextAfter: next, HasMore: page.HasMore, UpToDate: page.UpToDate})
}

type agentsResponse struct {
	SchemaVersion string                      `json:"schemaVersion"`
	GeneratedAt   time.Time                   `json:"generatedAt"`
	Window        string                      `json:"window"`
	Agents        []store.OperatorAgentHealth `json:"agents"`
}

// handleOperatorAgents serves how each agent did in the Runs the consumer may
// read, optionally of one Team.
func (s *Server) handleOperatorAgents(w http.ResponseWriter, r *http.Request) {
	if !operatorGET(w, r) {
		return
	}
	q, ok := operatorQuery(w, r, "window", "team")
	if !ok {
		return
	}
	window := "7d"
	if q.Has("window") {
		window = q.Get("window")
	}
	span, ok := operatorWindows[window]
	if !ok {
		operatorError(w, 400, "invalid_request", "window must be 24h, 7d or 30d.")
		return
	}
	principal, _ := OperatorPrincipalFromContext(r.Context())
	teams := principal.Teams
	if team := q.Get("team"); team != "" {
		if !operatorName.MatchString(team) {
			operatorError(w, 400, "invalid_request", "Invalid team identifier.")
			return
		}
		if !principal.AllowsTeam(team) {
			operatorError(w, 403, "forbidden", "The consumer cannot read this team.")
			return
		}
		teams = []string{team}
	}
	now := time.Now().UTC().Truncate(time.Second)
	agents, err := s.Store.OperatorAgents(r.Context(), teams, now.Add(-span))
	if err != nil {
		s.operatorReadError(w, err)
		return
	}
	operatorJSON(w, 200, agentsResponse{SchemaVersion: "1.0", GeneratedAt: now, Window: window, Agents: agents})
}
