package clickup

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const filesHeading = "## Files on the task\n\nPeople attached these files to the task. Agents cannot open them here; a person can say in a comment what one shows, or add it to the Work Item as context.\n\n"

func TestATaskNamesTheFilesPeopleAttached(t *testing.T) {
	many := make([]string, 22)
	for i := range many {
		many[i] = fmt.Sprintf(`{"title":"%d.png"}`, i+1)
	}
	for _, tc := range []struct {
		name, body, want string
	}{
		{"none", `"description":"Fix it","attachments":[]`, "Fix it"},
		{"a screenshot", `"description":"As in the screenshot\n","attachments":[{"title":"checkout.png","extension":"png","url":"https://files.example/checkout.png"}]`,
			"As in the screenshot\n\n" + filesHeading + "- checkout.png"},
		{"only a file, no text", `"attachments":[{"title":"brief.pdf"}]`, filesHeading + "- brief.pdf"},
		{"a deleted file", `"description":"Fix it","attachments":[{"title":"old.png","deleted":true}]`, "Fix it"},
		{"a name over two lines, and none", `"description":"Fix it","attachments":[{"title":"a\n# b.png"},{"title":""}]`,
			"Fix it\n\n" + filesHeading + "- a # b.png\n- a file without a name"},
		{"a long name", `"description":"Fix it","attachments":[{"title":"` + strings.Repeat("é", 130) + `"}]`,
			"Fix it\n\n" + filesHeading + "- " + strings.Repeat("é", 120) + "…"},
		{"a file in a shape Ploeg does not know", `"description":"Fix it","attachments":[{"title":7},{"title":"b.png"}]`,
			"Fix it\n\n" + filesHeading + "- b.png"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := describedAs(t, tc.body); got != tc.want {
				t.Errorf("description = %q\nwant %q", got, tc.want)
			}
		})
	}
	if got := describedAs(t, `"attachments":[`+strings.Join(many, ",")+`]`); !strings.HasSuffix(got, "- 20.png\n- and 2 more") {
		t.Errorf("22 files read %q", got)
	}
}

func TestATaskCarriesItsChecklists(t *testing.T) {
	many := make([]string, 103)
	for i := range many {
		many[i] = fmt.Sprintf(`{"name":"item %d","resolved":false}`, i+1)
	}
	for _, tc := range []struct {
		name, body, want string
	}{
		{"none", `"description":"Fix it","checklists":[]`, "Fix it"},
		{"an empty one", `"description":"Fix it","checklists":[{"name":"Accept when","items":[]}]`, "Fix it"},
		{"open and done items", `"description":"Fix it","checklists":[{"name":"Accept when","items":[{"name":"The total\nis right","resolved":true},{"name":"Mail goes out","resolved":false}]},{"name":"","items":[{"name":"Tell Kim"}]}]`,
			"Fix it\n\n## Checklists on the task\n\nAccept when:\n\n- [x] The total is right\n- [ ] Mail goes out\n\nChecklist:\n\n- [ ] Tell Kim"},
		{"with a file", `"checklists":[{"name":"Accept when","items":[{"name":"It works"}]}],"attachments":[{"title":"a.png"}]`,
			"## Checklists on the task\n\nAccept when:\n\n- [ ] It works\n\n" + filesHeading + "- a.png"},
		{"not a list", `"description":"Fix it","checklists":{"name":"x"}`, "Fix it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := describedAs(t, tc.body); got != tc.want {
				t.Errorf("description = %q\nwant %q", got, tc.want)
			}
		})
	}
	if got := describedAs(t, `"checklists":[{"name":"All","items":[`+strings.Join(many, ",")+`]}]`); !strings.HasSuffix(got, "- [ ] item 100\n- and 3 more") {
		t.Errorf("103 items end in %q", got[len(got)-60:])
	}
}

func describedAs(t *testing.T, fields string) string {
	t.Helper()
	srv, _ := newTaskServer(t, `{"id":"t1","name":"n","list":{"id":"1"},`+fields+`}`)
	p := &Provider{BaseURL: srv.URL, Token: "pk", HC: srv.Client()}
	item, err := p.FetchItem(context.Background(), "t1")
	if err != nil {
		t.Fatal(err)
	}
	return item.Description
}

func TestATaskCarriesTheFieldsPeopleWriteTextIn(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
	}{
		{"none", `"description":"Fix it","custom_fields":[]`, "Fix it"},
		{"acceptance criteria", `"description":"See the field","custom_fields":[{"name":"Acceptance criteria","type":"text","value":"1. It works.\n2. It is tested."},{"name":"Design","type":"url","value":"https://design.example/7"}]`,
			"See the field\n\n## Fields on the task\n\n**Acceptance criteria:**\n\n1. It works.\n2. It is tested.\n\n**Design:**\n\nhttps://design.example/7"},
		{"nobody filled it in", `"description":"Fix it","custom_fields":[{"name":"Acceptance criteria","type":"text"},{"name":"Note","type":"short_text","value":" "}]`, "Fix it"},
		{"amounts, people and contact details", `"description":"Fix it","custom_fields":[{"name":"Rate","type":"currency","value":"95"},{"name":"Client","type":"email","value":"kim@client.example"},{"name":"Owner","type":"users","value":[{"id":1}]}]`, "Fix it"},
		{"hidden from guests", `"description":"Fix it","custom_fields":[{"name":"Internal","type":"text","value":"Do not tell the client","hide_from_guests":true}]`, "Fix it"},
		{"a value in a shape Ploeg does not know", `"description":"Fix it","custom_fields":[{"name":"Odd","type":"text","value":{"a":1}},{"name":"Fine","type":"short_text","value":"yes"}]`,
			"Fix it\n\n## Fields on the task\n\n**Fine:**\n\nyes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := describedAs(t, tc.body); got != tc.want {
				t.Errorf("description = %q\nwant %q", got, tc.want)
			}
		})
	}
}

func TestATaskNamesItsSubtasks(t *testing.T) {
	got := describedAs(t, `"description":"Let people pick a moment","subtasks":[{"id":"a","name":"Morning or\nafternoon","status":{"type":"open"}},{"id":"b","name":"In the mail","status":{"type":"closed"}}]`)
	want := "Let people pick a moment\n\n## Subtasks of the task\n\nEach is a task of its own, which people can hand over separately.\n\n- [ ] Morning or afternoon\n- [x] In the mail"
	if got != want {
		t.Errorf("description = %q\nwant %q", got, want)
	}
}

func TestASubtaskIsBriefedWithTheLargerTaskItBelongsTo(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/task/a":
			fmt.Fprint(w, `{"id":"a","name":"Morning or afternoon","list":{"id":"1"},"parent":"big"}`)
		case "/task/big":
			fmt.Fprint(w, `{"id":"big","name":"Pick a moment","list":{"id":"1"},"description":"People choose when we deliver.","subtasks":[{"id":"a","name":"Morning or afternoon"}]}`)
		case "/task/orphan":
			fmt.Fprint(w, `{"id":"orphan","name":"n","list":{"id":"1"},"description":"Fix it","parent":"gone"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	p := &Provider{BaseURL: srv.URL, Token: "pk", HC: srv.Client()}
	for id, want := range map[string]string{
		"a": "## The larger task this belongs to\n\nThis task is a subtask of \"Pick a moment\". Do only this subtask; the larger task explains it:\n\n" +
			"People choose when we deliver.\n\n## Subtasks of the task\n\nEach is a task of its own, which people can hand over separately.\n\n- [ ] Morning or afternoon",
		"orphan": "Fix it",
	} {
		item, err := p.FetchItem(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if item.Description != want {
			t.Errorf("%s: description = %q\nwant %q", id, item.Description, want)
		}
	}
}
