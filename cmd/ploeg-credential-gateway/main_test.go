package main

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/credentialgateway"
	"github.com/ploeg-hq/ploeg/pkg/kubeauth"
)

type noPods struct{}

func (noPods) PodsAt(context.Context, string, string, string) ([]kubeauth.Pod, error) {
	return nil, nil
}

func localListener(t *testing.T, handler http.Handler) openListener {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return openListener{l, handler}
}

func TestAStoppingGatewayFinishesTheAnswerItIsCarrying(t *testing.T) {
	ploegd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer ploegd.Close()
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("token"), 0o600); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	g, err := credentialgateway.New(credentialgateway.Config{Namespace: "runs", PloegdURL: ploegd.URL, TokenFile: tokenFile,
		Bootstraps: map[string]string{"a--b": "c"}, Pods: noPods{}, Log: log})
	if err != nil {
		t.Fatal(err)
	}
	thinking, answer := make(chan struct{}), make(chan struct{})
	slow := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(thinking)
		<-answer
		_, _ = io.WriteString(w, "the answer")
	})
	quick := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	busy, unused := localListener(t, slow), localListener(t, quick)
	model, idle := busy.Addr().String(), unused.Addr().String()

	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	served := make(chan error, 1)
	go func() {
		served <- serve(ctx, log, g, []openListener{busy, unused}, time.Minute)
	}()

	type result struct {
		body string
		err  error
	}
	got := make(chan result, 1)
	go func() {
		resp, err := http.Post("http://"+model, "application/json", nil)
		if err != nil {
			got <- result{err: err}
			return
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		got <- result{string(body), err}
	}()
	select {
	case <-thinking:
	case r := <-got:
		t.Fatalf("the request ended before the model answered: %q, %v", r.body, r.err)
	}
	stop()

	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		conn, err := net.DialTimeout("tcp", idle, time.Second)
		if err != nil {
			break
		}
		conn.Close()
		if time.Now().After(deadline) {
			t.Fatal("a listener without work kept taking new requests while another one drained")
		}
	}
	select {
	case err := <-served:
		t.Fatalf("the gateway stopped with a request open: %v", err)
	default:
	}
	close(answer)
	if r := <-got; r.err != nil || r.body != "the answer" {
		t.Fatalf("the open request got %q, %v", r.body, r.err)
	}
	if err := <-served; err != nil {
		t.Fatal(err)
	}
}

func TestAGatewayThatCannotHaveOneOfItsPortsLetsGoOfTheOthers(t *testing.T) {
	taken, free := localListener(t, nil), localListener(t, nil)
	defer taken.Close()
	other := free.Addr().String()
	free.Close()
	if _, err := open([]listener{{other, nil}, {taken.Addr().String(), nil}}); err == nil {
		t.Fatal("a gateway without one of its ports started")
	}
	if conn, err := net.DialTimeout("tcp", other, time.Second); err == nil {
		conn.Close()
		t.Fatal("a gateway that did not start still holds a port")
	}
}

func TestTheGatewayPodMayLiveAsLongAsItsDrainTakes(t *testing.T) {
	if drainFor < 10*time.Minute {
		t.Fatalf("the drain is %s: a model may take ten minutes over one answer", drainFor)
	}
	chart, err := os.ReadFile("../../ops/helm/ploeg/templates/credential-gateway.yaml")
	if err != nil {
		t.Fatal(err)
	}
	seconds := func(pattern string) time.Duration {
		m := regexp.MustCompile(pattern).FindSubmatch(chart)
		if m == nil {
			t.Fatalf("the gateway's template has no %s", pattern)
		}
		n, _ := strconv.Atoi(string(m[1]))
		return time.Duration(n) * time.Second
	}
	const lastAuditBatch = 5 * time.Second
	grace, pause := seconds(`terminationGracePeriodSeconds: (\d+)`), seconds(`preStop:\s+sleep:\s+seconds: (\d+)`)
	if grace < pause+drainFor+lastAuditBatch {
		t.Fatalf("Kubernetes kills the pod after %s, before its pause of %s and drain of %s end", grace, pause, drainFor)
	}
}
