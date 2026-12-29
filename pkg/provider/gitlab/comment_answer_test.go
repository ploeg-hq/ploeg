package gitlab

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

var _ provider.CommentAnswerer = (*Provider)(nil)

type answeringDiscussions struct {
	*httptest.Server
	replies []string
	reads   int
	refuses string
}

func newAnsweringDiscussions(t *testing.T, notes ...[]int64) *answeringDiscussions {
	t.Helper()
	gl := &answeringDiscussions{}
	gl.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const base = "/api/v4/projects/acme%2Fwebshop/merge_requests/73/discussions"
		if r.Method == http.MethodGet && r.URL.EscapedPath() == base {
			gl.reads++
			var page, size int
			_, _ = fmt.Sscan(r.URL.Query().Get("page"), &page)
			_, _ = fmt.Sscan(r.URL.Query().Get("per_page"), &size)
			listed := []map[string]any{}
			for i := (page - 1) * size; i < min(page*size, len(notes)); i++ {
				var in []map[string]any
				for _, id := range notes[i] {
					in = append(in, map[string]any{"id": id, "body": "x"})
				}
				listed = append(listed, map[string]any{"id": fmt.Sprintf("d%d", i), "individual_note": len(in) == 1, "notes": in})
			}
			_ = json.NewEncoder(w).Encode(listed)
			return
		}
		discussion, isReply := strings.CutSuffix(strings.TrimPrefix(r.URL.EscapedPath(), base+"/"), "/notes")
		if r.Method != http.MethodPost || !isReply {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if discussion == gl.refuses {
			http.Error(w, `{"message":"403 Forbidden"}`, http.StatusForbidden)
			return
		}
		var sent struct{ Body string }
		_ = json.NewDecoder(r.Body).Decode(&sent)
		gl.replies = append(gl.replies, discussion+": "+sent.Body)
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(gl.Close)
	return gl
}

func (gl *answeringDiscussions) answer(answers ...provider.CommentAnswer) ([]string, error) {
	p := &Provider{BaseURL: gl.URL + "/", Token: "tok", HC: gl.Client()}
	return p.AnswerComments(context.Background(), "acme/webshop", 73, answers)
}

func TestAnswerCommentsRepliesInTheThreadOfEachNote(t *testing.T) {
	gl := newAnsweringDiscussions(t, []int64{10}, []int64{20, 21, 22}, []int64{30})

	answered, err := gl.answer(provider.CommentAnswer{CommentID: "10", Body: "It is 9.50 now."},
		provider.CommentAnswer{CommentID: "21", Body: "Yes.\n/close"}, provider.CommentAnswer{CommentID: "99", Body: "To nobody."})

	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"10", "21"}; !slices.Equal(answered, want) {
		t.Errorf("answered = %q, want %q: a note that is gone is no error", answered, want)
	}
	if len(gl.replies) != 2 || gl.replies[0] != "d0: It is 9.50 now." || !strings.HasPrefix(gl.replies[1], "d1: Yes.") {
		t.Errorf("replies = %q, want one in the discussion of each note", gl.replies)
	}
	if strings.Contains(strings.Join(gl.replies, "\n"), "\n/close") {
		t.Errorf("replies = %q, want no line GitLab runs as a quick action", gl.replies)
	}
}

func TestAnswerCommentsReadsNoFurtherThanTheLastNoteItNeeds(t *testing.T) {
	var notes [][]int64
	for id := range int64(250) {
		notes = append(notes, []int64{id + 1})
	}
	gl := newAnsweringDiscussions(t, notes...)

	answered, err := gl.answer(provider.CommentAnswer{CommentID: "150", Body: "Done."})

	if err != nil || !slices.Equal(answered, []string{"150"}) || !slices.Equal(gl.replies, []string{"d149: Done."}) {
		t.Fatalf("answered = %q (%v), replies = %q, want the note on the second page answered", answered, err, gl.replies)
	}
	if gl.reads != 2 {
		t.Errorf("read %d pages of discussions, want 2", gl.reads)
	}
}

func TestAnswerCommentsNamesWhatGitLabRefusedAndKeepsTheRest(t *testing.T) {
	gl := newAnsweringDiscussions(t, []int64{10}, []int64{20})
	gl.refuses = "d0"

	answered, err := gl.answer(provider.CommentAnswer{CommentID: "10", Body: "One."}, provider.CommentAnswer{CommentID: "20", Body: "Two."})

	if err == nil || !strings.Contains(err.Error(), "note 10") || !strings.Contains(err.Error(), "HTTP 403") {
		t.Errorf("err = %v, want the refused note by its id", err)
	}
	if !slices.Equal(answered, []string{"20"}) {
		t.Errorf("answered = %q, want the other note answered all the same", answered)
	}
}
