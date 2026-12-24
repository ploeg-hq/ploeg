package clickup

import (
	"context"
	"fmt"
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
