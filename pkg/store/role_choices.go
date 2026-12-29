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
}

func storedChoiceOf(c work.RoleChoice) storedRoleChoice {
	out := storedRoleChoice{Harness: c.Harness, Model: c.Model, Agent: c.Agent, Skills: c.Skills, Tools: c.Tools, MaxBudgetUSD: c.MaxBudgetUSD, MaxMinutes: c.MaxMinutes}
	if c.WhenStuck != nil {
		next := storedChoiceOf(*c.WhenStuck)
		out.WhenStuck = &next
	}
	return out
}

func (c storedRoleChoice) choice(role string, instructions map[string]string, at string) work.RoleChoice {
	out := work.RoleChoice{Role: role, Harness: c.Harness, Model: c.Model, Agent: c.Agent, Instructions: instructions[at],
		Skills: c.Skills, Tools: c.Tools, MaxBudgetUSD: c.MaxBudgetUSD, MaxMinutes: c.MaxMinutes}
	if c.WhenStuck != nil {
		next := c.WhenStuck.choice(role, instructions, at+whenStuckInstructions)
		out.WhenStuck = &next
	}
	return out
}

// whenStuckInstructions follows a Role in the key that holds the instructions
// of the agent it goes on with when it is stuck. No Role has a slash in it.
const whenStuckInstructions = "/whenStuck"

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

func workItemChoice(ctx context.Context, tx pgx.Tx, workItemID int64, role string) (work.RoleChoice, error) {
	var stored storedChoices
	if err := tx.QueryRow(ctx, `SELECT role_choices, role_instructions FROM work_items WHERE id = $1`, workItemID).
		Scan(&stored.choices, &stored.instructions); err != nil {
		return work.RoleChoice{}, err
	}
	choices, err := stored.decode()
	return choices.For(role), err
}

// RunChoice is what a person chose for the Role of the Run with this token,
// and the zero choice when nobody did.
func (s *Store) RunChoice(ctx context.Context, token string) (work.RoleChoice, error) {
	var stored storedChoices
	var role string
	err := s.pool.QueryRow(ctx, `SELECT r.role, w.role_choices, w.role_instructions
		FROM agent_runs r JOIN work_items w ON w.id = r.work_item_id WHERE r.run_token = $1`, token).
		Scan(&role, &stored.choices, &stored.instructions)
	if errors.Is(err, pgx.ErrNoRows) {
		return work.RoleChoice{}, ErrUnknownRun
	}
	if err != nil {
		return work.RoleChoice{}, err
	}
	choices, err := stored.decode()
	return choices.For(role), err
}

// roleChoicesSQL reads a role_instructions and a role_choices column as a JSON
// list of OperatorRoleChoice.
func roleChoicesSQL(instructions, choices string) string {
	return `COALESCE((SELECT jsonb_agg(` + roleChoiceFields("c.value", instructions+`->>c.key`) + ` || jsonb_build_object('role', c.key, 'whenStuck',
			CASE WHEN c.value ? 'whenStuck' THEN ` + roleChoiceFields("(c.value->'whenStuck')", instructions+`->>(c.key || '`+whenStuckInstructions+`')`) + ` END) ORDER BY c.key)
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
