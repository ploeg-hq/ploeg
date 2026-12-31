// Package operatorclient is a Go client for Ploeg's operator API
// (docs/contracts/operator-api.v1.schema.json). It sends one consumer's bearer
// credential, refuses redirects, bounds every call by time and size, and never
// puts the credential into an error. Its write methods name the person and
// channel of each change (ADR-0108) and need an execute-capable consumer.
package operatorclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/transcript"
)

// MaxResponseBytes is the largest operator response the client reads, the
// same bound ploegd puts on what it sends.
const MaxResponseBytes = 16 << 20

// DefaultTimeout bounds one call, matching the operator API's own deadline.
const DefaultTimeout = 5 * time.Second

// ErrUnauthorized, ErrForbidden, ErrNotFound and ErrConflict let a caller
// branch on the operator API's answer with errors.Is.
var (
	ErrUnauthorized = errors.New("operator credential refused")
	ErrForbidden    = errors.New("operator consumer cannot read this")
	ErrNotFound     = errors.New("not found")
	ErrConflict     = errors.New("conflict")
	ErrTimeout      = errors.New("operator API did not answer in time")
)

// Error is a non-2xx operator answer. Code and Message come from the
// response's error object when it has one.
type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("operator API %d %s: %s", e.Status, e.Code, e.Message)
	}
	return fmt.Sprintf("operator API answered %d", e.Status)
}

// Is maps a status to the sentinel errors above.
func (e *Error) Is(target error) bool {
	switch target {
	case ErrUnauthorized:
		return e.Status == http.StatusUnauthorized
	case ErrForbidden:
		return e.Status == http.StatusForbidden
	case ErrNotFound:
		return e.Status == http.StatusNotFound
	case ErrConflict:
		return e.Status == http.StatusConflict
	}
	return false
}

// Client calls one ploegd's operator API as one Operator Consumer.
type Client struct {
	base   *url.URL
	token  string
	http   *http.Client
	proven bool
}

// New returns a Client for baseURL (scheme and host, optionally a path
// prefix) authenticating with token.
func New(baseURL, token string) (*Client, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(baseURL), "/"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("operator URL must be an http(s) URL without credentials, query or fragment")
	}
	if len(token) < 32 || len(token) > 4096 || strings.ContainsAny(token, " \t\r\n,") {
		return nil, errors.New("operator token must be 32 to 4096 bytes without whitespace or commas")
	}
	return &Client{base: u, token: token, http: &http.Client{
		Timeout:       DefaultTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

// AsPerson returns a Client for the same ploegd that authenticates with a
// person token instead of the consumer's own credential: a JWT an identity
// provider issued for Ploeg's audience on behalf of a person, obtained by
// RFC 8693 token exchange (ADR-0150). ploegd then takes the person from the
// token, so this Client sends no X-Ploeg-Actor or X-Ploeg-Acting-User.
func (c *Client) AsPerson(personToken string) (*Client, error) {
	if len(personToken) < 32 || len(personToken) > 8192 || strings.ContainsAny(personToken, " \t\r\n,") {
		return nil, errors.New("person token must be 32 to 8192 bytes without whitespace or commas")
	}
	return &Client{base: c.base, token: personToken, http: c.http, proven: true}, nil
}

// Teams answers GET /teams.
func (c *Client) Teams(ctx context.Context) ([]store.OperatorTeam, error) {
	var out struct {
		Teams []store.OperatorTeam `json:"teams"`
	}
	return out.Teams, c.get(ctx, "teams", nil, &out)
}

// Summary is GET /summary for one window.
type Summary struct {
	GeneratedAt time.Time                   `json:"generatedAt"`
	Window      string                      `json:"window"`
	Teams       []store.OperatorTeamSummary `json:"teams"`
	Totals      store.OperatorSummaryTotals `json:"totals"`
}

// Summary answers GET /summary; window is 24h, 7d or 30d, empty meaning 7d.
func (c *Client) Summary(ctx context.Context, window string) (Summary, error) {
	q := url.Values{}
	if window != "" {
		q.Set("window", window)
	}
	var out Summary
	return out, c.get(ctx, "summary", q, &out)
}

// ItemFilter selects Work Items. After is the previous page's NextCursor.
type ItemFilter struct {
	Team       string
	State      string
	NeedsHuman bool
	Provider   string
	ExternalID string
	After      string
	Limit      int
}

// ItemPage is one page of Work Items; NextCursor is empty on the last page.
type ItemPage struct {
	Items      []store.OperatorItem `json:"items"`
	NextCursor *string              `json:"nextCursor"`
}

// WorkItems answers GET /work-items.
func (c *Client) WorkItems(ctx context.Context, f ItemFilter) (ItemPage, error) {
	q := url.Values{}
	set(q, "team", f.Team)
	set(q, "state", f.State)
	set(q, "provider", f.Provider)
	set(q, "externalId", f.ExternalID)
	set(q, "after", f.After)
	if f.NeedsHuman {
		q.Set("needsHuman", "true")
	}
	if f.Limit > 0 {
		q.Set("limit", strconv.Itoa(f.Limit))
	}
	var out ItemPage
	return out, c.get(ctx, "work-items", q, &out)
}

// WorkItem answers GET /work-items/{id}: the item with its Shifts, Runs,
// Checkpoints and Events.
func (c *Client) WorkItem(ctx context.Context, id string) (store.OperatorDetail, error) {
	if !numericID(id) {
		return store.OperatorDetail{}, &Error{Status: http.StatusBadRequest, Code: "invalid_request", Message: "Work Item id must be a positive integer."}
	}
	var out store.OperatorDetail
	return out, c.get(ctx, "work-items/"+id, nil, &out)
}

// RunFilter selects Runs newest first. Before is the previous page's NextCursor.
type RunFilter struct {
	Team    string
	State   string
	Outcome string
	Before  string
	Limit   int
}

// RunPage is one page of Runs.
type RunPage struct {
	Runs       []store.OperatorRunListItem `json:"runs"`
	NextCursor *string                     `json:"nextCursor"`
}

// Runs answers GET /runs.
func (c *Client) Runs(ctx context.Context, f RunFilter) (RunPage, error) {
	q := url.Values{}
	set(q, "team", f.Team)
	set(q, "state", f.State)
	set(q, "outcome", f.Outcome)
	set(q, "before", f.Before)
	if f.Limit > 0 {
		q.Set("limit", strconv.Itoa(f.Limit))
	}
	var out RunPage
	return out, c.get(ctx, "runs", q, &out)
}

// Run answers GET /runs/{id}.
func (c *Client) Run(ctx context.Context, id string) (store.OperatorRun, error) {
	if !numericID(id) {
		return store.OperatorRun{}, &Error{Status: http.StatusBadRequest, Code: "invalid_request", Message: "Run id must be a positive integer."}
	}
	var out struct {
		Run store.OperatorRun `json:"run"`
	}
	return out.Run, c.get(ctx, "runs/"+id, nil, &out)
}

// RunAccounting answers GET /runs/{id}/accounting: the Run's spend from its
// authorization to its settlement.
func (c *Client) RunAccounting(ctx context.Context, id string) (store.OperatorRunAccounting, error) {
	if !numericID(id) {
		return store.OperatorRunAccounting{}, &Error{Status: http.StatusBadRequest, Code: "invalid_request", Message: "Run id must be a positive integer."}
	}
	var out struct {
		Accounting store.OperatorRunAccounting `json:"accounting"`
	}
	return out.Accounting, c.get(ctx, "runs/"+id+"/accounting", nil, &out)
}

// EventFilter selects audit Events. After pages ascending; Before with
// Desc pages newest first.
type EventFilter struct {
	Team       string
	WorkItemID string
	// Actor keeps events whose attribution names this person as actor or
	// acting user.
	Actor  string
	After  string
	Before string
	Desc   bool
	Limit  int
}

// EventPage is one page of Events. LastCursor is what to pass as After to
// read only what happened since.
type EventPage struct {
	Events     []store.OperatorEvent `json:"events"`
	NextCursor *string               `json:"nextCursor"`
	LastCursor string                `json:"lastCursor"`
	HasMore    bool                  `json:"hasMore"`
}

// Events answers GET /events.
func (c *Client) Events(ctx context.Context, f EventFilter) (EventPage, error) {
	q := url.Values{}
	set(q, "team", f.Team)
	set(q, "workItemId", f.WorkItemID)
	set(q, "actor", f.Actor)
	set(q, "after", f.After)
	set(q, "before", f.Before)
	if f.Desc {
		q.Set("order", "desc")
	}
	if f.Limit > 0 {
		q.Set("limit", strconv.Itoa(f.Limit))
	}
	var out EventPage
	return out, c.get(ctx, "events", q, &out)
}

func (c *Client) get(ctx context.Context, path string, q url.Values, into any) error {
	return c.do(ctx, http.MethodGet, path, q, nil, nil, into)
}

func (c *Client) do(ctx context.Context, method, path string, q url.Values, who *Attribution, payload any, into any) error {
	return c.send(ctx, request{method: method, path: path, query: q, who: who, payload: payload, into: into})
}

type request struct {
	method  string
	path    string
	query   url.Values
	who     *Attribution
	header  http.Header
	payload any
	into    any
}

func (c *Client) send(ctx context.Context, r request) error {
	u := *c.base
	u.Path = strings.TrimRight(u.Path, "/") + "/api/v1/operator/" + r.path
	u.RawQuery = r.query.Encode()
	var reader io.Reader
	if r.payload != nil {
		data, err := json.Marshal(r.payload)
		if err != nil {
			return errors.New("could not encode the operator request")
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, r.method, u.String(), reader)
	if err != nil {
		return errors.New("could not build the operator request")
	}
	for k, v := range r.header {
		req.Header[k] = v
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if r.payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if r.who != nil {
		r.who.apply(req.Header)
	}
	if c.proven {
		req.Header.Del("X-Ploeg-Actor")
		req.Header.Del("X-Ploeg-Acting-User")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return c.transportError(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes+1))
	if err != nil {
		return c.transportError(err)
	}
	if len(body) > MaxResponseBytes {
		return &Error{Status: resp.StatusCode, Code: "too_large", Message: "Operator response exceeded 16 MiB."}
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var envelope struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(body, &envelope)
		return &Error{Status: resp.StatusCode, Code: c.redact(envelope.Error.Code), Message: c.redact(envelope.Error.Message)}
	}
	if r.into == nil || (resp.StatusCode == http.StatusNoContent && len(body) == 0) {
		return nil
	}
	if err := json.Unmarshal(body, r.into); err != nil {
		return &Error{Status: resp.StatusCode, Code: "invalid_response", Message: "Operator response did not match the contract."}
	}
	return nil
}

func (c *Client) transportError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) || isTimeout(err) {
		return ErrTimeout
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		err = urlErr.Err
	}
	return fmt.Errorf("operator API unreachable: %s", c.redact(err.Error()))
}

func (c *Client) redact(s string) string {
	return strings.ReplaceAll(s, c.token, "[redacted]")
}

func isTimeout(err error) bool {
	var t interface{ Timeout() bool }
	return errors.As(err, &t) && t.Timeout()
}

func set(q url.Values, key, value string) {
	if value != "" {
		q.Set(key, value)
	}
}

func numericID(id string) bool {
	n, err := strconv.ParseInt(id, 10, 64)
	return err == nil && n > 0 && strconv.FormatInt(n, 10) == id
}

// ToolCallPage is one page of a Run's tool calls.
type ToolCallPage struct {
	ToolCalls []store.OperatorToolCall `json:"toolCalls"`
	NextAfter int64                    `json:"nextAfter"`
	HasMore   bool                     `json:"hasMore"`
	UpToDate  bool                     `json:"upToDate"`
}

// ToolCalls answers GET /runs/{id}/tool-calls.
func (c *Client) ToolCalls(ctx context.Context, runID string, show store.ToolCallsShown, limit int) (ToolCallPage, error) {
	var out ToolCallPage
	if !numericID(runID) {
		return out, &Error{Status: http.StatusBadRequest, Code: "invalid_request", Message: "Run id must be a positive integer."}
	}
	q := url.Values{"show": {string(show)}, "limit": {strconv.Itoa(limit)}}
	return out, c.get(ctx, "runs/"+runID+"/tool-calls", q, &out)
}

// TranscriptPage is one page of a Run's transcript.
type TranscriptPage struct {
	Entries   []transcript.Entry `json:"entries"`
	NextAfter int64              `json:"nextAfter"`
	HasMore   bool               `json:"hasMore"`
}

// Transcript answers GET /runs/{id}/transcript after one sequence number.
func (c *Client) Transcript(ctx context.Context, runID string, after int64, limit int) (TranscriptPage, error) {
	var out TranscriptPage
	if !numericID(runID) {
		return out, &Error{Status: http.StatusBadRequest, Code: "invalid_request", Message: "Run id must be a positive integer."}
	}
	q := url.Values{"limit": {strconv.Itoa(limit)}}
	if after > 0 {
		q.Set("after", strconv.FormatInt(after, 10))
	}
	return out, c.get(ctx, "runs/"+runID+"/transcript", q, &out)
}

// Agents is GET /agents for one window.
type Agents struct {
	GeneratedAt time.Time                   `json:"generatedAt"`
	Window      string                      `json:"window"`
	Agents      []store.OperatorAgentHealth `json:"agents"`
}

// Agents answers GET /agents; an empty window means 7d, an empty team every
// Team the consumer reads.
func (c *Client) Agents(ctx context.Context, window, team string) (Agents, error) {
	q := url.Values{}
	set(q, "window", window)
	set(q, "team", team)
	var out Agents
	return out, c.get(ctx, "agents", q, &out)
}
