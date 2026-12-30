package config

import (
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

const registeredReads = `
targets:
  site:
    repo: acme/site
targetRegistration:
  enabled: true
  connections: ["*"]
  exclude: [acme/vault/*]
  readPullRequests:
    - repository: Acme/Team/App
      authors: [noor]
      team: readers
      quietFor: 10m
      silent: true
      maxOpen: 2
teams:
  readers: {}
`

func TestRegisteredPullRequestReads_CoverTheRepositoryOnEveryForgeOrTheOneNamed(t *testing.T) {
	f, err := Load(write(t, registeredReads))
	if err != nil {
		t.Fatal(err)
	}
	routes := f.RegisteredPullRequestReads()
	if len(routes) != 1 {
		t.Fatalf("routes = %+v", routes)
	}
	r := routes[0]
	if !r.Reads("Noor") || r.Team != "readers" || r.QuietFor != 10*time.Minute || !r.Silent || r.OpenCap() != 2 || r.ReviewCap() != 3 {
		t.Errorf("route = %+v", r)
	}
	app := work.Target{Forge: "forge-a", Owner: "acme/team", Repo: "app"}
	if !r.Covers(app) || r.Covers(work.Target{Forge: "forge-a", Owner: "acme/team", Repo: "other"}) {
		t.Error("a route covers its own repository and no other")
	}
	if r.Forge = "forge-b"; r.Covers(app) {
		t.Error("a route that names a forge covers the repository on another one")
	}
	if len(f.PullRequestReads()) != 0 {
		t.Error("a route on a registered repository made a static one")
	}
}

func TestRegisteredPullRequestReads_RefuseARouteThatCanNeverRead(t *testing.T) {
	for label, c := range map[string]struct{ old, new, want string }{
		"static target": {"Acme/Team/App", "acme/Site", "targets.site.readPullRequests"},
		"excluded":      {"Acme/Team/App", "acme/vault/keys", "excluded"},
		"a group":       {"Acme/Team/App", "acme/team/*", "full repository path"},
		"no repository": {"Acme/Team/App", `""`, "full repository path"},
		"switched off":  {"enabled: true", "enabled: false", "needs targetRegistration.enabled"},
		"no authors":    {"authors: [noor]", "authors: []", "author"},
		"unknown team":  {"team: readers", "team: gold", `team "gold"`},
		"negative wait": {"quietFor: 10m", "quietFor: -1m", "quietFor"},
		"no duration":   {"quietFor: 10m", "quietFor: soon", "soon"},
		"unknown key":   {"silent: true", "silently: true", "silently"},
	} {
		_, err := Load(write(t, strings.Replace(registeredReads, c.old, c.new, 1)))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error = %v, want one that says %q", label, err, c.want)
		}
	}
}
