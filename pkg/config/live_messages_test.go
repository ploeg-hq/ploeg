package config

import (
	"maps"
	"testing"
)

func TestATeamDecidesForItselfWhetherItsAgentsTalk(t *testing.T) {
	f, err := Load(write(t, `
teams:
  bronze:
    assignees: [jake]
    liveMessages: true
  copper:
    assignees: [kim]
    liveMessages: false
  silver:
    assignees: [lee]
`))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := f.LiveMessages(), map[string]bool{"bronze": true, "copper": false}; !maps.Equal(got, want) {
		t.Errorf("teams that decided = %v, want %v", got, want)
	}
}
