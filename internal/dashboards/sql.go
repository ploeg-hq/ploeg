package dashboards

import "strings"

// runsQuery is query with the Runs the filters on the dashboard leave as runs
// and their tool calls as calls.
func runsQuery(query string) string {
	return squeeze(`WITH runs AS (
		SELECT * FROM run_facts WHERE $__timeFilter(started_at)
		AND agent IN (${agent:sqlstring}) AND model IN (${model:sqlstring}) AND team IN (${team:sqlstring}) AND role IN (${role:sqlstring})
	), calls AS (` + callsOf("runs") + `) ` + withMore(query))
}

func callsOf(runs string) string {
	return `SELECT r.agent, r.agent_version, r.model, r.team, r.role, r.result, c.run_id, c.seq, c.started_at, c.finished_at, c.tool, c.kind, c.program,
		c.missing_program, c.skill, c.exit_code, c.failure, c.output_bytes, COALESCE(EXTRACT(EPOCH FROM c.finished_at - c.started_at), 0)::float8 AS seconds
		FROM ` + runs + ` r JOIN run_tool_calls c ON c.run_id = r.run_id`
}

// withMore lets query go on with common table expressions of its own: one that
// starts with a comma continues the list.
func withMore(query string) string { return strings.TrimSpace(query) }

func squeeze(query string) string { return strings.Join(strings.Fields(query), " ") }

// toolTime is the part of each Run in which at least one tool ran: calls that
// ran beside each other count once.
const toolTime = `, spans AS (
	SELECT run_id, started_at, finished_at, max(finished_at) OVER (PARTITION BY run_id ORDER BY started_at, finished_at ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING) AS busy_until
	FROM calls WHERE finished_at IS NOT NULL
), tool_time AS (
	SELECT run_id, sum(GREATEST(0, EXTRACT(EPOCH FROM finished_at - GREATEST(started_at, COALESCE(busy_until, started_at)))))::float8 AS tool_seconds
	FROM spans GROUP BY run_id
)`

// answers are the moments the model worked: from the end of everything that
// ran before a tool call to the start of that call.
const answers = `, steps AS (
	SELECT c.run_id, c.agent, c.model, c.seq, c.started_at,
		GREATEST(max(c.finished_at) OVER (PARTITION BY c.run_id ORDER BY c.started_at, c.seq ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING), r.prompt_started_at) AS free_at
	FROM calls c JOIN runs r ON r.run_id = c.run_id
), answers AS (
	SELECT run_id, agent, model, started_at, free_at, EXTRACT(EPOCH FROM started_at - free_at)::float8 AS seconds
	FROM steps WHERE started_at > free_at
)`

const (
	share      = `(count(*) FILTER (WHERE %s))::float8 / NULLIF(count(*), 0)`
	ended      = `result <> 'running'`
	bucket     = `date_trunc('${per:raw}', %s)`
	askedWrong = `failure IN ('invalid_arguments', 'unknown_tool', 'edit_mismatch', 'missing_file')`
	wasRefused = `failure IN ('command_not_found', 'denied', 'no_route')`
	median     = `percentile_cont(0.5) WITHIN GROUP (ORDER BY %s)`
	p90        = `percentile_cont(0.9) WITHIN GROUP (ORDER BY %s)`
)
