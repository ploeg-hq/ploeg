package computertunnel

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/gatewaycontract"
)

var ticket = strings.Repeat("a1", 32)

func tunnelTo(t *testing.T, relay http.HandlerFunc, path, family string) *httptest.Server {
	t.Helper()
	upstream := httptest.NewServer(relay)
	t.Cleanup(upstream.Close)
	cfg, err := ParseConfig(upstream.URL+path, ticket)
	if err != nil {
		t.Fatal(err)
	}
	tunnel := httptest.NewServer(Handler(cfg, family, Transport()))
	t.Cleanup(tunnel.Close)
	return tunnel
}

func TestARequestReachesTheRelayUnchangedWithTheTicket(t *testing.T) {
	var got *http.Request
	var body string
	tunnel := tunnelTo(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		got, body = r, string(raw)
		w.Header().Set("Location", "/elsewhere")
		w.WriteHeader(http.StatusFound)
	}, "/api/relay/", "forge")
	req, _ := http.NewRequest(http.MethodPost, tunnel.URL+"/acme/widgets.git/a%2Fb/%2e%2e/c?service=git-upload-pack", strings.NewReader("pack"))
	req.Header.Set("Authorization", "Basic abc")
	req.Header.Set(gatewaycontract.TicketHeader, "one the pod made up")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Errorf("the pod got %d, want the relay's own answer", resp.StatusCode)
	}
	if got.RequestURI != "/api/relay/forge/acme/widgets.git/a%2Fb/%2e%2e/c?service=git-upload-pack" || got.Method != http.MethodPost || body != "pack" {
		t.Errorf("the relay got %s %s with body %q", got.Method, got.RequestURI, body)
	}
	if v := got.Header.Values(gatewaycontract.TicketHeader); len(v) != 1 || v[0] != ticket {
		t.Errorf("the relay got the ticket %v", v)
	}
	if got.Header.Get("Authorization") != "Basic abc" || got.Header.Get("X-Forwarded-For") != "" {
		t.Errorf("the relay got the headers %v", got.Header)
	}
}

func TestARelayMayStandAtTheRootOfItsHost(t *testing.T) {
	var got string
	tunnel := tunnelTo(t, func(_ http.ResponseWriter, r *http.Request) { got = r.RequestURI }, "", "ploegd")
	resp, err := http.Post(tunnel.URL+"/api/v1/claim", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || got != "/ploegd/api/v1/claim" {
		t.Errorf("%d at %q", resp.StatusCode, got)
	}
}

func TestAnAnswerStreamsWhileItIsMade(t *testing.T) {
	next := make(chan struct{})
	tunnel := tunnelTo(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: one\n")
		w.(http.Flusher).Flush()
		<-next
		_, _ = io.WriteString(w, "data: two\n")
	}, "/api/relay", "model")
	resp, err := http.Post(tunnel.URL+"/v1/chat/completions", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	lines := bufio.NewReader(resp.Body)
	if line, _ := lines.ReadString('\n'); line != "data: one\n" {
		t.Fatalf("first line %q", line)
	}
	close(next)
	if line, _ := lines.ReadString('\n'); line != "data: two\n" {
		t.Fatalf("second line %q", line)
	}
}

func TestAnAnswerMayStartBeforeTheWholeQuestionIsRead(t *testing.T) {
	const firstHalf, secondHalf = `{"model":`, `"m"}`
	tunnel := tunnelTo(t, func(w http.ResponseWriter, r *http.Request) {
		answer := http.NewResponseController(w)
		_ = answer.EnableFullDuplex()
		_, _ = io.ReadFull(r.Body, make([]byte, len(firstHalf)))
		w.WriteHeader(http.StatusOK)
		_ = answer.Flush()
		rest, _ := io.ReadAll(r.Body)
		_, _ = w.Write(rest)
	}, "/api/relay", "model")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	question, ask := io.Pipe()
	defer context.AfterFunc(ctx, func() { _ = question.CloseWithError(ctx.Err()) })()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tunnel.URL+"/v1/chat/completions", question)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = io.WriteString(ask, firstHalf) }()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("the answer did not start: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	go func() {
		_, _ = io.WriteString(ask, secondHalf)
		_ = ask.Close()
	}()
	if got, err := io.ReadAll(resp.Body); err != nil || string(got) != secondHalf {
		t.Fatalf("answer = %q, %v, want %q", got, err, secondHalf)
	}
}

func TestAnUnreachableRelayIsARefusalThePodUnderstands(t *testing.T) {
	cfg, err := ParseConfig("http://127.0.0.1:1", ticket)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	Handler(cfg, "ploegd", Transport()).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/claim", nil))
	if w.Code != http.StatusBadGateway || w.Header().Get(gatewaycontract.RefusalHeader) != gatewaycontract.RefusedUnavailable {
		t.Errorf("%d %v", w.Code, w.Header())
	}
}

func TestATicketTravelsOnlyOverTLSOrWithinThisComputer(t *testing.T) {
	for relay, ok := range map[string]bool{
		"https://work.example/api/relay":       true,
		"http://host.docker.internal:3000/api": true,
		"http://work.example/api/relay":        false,
		"https://user:secret@work.example":     false,
		"https://work.example/?a=b":            false,
		"ftp://work.example":                   false,
		"":                                     false,
	} {
		if _, err := ParseConfig(relay, ticket); (err == nil) != ok {
			t.Errorf("ParseConfig(%q) = %v", relay, err)
		}
	}
	for _, bad := range []string{"", "abc", strings.Repeat("A1", 32)} {
		if _, err := ParseConfig("https://work.example", bad); err == nil || (bad != "" && strings.Contains(err.Error(), bad)) {
			t.Errorf("ticket %q: %v", bad, err)
		}
	}
}

func TestServeStopsWithItsContextAndRefusesAPortInUse(t *testing.T) {
	cfg, err := ParseConfig("http://127.0.0.1:1", ticket)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Ports = []Port{{"127.0.0.1:0", "ploegd"}, {"127.0.0.1:0", "forge"}}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := Serve(ctx, cfg); err != nil {
		t.Errorf("a stopped tunnel: %v", err)
	}
	busy := httptest.NewServer(http.NotFoundHandler())
	defer busy.Close()
	cfg.Ports = []Port{{busy.Listener.Addr().String(), "ploegd"}}
	if err := Serve(context.Background(), cfg); err == nil {
		t.Error("a port in use starts a tunnel that serves nothing")
	}
}
