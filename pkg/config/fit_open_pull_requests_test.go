package config

import "testing"

func TestOpenPullRequestsAreFittedOnlyForATeamThatAsksForIt(t *testing.T) {
	f, err := Load(write(t, `
teams:
  bronze:
    assignees: [jake]
    fitOpenPullRequests: true
  copper:
    assignees: [kim]
`))
	if err != nil {
		t.Fatal(err)
	}
	if got := f.FitsOpenPullRequests(); len(got) != 1 || !got["bronze"] {
		t.Errorf("fitted teams = %v, want only bronze", got)
	}
}
