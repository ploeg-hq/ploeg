package store

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

type storedRoleChoice struct {
	Harness      string            `json:"harness,omitempty"`
	Model        string            `json:"model,omitempty"`
	Agent        work.ChosenAgent  `json:"agent,omitzero"`
	Skills       []string          `json:"skills,omitzero"`
	Tools        []string          `json:"tools,omitzero"`
	MaxBudgetUSD float64           `json:"maxBudgetUsd,omitempty"`
	MaxMinutes   int               `json:"maxMinutes,omitempty"`
	WhenStuck    *storedRoleChoice `json:"whenStuck,omitempty"`
	Trial        *storedRoleTrial  `json:"trial,omitempty"`
	RunsOn       string            `json:"runsOn,omitempty"`
}

type storedRoleTrial struct {
	Ref   string `json:"ref"`
	Tasks int    `json:"tasks"`
	storedRoleChoice
}

func storedChoiceOf(c work.RoleChoice) storedRoleChoice {
	out := storedRoleChoice{Harness: c.Harness, Model: c.Model, Agent: c.Agent, Skills: c.Skills, Tools: c.Tools, MaxBudgetUSD: c.MaxBudgetUSD, MaxMinutes: c.MaxMinutes, RunsOn: c.RunsOn}
	if c.WhenStuck != nil {
		next := storedChoiceOf(*c.WhenStuck)
		out.WhenStuck = &next
	}
	if c.Trial != nil {
		out.Trial = &storedRoleTrial{Ref: c.Trial.Ref, Tasks: c.Trial.Tasks, storedRoleChoice: storedChoiceOf(c.Trial.RoleChoice)}
	}
	return out
}

func (c storedRoleChoice) choice(role string, instructions map[string]string, at string) work.RoleChoice {
	out := work.RoleChoice{Role: role, Harness: c.Harness, Model: c.Model, Agent: c.Agent, Instructions: instructions[at],
		Skills: c.Skills, Tools: c.Tools, MaxBudgetUSD: c.MaxBudgetUSD, MaxMinutes: c.MaxMinutes, RunsOn: c.RunsOn}
	if c.WhenStuck != nil {
		next := c.WhenStuck.choice(role, instructions, at+whenStuckInstructions)
		out.WhenStuck = &next
	}
	if c.Trial != nil {
		out.Trial = &work.RoleTrial{Ref: c.Trial.Ref, Tasks: c.Trial.Tasks, RoleChoice: c.Trial.choice(role, instructions, at+trialInstructions)}
	}
	return out
}

// whenStuckInstructions and trialInstructions follow a Role in the key that
// holds the instructions of the agent it goes on with when it is stuck, and of
// the one that is tried next to it. No Role has a slash in it.
const (
	whenStuckInstructions = "/whenStuck"
	trialInstructions     = "/trial"
)

// storedChoices are choices as two columns hold them, each an object with one
// member per Role or NULL when there is none. Instructions are a person's own
// words, so they have a column dashboards are not given.
type storedChoices struct {
	choices, instructions []byte
}

func encodeRoleChoices(choices work.RoleChoices) (storedChoices, error) {
	var out storedChoices
	if len(choices) == 0 {
		return out, nil
	}
	stored, instructions := make(map[string]storedRoleChoice, len(choices)), map[string]string{}
	for _, c := range choices {
		stored[c.Role] = storedChoiceOf(c)
		if c.Instructions != "" {
			instructions[c.Role] = c.Instructions
		}
		if c.WhenStuck != nil && c.WhenStuck.Instructions != "" {
			instructions[c.Role+whenStuckInstructions] = c.WhenStuck.Instructions
		}
		if c.Trial != nil && c.Trial.Instructions != "" {
			instructions[c.Role+trialInstructions] = c.Trial.Instructions
		}
	}
	var err error
	if out.choices, err = json.Marshal(stored); err != nil || len(instructions) == 0 {
		return out, err
	}
	out.instructions, err = json.Marshal(instructions)
	return out, err
}

func (s storedChoices) decode() (work.RoleChoices, error) {
	if len(s.choices) == 0 {
		return nil, nil
	}
	var stored map[string]storedRoleChoice
	if err := json.Unmarshal(s.choices, &stored); err != nil {
		return nil, err
	}
	var instructions map[string]string
	if len(s.instructions) > 0 {
		if err := json.Unmarshal(s.instructions, &instructions); err != nil {
			return nil, err
		}
	}
	choices := make(work.RoleChoices, 0, len(stored))
	for role, c := range stored {
		choices = append(choices, c.choice(role, instructions, role))
	}
	return choices.Sorted(), nil
}

func nonNilChoices(choices work.RoleChoices) work.RoleChoices {
	if choices == nil {
		return work.RoleChoices{}
	}
	return choices
}

// RunChoice is what a person chose for the Role of the Run with this token,
// and the zero choice when nobody did.
func (s *Store) RunChoice(ctx context.Context, token string) (work.RoleChoice, error) {
	return runChoice(ctx, s.pool, token)
}

func runChoice(ctx context.Context, q rowQuerier, token string) (work.RoleChoice, error) {
	var stored storedChoices
	var role string
	var tried bool
	err := q.QueryRow(ctx, `SELECT r.role, r.shadow AND r.trial IS NOT NULL, w.role_choices, w.role_instructions
		FROM agent_runs r JOIN work_items w ON w.id = r.work_item_id WHERE r.run_token = $1`, token).
		Scan(&role, &tried, &stored.choices, &stored.instructions)
	if errors.Is(err, pgx.ErrNoRows) {
		return work.RoleChoice{}, ErrUnknownRun
	}
	if err != nil {
		return work.RoleChoice{}, err
	}
	choices, err := stored.decode()
	choice := choices.For(role)
	if tried && choice.Trial != nil {
		return choice.Trial.RoleChoice, err
	}
	return choice, err
}

// runChoiceSQL is the stored choice of Run r for its Role on Work Item w.
const runChoiceSQL = `(CASE WHEN r.shadow AND r.trial IS NOT NULL THEN w.role_choices->r.role->'trial' ELSE w.role_choices->r.role END)`

// roleChoicesSQL reads a role_instructions and a role_choices column as a JSON
// list of OperatorRoleChoice.
func roleChoicesSQL(instructions, choices string) string {
	return `COALESCE((SELECT jsonb_agg(` + roleChoiceFields("c.value", instructions+`->>c.key`) + ` || jsonb_build_object('role', c.key, 'runsOn', c.value->'runsOn', 'whenStuck',
			CASE WHEN c.value ? 'whenStuck' THEN ` + roleChoiceFields("(c.value->'whenStuck')", instructions+`->>(c.key || '`+whenStuckInstructions+`')`) + ` END, 'trial',
			CASE WHEN c.value ? 'trial' THEN ` + roleChoiceFields("(c.value->'trial')", instructions+`->>(c.key || '`+trialInstructions+`')`) + `
				|| jsonb_build_object('ref', c.value->'trial'->'ref', 'tasks', c.value->'trial'->'tasks') END) ORDER BY c.key)
		FROM jsonb_each(` + choices + `) c), '[]'::jsonb)`
}

func roleChoiceFields(choice, instructions string) string {
	return `jsonb_build_object('harness', ` + choice + `->'harness', 'model', ` + choice + `->'model',
		'agent', CASE WHEN ` + choice + ` ? 'agent' THEN jsonb_build_object('ref', ` + choice + `->'agent'->'ref', 'name', ` + choice + `->'agent'->'name') END,
		'skills', ` + choice + `->'skills', 'tools', ` + choice + `->'tools', 'maxBudgetUsd', ` + choice + `->'maxBudgetUsd', 'maxMinutes', ` + choice + `->'maxMinutes',
		'instructions', ` + instructions + `)`
}

// OperatorChosenAgent is the consumer's own agent a choice was made from.
type OperatorChosenAgent struct {
	Ref  *string `json:"ref"`
	Name *string `json:"name"`
}

// OperatorRoleChoice is a Work Item's choice for one Role as operator reads
// give it; null leaves that part to the Work Item's harness, the model its
// admission named, and then the Role's own.
type OperatorRoleChoice struct {
	Role string `json:"role"`
	OperatorChosen
	// WhenStuck is the agent the Role goes on with when a Run of it ends
	// stuck (ADR-0222); null leaves that to a person.
	WhenStuck *OperatorChosen `json:"whenStuck"`
	// Trial is the agent that is tried next to this one (ADR-0224); null
	// when none is.
	Trial *OperatorRoleTrial `json:"trial"`
	// RunsOn is "own-computer" when the person's own computer runs the
	// Role's agent (ADR-0232); null when the cluster does.
	RunsOn *string `json:"runsOn"`
}

// OperatorRoleTrial is a choice that is tried for a number of tasks.
type OperatorRoleTrial struct {
	Ref   string `json:"ref"`
	Tasks int    `json:"tasks"`
	OperatorChosen
}

// OperatorChosen is what one choice asks for.
type OperatorChosen struct {
	Harness      *string              `json:"harness"`
	Model        *string              `json:"model"`
	Agent        *OperatorChosenAgent `json:"agent"`
	Instructions *string              `json:"instructions"`
	Skills       []string             `json:"skills"`
	Tools        []string             `json:"tools"`
	MaxBudgetUSD *float64             `json:"maxBudgetUsd"`
	MaxMinutes   *int                 `json:"maxMinutes"`
}
