package dashboards

import (
	"fmt"
	"strings"
)

const theRun = `WITH runs AS (SELECT * FROM run_facts WHERE run_id = ${run:sqlstring}::bigint), calls AS (%s) %s`

func runQuery(query string) string { return squeeze(fmt.Sprintf(theRun, callsOf("runs"), query)) }

func runChoice() object {
	return object{
		"type": "query", "name": "run", "label": "Run", "datasource": datasource, "definition": "", "refresh": 2, "sort": 0, "multi": false, "includeAll": false,
		"query": squeeze(`SELECT concat_ws(' · ', f.run_id, f.agent, NULLIF(f.role, ''), left(i.title, 60)) AS __text, f.run_id::text AS __value
			FROM run_facts f LEFT JOIN work_items i ON i.id = f.work_item_id WHERE $__timeFilter(f.started_at) ORDER BY f.run_id DESC LIMIT 500`),
		"options": []object{}, "current": object{}, "hide": 0,
	}
}

func oneRun() Board {
	lane := `CASE kind WHEN 'execute' THEN 'Commands' WHEN 'read' THEN 'Reading' WHEN 'edit' THEN 'Editing' WHEN 'search' THEN 'Searching' ELSE 'Other tools' END`
	return Board{
		UID: oneRunUID, Title: "Agents 7: one Run", from: "now-7d", variables: []object{runChoice()},
		Description: "Everything one Run did, step by step, without the text of its commands and answers. Open it from a Run number on another board.",
		rows: []row{
			{panels: []panel{
				word{title: "Agent", width: 4, sql: runQuery(`SELECT agent || ' ' || agent_version FROM runs`)}.panel(),
				word{title: "Model", width: 3, sql: runQuery(`SELECT model FROM runs`)}.panel(),
				word{title: "Result", width: 4, sql: runQuery(`SELECT ` + resultName + ` || CASE WHEN COALESCE(failure_reason, '') <> '' THEN ': ' || replace(failure_reason, '_', ' ') ELSE '' END FROM runs`)}.panel(),
				number{title: "Worked for", unit: "s", decimals: 1, width: 3, sql: runQuery(`SELECT COALESCE(work_seconds, EXTRACT(EPOCH FROM now() - COALESCE(prompt_started_at, started_at))) FROM runs`)}.panel(),
				number{title: "Tool calls", unit: "none", width: 2, sql: runQuery(`SELECT count(*) FROM calls`)}.panel(),
				number{title: "Failed", unit: "none", width: 2, sql: runQuery(`SELECT count(*) FROM calls WHERE failure <> ''`)}.panel(),
				number{title: "Tokens read", unit: "short", decimals: 1, width: 3, sql: runQuery(`SELECT read_tokens FROM runs`)}.panel(),
				word{title: "Zoom", width: 3, field: "Go", description: "Sets the time range to this Run, so the charts below show only that.",
					links: []object{{"title": "Zoom to this Run", "url": "/d/" + oneRunUID + "?var-run=${run}&from=${__data.fields.from}&to=${__data.fields.to}"}},
					sql:   runQuery(`SELECT 'this Run' AS "Go", ` + runCells("r") + ` FROM runs r`)}.panel(),
			}},
			{panels: []panel{
				laneTimeline(runQuery(`, lanes AS (SELECT ` + lane + ` AS lane, started_at, COALESCE(finished_at, started_at) AS finished_at, seq, failure <> '' AS failed FROM calls)
					SELECT time, lane, state FROM (
						SELECT started_at AS time, lane, CASE WHEN failed THEN 'failed' ELSE 'busy' END AS state, seq, 0 AS part FROM lanes
						UNION ALL SELECT GREATEST(finished_at, started_at + interval '1 second'), lane, 'idle', seq, 1 FROM lanes
						UNION ALL SELECT DISTINCT ON (lane) (SELECT COALESCE(prompt_started_at, started_at) FROM runs), lane, 'idle', 0, 0 FROM lanes
					) moments ORDER BY time, part`)),
			}},
			{panels: []panel{
				chart{title: "Tool output the model has to read", width: 12, height: 8, unit: "decbytes", colours: []paint{{series: "Together so far", colour: blue}},
					description: "Added up over the Run. A steep step is one answer that fills the context.",
					sql:         runQuery(`SELECT started_at AS time, sum(output_bytes) OVER (ORDER BY started_at, seq) AS "Together so far" FROM calls ORDER BY started_at, seq`)}.panel(),
				chart{title: "Time before each step", width: 12, height: 8, unit: "s", decimals: 0, bars: true, colours: []paint{{series: "Model and agent", colour: orange}},
					description: "How long the model and the agent took to come with the next tool call.",
					sql:         runQuery(answers + ` SELECT started_at AS time, seconds AS "Model and agent" FROM answers ORDER BY started_at`)}.panel(),
			}},
			{panels: []panel{
				table{title: "Every step", width: 24, height: 16, empty: "This Run made no tool calls, or Ploeg has not read them yet",
					description: "The commands and answers themselves are in the transcript of the Run, which dashboards cannot read.",
					columns: []column{{name: "Step", unit: "none", width: 60}, {name: "After", unit: "dthms", width: 90}, {name: "Waited", unit: "s", decimals: 1, width: 90, heat: true, maximum: 120},
						{name: "Took", unit: "s", decimals: 1, width: 90, heat: true, maximum: 120}, {name: "Output", unit: "decbytes", decimals: 1, width: 100, heat: true, maximum: 40000}, {name: "Exit code", unit: "none", width: 85}},
					sql: runQuery(answers + ` SELECT c.seq AS "Step", EXTRACT(EPOCH FROM c.started_at - COALESCE(r.prompt_started_at, r.started_at))::float8 AS "After", a.seconds AS "Waited", c.tool AS "Tool",
							COALESCE(NULLIF(c.program, ''), NULLIF(c.skill, '')) AS "Command or skill", c.seconds AS "Took", c.output_bytes AS "Output", c.exit_code AS "Exit code",
							replace(c.failure, '_', ' ') || CASE WHEN c.missing_program <> '' THEN ': ' || c.missing_program ELSE '' END AS "What went wrong"
						FROM calls c CROSS JOIN runs r LEFT JOIN answers a ON a.started_at = c.started_at ORDER BY c.seq`)}.panel(),
			}},
			{panels: []panel{
				table{title: "Skills it was offered", width: 12, height: 9, empty: "This Run does not say which skills it was offered",
					sql: runQuery(`SELECT s.name AS "Skill", ` + sourceName + ` AS "From", s.comes_from AS "Where", CASE WHEN EXISTS (SELECT 1 FROM calls c WHERE c.skill = s.name) THEN 'opened' ELSE '' END AS "Used"
						FROM runs r JOIN run_offered_skills s ON s.run_id = r.run_id ORDER BY 4 DESC, 1`)}.panel(),
				table{title: "Its other Runs on the same work", width: 12, height: 9,
					columns: runTable(column{name: "Result", state: true}, column{name: "Took", unit: "s", decimals: 1, width: 90}, column{name: "When", unit: "dateTimeFromNow", width: 130}),
					sql: runQuery(`SELECT ` + runCells("o") + `, o.agent AS "Agent", o.role AS "Role", ` + strings.Replace(resultName, "CASE result", "CASE o.result", 1) + ` AS "Result", o.work_seconds AS "Took", o.started_at AS "When"
						FROM runs r JOIN run_facts o ON o.work_item_id = r.work_item_id ORDER BY o.started_at`)}.panel(),
			}},
		},
	}
}

func laneTimeline(sql string) panel {
	states := []object{{"type": "value", "options": object{
		"busy": object{"text": "at work", "color": blue, "index": 0}, "failed": object{"text": "failed", "color": bad, "index": 1}, "idle": object{"text": " ", "color": "transparent", "index": 2}}}}
	p := panel{width: 24, height: 9, body: body("state-timeline", "The Run from start to end", "When which kind of tool was at work. Where nothing is drawn, the model was answering.", sql, "table",
		object{"mergeValues": false, "showValue": "never", "alignValue": "left", "rowHeight": 0.8, "legend": object{"showLegend": false, "displayMode": "list", "placement": "bottom"},
			"tooltip": object{"mode": "single", "sort": "none"}},
		object{"custom": object{"lineWidth": 0, "fillOpacity": 90, "spanNulls": false}, "color": object{"mode": "fixed", "fixedColor": blue}, "mappings": states, "noValue": "no data",
			"displayName": "${__field.labels.lane}"}, nil)}
	p.body["transformations"] = []object{{"id": "partitionByValues", "options": object{"fields": []string{"lane"}, "keepFields": false, "naming": object{"asLabels": true}}}}
	return p
}
