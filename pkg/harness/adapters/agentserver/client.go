package agentserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	maxResponseBytes = 64 << 20
	eventsPerPage    = 100
	requestTimeout   = 30 * time.Second
)

// client speaks the part of the Agent Server's REST API a Run needs. It never
// uses a proxy from the environment: the server listens on the loopback.
type client struct {
	base string
	key  string
	http *http.Client
}

func newClient(base, key string) *client {
	return &client{base: base, key: key, http: &http.Client{
		Timeout:   requestTimeout,
		Transport: &http.Transport{Proxy: nil},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
}

func (c *client) call(ctx context.Context, method, path string, body, into any) error {
	var payload io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		payload = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, payload)
	if err != nil {
		return err
	}
	req.Header.Set("X-Session-API-Key", c.key)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	if len(b) > maxResponseBytes {
		return fmt.Errorf("%s %s: the answer is larger than %d bytes", method, path, maxResponseBytes)
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s %s: %s: %s", method, path, resp.Status, clip(string(b), 600))
	}
	if into == nil {
		return nil
	}
	if err := json.Unmarshal(b, into); err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	return nil
}

func (c *client) healthy(ctx context.Context) bool {
	return c.call(ctx, http.MethodGet, "/health", nil, nil) == nil
}

func (c *client) version(ctx context.Context) string {
	var info struct {
		Version string `json:"version"`
	}
	if c.call(ctx, http.MethodGet, "/server_info", nil, &info) != nil {
		return ""
	}
	return info.Version
}

func (c *client) start(ctx context.Context, req startRequest) (conversation, error) {
	var conv conversation
	if err := c.call(ctx, http.MethodPost, "/api/conversations", req, &conv); err != nil {
		return conv, err
	}
	if conv.ID == "" {
		return conv, fmt.Errorf("the Agent Server started a conversation without an id")
	}
	return conv, nil
}

func (c *client) conversation(ctx context.Context, id string) (conversation, error) {
	var conv conversation
	err := c.call(ctx, http.MethodGet, "/api/conversations/"+url.PathEscape(id), nil, &conv)
	return conv, err
}

func (c *client) say(ctx context.Context, id, text string) error {
	return c.call(ctx, http.MethodPost, "/api/conversations/"+url.PathEscape(id)+"/events", userMessage(text), nil)
}

func (c *client) pause(ctx context.Context, id string) error {
	return c.call(ctx, http.MethodPost, "/api/conversations/"+url.PathEscape(id)+"/pause", struct{}{}, nil)
}

func (c *client) interrupt(ctx context.Context, id string) error {
	return c.call(ctx, http.MethodPost, "/api/conversations/"+url.PathEscape(id)+"/interrupt", struct{}{}, nil)
}

type eventPage struct {
	Items []event `json:"items"`
	Next  string  `json:"next_page_id"`
}

// events reads one page of the conversation in the order it happened,
// beginning at the event named from, which the page repeats.
func (c *client) events(ctx context.Context, id, from string) (eventPage, error) {
	q := url.Values{"limit": {strconv.Itoa(eventsPerPage)}}
	if from != "" {
		q.Set("page_id", from)
	}
	var page eventPage
	err := c.call(ctx, http.MethodGet, "/api/conversations/"+url.PathEscape(id)+"/events/search?"+q.Encode(), nil, &page)
	return page, err
}

func clip(s string, limit int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > limit {
		return strings.ToValidUTF8(s[:limit], "") + "…"
	}
	return s
}
