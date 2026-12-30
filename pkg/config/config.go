// Package config loads ploegd's routing and roster configuration from a FILE
// rather than from environment variables.
//
// The env-var forms it replaces — PLOEG_TARGET_MAP's
// "11/bronze=acme/widgets@development,…", PLOEG_TEAM_MAP's "jake=bronze,…"
// and PLOEG_TEAM_PLANS' inlined JSON — were three hand-rolled DSLs with no
// schema, no comments and no diff worth reading. They also forced the
// operator to write a Vikunja project ID into cluster config, where a bare
// `11` says nothing about which board it is and silently routes work to the
// wrong repository the day somebody rebuilds the project.
//
// So a project is named here, not numbered:
//
//	trackers:
//	  vikunja:
//	    projects:
//	      - name: "Ploeg Test"          # resolved to an id at boot
//	        repo: acme/widgets
//	        branch: development
//
// ploegd asks the tracker which id that name has when it starts, logs the
// mapping it resolved, and refuses to start if a name matches nothing. A
// typo becomes a boot failure with the available names in the message,
// instead of work quietly routed somewhere plausible.
package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/ploeg-hq/ploeg/pkg/connection"
	"math"
	"os"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/ploeg-hq/ploeg/pkg/followup"
	"github.com/ploeg-hq/ploeg/pkg/gate"
	"github.com/ploeg-hq/ploeg/pkg/plan"
	"github.com/ploeg-hq/ploeg/pkg/spendcap"
	"github.com/ploeg-hq/ploeg/pkg/team"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

// File is the whole of ploegd's file-backed configuration.
type File struct {
	Trackers Trackers `yaml:"trackers"`
	// Targets is the registry of repositories a `repo/<key>` label may
	// select (ADR-0038), keyed by the label's key. Omitted = labels never
	// affect routing.
	Targets map[string]Target `yaml:"targets"`
	// Teams is the roster: what each team is made of and what it may spend.
	Teams map[string]Team `yaml:"teams"`
	// Connections lets a proven operator make tracker and forge connections
	// at runtime (ADR-0195). Omitted = none is accepted.
	Connections *connection.Config `yaml:"connections"`
	// TargetRegistration lets a proven operator register Work Targets at
	// runtime for repositories a store-backed forge connection was granted
	// (ADR-0193). Omitted = none is accepted.
	TargetRegistration *TargetRegistration `yaml:"targetRegistration"`
	// ToolRegistry registers MCP servers and skill sources and lets a
	// proven operator change them at runtime (ADR-0199). Omitted = none.
	ToolRegistry *ToolRegistry `yaml:"toolRegistry"`
	// TeamCreation lets a proven person create Teams at runtime
	// (ADR-0198). Omitted = runtime Teams are refused.
	TeamCreation *TeamCreation `yaml:"teamCreation"`
}

type Trackers struct {
	Vikunja TrackerConfig `yaml:"vikunja"`
	Clickup TrackerConfig `yaml:"clickup"`
	// Github lists the repositories whose issues are work sources
	// (ADR-0085). A project's name is the repository "owner/name", which is
	// also its id; no lookup runs at boot.
	Github TrackerConfig `yaml:"github"`
}

type TrackerConfig struct {
	Projects []Project `yaml:"projects"`
	// People maps a tracker username to Ploeg's person id (the oidc- form
	// operator consumers send as X-Ploeg-Actor). A Work Item that user hands
	// to Ploeg runs its client-carried Runs for that person (ADR-0112);
	// work an unmapped user hands waits until one is added.
	People map[string]string `yaml:"people"`
	// Agents are the tracker members whose assignment hands work to Ploeg,
	// by username or email. When set, assigning or unassigning anyone else
	// is ignored, so a person assigning themselves starts nothing. Read for
	// ClickUp; production boards should set it.
	Agents []string `yaml:"agents"`
}

// Target is one registered repository, selected by the label
// `repo/<key>` on a board that allows it.
type Target struct {
	// Repo is "owner/name".
	Repo string `yaml:"repo"`
	// Branch is the base branch; empty means the repository's default.
	Branch string `yaml:"branch"`
	// Forge names which forge instance holds the repo. Empty = the
	// deployment's single forge.
	Forge string `yaml:"forge"`
	// ReadPullRequests routes the open pull requests of listed authors,
	// such as a dependency bot's, to a Team that reads them and reports on
	// the pull request (ADR-0109). Each route names its authors, its Team and
	// what the reader delivers. Omitted = nothing is read.
	ReadPullRequests []work.PullRequestReads `yaml:"readPullRequests"`
	// CI sets how long a Shift on this repository waits for the forge's CI
	// (ADR-0119). Omitted = 60 minutes.
	CI *CI `yaml:"ci"`
	// FastCheck is the repository's fast check: shell command lines a
	// writing Run runs after it rebases onto the base branch, and the worker
	// runs before it pushes a rebase of its own (ADR-0146). Omitted = none,
	// and a rebase is pushed with the check recorded as skipped.
	FastCheck []string `yaml:"fastCheck"`
}

// Project routes one tracker container to one repository, or to the
// registered targets it names.
type Project struct {
	// Name is the project's name on the board, exactly as a human sees it.
	// Resolved to the provider's id at boot.
	Name string `yaml:"name"`
	// ID pins the provider's id directly, skipping resolution. An escape
	// hatch for a board whose names are not unique or not readable by the
	// configured token — not the normal path.
	ID string `yaml:"id"`
	// Repo is "owner/name".
	Repo string `yaml:"repo"`
	// Branch is the base branch; empty means the repository's default, which
	// may be a stale stub (VIK-589), so pinning it is advised.
	Branch string `yaml:"branch"`
	// Forge names which forge instance holds the repo. Empty = the
	// deployment's single forge.
	Forge string `yaml:"forge"`
	// Team routes this project's work to one team. Empty means the assignee
	// decides, via the team's `assignees` list below.
	Team string `yaml:"team"`
	// Default is the registered target for work without a `repo/*` label,
	// instead of Repo. A project with neither requires the label.
	Default string `yaml:"default"`
	// Allow lists the other registered targets a `repo/<key>` label may
	// select on this project.
	Allow []string `yaml:"allow"`
	// Gates maps this board's statuses or bucket titles to delivery gates
	// (ADR-0051), and Ploeg records every status move of a board with gates.
	// Omitted = Ploeg records neither for this board's work.
	Gates *gate.Statuses `yaml:"gates"`
	// CI sets how long a Shift on Repo waits for the forge's CI (ADR-0119).
	// Omitted = 60 minutes.
	CI *CI `yaml:"ci"`
	// FastCheck is Repo's fast check, as Target.FastCheck (ADR-0146).
	FastCheck []string `yaml:"fastCheck"`
}

// Team is a roster entry: who works, at what cost, in what order.
type Team struct {
	// Name is the Team's display name (ADR-0198). Omitted = a hint built
	// from its plan. The file is its only source: the operator API refuses
	// to change a static Team's name.
	Name string `yaml:"name"`
	// Aliases are earlier keys of this Team. A key renamed in the file
	// keeps its Team id when the old key is listed here (ADR-0198).
	Aliases []string `yaml:"aliases"`
	// Assignees are the tracker usernames that dispatch to this team, so a
	// human assigns a colleague rather than an infrastructure tier.
	Assignees []string `yaml:"assignees"`
	// Plan is the ordered Rounds of a Shift; empty = a single writer.
	Plan *plan.TeamPlan `yaml:"plan"`
	// MaxRunning caps how many of the team's Runs may be running at once.
	// A claim over the cap returns no work. 0 = unlimited.
	MaxRunning int `yaml:"maxRunning"`
	// SpendCap bounds the team's total spend per calendar period (ADR-0162):
	// a claim whose hold would take the period's settled and held spend over
	// it starts nothing. Omitted = no cap.
	SpendCap *spendcap.Cap `yaml:"spendCap"`
	// PrepareRepository bounds a prepare_repository Work Item of this team
	// (ADR-0194). Omitted = a cap of USD 2.00.
	PrepareRepository *PrepareRepository `yaml:"prepareRepository"`
	// ForgeFollowUps opts this team in to acting on forge events on its pull
	// requests. Omitted = forge events are recorded and nothing else happens.
	ForgeFollowUps work.ForgeFollowUps `yaml:"forgeFollowUps"`
	// FitOpenPullRequests opts this Team's writing Runs in to being shown the
	// other open pull requests of their repository and to being merged with
	// them on trial before review (ADR-0226). Omitted = neither happens.
	FitOpenPullRequests bool `yaml:"fitOpenPullRequests"`
	// LiveMessages lets this Team's agents talk while they work, or keeps
	// them from it (ADR-0220). Omitted = the Team follows PLOEG_LIVE_MESSAGES.
	LiveMessages *bool `yaml:"liveMessages"`
	// CreatedWork limits the Work Items this Team's Runs may create
	// (ADR-0031). Absent fields take followup.Default.
	CreatedWork *CreatedWork `yaml:"createdWork"`
	// PremiseCheck opts this Team in to the premise check before its
	// writer (ADR-0123). Omitted = no check.
	PremiseCheck *PremiseCheck `yaml:"premiseCheck"`
	// Sponsor is the person a Run of this Team acts for when no person
	// handed its work over (ADR-0156): Ploeg's person id, the oidc- form,
	// never a bot. While ploegd signs transaction tokens, a Team without one
	// runs nothing.
	Sponsor string `yaml:"sponsor"`
	// TrackerBindings lets an Operator Consumer bind tracker Scopes to this
	// Team while ploegd runs (ADR-0186). Omitted = the Team accepts none.
	TrackerBindings *TrackerBindings `yaml:"trackerBindings"`
	// Tools gives this Team's Roles registered MCP servers and skill
	// sources by Role or "*" (ADR-0199). Set here, the file is the
	// authority and the operator API refuses to change it.
	Tools TeamTools `yaml:"tools"`
}

// PremiseCheck names the gateway model a Team's premise check calls. ploegd
// refuses to call it unless the gateway prices every deployment of it at
// zero.
type PremiseCheck struct {
	Model string `yaml:"model"`
}

var gatewayModel = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/@-]{0,127}$`)

// CreatedWork overrides followup.Default for one Team. Every field is
// optional.
type CreatedWork struct {
	AutoDispatch     *bool `yaml:"autoDispatch"`
	MaxCreatedPerRun *int  `yaml:"maxCreatedPerRun"`
	MaxDepth         *int  `yaml:"maxDepth"`
	MaxOpen          *int  `yaml:"maxOpen"`
	ItemBudgetUSD    *USD  `yaml:"itemBudgetUsd"`
	PoolUSD          *USD  `yaml:"poolUsd"`
	// RefinementTeam receives created Work Items that are not Ready.
	RefinementTeam string `yaml:"refinementTeam"`
	// RefinementRole names a planner Role instead; the Team whose plan runs
	// it receives the Work Items. It must match exactly one Team.
	RefinementRole string `yaml:"refinementRole"`
}

// USD is an amount of money that YAML may write as a number or a string.
type USD float64

// UnmarshalYAML accepts "2.00" and 2.00 alike.
func (u *USD) UnmarshalYAML(value *yaml.Node) error {
	s := strings.Trim(strings.TrimSpace(value.Value), `"`)
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return fmt.Errorf("money value %q: %w", s, err)
	}
	*u = USD(f)
	return nil
}

// Load reads and validates the file. A missing path is not an error — it
// means "no file-backed config", and the caller keeps whatever defaults it
// has. A malformed one IS an error: config that does not parse must never
// boot into a half-applied state.
func Load(path string) (*File, error) {
	if path == "" {
		return &File{}, nil
	}
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return &File{}, nil
	}
	if err != nil {
		return nil, err
	}
	var f File
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true) // a typo'd key is a boot failure, never a silent default
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := f.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &f, nil
}

// Validate catches what can be caught without talking to a tracker.
func (f *File) Validate() error {
	if err := f.validateTargets(); err != nil {
		return err
	}
	if len(f.Trackers.Vikunja.Agents) > 0 || len(f.Trackers.Github.Agents) > 0 {
		return fmt.Errorf("trackers.<tracker>.agents is read only for clickup")
	}
	for i, a := range f.Trackers.Clickup.Agents {
		if strings.TrimSpace(a) == "" {
			return fmt.Errorf("trackers.clickup.agents[%d]: empty", i)
		}
	}
	// One scope namespace across trackers, deliberately: the target map keys
	// on the provider's container id alone, so a vikunja project and a clickup
	// List sharing an id would silently route each other's work. Validating
	// them through one `seen` map turns that collision into a boot failure.
	seen := map[string]string{}
	for _, tr := range f.trackerProjects() {
		for i, p := range tr.projects {
			where := fmt.Sprintf("trackers.%s.projects[%d]", tr.provider, i)
			if tr.provider == "github" && p.ID == "" {
				return fmt.Errorf("%s: needs a name that is the repository owner/name", where)
			}
			if tr.provider == "clickup" && p.ID == "" {
				// The clickup provider has no name resolver yet; a name-only
				// entry would boot into "resolve" with nothing to ask.
				return fmt.Errorf("%s: needs an id (the List id); clickup name resolution is not implemented", where)
			}
			if p.Name == "" && p.ID == "" {
				return fmt.Errorf("%s: needs a name (preferred) or an id", where)
			}
			if err := f.validateRoute(p); err != nil {
				return fmt.Errorf("%s (%s): %w", where, p.label(), err)
			}
			// Keyed on project AND team, because per-team routing on one project
			// is the feature: RoutingTable renders one rule per "<id>/<team>", and
			// pkg/target resolves the team-specific rule ahead of the bare one. A
			// project-only key would forbid the very config it then generates.
			if prev, dup := seen[p.routeKey()]; dup {
				forTeam := ""
				if p.Team != "" {
					forTeam = fmt.Sprintf(" for team %q", p.Team)
				}
				return fmt.Errorf("%s: project %q is routed twice%s (already to %s)", where, p.label(), forTeam, prev)
			}
			seen[p.routeKey()] = p.destination()
			if p.Team != "" {
				if _, ok := f.Teams[p.Team]; !ok {
					return fmt.Errorf("%s (%s): routes to team %q, which is not in teams", where, p.label(), p.Team)
				}
			}
		}
	}
	// One assignee, one team. Two teams claiming the same username makes
	// AssigneeTeams() a coin flip over Go's map iteration order, so the SAME
	// config dispatches the same person's tickets to a different team on
	// different boots (measured on rc.12: 168/200 vs 32/200 in one process).
	// Team names are walked in sorted order so the error names the same two
	// teams every time — a nondeterministic message is a flaky test.
	byAssignee := map[string]string{}
	for _, team := range sortedTeamNames(f.Teams) {
		for _, a := range f.Teams[team].Assignees {
			key := strings.ToLower(strings.TrimSpace(a))
			if key == "" {
				continue
			}
			if prev, dup := byAssignee[key]; dup && prev != team {
				return fmt.Errorf("assignee %q is on both team %q and team %q; one assignee routes to exactly one team", key, prev, team)
			}
			byAssignee[key] = team
		}
	}
	for _, name := range sortedTeamNames(f.Teams) {
		if f.Teams[name].MaxRunning < 0 {
			return fmt.Errorf("teams.%s.maxRunning: must be 0 (unlimited) or more, got %d", name, f.Teams[name].MaxRunning)
		}
	}
	for _, name := range sortedTeamNames(f.Teams) {
		if c := f.Teams[name].SpendCap; c != nil {
			if err := c.Validate(); err != nil {
				return fmt.Errorf("teams.%s.spendCap: %w", name, err)
			}
		}
	}
	for _, name := range sortedTeamNames(f.Teams) {
		if p := f.Teams[name].PrepareRepository; p != nil && (p.MaxBudgetUSD == nil || !(*p.MaxBudgetUSD > 0) || math.IsInf(*p.MaxBudgetUSD, 0)) {
			return fmt.Errorf("teams.%s.prepareRepository.maxBudgetUsd: must be a finite number above 0", name)
		}
	}
	for name, t := range f.Teams {
		if t.ForgeFollowUps.MaxRepairs < 0 {
			return fmt.Errorf("teams.%s.forgeFollowUps.maxRepairs: must not be negative", name)
		}
		if t.ForgeFollowUps.MaxReworks < 0 {
			return fmt.Errorf("teams.%s.forgeFollowUps.maxReworks: must not be negative", name)
		}
		for i, reviewer := range t.ForgeFollowUps.ReworkReviewers {
			if strings.TrimSpace(reviewer) == "" {
				return fmt.Errorf("teams.%s.forgeFollowUps.reworkReviewers[%d]: must name a forge login", name, i)
			}
		}
		if t.Plan == nil {
			continue
		}
		if err := plan.Validate(*t.Plan); err != nil {
			return fmt.Errorf("teams.%s.plan: %w", name, err)
		}
	}
	for _, name := range sortedTeamNames(f.Teams) {
		if pc := f.Teams[name].PremiseCheck; pc != nil && !gatewayModel.MatchString(pc.Model) {
			return fmt.Errorf("teams.%s.premiseCheck.model: must name one gateway model, got %q", name, pc.Model)
		}
	}
	for _, name := range sortedTeamNames(f.Teams) {
		if _, err := f.createdWorkPolicy(name); err != nil {
			return fmt.Errorf("teams.%s.createdWork: %w", name, err)
		}
	}
	if err := f.validateTeamIdentity(); err != nil {
		return err
	}
	for _, name := range sortedTeamNames(f.Teams) {
		if sponsor := f.Teams[name].Sponsor; sponsor != "" && !personID.MatchString(sponsor) {
			return fmt.Errorf("teams.%s.sponsor: %q is not a person id", name, sponsor)
		}
	}
	if err := f.validatePeople(); err != nil {
		return err
	}
	if err := f.validateTrackerBindings(); err != nil {
		return err
	}
	if err := f.validateTargetRegistration(); err != nil {
		return err
	}
	if err := f.validateToolRegistry(); err != nil {
		return err
	}
	if err := f.validateTeamCreation(); err != nil {
		return err
	}
	if err := f.validateFastChecks(); err != nil {
		return err
	}
	if err := f.validateCI(); err != nil {
		return err
	}
	return f.validateGates()
}

func (f *File) validateTeamIdentity() error {
	holder := map[string]string{}
	for _, key := range sortedTeamNames(f.Teams) {
		if prev, taken := holder[strings.ToLower(key)]; taken {
			return fmt.Errorf("teams.%s: differs from team %q only in case, and Team keys ignore case", key, prev)
		}
		holder[strings.ToLower(key)] = key
	}
	for _, key := range sortedTeamNames(f.Teams) {
		t := f.Teams[key]
		if t.Name != "" {
			if err := team.ValidateName(t.Name); err != nil {
				return fmt.Errorf("teams.%s.name: %w", key, err)
			}
		}
		if len(t.Aliases) > team.MaxAliases {
			return fmt.Errorf("teams.%s.aliases: at most %d", key, team.MaxAliases)
		}
		for i, alias := range t.Aliases {
			if strings.TrimSpace(alias) == "" || alias != strings.TrimSpace(alias) {
				return fmt.Errorf("teams.%s.aliases[%d]: must be a key without spaces", key, i)
			}
			if prev, taken := holder[strings.ToLower(alias)]; taken {
				return fmt.Errorf("teams.%s.aliases[%d]: %q is already a key or alias of team %q", key, i, alias, prev)
			}
			holder[strings.ToLower(alias)] = key
		}
	}
	return nil
}

var personID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:@-]{0,127}$`)

func (f *File) validatePeople() error {
	for _, tr := range []struct {
		provider string
		people   map[string]string
	}{{"vikunja", f.Trackers.Vikunja.People}, {"clickup", f.Trackers.Clickup.People}, {"github", f.Trackers.Github.People}} {
		seen := map[string]string{}
		for _, user := range sortedKeys(tr.people) {
			key := strings.ToLower(strings.TrimSpace(user))
			if key == "" {
				return fmt.Errorf("trackers.%s.people: a username must not be empty", tr.provider)
			}
			if !personID.MatchString(tr.people[user]) {
				return fmt.Errorf("trackers.%s.people.%s: %q is not a person id", tr.provider, user, tr.people[user])
			}
			if prev, dup := seen[key]; dup {
				return fmt.Errorf("trackers.%s.people: %q and %q are one username", tr.provider, prev, user)
			}
			seen[key] = user
		}
	}
	return nil
}

// TrackerPeople maps each tracker's lowercased usernames to Ploeg's person
// ids, keyed by the tracker's provider name (ADR-0112).
func (f *File) TrackerPeople() map[string]map[string]string {
	out := map[string]map[string]string{}
	for provider, people := range map[string]map[string]string{
		"vikunja": f.Trackers.Vikunja.People, "clickup": f.Trackers.Clickup.People, "github": f.Trackers.Github.People} {
		if len(people) == 0 {
			continue
		}
		out[provider] = map[string]string{}
		for user, person := range people {
			out[provider][strings.ToLower(strings.TrimSpace(user))] = person
		}
	}
	return out
}

func (f *File) validateGates() error {
	for _, tr := range f.trackerProjects() {
		where := map[string]string{}
		mapped := map[string]gate.Statuses{}
		for i, p := range tr.projects {
			if p.Gates == nil {
				continue
			}
			at := fmt.Sprintf("trackers.%s.projects[%d]", tr.provider, i)
			if _, err := gate.NewMap(*p.Gates); err != nil {
				return fmt.Errorf("%s.gates: %w", at, err)
			}
			if prev, dup := mapped[p.label()]; dup && !reflect.DeepEqual(prev, *p.Gates) {
				return fmt.Errorf("%s.gates: project %q maps its statuses differently at %s", at, p.label(), where[p.label()])
			}
			mapped[p.label()], where[p.label()] = *p.Gates, at
		}
	}
	return nil
}

func (f *File) validateTargets() error {
	for _, key := range sortedTargetKeys(f.Targets) {
		if key == "" || strings.TrimSpace(key) != key {
			return fmt.Errorf("targets: key %q must be non-empty with no surrounding space", key)
		}
		if !ownerName(f.Targets[key].Repo) {
			return fmt.Errorf("targets.%s: repo %q must be owner/name", key, f.Targets[key].Repo)
		}
		for i, route := range f.Targets[key].ReadPullRequests {
			if err := f.validatePullRequestReads(route); err != nil {
				return fmt.Errorf("targets.%s.readPullRequests[%d]: %w", key, i, err)
			}
		}
	}
	return nil
}

func (f *File) validatePullRequestReads(d work.PullRequestReads) error {
	if !d.Enabled() {
		return fmt.Errorf("needs at least one author whose pull requests are read")
	}
	if strings.TrimSpace(d.Team) == "" {
		return fmt.Errorf("needs the team that reads them")
	}
	if len(f.Teams) > 0 {
		if _, ok := f.Teams[d.Team]; !ok {
			return fmt.Errorf("team %q is not in teams", d.Team)
		}
	}
	if d.Priority < 0 {
		return fmt.Errorf("priority must not be negative")
	}
	if d.MaxOpen < 0 || d.MaxReviewsPerPullRequest < 0 {
		return fmt.Errorf("maxOpen and maxReviewsPerPullRequest must be 0 (the default) or more")
	}
	if d.QuietFor < 0 {
		return fmt.Errorf("quietFor must not be negative")
	}
	return nil
}

// PullRequestReads returns every route of every registered target whose
// pull requests a Team reads, in target key order and then route order
// (ADR-0109). A target without routes is absent.
func (f *File) PullRequestReads() []work.PullRequestReadRoute {
	var out []work.PullRequestReadRoute
	for _, key := range sortedTargetKeys(f.Targets) {
		t := f.Targets[key]
		for _, route := range t.ReadPullRequests {
			if !route.Enabled() {
				continue
			}
			out = append(out, work.PullRequestReadRoute{Key: key, Target: targetOf(t), Policy: route})
		}
	}
	return out
}

func (f *File) validateRoute(p Project) error {
	if p.Default != "" && (p.Repo != "" || p.Branch != "" || p.Forge != "") {
		return fmt.Errorf("set default or repo/branch/forge, not both")
	}
	if p.Repo == "" && p.Default == "" && len(p.Allow) == 0 {
		return fmt.Errorf("needs a repo, a default target or allowed targets")
	}
	if p.Repo != "" && !ownerName(p.Repo) {
		return fmt.Errorf("repo %q must be owner/name", p.Repo)
	}
	return CheckTargetKeys(p.Default, p.Allow, func(key string) bool {
		_, ok := f.Targets[key]
		return ok
	})
}

// CheckTargetKeys applies the rule a route's destination keys follow, at boot
// for a static route and at the call for a runtime binding (ADR-0186): every
// key names a target the registry knows.
func CheckTargetKeys(def string, allow []string, known func(string) bool) error {
	for _, key := range append([]string{def}, allow...) {
		if key == "" {
			continue
		}
		if !known(key) {
			return &UnknownTargetError{Key: key}
		}
	}
	return nil
}

// UnknownTargetError names a destination key the registry does not know.
type UnknownTargetError struct{ Key string }

func (e *UnknownTargetError) Error() string {
	return fmt.Sprintf("target %q is not in targets", e.Key)
}

func ownerName(repo string) bool {
	owner, name, ok := strings.Cut(repo, "/")
	return ok && owner != "" && name != ""
}

func (p Project) destination() string {
	switch {
	case p.Repo != "":
		return p.Repo
	case p.Default != "":
		return "target " + p.Default
	default:
		return "a repo label"
	}
}

func sortedTargetKeys(targets map[string]Target) []string {
	out := make([]string, 0, len(targets))
	for key := range targets {
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}

// CreatedWorkPolicies returns every configured Team's created-work limits.
// A Team absent from the result uses followup.Default.
func (f *File) CreatedWorkPolicies() (map[string]followup.Policy, error) {
	out := map[string]followup.Policy{}
	for _, name := range sortedTeamNames(f.Teams) {
		p, err := f.createdWorkPolicy(name)
		if err != nil {
			return nil, fmt.Errorf("teams.%s.createdWork: %w", name, err)
		}
		out[name] = p
	}
	return out, nil
}

func (f *File) createdWorkPolicy(team string) (followup.Policy, error) {
	p := followup.Default()
	c := f.Teams[team].CreatedWork
	if c == nil {
		return p, nil
	}
	if c.AutoDispatch != nil {
		p.AutoDispatch = *c.AutoDispatch
	}
	for _, v := range []struct {
		name string
		src  *int
		dst  *int
	}{
		{"maxCreatedPerRun", c.MaxCreatedPerRun, &p.MaxCreatedPerRun},
		{"maxDepth", c.MaxDepth, &p.MaxDepth},
		{"maxOpen", c.MaxOpen, &p.MaxOpen},
	} {
		if v.src == nil {
			continue
		}
		if *v.src < 0 {
			return p, fmt.Errorf("%s must not be negative, got %d", v.name, *v.src)
		}
		*v.dst = *v.src
	}
	if c.ItemBudgetUSD != nil {
		p.ItemBudgetUSD = float64(*c.ItemBudgetUSD)
	}
	if c.PoolUSD != nil {
		p.PoolUSD = float64(*c.PoolUSD)
	}
	if p.ItemBudgetUSD <= 0 {
		return p, fmt.Errorf("itemBudgetUsd must be positive: a created Work Item's Shift is always metered")
	}
	if p.PoolUSD < p.ItemBudgetUSD {
		return p, fmt.Errorf("poolUsd %.2f is smaller than itemBudgetUsd %.2f, so no Work Item could ever be created", p.PoolUSD, p.ItemBudgetUSD)
	}
	if c.RefinementTeam != "" && c.RefinementRole != "" {
		return p, fmt.Errorf("set refinementTeam or refinementRole, not both")
	}
	if c.RefinementTeam != "" {
		if _, ok := f.Teams[c.RefinementTeam]; !ok {
			return p, fmt.Errorf("refinementTeam %q is not in teams", c.RefinementTeam)
		}
		p.RefinementTeam = c.RefinementTeam
	}
	if c.RefinementRole != "" {
		var owners []string
		for _, name := range sortedTeamNames(f.Teams) {
			if tp := f.Teams[name].Plan; tp != nil && tp.HasRole(c.RefinementRole) {
				owners = append(owners, name)
			}
		}
		if len(owners) != 1 {
			return p, fmt.Errorf("refinementRole %q must be in exactly one team's plan, found %d %v", c.RefinementRole, len(owners), owners)
		}
		p.RefinementTeam = owners[0]
	}
	return p, nil
}

// routeKey is what may only appear once: a project, per team. NUL separates
// the two halves so a team name can never be mistaken for part of a project
// name that happens to contain the separator.
func (p Project) routeKey() string {
	return p.label() + "\x00" + p.Team
}

func (p Project) label() string {
	if p.Name != "" {
		return p.Name
	}
	return "id " + p.ID
}

// Plans projects the roster into the shape the shift engine consumes.
func (f *File) Plans() plan.Plans {
	out := plan.Plans{}
	for name, t := range f.Teams {
		if t.Plan != nil {
			out[name] = *t.Plan
		}
	}
	return out
}

// RunCaps maps a team to its concurrency cap: the most Runs it may have
// running at once. A team that is absent or mapped to 0 is unlimited.
type RunCaps map[string]int

// MaxRunning returns the team's cap, 0 when unlimited.
func (c RunCaps) MaxRunning(team string) int { return c[team] }

// ParseRunCaps reads a JSON object of team name to cap, the shape the chart
// renders into PLOEG_TEAM_MAX_RUNNING. An empty string is no caps.
func ParseRunCaps(raw string) (RunCaps, error) {
	caps := RunCaps{}
	if strings.TrimSpace(raw) == "" {
		return caps, nil
	}
	if err := json.Unmarshal([]byte(raw), &caps); err != nil {
		return nil, err
	}
	for team, n := range caps {
		if n < 0 {
			return nil, fmt.Errorf("team %s: maxRunning must be 0 (unlimited) or more, got %d", team, n)
		}
	}
	return caps, nil
}

// RunCaps overlays the roster's per-team maxRunning onto base, so a team
// capped in the file wins over the same team capped by environment.
func (f *File) RunCaps(base RunCaps) RunCaps {
	out := RunCaps{}
	for team, n := range base {
		out[team] = n
	}
	for team, t := range f.Teams {
		if t.MaxRunning > 0 {
			out[team] = t.MaxRunning
		}
	}
	return out
}

// SpendCaps overlays the roster's per-team spendCap onto base, so a team
// capped in the file wins over the same team capped by environment.
func (f *File) SpendCaps(base spendcap.Caps) spendcap.Caps {
	out := spendcap.Caps{}
	for team, c := range base {
		out[team] = c
	}
	for team, t := range f.Teams {
		if t.SpendCap != nil {
			out[team] = *t.SpendCap
		}
	}
	return out
}

// PrepareRepository is a team's bound on prepare_repository Work Items
// (ADR-0194).
type PrepareRepository struct {
	// MaxBudgetUSD caps the Shift pool of each prepare_repository Work Item,
	// below the plan's pool, the consumer's maxBudgetUsd and the Admission's
	// budgetUsd.
	MaxBudgetUSD *float64 `yaml:"maxBudgetUsd"`
}

// PrepareRepositoryCaps returns each team's prepareRepository.maxBudgetUsd;
// a team that sets none is absent and takes the default.
func (f *File) PrepareRepositoryCaps() map[string]float64 {
	out := map[string]float64{}
	for name, t := range f.Teams {
		if t.PrepareRepository != nil && t.PrepareRepository.MaxBudgetUSD != nil {
			out[name] = *t.PrepareRepository.MaxBudgetUSD
		}
	}
	return out
}

// ForgeFollowUps returns the forge-event policy of every team that enabled
// one. A team that is missing acts on no forge event.
func (f *File) ForgeFollowUps() map[string]work.ForgeFollowUps {
	out := map[string]work.ForgeFollowUps{}
	for name, t := range f.Teams {
		if t.ForgeFollowUps.Enabled() {
			out[name] = t.ForgeFollowUps
		}
	}
	return out
}

// FitsOpenPullRequests names every Team that set fitOpenPullRequests.
func (f *File) FitsOpenPullRequests() map[string]bool {
	out := map[string]bool{}
	for name, t := range f.Teams {
		if t.FitOpenPullRequests {
			out[name] = true
		}
	}
	return out
}

// LiveMessages says for every Team that set liveMessages whether its agents
// talk while they work. A team that is missing follows the installation.
func (f *File) LiveMessages() map[string]bool {
	out := map[string]bool{}
	for name, t := range f.Teams {
		if t.LiveMessages != nil {
			out[name] = *t.LiveMessages
		}
	}
	return out
}

// PremiseChecks maps every Team that opted in to the premise check to the
// gateway model it calls (ADR-0123).
func (f *File) PremiseChecks() map[string]string {
	out := map[string]string{}
	for name, t := range f.Teams {
		if t.PremiseCheck != nil {
			out[name] = t.PremiseCheck.Model
		}
	}
	return out
}

// Sponsors maps each Team that names a sponsor to that person (ADR-0156).
func (f *File) Sponsors() map[string]string {
	out := map[string]string{}
	for name, t := range f.Teams {
		if t.Sponsor != "" {
			out[name] = t.Sponsor
		}
	}
	return out
}

// AssigneeTeams projects the roster into assignee → team, lowercased.
//
// Sorted, not map order. Validate() rejects an assignee shared by two teams,
// but Validate() only runs from Load() — a File built in a test or from a
// future source would otherwise resolve routing by coin flip. Determinism
// here costs nothing and removes the failure mode entirely.
func (f *File) AssigneeTeams() map[string]string {
	out := map[string]string{}
	for _, team := range sortedTeamNames(f.Teams) {
		for _, a := range f.Teams[team].Assignees {
			out[strings.ToLower(a)] = team
		}
	}
	return out
}

// sortedTeamNames walks the roster in a stable order.
func sortedTeamNames(teams map[string]Team) []string {
	out := make([]string, 0, len(teams))
	for name := range teams {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// StaticTeamIdentity is a static Team's key, aliases and configured name,
// sorted by key, as the boot reconciler of ADR-0198 reads them.
type StaticTeamIdentity struct {
	Key     string
	Aliases []string
	Name    string
	// Digest fingerprints everything the Team is made of except its name
	// and aliases, so a key that left the file and a new key with the same
	// Digest read as a rename that forgot its alias.
	Digest string
}

// StaticTeams returns the identity of every Team in the file.
func (f *File) StaticTeams() []StaticTeamIdentity {
	out := make([]StaticTeamIdentity, 0, len(f.Teams))
	for _, key := range sortedTeamNames(f.Teams) {
		t := f.Teams[key]
		out = append(out, StaticTeamIdentity{Key: key, Aliases: append([]string(nil), t.Aliases...), Name: t.Name, Digest: teamDigest(t)})
	}
	return out
}

func teamDigest(t Team) string {
	t.Name, t.Aliases = "", nil
	raw, err := yaml.Marshal(t)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
