// Package plan parses and validates Team plans: the ordered list of Rounds a
// Shift works through, each naming Roles with their writes flag and per-Run
// spending cap (run-multi-agent-shifts design.md D5).
//
// A plan is CONFIG, not state — read at boot from PLOEG_TEAM_PLANS (JSON,
// rendered by the chart from executor.teams[].plan via toJson) and never
// resolved mid-Round. Parsing fails fast, like PLOEG_TARGET_MAP: a malformed
// plan that could open a malformed Round must never boot.
//
// The chart serialises the whole plan, including per-role workload knobs
// (model, image, harness) that only the pod templates consume; this package
// deliberately ignores those keys and reads only what the orchestrator needs.
package plan

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

// Role is one slot in a Round, as the orchestrator sees it.
type Role struct {
	Name string `json:"name" yaml:"name"`
	// Writes distinguishes the single writer of a Round from its readers
	// (ADR-0010).
	Writes bool `json:"writes" yaml:"writes"`
	// Cap bounds one Run's spend; the claim authorizes min(cap, pool
	// remaining) (ADR-0012). Zero = no per-Run cap beyond the pool.
	Cap money `json:"cap" yaml:"cap"`
	// Planner makes the Role split or clarify its Work Item and return the
	// result as created Work Items instead of code (ADR-0031). A planner
	// reads; it never writes.
	Planner bool `json:"planner,omitempty" yaml:"planner"`
	// Shadow makes a reading Role's Runs record their verdict and findings
	// without acting on them: no fix round, no close reason, no pull request
	// comment, no briefing for later Rounds (ADR-0096).
	Shadow bool `json:"shadow,omitempty" yaml:"shadow"`
}

// Round is a set of Runs that start together: a fan-out of readers or a
// single writer, never both. store.OpenRound enforces the same rule at the
// database; validating here as well means a bad plan fails at boot instead of
// leasing a ticket it cannot work.
type Round struct {
	Roles []Role `json:"roles" yaml:"roles"`
}

// TeamPlan is one Team's plan: the Shift pool and the ordered Rounds.
type TeamPlan struct {
	// Pool is the Shift budget (ADR-0012). Zero = unmetered, preserving the
	// env-budget behaviour of a plan-less team.
	Pool   money   `json:"pool" yaml:"pool"`
	Rounds []Round `json:"rounds" yaml:"rounds"`
	// MaxFixRounds bounds the review loop: how many times a reviewer's
	// request_changes may re-open the plan's own writing Round (ADR-0017).
	// Zero disables the loop, and the plan simply runs to exhaustion.
	//
	// It is the SECOND bound, never the first — the Shift pool is checked
	// before it, because money is the limit that cannot be argued with.
	MaxFixRounds int `json:"maxFixRounds" yaml:"maxFixRounds"`
	// IndependentReview, when set, makes ploegd refuse to start unless every
	// reviewing Role differs from every writing Role it judges (ADR-0163).
	IndependentReview *IndependentReview `json:"independentReview,omitempty" yaml:"independentReview"`
}

// WriterRound returns the index of the plan's last writing Round — the one a
// request_changes verdict re-opens. The rule is positional by design: the
// verdict re-runs work the operator configured and cannot author its own
// (ADR-0017).
func (p TeamPlan) WriterRound() (int, bool) {
	for i := len(p.Rounds) - 1; i >= 0; i-- {
		for _, r := range p.Rounds[i].Roles {
			if r.Writes {
				return i, true
			}
		}
	}
	return 0, false
}

// RoleFacts is one Role of a plan as people choose for it: the first Round it
// works in counted from 1, whether it writes, and what one Run may spend, where
// zero is no cap beyond the pool.
type RoleFacts struct {
	Name   string
	Round  int
	Writes bool
	CapUSD float64
}

// RoleFacts lists the plan's Roles in plan order, each once.
func (p TeamPlan) RoleFacts() []RoleFacts {
	var out []RoleFacts
	seen := map[string]bool{}
	for i, round := range p.Rounds {
		for _, r := range round.Roles {
			if !seen[r.Name] {
				seen[r.Name] = true
				out = append(out, RoleFacts{Name: r.Name, Round: i + 1, Writes: r.Writes, CapUSD: r.CapUSD()})
			}
		}
	}
	return out
}

// Plans maps team name to plan. A team absent here is plan-less and follows
// the legacy single-writer dispatch path unchanged.
type Plans map[string]TeamPlan

// money accepts both JSON numbers and the chart's string-typed money values
// ("6", "0.50" — values.yaml types budgets as strings so YAML cannot mangle
// them).
type money float64

// UnmarshalYAML mirrors UnmarshalJSON: the chart renders money as strings so
// YAML cannot mangle them into floats, and a hand-written file may use either.
func (m *money) UnmarshalYAML(value *yaml.Node) error {
	return m.parse(value.Value)
}

func (m *money) parse(s string) error {
	s = strings.Trim(strings.TrimSpace(s), `"`)
	if s == "" || s == "null" {
		*m = 0
		return nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return fmt.Errorf("money value %q: %w", s, err)
	}
	*m = money(f)
	return nil
}

func (m *money) UnmarshalJSON(b []byte) error {
	return m.parse(string(b))
}

// roleName mirrors the chart's team-name pattern: these become workload name
// suffixes (ploeg-worker-<team>-<role>), so they must be DNS-label-safe.
var roleName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)

// Parse reads PLOEG_TEAM_PLANS. Empty input is an empty set of plans — the
// factory runs plan-less, exactly as before.
func Parse(env string) (Plans, error) {
	env = strings.TrimSpace(env)
	if env == "" {
		return Plans{}, nil
	}
	var p Plans
	if err := json.Unmarshal([]byte(env), &p); err != nil {
		return nil, fmt.Errorf("invalid JSON: %w", err)
	}
	for team, tp := range p {
		if err := Validate(tp); err != nil {
			return nil, fmt.Errorf("team %q: %w", team, err)
		}
	}
	return p, nil
}

// Validate checks one team's plan. Exported so config loaded from a file
// gets the identical rules the env-var path applies — one plan validator,
// not two that drift.
func Validate(tp TeamPlan) error {
	if tp.Pool < 0 {
		return fmt.Errorf("pool must not be negative, got %v", float64(tp.Pool))
	}
	if len(tp.Rounds) == 0 {
		return fmt.Errorf("a plan needs at least one round")
	}
	if tp.IndependentReview != nil && !tp.IndependentReview.Model && !tp.IndependentReview.Harness {
		return fmt.Errorf("independentReview asks for neither a different model nor a different harness; set model, harness or both, or remove it (ADR-0163)")
	}
	if tp.MaxFixRounds < 0 {
		return fmt.Errorf("maxFixRounds must not be negative, got %d", tp.MaxFixRounds)
	}
	// Caught at boot rather than at the moment a reviewer asks for changes:
	// a plan that configures fix rounds with nothing to re-run would look
	// fine for hours and then quietly ignore its first real verdict.
	if tp.MaxFixRounds > 0 {
		if _, ok := tp.WriterRound(); !ok {
			return fmt.Errorf("maxFixRounds is %d but the plan has no writing round to re-open (ADR-0017)", tp.MaxFixRounds)
		}
	}
	// A role name is one workload; its writes flag must not flip between
	// rounds, or the same pod shape would need to be both reader and writer.
	writesByRole := map[string]bool{}
	shadowByRole := map[string]bool{}
	for i, round := range tp.Rounds {
		if len(round.Roles) == 0 {
			return fmt.Errorf("round %d has no roles", i+1)
		}
		writers := 0
		seen := map[string]bool{}
		for _, r := range round.Roles {
			if !roleName.MatchString(r.Name) {
				return fmt.Errorf("round %d: role name %q must be a lowercase DNS label", i+1, r.Name)
			}
			if r.Name == work.AskRole {
				return fmt.Errorf("round %d: role name %q is reserved for Asks (ADR-0082)", i+1, r.Name)
			}
			if r.Name == work.ChatRole {
				return fmt.Errorf("round %d: role name %q is reserved for chat messages (ADR-0128)", i+1, r.Name)
			}
			if len(r.Name) > 30 {
				return fmt.Errorf("round %d: role name %q exceeds 30 characters (it becomes a workload name suffix)", i+1, r.Name)
			}
			if seen[r.Name] {
				return fmt.Errorf("round %d: role %q appears twice", i+1, r.Name)
			}
			seen[r.Name] = true
			if r.Cap < 0 {
				return fmt.Errorf("round %d: role %q cap must not be negative", i+1, r.Name)
			}
			if r.Planner && r.Writes {
				return fmt.Errorf("round %d: role %q is a planner and a writer; a planner returns created Work Items and never writes (ADR-0031)", i+1, r.Name)
			}
			if r.Shadow {
				if err := validateShadow(i+1, r, round); err != nil {
					return err
				}
			}
			if prev, ok := shadowByRole[r.Name]; ok && prev != r.Shadow {
				return fmt.Errorf("role %q is a shadow in one round and not in another — one role, one shadow flag (ADR-0096)", r.Name)
			}
			shadowByRole[r.Name] = r.Shadow
			if prev, ok := writesByRole[r.Name]; ok && prev != r.Writes {
				return fmt.Errorf("role %q is a writer in one round and a reader in another — one role, one workload, one writes flag", r.Name)
			}
			writesByRole[r.Name] = r.Writes
			if r.Writes {
				writers++
			}
		}
		if writers > 1 {
			return fmt.Errorf("round %d has %d writers; a round admits at most one (ADR-0010)", i+1, writers)
		}
		if writers > 0 && writers != len(round.Roles) {
			return fmt.Errorf("round %d mixes a writer with readers; a round is either readers or one writer (ADR-0010)", i+1)
		}
		// Checked after the structural rules, so a malformed round reports
		// what is actually wrong with it first.
		//
		// A fan-out without caps does not fan out. The claim authorizes
		// min(cap, poolRemaining) and holds it for the whole Run (ADR-0012),
		// so an uncapped first reader reserves the ENTIRE pool and every
		// sibling is refused ErrBudgetExhausted — the fan-out silently
		// becomes a queue of one. Caps are what make readers concurrent, so
		// they are required wherever a metered Round has more than one Role.
		if tp.Pool > 0 && len(round.Roles) > 1 {
			for _, r := range round.Roles {
				if r.Cap == 0 {
					return fmt.Errorf("round %d: role %q needs a cap — in a %d-role round an uncapped Run reserves the whole pool and starves its siblings (ADR-0012)",
						i+1, r.Name, len(round.Roles))
				}
			}
		}
	}
	return nil
}

// validateShadow checks one shadow Role against its Round (ADR-0096).
func validateShadow(round int, r Role, in Round) error {
	if r.Writes {
		return fmt.Errorf("round %d: role %q is a shadow and a writer; only a reading Role can be a shadow (ADR-0096)", round, r.Name)
	}
	if r.Planner {
		return fmt.Errorf("round %d: role %q is a shadow and a planner; a planner's created Work Items act, so it cannot be a shadow (ADR-0096)", round, r.Name)
	}
	if r.Cap <= 0 {
		return fmt.Errorf("round %d: shadow role %q needs its own cap (ADR-0096)", round, r.Name)
	}
	for _, other := range in.Roles {
		if !other.Shadow {
			return nil
		}
	}
	return fmt.Errorf("round %d: shadow role %q needs a reading Role beside it that is not a shadow (ADR-0096)", round, r.Name)
}

// IsShadow reports whether a team's role is configured as a shadow
// (ADR-0096).
func (p Plans) IsShadow(team, role string) bool {
	tp, ok := p[team]
	if !ok || role == "" {
		return false
	}
	for _, round := range tp.Rounds {
		for _, r := range round.Roles {
			if r.Name == role {
				return r.Shadow
			}
		}
	}
	return false
}

// Cap returns a role's cap as a plain float for callers converting to other
// shapes.
func (r Role) CapUSD() float64 { return float64(r.Cap) }

// HasRole reports whether any Round of the plan names the role.
func (p TeamPlan) HasRole(role string) bool {
	for _, round := range p.Rounds {
		for _, r := range round.Roles {
			if r.Name == role {
				return true
			}
		}
	}
	return false
}

// MaxRounds returns the most Rounds a Shift of the team can run: the plan's
// Rounds and, for each fix Round the loop allows, the re-opened writing Round
// and the review Round after it (ADR-0017). Zero for an unknown team.
func (p Plans) MaxRounds(team string) int {
	tp, ok := p[team]
	if !ok {
		return 0
	}
	return len(tp.Rounds) + 2*max(tp.MaxFixRounds, 0)
}

// IsPlanner reports whether a team's role is configured as a planner.
func (p Plans) IsPlanner(team, role string) bool {
	tp, ok := p[team]
	if !ok || role == "" {
		return false
	}
	for _, round := range tp.Rounds {
		for _, r := range round.Roles {
			if r.Name == role {
				return r.Planner
			}
		}
	}
	return false
}

// RoleCap returns a role's cap for the claim path: the per-Run ceiling the
// authorization is bounded by. Zero (and an unknown role) mean "pool only".
func (p Plans) RoleCap(team, role string) float64 {
	tp, ok := p[team]
	if !ok {
		return 0
	}
	for _, round := range tp.Rounds {
		for _, r := range round.Roles {
			if r.Name == role {
				return float64(r.Cap)
			}
		}
	}
	return 0
}

// Hash identifies a team's plan as ploegd parsed it: "sha256:" and the hex
// digest of the plan's JSON encoding, whose field order is fixed. Two Runs
// with the same hash ran under the same pool, Rounds, Roles, caps and fix
// bound (ADR-0091). A plan-less team has no hash.
func (p Plans) Hash(team string) string {
	tp, ok := p[team]
	if !ok {
		return ""
	}
	b, err := json.Marshal(tp)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}
