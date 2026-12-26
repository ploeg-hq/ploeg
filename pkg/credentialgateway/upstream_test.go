package credentialgateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/gatewaycontract"
)

func TestTheModelMayAnswerBeforeTheWholeQuestionIsRead(t *testing.T) {
	const firstHalf, secondHalf = `{"model":`, `"m"}`
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer := http.NewResponseController(w)
		_ = answer.EnableFullDuplex()
		_, _ = io.ReadFull(r.Body, make([]byte, len(firstHalf)))
		w.WriteHeader(http.StatusOK)
		_ = answer.Flush()
		rest, _ := io.ReadAll(r.Body)
		_, _ = w.Write(rest)
	}))
	defer model.Close()
	upstream, err := newModelUpstream(model.URL)
	if err != nil {
		t.Fatal(err)
	}
	run := Run{Grant: gatewaycontract.Grant{ModelKey: realModelKey}}
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstream.Serve(&recorder{ResponseWriter: w, status: http.StatusOK}, r, run)
	}))
	defer gateway.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	question, ask := io.Pipe()
	defer context.AfterFunc(ctx, func() { _ = question.CloseWithError(ctx.Err()) })()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, gateway.URL+"/v1/chat/completions", question)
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
	got, err := io.ReadAll(resp.Body)
	if err != nil || string(got) != secondHalf {
		t.Fatalf("answer = %q, %v, want %q", got, err, secondHalf)
	}
}
