package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// OperatorToolCall is one tool call of a Run without its text (ADR-0235).
type OperatorToolCall struct {
	Seq            int64      `json:"seq"`
	StartedAt      time.Time  `json:"startedAt"`
	FinishedAt     *time.Time `json:"finishedAt"`
	Tool           string     `json:"tool"`
	Kind           string     `json:"kind"`
	Program        string     `json:"program"`
	MissingProgram string     `json:"missingProgram"`
	Skill          string     `json:"skill"`
	Status         string     `json:"status"`
	ExitCode       *int       `json:"exitCode"`
	Failure        string     `json:"failure"`
	OutputBytes    int64      `json:"outputBytes"`
}

// ToolCallsShown picks which calls of a Run OperatorToolCalls returns.
type ToolCallsShown string

// The choices of ToolCallsShown.
const (
	ToolCallsAll    ToolCallsShown = "all"
	ToolCallsFailed ToolCallsShown = "failed"
	ToolCallsSkills ToolCallsShown = "skills"
)

// OperatorToolCallPage is one page of a Run's tool calls in the order they
// began. UpToDate is false while ploegd has not read the newest entries of the
// Run's transcript yet.
type OperatorToolCallPage struct {
	Calls    []OperatorToolCall
	HasMore  bool
	UpToDate bool
}

// OperatorToolCalls reads the tool calls of Run runID after sequence number
// after. A Run outside teams (nil means every team) is ErrOperatorNotFound.
func (s *Store) OperatorToolCalls(ctx context.Context, runID int64, teams []string, shown ToolCallsShown, after int64, limit int) (OperatorToolCallPage, error) {
	var page OperatorToolCallPage
	err := s.pool.QueryRow(ctx, `SELECT COALESCE(t.calls_entries >= t.entries, true)
		FROM agent_runs r JOIN work_items i ON i.id = r.work_item_id LEFT JOIN run_transcript_totals t ON t.run_id = r.id
		WHERE r.id = $1 AND ($2::text[] IS NULL OR i.team = ANY($2))`, runID, teams).Scan(&page.UpToDate)
	if errors.Is(err, pgx.ErrNoRows) {
		return page, ErrOperatorNotFound
	}
	if err != nil {
		return page, err
	}
	rows, err := s.pool.Query(ctx, `SELECT seq, started_at, finished_at, tool, kind, program, missing_program, skill, status, exit_code, failure, output_bytes
		FROM run_tool_calls WHERE run_id = $1 AND seq > $2
			AND ($3 = 'all' OR $3 = 'failed' AND (failure <> '' OR missing_program <> '') OR $3 = 'skills' AND skill <> '')
		ORDER BY seq LIMIT $4`, runID, after, string(shown), limit+1)
	if err != nil {
		return page, err
	}
	if page.Calls, err = pgx.CollectRows(rows, pgx.RowToStructByPos[OperatorToolCall]); err != nil {
		return page, err
	}
	if len(page.Calls) > limit {
		page.Calls, page.HasMore = page.Calls[:limit], true
	}
	return page, nil
}

// OperatorAgentHealth is how one agent, in one version on one model, did: its
// Runs, what went wrong in their tool calls, and which skills it opened of
// those it was offered.
type OperatorAgentHealth struct {
	Agent           string                 `json:"agent"`
	Version         string                 `json:"version"`
	Model           string                 `json:"model"`
	Runs            int64                  `json:"runs"`
	FailedRuns      int64                  `json:"failedRuns"`
	StuckRuns       int64                  `json:"stuckRuns"`
	Calls           int64                  `json:"calls"`
	FailedCalls     int64                  `json:"failedCalls"`
	ToolSeconds     float64                `json:"toolSeconds"`
	RunSeconds      float64                `json:"runSeconds"`
	Failures        []OperatorCallFailure  `json:"failures"`
	MissingPrograms []OperatorMissingTool  `json:"missingPrograms"`
	Skills          []OperatorSkillReading `json:"skills"`
}

// OperatorCallFailure counts the calls that failed for one reason with one
// tool and program.
type OperatorCallFailure struct {
	Reason  string `json:"reason"`
	Tool    string `json:"tool"`
	Program string `json:"program"`
	Calls   int64  `json:"calls"`
	Runs    int64  `json:"runs"`
}

// OperatorMissingTool counts the calls that ran into a program the agent's
// image does not have.
type OperatorMissingTool struct {
	Program string `json:"program"`
	Calls   int64  `json:"calls"`
	Runs    int64  `json:"runs"`
}

// OperatorSkillReading counts the Runs that were offered a skill and those that
// opened it.
type OperatorSkillReading struct {
	Name    string `json:"name"`
	Offered int64  `json:"offered"`
	Opened  int64  `json:"opened"`
}

const (
	maxHealthFailures = 25
	maxHealthSkills   = 100
)

// OperatorAgents reads how each agent did in the Runs of teams (nil means
// every team) that started since, busiest agent first.
func (s *Store) OperatorAgents(ctx context.Context, teams []string, since time.Time) ([]OperatorAgentHealth, error) {
	rows, err := s.pool.Query(ctx, `WITH runs AS (
			SELECT r.id, COALESCE(NULLIF(r.harness_profile, ''), NULLIF(r.harness, ''), 'unknown') AS agent, COALESCE(r.harness_version, '') AS version,
				COALESCE(NULLIF(r.model_selected, ''), r.configured_model, '') AS model, r.outcome,
				EXTRACT(EPOCH FROM COALESCE(r.finished_at, now()) - COALESCE(r.prompt_started_at, r.started_at))::float8 AS seconds
			FROM agent_runs r JOIN work_items i ON i.id = r.work_item_id
			WHERE r.started_at >= $2 AND r.state <> 'pending' AND ($1::text[] IS NULL OR i.team = ANY($1))
		), calls AS (
			SELECT u.agent, u.version, u.model, c.* FROM runs u JOIN run_tool_calls c ON c.run_id = u.id
		), reasons AS (
			SELECT agent, version, model, failure, tool, program, count(*) AS n, count(DISTINCT run_id) AS in_runs,
				row_number() OVER (PARTITION BY agent, version, model ORDER BY count(*) DESC, failure, tool, program) AS place
			FROM calls WHERE failure <> '' GROUP BY 1, 2, 3, 4, 5, 6
		), missing AS (
			SELECT agent, version, model, missing_program, count(*) AS n, count(DISTINCT run_id) AS in_runs
			FROM calls WHERE missing_program <> '' GROUP BY 1, 2, 3, 4
		), read AS (
			SELECT u.agent, u.version, u.model, k.name, count(DISTINCT u.id) FILTER (WHERE k.offered) AS offered,
				count(DISTINCT u.id) FILTER (WHERE NOT k.offered) AS opened,
				row_number() OVER (PARTITION BY u.agent, u.version, u.model ORDER BY count(DISTINCT u.id) FILTER (WHERE NOT k.offered) DESC, count(*) DESC, k.name) AS place
			FROM runs u JOIN (SELECT run_id, name, true AS offered FROM run_offered_skills
				UNION ALL SELECT run_id, skill, false FROM run_tool_calls WHERE skill <> '') k ON k.run_id = u.id
			GROUP BY 1, 2, 3, 4
		)
		SELECT u.agent, u.version, u.model, count(*), count(*) FILTER (WHERE u.outcome = 'failed'), count(*) FILTER (WHERE u.outcome = 'stuck'),
			COALESCE((SELECT count(*) FROM calls c WHERE (c.agent, c.version, c.model) = (u.agent, u.version, u.model)), 0),
			COALESCE((SELECT count(*) FROM calls c WHERE (c.agent, c.version, c.model) = (u.agent, u.version, u.model) AND c.failure <> ''), 0),
			COALESCE((SELECT sum(EXTRACT(EPOCH FROM c.finished_at - c.started_at)) FROM calls c WHERE (c.agent, c.version, c.model) = (u.agent, u.version, u.model)), 0)::float8,
			COALESCE(sum(u.seconds), 0)::float8,
			COALESCE((SELECT jsonb_agg(jsonb_build_object('reason', f.failure, 'tool', f.tool, 'program', f.program, 'calls', f.n, 'runs', f.in_runs) ORDER BY f.place)
				FROM reasons f WHERE (f.agent, f.version, f.model) = (u.agent, u.version, u.model) AND f.place <= $3), '[]'),
			COALESCE((SELECT jsonb_agg(jsonb_build_object('program', m.missing_program, 'calls', m.n, 'runs', m.in_runs) ORDER BY m.n DESC, m.missing_program)
				FROM missing m WHERE (m.agent, m.version, m.model) = (u.agent, u.version, u.model)), '[]'),
			COALESCE((SELECT jsonb_agg(jsonb_build_object('name', k.name, 'offered', k.offered, 'opened', k.opened) ORDER BY k.place)
				FROM read k WHERE (k.agent, k.version, k.model) = (u.agent, u.version, u.model) AND k.place <= $4), '[]')
		FROM runs u GROUP BY u.agent, u.version, u.model ORDER BY count(*) DESC, u.agent, u.version, u.model`,
		teams, since, maxHealthFailures, maxHealthSkills)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[OperatorAgentHealth])
}
