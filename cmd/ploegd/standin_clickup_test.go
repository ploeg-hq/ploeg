package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	standInWorkspace  = "9001"
	standInSpace      = "70"
	standInList       = "901"
	standInUnseenList = "902"
	clickUpAttempts   = 5
)

type clickUpUser struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
	Email    string `json:"email"`
}

type clickUpTask struct {
	id, name, description, status, list string
	created, updated                    time.Time
	assignees                           []clickUpUser
	comments                            []clickUpComment
}

type clickUpComment struct {
	text string
	by   clickUpUser
	at   time.Time
}

type clickUpHook struct {
	id, endpoint, secret, list string
	events                     []string
	failCount                  int
	suspended                  bool
}

type clickUpDelivery struct {
	Event, Task string
	Answers     []int
}

type standInClickUp struct {
	t          *testing.T
	mu         sync.Mutex
	srv        *httptest.Server
	users      map[string]clickUpUser
	tasks      map[string]*clickUpTask
	hooks      []*clickUpHook
	deliveries []clickUpDelivery
	unserved   []string
	next       int
	sending    sync.WaitGroup
	redeliver  time.Duration
}

func newStandInClickUp(t *testing.T) *standInClickUp {
	t.Helper()
	c := &standInClickUp{t: t, tasks: map[string]*clickUpTask{}, next: 100, redeliver: 200 * time.Millisecond, users: map[string]clickUpUser{
		"pk_member_standin": {ID: 41, Username: "Ploeg", Email: "ploeg@example.test"},
		"pk_person_standin": {ID: 42, Username: "Robin", Email: "robin@example.test"},
	}}
	c.srv = httptest.NewServer(c)
	t.Cleanup(func() {
		c.sending.Wait()
		c.srv.Close()
	})
	return c
}

func (c *standInClickUp) seesList(u clickUpUser, list string) bool {
	return list == standInList || (list == standInUnseenList && u.ID == 42)
}

func (c *standInClickUp) refuseToken(token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.users, token)
}

func (c *standInClickUp) admitToken(token string, id int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.users[token] = clickUpUser{ID: id, Username: "Ploeg", Email: "ploeg@example.test"}
}

func (c *standInClickUp) deliveriesOf(task, event string) []clickUpDelivery {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []clickUpDelivery
	for _, d := range c.deliveries {
		if d.Task == task && d.Event == event {
			out = append(out, d)
		}
	}
	return out
}

func answerJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if v != nil {
		_ = json.NewEncoder(w).Encode(v)
	}
}

func clickUpRefusal(w http.ResponseWriter, status int, message, code string) {
	answerJSON(w, status, map[string]string{"err": message, "ECODE": code})
}

func (c *standInClickUp) listJSON(id string) map[string]any {
	name := map[string]string{standInList: "Qualification", standInUnseenList: "Unseen"}[id]
	return map[string]any{"id": id, "name": name, "permission_level": "create", "folder": map[string]any{"id": "80", "name": "hidden", "hidden": true},
		"space": map[string]any{"id": standInSpace, "name": "Engineering"}, "statuses": []map[string]any{
			{"status": "to do", "type": "open"}, {"status": "in review", "type": "custom"}, {"status": "blocked", "type": "custom"}, {"status": "complete", "type": "closed"}}}
}

func clickUpStatusType(status string) string {
	switch status {
	case "to do":
		return "open"
	case "complete":
		return "closed"
	}
	return "custom"
}

func (t *clickUpTask) json() map[string]any {
	return map[string]any{"id": t.id, "name": t.name, "description": t.description, "text_content": t.description, "markdown_description": t.description,
		"url": "https://app.clickup.com/t/" + t.id, "status": map[string]any{"status": t.status, "type": clickUpStatusType(t.status)},
		"date_created": strconv.FormatInt(t.created.UnixMilli(), 10), "date_updated": strconv.FormatInt(t.updated.UnixMilli(), 10),
		"assignees": slices.Clone(t.assignees), "list": map[string]any{"id": t.list, "name": "Qualification"}, "tags": []any{}, "priority": nil, "archived": false}
}

func (c *standInClickUp) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	user, known := c.users[r.Header.Get("Authorization")]
	if !known {
		clickUpRefusal(w, 401, "Token invalid", "OAUTH_025")
		return
	}
	var body map[string]any
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body)
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v2/"), "/")
	route := r.Method + " " + parts[0]
	if len(parts) > 2 {
		route += "/" + parts[2]
	}
	switch route {
	case "GET user":
		answerJSON(w, 200, map[string]any{"user": user})
	case "GET team":
		answerJSON(w, 200, map[string]any{"teams": []map[string]any{{"id": standInWorkspace, "name": "Stand-in"}}})
	case "GET team/space":
		answerJSON(w, 200, map[string]any{"spaces": []map[string]any{{"id": standInSpace, "name": "Engineering"}}})
	case "GET space/folder":
		answerJSON(w, 200, map[string]any{"folders": []any{}})
	case "GET space/list":
		lists := []map[string]any{}
		for _, id := range []string{standInList, standInUnseenList} {
			if c.seesList(user, id) {
				lists = append(lists, c.listJSON(id))
			}
		}
		answerJSON(w, 200, map[string]any{"lists": lists})
	case "GET list", "GET list/member", "GET list/task", "POST list/task":
		if !c.seesList(user, parts[1]) {
			clickUpRefusal(w, 401, "Team(s) not authorized", "OAUTH_027")
			return
		}
		c.serveList(w, route, parts[1], user, body)
	case "GET team/webhook", "POST team/webhook", "DELETE webhook":
		c.serveHooks(w, route, parts[1], body)
	case "GET task", "PUT task", "GET task/comment", "POST task/comment":
		task := c.tasks[parts[1]]
		if task == nil || !c.seesList(user, task.list) {
			clickUpRefusal(w, 401, "Team not authorized", "OAUTH_027")
			return
		}
		c.serveTask(w, route, task, user, body)
	default:
		c.unserved = append(c.unserved, r.Method+" "+r.URL.Path)
		clickUpRefusal(w, 404, "Route not found", "APP_001")
	}
}

func (c *standInClickUp) serveList(w http.ResponseWriter, route, list string, user clickUpUser, body map[string]any) {
	switch route {
	case "GET list":
		answerJSON(w, 200, c.listJSON(list))
	case "GET list/member":
		answerJSON(w, 200, map[string]any{"members": []clickUpUser{{ID: 41, Username: "Ploeg"}, {ID: 42, Username: "Robin"}}})
	case "GET list/task":
		open := []map[string]any{}
		for _, id := range slices.Sorted(maps.Keys(c.tasks)) {
			if task := c.tasks[id]; task.list == list && clickUpStatusType(task.status) != "closed" {
				open = append(open, task.json())
			}
		}
		answerJSON(w, 200, map[string]any{"tasks": open, "last_page": true})
	case "POST list/task":
		c.next++
		now := time.Now()
		name, _ := body["name"].(string)
		description, _ := body["markdown_content"].(string)
		task := &clickUpTask{id: fmt.Sprintf("86std%d", c.next), name: name, description: description, status: "to do", list: list, created: now, updated: now}
		c.tasks[task.id] = task
		answerJSON(w, 200, task.json())
	}
}

func (c *standInClickUp) serveHooks(w http.ResponseWriter, route, id string, body map[string]any) {
	switch route {
	case "GET team/webhook":
		out := []map[string]any{}
		for _, h := range c.hooks {
			health := "active"
			if h.suspended {
				health = "suspended"
			}
			out = append(out, map[string]any{"id": h.id, "endpoint": h.endpoint, "events": h.events, "list_id": json.Number(h.list),
				"health": map[string]any{"status": health, "fail_count": h.failCount}})
		}
		answerJSON(w, 200, map[string]any{"webhooks": out})
	case "POST team/webhook":
		c.next++
		h := &clickUpHook{id: fmt.Sprintf("hook-%d", c.next), secret: fmt.Sprintf("STANDINHOOKSECRET%d", c.next)}
		h.endpoint, _ = body["endpoint"].(string)
		h.list = fmt.Sprintf("%.0f", body["list_id"])
		events, _ := body["events"].([]any)
		for _, e := range events {
			h.events = append(h.events, fmt.Sprint(e))
		}
		c.hooks = append(c.hooks, h)
		answerJSON(w, 200, map[string]any{"id": h.id, "webhook": map[string]any{"id": h.id, "endpoint": h.endpoint, "secret": h.secret, "events": h.events}})
	case "DELETE webhook":
		c.hooks = slices.DeleteFunc(c.hooks, func(h *clickUpHook) bool { return h.id == id })
		answerJSON(w, 200, map[string]any{})
	}
}

func (c *standInClickUp) serveTask(w http.ResponseWriter, route string, task *clickUpTask, user clickUpUser, body map[string]any) {
	switch route {
	case "GET task":
		answerJSON(w, 200, task.json())
	case "GET task/comment":
		out := []map[string]any{}
		for i := len(task.comments) - 1; i >= 0; i-- {
			cm := task.comments[i]
			out = append(out, map[string]any{"id": strconv.Itoa(i + 1), "comment_text": cm.text, "user": cm.by, "date": strconv.FormatInt(cm.at.UnixMilli(), 10)})
		}
		answerJSON(w, 200, map[string]any{"comments": out})
	case "POST task/comment":
		text, _ := body["comment_text"].(string)
		task.comments = append(task.comments, clickUpComment{text: text, by: user, at: time.Now()})
		answerJSON(w, 200, map[string]any{"id": strconv.Itoa(len(task.comments))})
	case "PUT task":
		c.changeTask(task, user, body)
		answerJSON(w, 200, task.json())
	}
}

func (c *standInClickUp) changeTask(task *clickUpTask, by clickUpUser, body map[string]any) {
	task.updated = time.Now()
	if status, ok := body["status"].(string); ok && status != task.status {
		before := task.status
		task.status = status
		c.announce(task, by, "taskStatusUpdated", "status", map[string]any{"status": before}, map[string]any{"status": status})
	}
	change, _ := body["assignees"].(map[string]any)
	for _, raw := range anyList(change["add"]) {
		if u, ok := c.userByID(raw); ok && !slices.Contains(task.assignees, u) {
			task.assignees = append(task.assignees, u)
			c.announce(task, by, "taskAssigneeUpdated", "assignee_add", nil, u)
		}
	}
	for _, raw := range anyList(change["rem"]) {
		if u, ok := c.userByID(raw); ok && slices.Contains(task.assignees, u) {
			task.assignees = slices.DeleteFunc(task.assignees, func(a clickUpUser) bool { return a == u })
			c.announce(task, by, "taskAssigneeUpdated", "assignee_rem", u, nil)
		}
	}
}

func anyList(v any) []any {
	out, _ := v.([]any)
	return out
}

func (c *standInClickUp) userByID(raw any) (clickUpUser, bool) {
	id, _ := raw.(float64)
	if int64(id) == 41 {
		return clickUpUser{ID: 41, Username: "Ploeg", Email: "ploeg@example.test"}, true
	}
	for _, u := range c.users {
		if u.ID == int64(id) {
			return u, true
		}
	}
	return clickUpUser{}, false
}

func (c *standInClickUp) announce(task *clickUpTask, by clickUpUser, event, field string, before, after any) {
	c.next++
	for _, h := range c.hooks {
		if h.suspended || !slices.Contains(h.events, event) || (h.list != "" && h.list != task.list) {
			continue
		}
		payload, _ := json.Marshal(map[string]any{"event": event, "task_id": task.id, "webhook_id": h.id, "history_items": []map[string]any{{
			"id": fmt.Sprintf("48000%d", c.next), "type": 1, "date": strconv.FormatInt(time.Now().UnixMilli(), 10), "field": field, "parent_id": task.list,
			"data": map[string]any{}, "source": nil, "user": by, "before": before, "after": after}}})
		c.sending.Add(1)
		go c.deliver(h, event, task.id, payload)
	}
}

func (c *standInClickUp) deliver(h *clickUpHook, event, task string, payload []byte) {
	defer c.sending.Done()
	mac := hmac.New(sha256.New, []byte(h.secret))
	mac.Write(payload)
	signature := hex.EncodeToString(mac.Sum(nil))
	client := &http.Client{Timeout: 7 * time.Second}
	d := clickUpDelivery{Event: event, Task: task}
	for attempt := range clickUpAttempts {
		if attempt > 0 {
			time.Sleep(c.redeliver)
		}
		status := 0
		req, err := http.NewRequest(http.MethodPost, h.endpoint, bytes.NewReader(payload))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Signature", signature)
			if resp, err := client.Do(req); err == nil {
				_ = resp.Body.Close()
				status = resp.StatusCode
			}
		}
		d.Answers = append(d.Answers, status)
		if status >= 200 && status < 300 {
			break
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.deliveries = append(c.deliveries, d)
	last := d.Answers[len(d.Answers)-1]
	if last < 200 || last >= 300 {
		h.failCount++
		h.suspended = h.failCount >= 100 || last == 401 || last == 410
	} else {
		h.failCount = 0
	}
}
