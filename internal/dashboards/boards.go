package dashboards

import "fmt"

const oneRunUID = "ploeg-agents-run"

// All is every dashboard, in the order people read them.
func All() []Board {
	return []Board{versions(), failures(), timeSpent(), contextUse(), skills(), sideBySide(), oneRun()}
}

var runColumns = []column{{name: "Run", run: true}, {name: "from", hidden: true}, {name: "to", hidden: true}}

// runCells are the cells behind runColumns for the Run in alias.
func runCells(alias string) string {
	return fmt.Sprintf(`%[1]s.run_id AS "Run", (EXTRACT(EPOCH FROM %[1]s.started_at) * 1000 - 60000)::bigint AS "from",
		(EXTRACT(EPOCH FROM COALESCE(%[1]s.finished_at, now())) * 1000 + 60000)::bigint AS "to"`, alias)
}

func runTable(columns ...column) []column {
	return append(append([]column{}, runColumns...), columns...)
}

func versions() Board {
	return Board{
		UID: "ploeg-agents-versions", Title: "Agents 1: versions and results", from: "now-14d", variables: runFilters(),
		Description: "Which agent ran in which version on which model, how its Runs ended, and whether a new version made it better or worse.",
		rows: []row{
			{panels: []panel{
				number{title: "Runs", sql: runsQuery(`SELECT count(*) FROM runs`)}.panel(),
				number{title: "Finished", unit: "percentunit", description: "Runs that delivered something or found nothing to change, of all Runs that ended.",
					sql: runsQuery(`SELECT ` + fmt.Sprintf(share, `result = 'finished'`) + ` FROM runs WHERE ` + ended)}.panel(),
				number{title: "Stuck", unit: "percentunit", description: "The agent stopped and asked a person.",
					sql: runsQuery(`SELECT ` + fmt.Sprintf(share, `result = 'stuck'`) + ` FROM runs WHERE ` + ended)}.panel(),
				number{title: "Agent failed", unit: "percentunit", description: "The agent stopped with an error, ran out of time or budget, or said nothing for too long.",
					sql: runsQuery(`SELECT ` + fmt.Sprintf(share, `result = 'agent_failed'`) + ` FROM runs WHERE ` + ended)}.panel(),
				number{title: "Platform failed", unit: "percentunit", description: "The machine, the model gateway or a shared budget ended the Run. The agent did nothing wrong.",
					sql: runsQuery(`SELECT ` + fmt.Sprintf(share, `result = 'platform_failed'`) + ` FROM runs WHERE ` + ended)}.panel(),
				number{title: "On the newest version", unit: "percentunit", description: "Runs in the version of their agent that was seen last. A low number after an upgrade means an old image is still in use.",
					sql: runsQuery(`, newest AS (SELECT DISTINCT ON (agent) agent, agent_version FROM runs WHERE agent_version <> 'unknown' ORDER BY agent, started_at DESC)
						SELECT ` + fmt.Sprintf(share, `n.agent IS NOT NULL`) + ` FROM runs r LEFT JOIN newest n ON (n.agent, n.agent_version) = (r.agent, r.agent_version)
						WHERE r.agent IN (SELECT agent FROM newest)`)}.panel(),
			}},
			{panels: []panel{
				table{title: "Every agent, version and model", width: 24, height: 12,
					description: "One row per combination that ran. Failed calls are tool calls that failed, of all tool calls. Cost is what the model gateway counted; a model of your own counts as nothing.",
					columns: []column{{name: "Runs", unit: "none", width: 70}, {name: "Finished", unit: "percentunit", gauge: true, maximum: 1}, {name: "Stuck", unit: "percentunit", heat: true, maximum: 0.4},
						{name: "Agent failed", unit: "percentunit", heat: true, maximum: 0.4}, {name: "Platform failed", unit: "percentunit", heat: true, maximum: 0.4},
						{name: "Failed calls", unit: "percentunit", decimals: 1, heat: true, maximum: 0.25}, {name: "Typical time", unit: "s", decimals: 1}, {name: "Cost per Run", unit: "currencyUSD", decimals: 2},
						{name: "First Run", unit: "dateTimeFromNow"}, {name: "Last Run", unit: "dateTimeFromNow"}},
					sql: runsQuery(`, wrong AS (SELECT agent, agent_version, model, ` + fmt.Sprintf(share, `failure <> ''`) + ` AS part FROM calls GROUP BY 1, 2, 3)
						SELECT r.agent AS "Agent", r.agent_version AS "Version", r.model AS "Model", count(*) AS "Runs",
							` + ofEnded("finished") + ` AS "Finished", ` + ofEnded("stuck") + ` AS "Stuck", ` + ofEnded("agent_failed") + ` AS "Agent failed", ` + ofEnded("platform_failed") + ` AS "Platform failed",
							max(w.part) AS "Failed calls", ` + fmt.Sprintf(median, "r.work_seconds") + ` AS "Typical time", avg(r.cost_usd) AS "Cost per Run",
							min(r.started_at) AS "First Run", max(r.started_at) AS "Last Run"
						FROM runs r LEFT JOIN wrong w ON (w.agent, w.agent_version, w.model) = (r.agent, r.agent_version, r.model)
						GROUP BY 1, 2, 3 ORDER BY 4 DESC, 1, 2`)}.panel(),
			}},
			{title: "Over time", panels: []panel{
				chart{title: "How Runs ended", width: 12, height: 9, bars: true, stacked: true, colours: resultColours, unit: "none",
					sql: runsQuery(`SELECT ` + fmt.Sprintf(bucket, "started_at") + ` AS time, count(*) FILTER (WHERE result = 'finished') AS "Finished", count(*) FILTER (WHERE result = 'stuck') AS "Stuck",
						count(*) FILTER (WHERE result = 'agent_failed') AS "Agent failed", count(*) FILTER (WHERE result = 'platform_failed') AS "Platform failed", count(*) FILTER (WHERE result = 'yielded') AS "Taken over",
						count(*) FILTER (WHERE result = 'running') AS "Running" FROM runs GROUP BY 1 ORDER BY 1`)}.panel(),
				versionTimeline(),
			}},
			{title: "Did a new version help?", panels: []panel{
				table{title: "Each version against the one before it", width: 24, height: 9, empty: "No agent changed version in this period",
					description: "Only versions with a Run before them in this period. Fewer than twenty Runs on either side says little.",
					columns: []column{{name: "Runs before", unit: "none"}, {name: "Runs after", unit: "none"}, {name: "Finished before", unit: "percentunit"}, {name: "Finished after", unit: "percentunit"},
						{name: "Failed calls before", unit: "percentunit", decimals: 1}, {name: "Failed calls after", unit: "percentunit", decimals: 1},
						{name: "Time before", unit: "s", decimals: 1}, {name: "Time after", unit: "s", decimals: 1}, {name: "Since", unit: "dateTimeFromNow"}},
					sql: runsQuery(`, wrong AS (SELECT run_id, count(*) AS calls, count(*) FILTER (WHERE failure <> '') AS failed FROM calls GROUP BY 1),
						each AS (SELECT agent, agent_version, min(started_at) AS since, count(*) AS runs, ` + ofEnded("finished") + ` AS finished,
							sum(w.failed)::float8 / NULLIF(sum(w.calls), 0) AS failed, ` + fmt.Sprintf(median, "work_seconds") + ` AS took
							FROM runs r LEFT JOIN wrong w ON w.run_id = r.run_id WHERE agent_version <> 'unknown' GROUP BY 1, 2),
						pairs AS (SELECT *, lag(agent_version) OVER w AS old_version, lag(runs) OVER w AS old_runs, lag(finished) OVER w AS old_finished, lag(failed) OVER w AS old_failed, lag(took) OVER w AS old_took
							FROM each WINDOW w AS (PARTITION BY agent ORDER BY since))
						SELECT agent AS "Agent", old_version AS "Before", agent_version AS "After", since AS "Since", old_runs AS "Runs before", runs AS "Runs after",
							old_finished AS "Finished before", finished AS "Finished after", old_failed AS "Failed calls before", failed AS "Failed calls after", old_took AS "Time before", took AS "Time after"
						FROM pairs WHERE old_version IS NOT NULL ORDER BY since DESC`)}.panel(),
			}},
			{title: "Why Runs failed", panels: []panel{
				table{title: "Reasons per agent", width: 14, height: 9, empty: "No Run failed in this period",
					description: "Runs that ended as failed, by the reason Ploeg recorded.",
					matrix:      &matrix{rows: "Agent", columns: "Reason", value: "Runs", unit: "none"},
					sql: runsQuery(`SELECT agent AS "Agent", COALESCE(NULLIF(replace(failure_reason, '_', ' '), ''), 'not said') AS "Reason", count(*) AS "Runs" FROM runs
						WHERE result IN ('agent_failed', 'platform_failed') GROUP BY 1, 2 ORDER BY 2, 1`)}.panel(),
				table{title: "Per version of Ploeg", width: 10, height: 9,
					description: "ploegd's own version, because an upgrade of Ploeg also brings new agents, prompts and limits.",
					columns:     []column{{name: "Runs", unit: "none"}, {name: "Finished", unit: "percentunit", gauge: true, maximum: 1}, {name: "Typical time", unit: "s", decimals: 1}, {name: "Last Run", unit: "dateTimeFromNow"}},
					sql: runsQuery(`SELECT ploegd_version AS "Ploeg", count(*) AS "Runs", ` + ofEnded("finished") + ` AS "Finished", ` + fmt.Sprintf(median, "work_seconds") + ` AS "Typical time", max(started_at) AS "Last Run"
						FROM runs GROUP BY 1 ORDER BY max(started_at) DESC`)}.panel(),
			}},
		},
	}
}

func ofEnded(result string) string {
	return fmt.Sprintf(`(count(*) FILTER (WHERE result = '%s'))::float8 / NULLIF(count(*) FILTER (WHERE %s), 0)`, result, ended)
}

func versionTimeline() panel {
	p := panel{width: 12, height: 9, body: body("state-timeline", "Which version ran when",
		"The version most Runs of an agent had in each hour, day or week. Two versions back and forth means two images are in use.",
		runsQuery(`, counted AS (SELECT `+fmt.Sprintf(bucket, "started_at")+` AS time, agent, agent_version, count(*) AS n FROM runs GROUP BY 1, 2, 3)
			SELECT DISTINCT ON (time, agent) time, agent, agent_version AS version FROM counted ORDER BY time, agent, n DESC, agent_version DESC`), "table",
		object{"mergeValues": true, "showValue": "auto", "alignValue": "left", "rowHeight": 0.85, "legend": object{"showLegend": false, "displayMode": "list", "placement": "bottom"},
			"tooltip": object{"mode": "single", "sort": "none"}},
		object{"custom": object{"lineWidth": 2, "fillOpacity": 25, "spanNulls": true}, "color": object{"mode": "fixed", "fixedColor": blue}, "noValue": "no data",
			"displayName": "${__field.labels.agent}"}, nil)}
	p.body["transformations"] = []object{{"id": "partitionByValues", "options": object{"fields": []string{"agent"}, "keepFields": false, "naming": object{"asLabels": true}}}}
	return p
}
