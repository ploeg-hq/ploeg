package worker

import (
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/harness"
)

func gitlabSpec(role string) harness.TaskSpec {
	spec := specFor(testCfg("main"), testItem(), "agent/vik-585", "ploeg-abc123def456")
	spec.Role = role
	spec.Repo = harness.RepoRef{
		Forge:      harness.ForgeGitLab,
		ForgeURL:   "https://gitlab.com",
		Owner:      "acme",
		Name:       "internal/widgets",
		BaseBranch: "main",
	}
	return spec
}

func TestComposePrompt_GitLabWriterOpensAMergeRequest(t *testing.T) {
	task := ComposePrompt(gitlabSpec("builder"), true, "", true)

	for _, want := range []string{
		"open a merge request",
		"https://gitlab.com/api/v4/projects/acme%2Finternal%2Fwidgets/merge_requests",
		"PRIVATE-TOKEN",
		"Do NOT merge the merge request",
	} {
		if !strings.Contains(task, want) {
			t.Errorf("GitLab writer prompt missing %q:\n%s", want, task)
		}
	}
	for _, reject := range []string{"Forgejo", "/api/v1/repos/", "pull request"} {
		if strings.Contains(task, reject) {
			t.Errorf("GitLab writer prompt still says %q:\n%s", reject, task)
		}
	}
}

func TestComposePrompt_AWriterOpensWorkAPersonCanMerge(t *testing.T) {
	github := gitlabSpec("builder")
	github.Repo.Forge, github.Repo.ForgeURL = harness.ForgeGitHub, "https://github.com"
	for name, spec := range map[string]harness.TaskSpec{
		"GitLab": gitlabSpec("builder"), "GitHub": github, "Forgejo": roleSpec("builder", nil),
	} {
		t.Run(name, func(t *testing.T) {
			if task := ComposePrompt(spec, true, "", true); !strings.Contains(task, "ready for review, not as a draft, unless the repository's own") {
				t.Errorf("the prompt does not say that nobody can merge a draft:\n%s", task)
			}
		})
	}
}

func TestComposePrompt_AWriterOffersAVersionAsADraft(t *testing.T) {
	github := gitlabSpec("builder")
	github.Repo.Forge, github.Repo.ForgeURL = harness.ForgeGitHub, "https://github.com"
	for name, tc := range map[string]struct {
		spec harness.TaskSpec
		want string
	}{
		"GitLab":  {gitlabSpec("builder"), `start its title with "Draft: "`},
		"GitHub":  {github, `send "draft": true`},
		"Forgejo": {roleSpec("builder", nil), `start its title with "WIP: "`},
	} {
		t.Run(name, func(t *testing.T) {
			tc.spec.OpensDraft = true
			task := ComposePrompt(tc.spec, true, "", true)
			for _, want := range []string{"Open it as a draft: " + tc.want, "a person chooses which version to go"} {
				if !strings.Contains(task, want) {
					t.Errorf("the prompt misses %q:\n%s", want, task)
				}
			}
			if strings.Contains(task, "not as a draft") {
				t.Errorf("the prompt asks for a draft and for none:\n%s", task)
			}
			if later := ComposePrompt(tc.spec, true, "https://forge.example.org/acme/widgets/pulls/7", true); strings.Contains(later, "Open it as a draft") {
				t.Errorf("a pull request that exists is opened again:\n%s", later)
			}
		})
	}
}

func TestComposePrompt_ForgejoWriterUnchanged(t *testing.T) {
	task := ComposePrompt(roleSpec("builder", nil), true, "", true)

	for _, want := range []string{
		"open a pull request",
		"via the Forgejo API",
		"/api/v1/repos/webgrip/ploeg/pulls",
		"authenticated as agent-builder",
		"Do NOT merge the pull request",
	} {
		if !strings.Contains(task, want) {
			t.Errorf("Forgejo writer prompt missing %q:\n%s", want, task)
		}
	}
	if strings.Contains(task, "merge request") {
		t.Errorf("Forgejo writer prompt leaked GitLab vocabulary:\n%s", task)
	}
}

func TestComposePrompt_AWriterIsToldWhereItsForgeTokenIsOnEveryForge(t *testing.T) {
	for forge, header := range map[string]string{
		harness.ForgeForgejo: "Authorization: token $AGENT_BUILDER_TOKEN",
		harness.ForgeGitLab:  "PRIVATE-TOKEN",
		harness.ForgeGitHub:  "Authorization: Bearer",
	} {
		t.Run(forge, func(t *testing.T) {
			spec := gitlabSpec("builder")
			spec.Repo = harness.RepoRef{Forge: forge, ForgeURL: "https://forge.example", Owner: "acme", Name: "widgets", BaseBranch: "main"}
			task := ComposePrompt(spec, true, "", true)
			for _, want := range []string{"AGENT_BUILDER_TOKEN", header} {
				if !strings.Contains(task, want) {
					t.Errorf("the writer prompt never says %q, so an agent has to search for its credential:\n%s", want, task)
				}
			}
		})
	}
}

func TestComposePrompt_GitLabReaderUsesMergeRequestVocabulary(t *testing.T) {
	task := ComposePrompt(gitlabSpec("reviewer"), false, "https://gitlab.com/acme/internal/widgets/-/merge_requests/4", true)

	for _, want := range []string{
		"Do not open, update, comment on, or merge a merge request",
		"posted as a comment on this merge request",
		"-/merge_requests/4",
	} {
		if !strings.Contains(task, want) {
			t.Errorf("GitLab reader prompt missing %q:\n%s", want, task)
		}
	}
	if strings.Contains(task, "pull request") {
		t.Errorf("GitLab reader prompt still says pull request:\n%s", task)
	}
}

func TestComposePrompt_GitLabWriterUpdatesExistingMR(t *testing.T) {
	pr := "https://gitlab.com/acme/internal/widgets/-/merge_requests/4"
	task := ComposePrompt(gitlabSpec("builder"), true, pr, true)

	for _, want := range []string{
		"A merge request is ALREADY OPEN on this branch: " + pr,
		"Do NOT open a second merge request",
	} {
		if !strings.Contains(task, want) {
			t.Errorf("GitLab update-existing prompt missing %q:\n%s", want, task)
		}
	}
}

func TestComposePrompt_AReworkingWriterKeepsTheTextAPersonMergesOnTrue(t *testing.T) {
	for _, c := range []struct {
		spec harness.TaskSpec
		pr   string
		want []string
	}{
		{gitlabSpec("builder"), "https://gitlab.com/acme/internal/widgets/-/merge_requests/4",
			[]string{"title and the description of that merge request", "PUT\n", "/api/v4/projects/acme%2Finternal%2Fwidgets/merge_requests/4\n"}},
		{githubSpec("builder"), "https://github.com/acme/widgets/pull/9",
			[]string{"title and the description of that pull request", "PATCH\n", "https://api.github.com/repos/acme/widgets/pulls/9 with title and body"}},
		{roleSpec("builder", nil), "https://forgejo.example/webgrip/ploeg/pulls/7",
			[]string{"title and the description of that pull request", "PATCH\n", "/api/v1/repos/webgrip/ploeg/pulls/7 with title and body"}},
	} {
		task := ComposePrompt(c.spec, true, c.pr, true)
		for _, want := range append(c.want, "because the request\n  changed", "in it, and what a person added", "starts with \"Draft:\" or \"WIP:\", leave that there", "Never add it yourself") {
			if !strings.Contains(task, want) {
				t.Errorf("rework prompt for %s missing %q:\n%s", c.pr, want, task)
			}
		}
		if first := ComposePrompt(c.spec, true, "", true); strings.Contains(first, "what a person added") {
			t.Errorf("a writer without an open pull request is told to rewrite one:\n%s", first)
		}
	}
}

func TestComposePrompt_AReworkingWriterIsToldWhereTheReviewersCommentsAre(t *testing.T) {
	for _, c := range []struct {
		spec harness.TaskSpec
		pr   string
		want []string
	}{
		{gitlabSpec("builder"), "https://gitlab.com/acme/internal/widgets/-/merge_requests/4",
			[]string{"/api/v4/projects/acme%2Finternal%2Fwidgets/merge_requests/4/notes", "PRIVATE-TOKEN", `Leave out a note with "resolved": true`}},
		{githubSpec("builder"), "https://github.com/acme/widgets/pull/9",
			[]string{"https://api.github.com/repos/acme/widgets/pulls/9/comments", "pulls/9/reviews", "Authorization: Bearer"}},
		{roleSpec("builder", nil), "https://forgejo.example/webgrip/ploeg/pulls/7",
			[]string{"/pulls/7/reviews", "/pulls/7/reviews/<id>/comments", `Leave out a comment whose "resolver" names someone`}},
	} {
		task := ComposePrompt(c.spec, true, c.pr, true)
		for _, want := range append(c.want, "read that person's comments", "When two people ask for opposite things there, do not pick one") {
			if !strings.Contains(task, want) {
				t.Errorf("rework prompt for %s missing %q:\n%s", c.pr, want, task)
			}
		}
		if first := ComposePrompt(c.spec, true, "", true); strings.Contains(first, "read that person's comments") {
			t.Errorf("a first writer, with nothing to read yet, is sent to %s's comments", c.pr)
		}
	}
}
