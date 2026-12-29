package main

import (
	"log/slog"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/provider"
	"github.com/ploeg-hq/ploeg/pkg/provider/forgejo"
	"github.com/ploeg-hq/ploeg/pkg/provider/gitlab"
	"github.com/ploeg-hq/ploeg/pkg/worktarget"
)

func TestTheJobThatShowsAChangeIsNamedToEveryGitLab(t *testing.T) {
	for setting, want := range map[string]string{"change-film": "change-film", " change-film ": "change-film", "": "", "  ": ""} {
		one, two := &gitlab.Provider{}, &gitlab.Provider{}
		forges := map[string]provider.ForgeProvider{"gitlab": one, "gitlab-two": two, "forgejo": &forgejo.Provider{}}
		showChangesThrough(forges, setting, slog.New(slog.DiscardHandler))
		if one.ProofJobName != want || two.ProofJobName != want {
			t.Errorf("PLOEG_CHANGE_PROOF_JOB=%q named %q and %q, want %q", setting, one.ProofJobName, two.ProofJobName, want)
		}
	}
}

func TestARepositoryConnectedAtRuntimeShowsItsChangesToo(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	forges := map[string]provider.ForgeProvider{}
	runtimeForges(log, runtimeGitLabConnections(), forges, &worktarget.Service{})
	showChangesThrough(forges, "change-film", log)
	if gl := forges["gitlab-main"].(*gitlab.Provider); gl.ProofJobName != "change-film" {
		t.Errorf("the runtime GitLab looks for the job %q, want change-film", gl.ProofJobName)
	}
}
