package clickup

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

func TestParseWebhookStatusChangeCarriesWhoAndWhen(t *testing.T) {
	events, err := post(t, &Provider{}, map[string]any{
		"event": "taskStatusUpdated", "task_id": "abc",
		"history_items": []map[string]any{
			{"field": "assignee_add", "user": map[string]any{"username": "someone"}, "date": "1"},
			{"field": "status", "user": map[string]any{"username": "qa-quinn"}, "date": "1759310400000",
				"before": map[string]any{"status": "in test"}, "after": map[string]any{"status": "in progress"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Kind != provider.TrackerUpdated || events[0].Actor != "qa-quinn" ||
		!events[0].At.Equal(time.UnixMilli(1759310400000).UTC()) {
		t.Fatalf("events = %+v", events)
	}
	events, err = post(t, &Provider{}, map[string]any{"event": "taskUpdated", "task_id": "abc"})
	if err != nil || events[0].Actor != "" || !events[0].At.IsZero() {
		t.Fatalf("a payload without history: %+v, %v", events, err)
	}
}

func TestBoardStatusReadsStatusListAndTags(t *testing.T) {
	var gotPath, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth = r.URL.Path, r.Header.Get("Authorization")
		fmt.Fprint(w, `{"id":"abc","status":{"status":"in test","type":"custom"},"list":{"id":"901"},"tags":[{"name":"bounce:requirement"}]}`)
	}))
	defer srv.Close()
	got, err := (&Provider{BaseURL: srv.URL, Token: "pk_x"}).BoardStatus(context.Background(), "abc")
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/task/abc" || gotAuth != "pk_x" {
		t.Fatalf("request %s auth %q", gotPath, gotAuth)
	}
	want := provider.BoardStatus{Scope: "901", Statuses: []string{"in test"}, Labels: []string{"bounce:requirement"}, Estimates: true}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("status = %+v", got)
	}
}

func TestBoardStatusAndFetchReadTheCreationTimeAndEstimate(t *testing.T) {
	estimate := `3600000`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"id":"abc","date_created":"1759310400000","time_estimate":%s,"status":{"status":"open","type":"open"},"list":{"id":"901"}}`, estimate)
	}))
	defer srv.Close()
	p := &Provider{BaseURL: srv.URL, Token: "pk_x"}
	created := time.UnixMilli(1759310400000).UTC()
	for _, tc := range []struct {
		raw  string
		want *int64
	}{{`3600000`, ptr(int64(3600))}, {`"5400000"`, ptr(int64(5400))}, {`null`, nil}, {`"soon"`, nil}, {`-5`, nil}} {
		estimate = tc.raw
		got, err := p.BoardStatus(context.Background(), "abc")
		if err != nil {
			t.Fatal(err)
		}
		if !got.Created.Equal(created) || !got.Estimates || !reflect.DeepEqual(got.EstimateSeconds, tc.want) {
			t.Errorf("time_estimate %s: created %v, estimates %v, estimate %v; want %v", tc.raw, got.Created, got.Estimates, got.EstimateSeconds, tc.want)
		}
		item, err := p.FetchItem(context.Background(), "abc")
		if err != nil {
			t.Fatal(err)
		}
		if !item.TrackerCreatedAt.Equal(created) || !reflect.DeepEqual(item.EstimateSeconds, tc.want) {
			t.Errorf("time_estimate %s: fetched created %v, estimate %v", tc.raw, item.TrackerCreatedAt, item.EstimateSeconds)
		}
	}
}

func ptr[T any](v T) *T { return &v }

func TestBoardCommentsReadsTextAuthorAndDate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/task/abc/comment" {
			t.Errorf("path %s", r.URL.Path)
		}
		fmt.Fprint(w, `{"comments":[{"comment_text":"bounce:defect login fails","date":"1759310400000","user":{"username":"qa-quinn"}}]}`)
	}))
	defer srv.Close()
	got, err := (&Provider{BaseURL: srv.URL, Token: "pk_x"}).BoardComments(context.Background(), "abc")
	if err != nil {
		t.Fatal(err)
	}
	want := []provider.BoardComment{{Text: "bounce:defect login fails", Author: "qa-quinn", At: time.UnixMilli(1759310400000).UTC()}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("comments = %+v", got)
	}
}

func TestPeopleCommentsLeavesOutPloegAndEarlierComments(t *testing.T) {
	const comments = `{"comments":[
		{"comment_text":"and at 16:00","date":"5000","user":{"id":7,"username":"robin"}},
		{"comment_text":"on Friday","date":"4000","user":{"id":"8","username":"sam"}},
		{"comment_text":"which day?","date":"3000","user":{"id":4242,"username":"Ploeg"}},
		{"comment_text":"noted","date":"3500","user":{"id":9,"username":"Extra-Agent"}},
		{"comment_text":"team note","date":"3600","user":{"id":10,"username":"team-web"}},
		{"comment_text":"asked at the same moment","date":"3000","user":{"id":7,"username":"robin"}},
		{"comment_text":"before the question","date":"2000","user":{"id":7,"username":"robin"}}]}`
	api := func(t *testing.T, user string) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/task/abc/comment":
				_, _ = w.Write([]byte(comments))
			case "/user":
				if user == "" {
					http.Error(w, "unavailable", http.StatusBadGateway)
					return
				}
				_, _ = w.Write([]byte(`{"user":{"id":` + user + `}}`))
			}
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	since := time.UnixMilli(3000).UTC()
	provider := func(url string) *Provider {
		return &Provider{BaseURL: url, Token: "pk_x", Agents: []string{"extra-agent"}, TeamMap: map[string]string{"team-web": "web"}, Log: slog.New(slog.DiscardHandler)}
	}
	assertReplies := func(t *testing.T, p *Provider) {
		t.Helper()
		got, err := p.PeopleComments(context.Background(), "abc", since)
		if err != nil || len(got) != 2 || got[0].Text != "on Friday" || got[0].Author != "sam" || got[1].Text != "and at 16:00" {
			t.Fatalf("PeopleComments = %+v, %v; want the two replies, oldest first", got, err)
		}
	}
	t.Run("the static token's account", func(t *testing.T) {
		assertReplies(t, provider(api(t, "4242").URL))
	})
	t.Run("the connection's own account", func(t *testing.T) {
		p := provider("http://127.0.0.1:1")
		p.Connections = fakeConnections{conn: Connection{ID: "c", Agent: "4242", Token: "pk_c", BaseURL: api(t, "").URL},
			bound: map[string]bool{"901": true}, held: map[string]string{"abc": "901"}}
		assertReplies(t, p)
	})
	t.Run("an account that cannot be read", func(t *testing.T) {
		if got, err := provider(api(t, "").URL).PeopleComments(context.Background(), "abc", since); err == nil {
			t.Fatalf("PeopleComments = %+v without knowing which comments are Ploeg's", got)
		}
	})
}

func TestFetchItemSaysWhenTheTaskWasClosed(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		want time.Time
	}{
		"done, then closed": {`{"id":"abc","date_done":"1759310400000","date_closed":"1759314000000","status":{"status":"closed","type":"closed"}}`, time.UnixMilli(1759314000000).UTC()},
		"done":              {`{"id":"abc","date_done":"1759310400000","date_closed":null,"status":{"status":"complete","type":"done"}}`, time.UnixMilli(1759310400000).UTC()},
		"open again":        {`{"id":"abc","date_done":"1759310400000","date_closed":null,"status":{"status":"to do","type":"open"}}`, time.Time{}},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, tc.body) }))
			defer srv.Close()
			item, err := (&Provider{BaseURL: srv.URL, Token: "pk_x"}).FetchItem(context.Background(), "abc")
			if err != nil || !item.ClosedAt.Equal(tc.want) {
				t.Fatalf("closed at %v, %v; want %v", item.ClosedAt, err, tc.want)
			}
		})
	}
}
