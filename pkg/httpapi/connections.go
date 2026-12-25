package httpapi

import (
	"context"
	"net/http"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/target"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// connectionEventWindowDays bounds how far back the connections view looks
// for a repository's latest forge webhook event.
const connectionEventWindowDays = 30

// connectionReadinessTimeout bounds the forge reads one connections or targets
// request may make for repositories that were not ready when last inspected.
// It is shorter than the 5 seconds a consumer such as ploeg mcp waits, so
// a slow forge costs it a fresh verdict and not the whole view.
const connectionReadinessTimeout = 4 * time.Second

// Board webhook states in the connections view.
const (
	BoardWebhookPresent     = "present"
	BoardWebhookUndelivered = "undelivered"
	BoardWebhookMissing     = "missing"
	BoardWebhookUnreadable  = "unreadable"
	BoardWebhookUnresolved  = "unresolved"
	BoardWebhookUnchecked   = "unchecked"
)

// ConnectionRepository is one repository Ploeg may route work to: a
// registered target, or the repository a board names directly.
type ConnectionRepository struct {
	// Key identifies the repository in the view and in Readiness. It is the
	// target key for a registered target and "owner/name@branch" otherwise.
	Key string
	// Label is the registered target key a repo/<key> label selects, or
	// empty when only a board's own rule reaches the repository.
	Label  string
	Target work.Target
}

// ConnectionBoard is one configured tracker board and how it routes.
type ConnectionBoard struct {
	Tracker string
	Name    string
	// ID is the pinned tracker id; empty when the board is resolved by name.
	ID   string
	Team string
	// Repository is the Key of the repository the board names directly.
	Repository string
	Default    string
	Allow      []string
}

// BoardWiring is what the latest tracker check found on one board.
type BoardWiring struct {
	ProjectID string
	Webhook   string
	// Shared lists the usernames the board is shared with directly. Nil when
	// the share list could not be read.
	Shared []string
}

// Connections is what the configuration adds to GET
// /api/v1/operator/connections: every board and repository it routes to, and
// whether each is wired. Repositories registered at runtime join it per read.
type Connections struct {
	Boards       []ConnectionBoard
	Repositories []ConnectionRepository
	// Readiness gates every repository in Repositories by its Key.
	Readiness *target.Gate

	mu          sync.Mutex
	checks      map[string]boardCheck
	undelivered map[string]bool
}

type boardCheck struct {
	wiring map[string]BoardWiring
	at     time.Time
}

// RecordBoards replaces one tracker's wiring with a completed check, keyed by
// board name and, for a pinned board, by its id.
func (c *Connections) RecordBoards(tracker string, wiring map[string]BoardWiring, at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.checks == nil {
		c.checks = map[string]boardCheck{}
	}
	c.checks[tracker] = boardCheck{wiring: wiring, at: at}
}

// RecordDelivery records whether the newest assignments on one Scope reached
// Ploeg by webhook. A tracker can hold a webhook whose deliveries never
// arrive, and only a missed assignment shows that.
func (c *Connections) RecordDelivery(tracker, scope string, delivered bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.undelivered == nil {
		c.undelivered = map[string]bool{}
	}
	c.undelivered[tracker+"/"+scope] = !delivered
}

// RefreshReadiness inspects every repository again.
func (c *Connections) RefreshReadiness(ctx context.Context) {
	if c.Readiness != nil {
		c.Readiness.Load(ctx)
	}
}

// Wiring returns what the latest check of the board's tracker found on it,
// when that check finished, and whether the board was checked.
func (c *Connections) Wiring(b ConnectionBoard) (BoardWiring, time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	check, ok := c.checks[b.Tracker]
	if !ok || check.at.IsZero() {
		return BoardWiring{}, time.Time{}, false
	}
	key := b.Name
	if b.ID != "" {
		key = "#" + b.ID
	}
	w, ok := check.wiring[key]
	if w.Webhook == BoardWebhookPresent && c.undelivered[b.Tracker+"/"+w.ProjectID] {
		w.Webhook = BoardWebhookUndelivered
	}
	return w, check.at, ok
}

type connectionsResponse struct {
	SchemaVersion string                   `json:"schemaVersion"`
	GeneratedAt   time.Time                `json:"generatedAt"`
	CheckedAt     *time.Time               `json:"checkedAt"`
	EventWindow   int                      `json:"eventWindowDays"`
	Repositories  []connectionRepositoryV1 `json:"repositories"`
	Boards        []connectionBoardV1      `json:"boards"`
}

type connectionRepositoryV1 struct {
	Key        string  `json:"key"`
	Label      *string `json:"label"`
	Forge      string  `json:"forge"`
	Owner      string  `json:"owner"`
	Repo       string  `json:"repo"`
	BaseBranch string  `json:"baseBranch"`
	Readiness  string  `json:"readiness"`
	Reason     string  `json:"reason"`
	// PrepareAvailable is true when the repository is a registered target
	// whose only readiness reason is its missing instruction file, so a
	// prepare_repository Admission may make it ready (ADR-0194).
	PrepareAvailable bool       `json:"prepareAvailable"`
	LastForgeEvent   *time.Time `json:"lastForgeEventAt"`
	BoardsRoutingTo  []string   `json:"boards"`
}

type connectionBoardV1 struct {
	Tracker    string             `json:"tracker"`
	Name       string             `json:"name"`
	ProjectID  *string            `json:"projectId"`
	Team       *string            `json:"team"`
	Repository *string            `json:"repository"`
	Default    *string            `json:"default"`
	Allow      []string           `json:"allow"`
	Webhook    string             `json:"webhook"`
	Teams      []connectionTeamV1 `json:"teams"`
}

type connectionTeamV1 struct {
	Team      string                 `json:"team"`
	Assignees []connectionAssigneeV1 `json:"assignees"`
}

type connectionAssigneeV1 struct {
	Username string `json:"username"`
	Shared   *bool  `json:"shared"`
}

func (s *Server) handleOperatorConnections(w http.ResponseWriter, r *http.Request) {
	if !operatorGET(w, r) {
		return
	}
	if r.URL.RawQuery != "" {
		operatorError(w, 400, "invalid_request", "Connections does not accept query parameters.")
		return
	}
	principal, _ := OperatorPrincipalFromContext(r.Context())
	now := time.Now().UTC()
	body := connectionsResponse{SchemaVersion: "1.0", GeneratedAt: now, EventWindow: connectionEventWindowDays,
		Repositories: []connectionRepositoryV1{}, Boards: []connectionBoardV1{}}
	c := s.Connections
	if c == nil {
		c = &Connections{}
	}
	events, err := s.Store.LatestForgeEvents(r.Context(), now.AddDate(0, 0, -connectionEventWindowDays))
	if err != nil {
		s.operatorReadError(w, err)
		return
	}
	var boards []ConnectionBoard
	for _, b := range c.Boards {
		if b.Team == "" || principal.AllowsTeam(b.Team) {
			boards = append(boards, b)
		}
	}
	teams := s.connectionTeams(principal)
	var checkedAt time.Time
	for _, b := range boards {
		view, at := connectionBoard(c, b, teams)
		if !at.IsZero() && (checkedAt.IsZero() || at.Before(checkedAt)) {
			checkedAt = at
		}
		body.Boards = append(body.Boards, view)
	}
	if !checkedAt.IsZero() {
		body.CheckedAt = &checkedAt
	}
	ctx, cancel := context.WithTimeout(r.Context(), connectionReadinessTimeout)
	defer cancel()
	runtime, runtimeGate := s.runtimeRepositories(principal)
	repositories := slices.Concat(c.Repositories, runtime)
	readiness := make([]*target.Readiness, len(repositories))
	target.InspectEach(len(repositories), func(i int) {
		gate := c.Readiness
		if i >= len(c.Repositories) {
			gate = runtimeGate
		}
		readiness[i] = s.repositoryReadiness(ctx, gate, repositories[i])
	})
	for i, repo := range repositories {
		body.Repositories = append(body.Repositories, connectionRepository(readiness[i], repo, boards, events))
	}
	operatorJSON(w, 200, body)
}

// runtimeRepositories is every active Work Target registered at runtime that
// principal may read (ADR-0193), and the gate that knows its readiness. A
// shadowed or invalid target takes no work, so it is not a place to route to.
func (s *Server) runtimeRepositories(principal OperatorPrincipal) ([]ConnectionRepository, *target.Gate) {
	svc := s.targetService()
	if svc == nil {
		return nil, nil
	}
	visible := s.targetsVisible(principal)
	var out []ConnectionRepository
	for _, live := range svc.Live() {
		if live.State != store.WorkTargetActive || visible != nil && !visible(live.Key) {
			continue
		}
		if t, registered := svc.Gate.Target(live.Key); registered {
			out = append(out, ConnectionRepository{Key: live.Key, Label: live.Key, Target: t})
		}
	}
	return out, svc.Gate
}

func (s *Server) connectionTeams(principal OperatorPrincipal) map[string][]string {
	out := map[string][]string{}
	for team, assignees := range s.OperatorConfig.TeamAssignees {
		if principal.AllowsTeam(team) && len(assignees) > 0 {
			out[team] = slices.Sorted(slices.Values(assignees))
		}
	}
	return out
}

func connectionBoard(c *Connections, b ConnectionBoard, teams map[string][]string) (connectionBoardV1, time.Time) {
	view := connectionBoardV1{Tracker: b.Tracker, Name: b.Name, Team: optional(b.Team), Repository: optional(b.Repository),
		Default: optional(b.Default), Allow: append([]string{}, b.Allow...), Webhook: BoardWebhookUnchecked, Teams: []connectionTeamV1{}}
	if b.ID != "" {
		view.ProjectID = optional(b.ID)
	}
	wiring, at, checked := c.Wiring(b)
	if checked {
		view.Webhook = wiring.Webhook
		if wiring.ProjectID != "" {
			view.ProjectID = optional(wiring.ProjectID)
		}
	}
	names := make([]string, 0, len(teams))
	for team := range teams {
		if b.Team == "" || b.Team == team {
			names = append(names, team)
		}
	}
	sort.Strings(names)
	for _, team := range names {
		entry := connectionTeamV1{Team: team, Assignees: []connectionAssigneeV1{}}
		for _, username := range teams[team] {
			a := connectionAssigneeV1{Username: username}
			if checked && wiring.Shared != nil {
				shared := slices.Contains(wiring.Shared, username)
				a.Shared = &shared
			}
			entry.Assignees = append(entry.Assignees, a)
		}
		view.Teams = append(view.Teams, entry)
	}
	return view, at
}

// repositoryReadiness trusts a verdict of ready until the hourly check, unless
// the check before a Run found the repository unready since: then the forge is
// asked again.
func (s *Server) repositoryReadiness(ctx context.Context, gate *target.Gate, repo ConnectionRepository) *target.Readiness {
	if gate == nil {
		return nil
	}
	v, seen := gate.Verdict(repo.Key)
	if !seen || !v.Ready || s.lastClaimFoundUnready(repo.Target) {
		v = gate.View(ctx, repo.Key)
	}
	return &v
}

func (s *Server) lastClaimFoundUnready(t work.Target) bool {
	if s.Readiness == nil {
		return false
	}
	key, registered := s.Readiness.KeyOf(t)
	if !registered {
		return false
	}
	v, seen := s.Readiness.Verdict(key)
	return seen && !v.Ready
}

func connectionRepository(v *target.Readiness, repo ConnectionRepository, boards []ConnectionBoard, events map[string]time.Time) connectionRepositoryV1 {
	t := repo.Target
	forge := t.Forge
	view := connectionRepositoryV1{Key: repo.Key, Label: optional(repo.Label), Forge: forge, Owner: t.Owner, Repo: t.Repo,
		BaseBranch: t.BaseBranch, Readiness: "unknown", BoardsRoutingTo: []string{}}
	if v != nil {
		switch {
		case v.Ready:
			view.Readiness = "ready"
		case v.Unknown:
			view.Reason = v.Reason
		default:
			view.Readiness, view.Reason = "not_ready", v.Reason
			view.PrepareAvailable = repo.Label != "" && v.PrepareAvailable()
		}
	}
	if at, ok := events[store.ForgeEventKey(forge, t.Owner+"/"+t.Repo)]; ok {
		view.LastForgeEvent = &at
	}
	for _, b := range boards {
		if b.Repository == repo.Key || (repo.Label != "" && (b.Default == repo.Label || slices.Contains(b.Allow, repo.Label))) {
			view.BoardsRoutingTo = append(view.BoardsRoutingTo, b.Name)
		}
	}
	return view
}

func optional(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}
