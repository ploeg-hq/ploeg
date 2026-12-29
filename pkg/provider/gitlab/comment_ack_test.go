package gitlab

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestAcknowledgeCommentPutsEyesOnTheNote(t *testing.T) {
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.Method+" "+r.URL.EscapedPath()+"?"+r.URL.RawQuery+" "+r.Header.Get("PRIVATE-TOKEN"))
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(srv.Close)
	p := &Provider{BaseURL: srv.URL + "/", Token: "tok", HC: srv.Client()}

	if err := p.AcknowledgeComment(context.Background(), "acme/webshop", 73, "1801"); err != nil {
		t.Fatal(err)
	}

	if want := []string{"POST /api/v4/projects/acme%2Fwebshop/merge_requests/73/notes/1801/award_emoji?name=eyes tok"}; !slices.Equal(asked, want) {
		t.Errorf("asked GitLab %q, want %q", asked, want)
	}
}

func TestAcknowledgeCommentKnowsAMarkItAlreadyMadeFromARefusal(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		answer string
		says   string
	}{
		"the mark stands already": {http.StatusNotFound, `{"message":"404 Award Emoji Name has already been taken Not Found"}`, ""},
		"the note is gone":        {http.StatusNotFound, `{"message":"404 Not found"}`, "HTTP 404"},
		"the token may not do it": {http.StatusForbidden, `{"message":"403 Forbidden"}`, "HTTP 403"},
	} {
		t.Run(name, func(t *testing.T) {
			p, _ := answeringNotes(t, tc.status, tc.answer)
			err := p.AcknowledgeComment(context.Background(), "acme/webshop", 73, "1801")
			if tc.says == "" && err != nil || tc.says != "" && (err == nil || !strings.Contains(err.Error(), tc.says)) {
				t.Errorf("err = %v, want %q", err, tc.says)
			}
		})
	}
}

func TestAcknowledgeCommentAsksNothingForWhatIsNoNote(t *testing.T) {
	for _, id := range []string{"", "0", "-4", "12/award_emoji", "abc"} {
		p, posted := answeringNotes(t, http.StatusCreated, `{}`)
		if err := p.AcknowledgeComment(context.Background(), "acme/webshop", 73, id); err == nil || len(*posted) != 0 {
			t.Errorf("%q: err = %v, posted %q, want a refusal before a request is spent", id, err, *posted)
		}
	}
}
