package clickup

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// ownAssignment finds the assignee change of one of Ploeg's own accounts
// (ADR-0205): a connection's own account on a List bound through that
// connection (ADR-0207), an extra agent or team account by name, else the
// account the static Token belongs to by user id. The connection comes first,
// because a configuration may name its account as well, and a match by name
// alone leaves the task without the credential that reads it. Any other member
// is not Ploeg, so its assignment or removal is no hand-over.
func (p *Provider) ownAssignment(ctx context.Context, pl hookPayload) (handedOver, bool, error) {
	if h, ok, err := p.handOver(ctx, pl); ok || err != nil {
		return h, ok, err
	}
	self, selfRead := "", false
	for _, h := range pl.HistoryItems {
		if !assigneeField(h.Field) {
			continue
		}
		member := h.After
		if member.ID == "" && member.Username == "" && member.Email == "" {
			member = h.Before
		}
		removed := h.Field == "assignee_rem"
		if p.isAgent(member.Username, member.Email) || p.isTeamAccount(member.Username, member.Email) {
			return handedOver{who: firstNonEmpty(member.Username, member.Email), removed: removed}, true, nil
		}
		if member.ID == "" {
			continue
		}
		if !selfRead {
			self, selfRead = p.ownID(ctx), true
		}
		if self != "" && member.ID == self {
			return handedOver{who: firstNonEmpty(member.Username, member.Email, member.ID), removed: removed}, true, nil
		}
	}
	return handedOver{}, false, nil
}

// wroteComment reports whether the account Ploeg comments with wrote the
// comments a delivery announces. PeopleComments leaves those out, so reading
// the task again would find nothing.
func (p *Provider) wroteComment(ctx context.Context, pl hookPayload) bool {
	self := p.via(ctx, pl.TaskID).ownID(ctx)
	for _, h := range pl.HistoryItems {
		if h.User.ID != self {
			return false
		}
	}
	return self != "" && len(pl.HistoryItems) > 0
}

func assigneeField(field string) bool {
	return field == "assignee" || field == "assignee_add" || field == "assignee_rem"
}

func (p *Provider) isTeamAccount(identities ...string) bool {
	for _, id := range identities {
		if _, ok := p.TeamMap[strings.ToLower(strings.TrimSpace(id))]; ok && id != "" {
			return true
		}
	}
	return false
}

// ownID returns the ClickUp user id of the account the static Token belongs
// to, read once from GET /user. A failed read is not cached, so the next
// assignment tries again; until then only the other own accounts count.
func (p *Provider) ownID(ctx context.Context) string {
	if id := p.self.Load(); id != nil {
		return *id
	}
	if !p.configured() {
		return ""
	}
	var me struct {
		User struct {
			ID flexID `json:"id"`
		} `json:"user"`
	}
	if err := p.do(ctx, http.MethodGet, "/user", nil, &me); err != nil || me.User.ID == "" {
		p.log().Warn("clickup token's own account not read; its assignments are ignored until it is", "err", err)
		return ""
	}
	id := string(me.User.ID)
	p.self.Store(&id)
	return id
}

// Connection is a store-backed ClickUp connection (ADR-0195) as intake and
// write-back reach it. Token is the connection's own credential from the
// secret store; it is never logged.
type Connection struct {
	ID string
	// Agent is the ClickUp user id of the connection's own account, which
	// hands work over on the Lists bound through the connection (ADR-0207).
	Agent   string
	Token   string
	BaseURL string
	// HC sends the connection's own calls; nil sends them as the provider
	// sends its own.
	HC *http.Client
	// ScopeStatuses returns the status names the binding of a List through
	// this connection overrides Statuses with.
	ScopeStatuses func(listID string) map[work.State]string
}

// Connections finds the store-backed connections a delivery or a
// write-back goes through. ploegd builds it from the connection store, the
// runtime tracker bindings and the Work Items Ploeg holds.
type Connections interface {
	// HandOverAgents returns the active connections whose own account, by
	// ClickUp user id, is a hand-over agent.
	HandOverAgents(ctx context.Context, userID string) []Connection
	// BoundThrough returns the active store-backed connection through which
	// a routed runtime binding binds the List (ADR-0186). A List a static
	// route covers has no routed binding, so static routing wins.
	BoundThrough(ctx context.Context, listID string) (Connection, bool)
	// TaskList returns the List Ploeg recorded for a task it holds.
	TaskList(ctx context.Context, taskID string) (string, bool)
}

type handedOver struct {
	who     string
	removed bool
	// turnedBack is a change a person undid before Ploeg could act on it.
	turnedBack bool
}

// handOver finds an assignee change of a connection's own hand-over account
// on a List bound through that same connection. The task is read with the
// connection's credential, because only it is known to see the List. A
// match is remembered so the task's first mirror and write-backs go through
// the connection before its Work Item exists. A task no connection could read
// because ClickUp was unreachable, busy or failing is
// provider.ErrDeliverAgain: the assignment is Ploeg's own, only its List is
// unknown. A refused token is not, because ClickUp suspends a webhook after
// 100 failed deliveries and only a reconnect ends the refusal.
func (p *Provider) handOver(ctx context.Context, pl hookPayload) (handedOver, bool, error) {
	if p.Connections == nil {
		return handedOver{}, false, nil
	}
	var unread error
	turned := false
	for _, h := range pl.HistoryItems {
		if h.Field != "assignee" && h.Field != "assignee_add" && h.Field != "assignee_rem" {
			continue
		}
		member := h.After
		if member.ID == "" {
			member = h.Before
		}
		if member.ID == "" {
			continue
		}
		for _, c := range p.Connections.HandOverAgents(ctx, member.ID) {
			if c.Agent != member.ID {
				continue
			}
			t, err := p.through(c).readTask(ctx, pl.TaskID)
			if err != nil || t.List.ID == "" {
				p.log().Warn("clickup hand-over assignment not read through its connection", "task", pl.TaskID, "connection", c.ID, "err", err)
				if passing(err) {
					unread = fmt.Errorf("%w: task %s not read through connection %s", provider.ErrDeliverAgain, pl.TaskID, c.ID)
				}
				continue
			}
			bound, ok := p.Connections.BoundThrough(ctx, t.List.ID)
			if !ok || bound.ID != c.ID {
				p.log().Debug("clickup hand-over assignment ignored: the List is not bound through the agent's connection", "task", pl.TaskID, "connection", c.ID, "list", t.List.ID)
				continue
			}
			removed := h.Field == "assignee_rem"
			if turnedBack(h.Date, removed, t, c.Agent) {
				turned = true
				continue
			}
			p.handed.Store(pl.TaskID, t.List.ID)
			who := firstNonEmpty(member.Username, member.Email, member.ID)
			return handedOver{who: who, removed: removed}, true, nil
		}
	}
	return handedOver{turnedBack: turned}, turned && unread == nil, unread
}

// lateChange is how old an assignee change is before the task's present
// assignees outweigh it. A fresh change does, because a read right after it
// may still show the task as it was.
const lateChange = 20 * time.Second

// turnedBack reports whether a delivery that is acted on late says the
// opposite of the task it is about: the account was added but is no longer
// on the task, or was removed and is back.
func turnedBack(changedAt string, removed bool, t task, agent string) bool {
	at := unixMillis(changedAt)
	if at.IsZero() || t.Assignees == nil || time.Since(at) < lateChange {
		return false
	}
	for _, a := range t.Assignees {
		if string(a.ID) == agent {
			return removed
		}
	}
	return !removed
}

// passing reports whether a failed read may succeed when it is repeated
// within minutes: no answer, a rate limit or a server error.
func passing(err error) bool {
	if err == nil || errors.Is(err, provider.ErrNotFound) {
		return false
	}
	var answered *apiError
	return !errors.As(err, &answered) || answered.status == http.StatusTooManyRequests || answered.status >= http.StatusInternalServerError
}

// via returns the provider a task's reads and write-backs go through: the
// store-backed connection its List is bound through at runtime, else p with
// the static credential. The List is the one Ploeg recorded for the task,
// or before its Work Item exists the one a hand-over read found.
func (p *Provider) via(ctx context.Context, taskID string) *Provider {
	if p.Connections == nil || taskID == "" {
		return p
	}
	list, ok := p.Connections.TaskList(ctx, taskID)
	if !ok {
		found, seen := p.handed.Load(taskID)
		if !seen {
			return p
		}
		list = found.(string)
	}
	if c, bound := p.Connections.BoundThrough(ctx, list); bound {
		return p.through(c)
	}
	return p
}

// through is p acting with a store-backed connection's credential, keeping
// p's routing and status settings.
func (p *Provider) through(c Connection) *Provider {
	statuses := p.ScopeStatuses
	if c.ScopeStatuses != nil {
		statuses = c.ScopeStatuses
	}
	client := p.HC
	if c.HC != nil {
		client = c.HC
	}
	own := &Provider{DefaultTeam: p.DefaultTeam, TeamMap: p.TeamMap, Agents: p.Agents, BaseURL: c.BaseURL, Token: c.Token, DoneStatus: p.DoneStatus,
		Statuses: p.Statuses, ScopeStatuses: statuses, HC: client, Log: p.Log}
	if c.Agent != "" {
		own.self.Store(&c.Agent)
	}
	return own
}

// ConnectionBaseURL is the API root a store-backed connection of inst reads
// and writes through: the instance's apiUrl with ClickUp's /v2, as the
// connection probe uses it.
func ConnectionBaseURL(inst provider.ConnectionInstance) string {
	return apiURL(inst) + "/v2"
}
