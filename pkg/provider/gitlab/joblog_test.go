package gitlab

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

var _ provider.CIJobLogReader = (*Provider)(nil)

const styleJobLog = "2026-12-25T01:02:00.000001Z 01O section_start:1:step_script\r\x1b[0K\x1b[36;1mExecuting \"step_script\"\x1b[0;m\r\n" +
	"2026-12-25T01:02:15.770169Z 01O   .........\n" +
	"2026-12-25T01:02:15.770173Z 01O   .........\n" +
	"2026-12-25T01:02:15.770175Z 01O   .........\n" +
	"2026-12-25T01:02:15.900000Z 01O checking 10%\rchecking 100%\n" +
	"2026-12-25T01:02:16.270823Z 01O   \x1b[31m⨯\x1b[0m app/Limit.php  single_blank_line_at_eof\n" +
	"2026-12-25T01:02:16.339685Z 00O section_end:2:step_script\r\x1b[0K\n" +
	"2026-12-25T01:02:16.341095Z 00O+\x1b[36;1mCleaning up project directory\x1b[0;m\n"

func TestAJobLogEndsWhereItsScriptEndedAndReadsAsPlainText(t *testing.T) {
	var path, token string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, token = r.URL.EscapedPath(), r.Header.Get("PRIVATE-TOKEN")
		_, _ = w.Write([]byte(styleJobLog))
	}))
	defer srv.Close()
	p := &Provider{BaseURL: srv.URL, Token: "reader"}

	got, err := p.CIJobLog(context.Background(), "acme/team/app", provider.CommitCheck{Context: "style", TargetURL: "https://gitlab.example/acme/team/app/-/jobs/42"}, 4096)

	if err != nil || path != "/api/v4/projects/acme%2Fteam%2Fapp/jobs/42/trace" || token != "reader" {
		t.Fatalf("read %q with %q: %v", path, token, err)
	}
	want := "Executing \"step_script\"\n  .........\n(the line above 2 more times)\nchecking 100%\n  ⨯ app/Limit.php  single_blank_line_at_eof"
	if got != want {
		t.Fatalf("log = %q\nwant  %q", got, want)
	}
}

func TestALongJobLogKeepsItsLastWholeLines(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for range 40000 {
			_, _ = w.Write([]byte("a test passed\nanother test passed\n"))
		}
		_, _ = w.Write([]byte("Tests: 1 failed\n"))
	}))
	defer srv.Close()

	got, err := (&Provider{BaseURL: srv.URL}).CIJobLog(context.Background(), "acme/app", provider.CommitCheck{TargetURL: srv.URL + "/acme/app/-/jobs/7"}, 100)

	if err != nil || len(got) > 100 || !strings.HasSuffix(got, "\nTests: 1 failed") {
		t.Fatalf("log = %q, %v", got, err)
	}
	if first, _, _ := strings.Cut(got, "\n"); first != "a test passed" && first != "another test passed" {
		t.Fatalf("the log starts in the middle of a line: %q", first)
	}
}

func TestACheckWithoutAGitLabJobHasNoLogAndAnUnreadableOneIsAnError(t *testing.T) {
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked++
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()
	p := &Provider{BaseURL: srv.URL}

	for _, target := range []string{"", "https://scanner.example/report/7", srv.URL + "/acme/app/-/pipelines/9"} {
		if got, err := p.CIJobLog(context.Background(), "acme/app", provider.CommitCheck{TargetURL: target}, 100); got != "" || err != nil {
			t.Errorf("%q: log = %q, %v", target, got, err)
		}
	}
	if asked != 0 {
		t.Fatalf("GitLab was asked %d times for a job it does not have", asked)
	}
	if _, err := p.CIJobLog(context.Background(), "acme/app", provider.CommitCheck{TargetURL: srv.URL + "/acme/app/-/jobs/7"}, 100); err == nil {
		t.Fatal("a refused log read is no error")
	}
}

func TestTheTokenDoesNotFollowALogToTheObjectStorage(t *testing.T) {
	leaked := "unread"
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked = r.Header.Get("PRIVATE-TOKEN")
		_, _ = w.Write([]byte("Tests: 1 failed\n"))
	}))
	defer storage.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, storage.URL+"/job.log", http.StatusFound)
	}))
	defer srv.Close()

	got, err := (&Provider{BaseURL: srv.URL, Token: "reader"}).CIJobLog(context.Background(), "acme/app", provider.CommitCheck{TargetURL: srv.URL + "/acme/app/-/jobs/7"}, 100)

	if err != nil || got != "Tests: 1 failed" || leaked != "" {
		t.Fatalf("log = %q, %v; the storage saw the token %q", got, err, leaked)
	}
}
