//go:build unix

package worker

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/llmbroker"
)

type keepsAsking struct{ harness.Adapter }

func (a keepsAsking) Run(ctx context.Context, spec harness.TaskSpec, env harness.RunEnv) (harness.OutcomeReport, error) {
	asking, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		for asking.Err() == nil {
			call, giveUp := context.WithTimeout(asking, 50*time.Millisecond)
			_, _ = givesUpAfterCalls{routes: []string{"/chat/completions"}}.Run(call, spec, env)
			giveUp()
		}
	}()
	return a.Adapter.Run(ctx, spec, env)
}

func TestAskingASilentModelAgainIsNoSignOfLife(t *testing.T) {
	answersLate := func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(20 * time.Millisecond)
		answers(w, r)
	}
	for _, c := range []struct {
		name   string
		answer http.HandlerFunc
		want   error
	}{
		{"the model never answers", func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }, harness.ErrIdle},
		{"the model answers every call", answersLate, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				c.answer(w, r)
			}))
			defer gateway.Close()
			env := runEnv(t)
			env.LLM.BaseURL = gateway.URL
			env.IdleTimeout, env.Activity = 600*time.Millisecond, harness.NewActivity()

			_, mintErr, runErr := runAgent(context.Background(), discardLog(), &recordingBroker{key: "sk-real-run-key"},
				keepsAsking{hangingAdapter(t, "exec sleep 2")}, testTaskSpec(), env, llmbroker.MintRequest{RunToken: "abc123def456ff"}, 10*time.Second, KeyIsolationProxy)
			if mintErr != nil {
				t.Fatal(mintErr)
			}
			if !errors.Is(runErr, c.want) {
				t.Fatalf("run error = %v, want %v", runErr, c.want)
			}
		})
	}
}
