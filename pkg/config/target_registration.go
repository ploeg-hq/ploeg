package config

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/connection"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// DefaultMaxRuntimeTargets is how many live runtime Work Targets a Tenant
// holds when targetRegistration names no max (ADR-0193 section 5).
const DefaultMaxRuntimeTargets = 100

// MaxRuntimeTargetsCeiling bounds targetRegistration.max.
const MaxRuntimeTargetsCeiling = 10000

// TargetRegistration is the installation's opt-in to Work Targets a proven
// operator registers at runtime (ADR-0193 section 5). Omitted, or Enabled
// false, refuses every registration with registration_not_accepted.
type TargetRegistration struct {
	Enabled bool `yaml:"enabled"`
	// Connections names the store-backed forge connections whose grant may
	// make a runtime target, or ["*"] for every one.
	Connections []string `yaml:"connections"`
	// Exclude names repositories no runtime target may ever work in, whatever
	// a connection's grant reaches: a full path, or a path and /* for
	// everything under it (ADR-0213).
	Exclude []string `yaml:"exclude"`
	// Max is the number of live runtime targets per Tenant; omitted is
	// DefaultMaxRuntimeTargets.
	Max *int `yaml:"max"`
	// RequireClaims are the person token claims operator authority needs,
	// matched as ADR-0150 matches claims.
	RequireClaims map[string][]string `yaml:"requireClaims"`
	// StepUp is the authentication the person's token must show.
	StepUp *connection.StepUp `yaml:"stepUp"`
	// ReadPullRequests routes the open pull requests of listed authors on a
	// repository registered at runtime to a Team that reads them, as
	// targets.<key>.readPullRequests does for a static target (ADR-0234).
	ReadPullRequests []RegisteredPullRequestReads `yaml:"readPullRequests"`
}

// RegisteredPullRequestReads is one route on a repository somebody registers
// at runtime. It takes effect while an active runtime target works in
// Repository, and never registers one.
type RegisteredPullRequestReads struct {
	// Repository is the full path on the forge.
	Repository string `yaml:"repository"`
	// Forge is the forge instance id; empty covers Repository on every one.
	Forge                 string `yaml:"forge"`
	work.PullRequestReads `yaml:",inline"`
}

// Covers reports whether the route reads the pull requests of t.
func (r RegisteredPullRequestReads) Covers(t work.Target) bool {
	return strings.EqualFold(r.Repository, t.Owner+"/"+t.Repo) && (r.Forge == "" || r.Forge == t.Forge)
}

// RegisteredPullRequestReads returns the routes on repositories registered at
// runtime, in configuration order.
func (f *File) RegisteredPullRequestReads() []RegisteredPullRequestReads {
	if !f.TargetRegistration.Accepting() {
		return nil
	}
	return f.TargetRegistration.ReadPullRequests
}

// Limit is the number of live runtime targets a Tenant may hold.
func (t *TargetRegistration) Limit() int {
	if t == nil || t.Max == nil {
		return DefaultMaxRuntimeTargets
	}
	return *t.Max
}

// Accepting reports whether runtime registration is switched on.
func (t *TargetRegistration) Accepting() bool { return t != nil && t.Enabled }

// AcceptsConnection reports whether a target may be registered through the
// store-backed forge connection id.
func (t *TargetRegistration) AcceptsConnection(id string) bool {
	if !t.Accepting() {
		return false
	}
	for _, entry := range t.Connections {
		if entry == "*" || entry == id {
			return true
		}
	}
	return false
}

// Excludes reports whether Exclude names repository, a full path, in any
// letter case.
func (t *TargetRegistration) Excludes(repository string) bool {
	if t == nil {
		return false
	}
	path := strings.ToLower(repository)
	for _, entry := range t.Exclude {
		entry = strings.ToLower(entry)
		if group, all := strings.CutSuffix(entry, "/*"); all && strings.HasPrefix(path, group+"/") || path == entry {
			return true
		}
	}
	return false
}

var excludedRepository = regexp.MustCompile(`^[A-Za-z0-9_.][A-Za-z0-9_.-]*(/[A-Za-z0-9_.][A-Za-z0-9_.-]*)*(/[A-Za-z0-9_.][A-Za-z0-9_.-]*|/\*)$`)

var registrationConnection = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)

func (f *File) validateTargetRegistration() error {
	t := f.TargetRegistration
	if t == nil {
		return nil
	}
	seen := map[string]bool{}
	for i, entry := range t.Connections {
		if (entry != "*" && !registrationConnection.MatchString(entry)) || seen[entry] {
			return fmt.Errorf("targetRegistration.connections[%d]: %q is not a connection id or \"*\", or is named twice", i, entry)
		}
		seen[entry] = true
	}
	excluded := map[string]bool{}
	for i, entry := range t.Exclude {
		if !excludedRepository.MatchString(entry) || excluded[strings.ToLower(entry)] {
			return fmt.Errorf("targetRegistration.exclude[%d]: %q is not a repository path such as acme/shop or a group such as acme/platform/*, or is named twice", i, entry)
		}
		excluded[strings.ToLower(entry)] = true
	}
	if t.Enabled && len(t.Connections) == 0 {
		return fmt.Errorf("targetRegistration.connections: name at least one store-backed forge connection or \"*\"")
	}
	if t.Max != nil && (*t.Max < 1 || *t.Max > MaxRuntimeTargetsCeiling) {
		return fmt.Errorf("targetRegistration.max: must be between 1 and %d, got %d", MaxRuntimeTargetsCeiling, *t.Max)
	}
	for name, values := range t.RequireClaims {
		if name == "" || len(values) == 0 {
			return fmt.Errorf("targetRegistration.requireClaims: claim %q needs at least one value", name)
		}
	}
	if s := t.StepUp; s != nil && s.MaxAge < 0 {
		return fmt.Errorf("targetRegistration.stepUp.maxAge: must not be negative")
	}
	for i, route := range t.ReadPullRequests {
		if err := f.validateRegisteredPullRequestReads(route); err != nil {
			return fmt.Errorf("targetRegistration.readPullRequests[%d]: %w", i, err)
		}
	}
	return nil
}

func (f *File) validateRegisteredPullRequestReads(r RegisteredPullRequestReads) error {
	t := f.TargetRegistration
	switch {
	case !t.Enabled:
		return fmt.Errorf("needs targetRegistration.enabled")
	case !ownerName(r.Repository) || !excludedRepository.MatchString(r.Repository) || strings.HasSuffix(r.Repository, "/*"):
		return fmt.Errorf("repository %q is not a full repository path such as acme/shop", r.Repository)
	case t.Excludes(r.Repository):
		return fmt.Errorf("repository %q is excluded by targetRegistration.exclude", r.Repository)
	}
	for _, key := range sortedTargetKeys(f.Targets) {
		static := f.Targets[key]
		if strings.EqualFold(static.Repo, r.Repository) && (r.Forge == "" || static.Forge == "" || r.Forge == static.Forge) {
			return fmt.Errorf("repository %q is the static target %q, which wins over a runtime target: put the route in targets.%s.readPullRequests", r.Repository, key, key)
		}
	}
	return f.validatePullRequestReads(r.PullRequestReads)
}
