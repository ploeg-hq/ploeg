package store

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

type storedRoleChoice struct {
	Harness      string           `json:"harness,omitempty"`
	Model        string           `json:"model,omitempty"`
	Agent        work.ChosenAgent `json:"agent,omitzero"`
	Skills       []string         `json:"skills,omitzero"`
	Tools        []string         `json:"tools,omitzero"`
	MaxBudgetUSD float64          `json:"maxBudgetUsd,omitempty"`
	MaxMinutes   int              `json:"maxMinutes,omitempty"`
}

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
		stored[c.Role] = storedRoleChoice{Harness: c.Harness, Model: c.Model, Agent: c.Agent, Skills: c.Skills, Tools: c.Tools, MaxBudgetUSD: c.MaxBudgetUSD, MaxMinutes: c.MaxMinutes}
		if c.Instructions != "" {
			instructions[c.Role] = c.Instructions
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
		choices = append(choices, work.RoleChoice{Role: role, Harness: c.Harness, Model: c.Model, Agent: c.Agent, Instructions: instructions[role],
			Skills: c.Skills, Tools: c.Tools, MaxBudgetUSD: c.MaxBudgetUSD, MaxMinutes: c.MaxMinutes})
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

// roleChoicesFrom, roleChoicesOf and roleChoicesTo wrap the role_instructions
// and role_choices columns in the SQL that reads them as a JSON list of
// OperatorRoleChoice.
const (
	roleChoicesFrom = `COALESCE((SELECT jsonb_agg(jsonb_build_object('role', c.key, 'harness', c.value->'harness', 'model', c.value->'model',
		'agent', CASE WHEN c.value ? 'agent' THEN jsonb_build_object('ref', c.value->'agent'->'ref', 'name', c.value->'agent'->'name') END,
		'skills', c.value->'skills', 'tools', c.value->'tools', 'maxBudgetUsd', c.value->'maxBudgetUsd', 'maxMinutes', c.value->'maxMinutes',
		'instructions', `
	roleChoicesOf = `->>c.key) ORDER BY c.key)
		FROM jsonb_each(`
	roleChoicesTo = `) c), '[]'::jsonb)`
)

// OperatorChosenAgent is the consumer's own agent a choice was made from.
type OperatorChosenAgent struct {
	Ref  *string `json:"ref"`
	Name *string `json:"name"`
}

// OperatorRoleChoice is a Work Item's choice for one Role as operator reads
// give it; null leaves that part to the Work Item's harness, the model its
// admission named, and then the Role's own.
type OperatorRoleChoice struct {
	Role         string               `json:"role"`
	Harness      *string              `json:"harness"`
	Model        *string              `json:"model"`
	Agent        *OperatorChosenAgent `json:"agent"`
	Instructions *string              `json:"instructions"`
	Skills       []string             `json:"skills"`
	Tools        []string             `json:"tools"`
	MaxBudgetUSD *float64             `json:"maxBudgetUsd"`
	MaxMinutes   *int                 `json:"maxMinutes"`
}
