package worker

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/harness"
)

const (
	jsonBody = "application/json"
	formBody = "application/x-www-form-urlencoded"
)

func startGitLabProxy(t *testing.T, forge string, access forgeAccess) *forgeTokenProxy {
	t.Helper()
	return startTestForgeProxyFor(t, harness.RepoRef{Forge: harness.ForgeGitLab, ForgeURL: forge, Owner: "group/sub", Name: "example"}, access)
}

func sendText(t *testing.T, p *forgeTokenProxy, method, path, contentType, body string) int {
	t.Helper()
	header := http.Header{"Private-Token": {p.placeholder}}
	if contentType != "" {
		header.Set("Content-Type", contentType)
	}
	return sendBody(t, p, method, path, header, strings.NewReader(body))
}

func TestForgeProxyRefusesGitLabTextThatHoldsAQuickAction(t *testing.T) {
	const merges = "/api/v4/projects/group%2Fsub%2Fexample/merge_requests"
	for _, c := range []struct{ name, method, path, contentType, body string }{
		{"a note", http.MethodPost, merges + "/3/notes", jsonBody, `{"body":"Done.\n/approve"}`},
		{"a note as a form", http.MethodPost, merges + "/3/notes", formBody, url.Values{"body": {"Done.\r\n/close"}}.Encode()},
		{"a note in the query", http.MethodPost, merges + "/3/notes?body=%2Fclose", "", ""},
		{"a new merge request", http.MethodPost, merges, jsonBody + "; charset=utf-8", `{"source_branch":"agent/vik-7","target_branch":"main","title":"x","description":"/target_branch release"}`},
		{"an edited merge request", http.MethodPut, merges + "/3", jsonBody, `{"description":"/close"}`},
		{"a repeated key", http.MethodPost, merges + "/3/notes", jsonBody, `{"body":"/close","body":"Done."}`},
		{"a nested value", http.MethodPost, merges + "/3/notes", jsonBody, `{"body":["Done.",{"x":"/close"}]}`},
		{"consent to merge", http.MethodPost, merges + "/3/notes", jsonBody, `{"body":"Done.","merge_request_diff_head_sha":"abc"}`},
	} {
		for role, access := range map[string]forgeAccess{"writer": forgeWriter, "reader": forgeReader} {
			if access == forgeReader && !strings.Contains(c.path, "/notes") {
				continue
			}
			forge, seen := fakeForge(t)
			p := startGitLabProxy(t, forge.URL, access)
			if status := sendText(t, p, c.method, c.path, c.contentType, c.body); status != http.StatusForbidden {
				t.Errorf("%s by a %s: status %d, want 403", c.name, role, status)
			}
			if seen.count() != 0 {
				t.Errorf("%s by a %s reached the forge", c.name, role)
			}
		}
	}
}

func TestForgeProxyRefusesAGitLabWriteItCannotRead(t *testing.T) {
	const notes = "/api/v4/projects/group%2Fsub%2Fexample/merge_requests/3/notes"
	for _, c := range []struct{ name, contentType, body string }{
		{"no content type", "", `{"body":"Done."}`},
		{"multipart", "multipart/form-data; boundary=x", "--x\r\nContent-Disposition: form-data; name=\"body\"\r\n\r\n/close\r\n--x--\r\n"},
		{"broken JSON", jsonBody, `{"body":"Done."} /* {"body":"/close"} */`},
		{"broken form", formBody, "body=Done.;body=%2Fclose"},
		{"another type", "text/plain", "/close"},
	} {
		forge, seen := fakeForge(t)
		p := startGitLabProxy(t, forge.URL, forgeWriter)
		if status := sendText(t, p, http.MethodPost, notes, c.contentType, c.body); status != http.StatusForbidden {
			t.Errorf("%s: status %d, want 403", c.name, status)
		}
		if seen.count() != 0 {
			t.Errorf("%s reached the forge", c.name)
		}
	}
}

func TestForgeProxyForwardsOrdinaryGitLabText(t *testing.T) {
	const merges = "/api/v4/projects/group%2Fsub%2Fexample/merge_requests"
	const description = "Reads /etc/hosts.\n\n/usr/bin/env is used and `/close` is not.\n"
	forge, seen := bodyRecordingForge(t)
	p := startGitLabProxy(t, forge.URL, forgeWriter)
	for _, c := range []struct{ name, contentType, body string }{
		{"JSON", jsonBody, `{"source_branch":"agent/vik-7","target_branch":"main","title":"x","labels":["a"],"squash":true,"description":"Reads /etc/hosts.\n\n/usr/bin/env is used."}`},
		{"a form", formBody, url.Values{"source_branch": {writerBranch}, "title": {"x"}, "description": {description}}.Encode()},
	} {
		if status := sendText(t, p, http.MethodPost, merges, c.contentType, c.body); status != http.StatusOK {
			t.Errorf("%s: status %d, want it forwarded", c.name, status)
		}
		if got := seen.received(); len(got) == 0 || got[len(got)-1] != c.body {
			t.Errorf("%s: the forge received %q, want the body unchanged", c.name, got)
		}
	}
}

func TestForgeProxyLeavesSlashLinesToForgesThatDoNotRunThem(t *testing.T) {
	forge, seen := bodyRecordingForge(t)
	p := startTestForgeProxy(t, harness.RepoRef{ForgeURL: forge.URL, Owner: "webgrip", Name: "example"})
	header := http.Header{"Authorization": {"token " + p.placeholder}, "Content-Type": {jsonBody}}
	if status := sendBody(t, p, http.MethodPost, "/api/v1/repos/webgrip/example/pulls", header, strings.NewReader(`{"body":"/close"}`)); status != http.StatusOK {
		t.Fatalf("status %d, want the Forgejo request forwarded", status)
	}
	if len(seen.received()) != 1 {
		t.Fatal("the Forgejo request did not reach the forge")
	}
}
