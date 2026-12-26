package worker

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
)

func TestAnAnswerMayStartBeforeTheWholeQuestionIsRead(t *testing.T) {
	const firstHalf, secondHalf = `{"model":`, `"m"}`
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer := http.NewResponseController(w)
		_ = answer.EnableFullDuplex()
		_, _ = io.ReadFull(r.Body, make([]byte, len(firstHalf)))
		w.WriteHeader(http.StatusOK)
		_ = answer.Flush()
		rest, _ := io.ReadAll(r.Body)
		_, _ = w.Write(rest)
	}))
	defer gateway.Close()

	observer, err := startLLMObserver(gateway.URL, harness.NewActivity())
	if err != nil {
		t.Fatal(err)
	}
	defer observer.close()
	isolated, err := startLLMKeyProxy(gateway.URL, "sk-real-run-key", harness.NewActivity(), proxyRun{})
	if err != nil {
		t.Fatal(err)
	}
	defer isolated.close()

	for name, proxy := range map[string]*llmKeyProxy{"observed": observer, "isolated key": isolated} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			question, ask := io.Pipe()
			defer context.AfterFunc(ctx, func() { _ = question.CloseWithError(ctx.Err()) })()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, proxy.baseURL+"/chat/completions", question)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+proxy.placeholder)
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
			if failed := proxy.lastCall.failed(); failed.reason != "" {
				t.Fatalf("the model is blamed: %+v", failed)
			}
		})
	}
}
