package gitlab

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

var _ provider.ReviewThreadReader = (*Provider)(nil)

func TestReviewThreads_ReadsEveryPageAndLeavesOutWhatNobodyCanResolve(t *testing.T) {
	const note = `{"id":%d,"body":%q,"resolvable":%t,"resolved":%t,"system":%t,"author":{"username":%q},"position":{"new_path":"src/a.go","new_line":12}}`
	thread := `{"id":"t1","notes":[` + fmt.Sprintf(note, 1, "Off by one", true, true, false, "review-bot") + `,` +
		fmt.Sprintf(note, 2, "changed this line", false, false, true, "noor") + `,` + fmt.Sprintf(note, 3, "Fixed", true, true, false, "noor") + `]}`
	comment := `{"id":"c","notes":[{"id":4,"body":"Nice","resolvable":false,"author":{"username":"sam"}}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.EscapedPath() != closedProject+"/386/discussions":
			http.NotFound(w, r)
		case r.URL.Query().Get("page") == "2":
			fmt.Fprint(w, `[{"id":"t2","notes":[{"id":9,"body":"Why?","resolvable":true,"resolved":false,"author":{"username":"sam"}}]}]`)
		default:
			fmt.Fprint(w, "["+thread+strings.Repeat(","+comment, notesPerPage-1)+"]")
		}
	}))
	defer srv.Close()
	got, err := (&Provider{BaseURL: srv.URL, Token: "tok"}).ReviewThreads(context.Background(), "acme/internal/widgets", 386)
	if err != nil {
		t.Fatal(err)
	}
	page := srv.URL + "/acme/internal/widgets/-/merge_requests/386#note_"
	want := []provider.ReviewThread{
		{ID: "t1", URL: page + "1", Place: "src/a.go, line 12", Resolved: true,
			Comments: []provider.ThreadComment{{Author: "review-bot", Body: "Off by one"}, {Author: "noor", Body: "Fixed"}}},
		{ID: "t2", URL: page + "9", Comments: []provider.ThreadComment{{Author: "sam", Body: "Why?"}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("threads = %+v, want %+v", got, want)
	}
	if _, err := (&Provider{BaseURL: srv.URL, Token: "tok"}).ReviewThreads(context.Background(), "acme/internal/widgets", 387); err == nil {
		t.Error("threads that cannot be read are no empty list")
	}
}

func TestAMergeRequestSummarySaysWhenItLastChanged(t *testing.T) {
	if got := (mergeRequestSummary{UpdatedAt: "2026-05-04T14:00:00.000+02:00"}).summary().UpdatedAt; !got.Equal(time.Date(2026, 5, 4, 12, 0, 0, 0, time.UTC)) {
		t.Errorf("updated at %s", got)
	}
}
