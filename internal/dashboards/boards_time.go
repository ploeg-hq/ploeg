package dashboards

import "fmt"

func timeSpent() Board {
	kindName := `CASE c.kind WHEN 'execute' THEN 'commands' WHEN 'read' THEN 'reading' WHEN 'edit' THEN 'editing' WHEN 'search' THEN 'searching' ELSE 'other tools' END`
	return Board{
		UID: "ploeg-agents-time", Title: "Agents 3: where the time goes", from: "now-7d", variables: runFilters(),
		Description: "A Run waits to start, waits for the model, or waits for a tool. Which of the three to make faster depends on the agent and on the hour.",
		rows: []row{
			{panels: []panel{
				number{title: "Typical Run", unit: "s", decimals: 1, description: "Half of the Runs took less, from the first prompt to the end.",
					sql: runsQuery(`SELECT ` + fmt.Sprintf(median, "work_seconds") + ` FROM runs`)}.panel(),
				number{title: "One in ten takes longer than", unit: "s", decimals: 1, sql: runsQuery(`SELECT ` + fmt.Sprintf(p90, "work_seconds") + ` FROM runs`)}.panel(),
				number{title: "Wait before the start", unit: "s", decimals: 0, description: "From the claim of the Run to its first prompt: the image, the clone and the start of the agent.",
					sql: runsQuery(`SELECT ` + fmt.Sprintf(median, "start_seconds") + ` FROM runs`)}.panel(),
				number{title: "Part spent in tools", unit: "percentunit", description: "The rest is the model and the agent itself.",
					sql: runsQuery(toolTime + ` SELECT sum(t.tool_seconds) / NULLIF(sum(r.work_seconds), 0) FROM runs r JOIN tool_time t ON t.run_id = r.run_id WHERE r.work_seconds IS NOT NULL`)}.panel(),
				number{title: "Typical model answer", unit: "s", decimals: 1, description: "From the end of one tool call to the start of the next.",
					sql: runsQuery(answers + ` SELECT ` + fmt.Sprintf(median, "seconds") + ` FROM answers`)}.panel(),
				number{title: "Longest silence", unit: "s", decimals: 1, description: "The longest time between two tool calls in any Run.", sql: runsQuery(answers + ` SELECT max(seconds) FROM answers`)}.panel(),
			}},
			{panels: []panel{
				barChart{title: "An average Run of each agent", width: 12, height: 10, flat: true, stacked: true, label: "agent", unit: "s", decimals: 0,
					colours:     []paint{{series: "Waiting to start", colour: muted}, {series: "Model and agent", colour: blue}, {series: "Tools", colour: orange}},
					description: "Tools that run beside each other count once. Model and agent is everything else: the model's answers and the agent's own work.",
					sql: runsQuery(toolTime + ` SELECT r.agent, avg(COALESCE(r.start_seconds, 0)) AS "Waiting to start", avg(r.work_seconds - COALESCE(t.tool_seconds, 0)) AS "Model and agent", avg(COALESCE(t.tool_seconds, 0)) AS "Tools"
						FROM runs r LEFT JOIN tool_time t ON t.run_id = r.run_id WHERE r.work_seconds IS NOT NULL GROUP BY 1 ORDER BY avg(r.work_seconds)`)}.panel(),
				barChart{title: "How long the model takes to answer, by hour of the day", width: 12, height: 10, label: "hour", unit: "s", decimals: 0,
					colours:     []paint{{series: "Half of the answers", colour: blue}, {series: "One in ten takes longer", colour: orange}},
					description: "All models together; choose one with the filter. Hours that stand out are hours in which something else uses the same model. Hours are those of the database, usually UTC.",
					sql: runsQuery(answers + ` SELECT to_char(started_at, 'HH24:00') AS hour, ` + fmt.Sprintf(median, "seconds") + ` AS "Half of the answers", ` + fmt.Sprintf(p90, "seconds") + ` AS "One in ten takes longer"
						FROM answers GROUP BY 1 ORDER BY 1`)}.panel(),
			}},
			{title: "The model", panels: []panel{
				table{title: "Answers per model and agent", width: 12, height: 9,
					description: "The same model behind two agents should answer as fast. When it does not, one agent sends far more text or waits by itself.",
					columns: []column{{name: "Answers", unit: "none", width: 80}, {name: "Typical", unit: "s", decimals: 1, heat: true}, {name: "One in ten longer than", unit: "s", decimals: 1, width: 160}, {name: "Hours in all", unit: "h", decimals: 1},
						{name: "Written per second", unit: "none", decimals: 0, width: 140}},
					sql: runsQuery(answers + `, pace AS (SELECT agent, model, sum(written_tokens) / NULLIF(sum(model_seconds), 0) AS tokens FROM runs WHERE written_tokens IS NOT NULL AND model_seconds > 0 GROUP BY 1, 2)
						SELECT a.model AS "Model", a.agent AS "Agent", count(*) AS "Answers", ` + fmt.Sprintf(median, "a.seconds") + ` AS "Typical", ` + fmt.Sprintf(p90, "a.seconds") + ` AS "One in ten longer than",
							sum(a.seconds) / 3600 AS "Hours in all", max(p.tokens)::float8 AS "Written per second"
						FROM answers a LEFT JOIN pace p ON (p.agent, p.model) = (a.agent, a.model) GROUP BY 1, 2 ORDER BY 1, 4 DESC`)}.panel(),
				chart{title: "Answers of the model over time", width: 12, height: 9, unit: "s", decimals: 0, colours: []paint{{series: "Half of the answers", colour: blue}, {series: "One in ten takes longer", colour: orange}},
					sql: runsQuery(answers + `, per AS (SELECT ` + fmt.Sprintf(bucket, "started_at") + ` AS time, ` + fmt.Sprintf(median, "seconds") + ` AS half, ` + fmt.Sprintf(p90, "seconds") + ` AS slow FROM answers GROUP BY 1)
						SELECT time, half AS "Half of the answers", slow AS "One in ten takes longer" FROM per ORDER BY time`)}.panel(),
			}},
			{title: "The tools", panels: []panel{
				table{title: "Commands that take the time", width: 12, height: 10,
					columns: []column{{name: "Calls", unit: "none", width: 70}, {name: "Hours in all", unit: "h", decimals: 1, gauge: true}, {name: "Typical", unit: "s", decimals: 1}, {name: "One in ten longer than", unit: "s", decimals: 1, width: 160}, {name: "Longest", unit: "s", decimals: 1}},
					sql: runsQuery(`SELECT program AS "Command", count(*) AS "Calls", sum(seconds) / 3600 AS "Hours in all", ` + fmt.Sprintf(median, "seconds") + ` AS "Typical", ` + fmt.Sprintf(p90, "seconds") + ` AS "One in ten longer than", max(seconds) AS "Longest"
						FROM calls WHERE program <> '' GROUP BY 1 ORDER BY 3 DESC LIMIT 30`)}.panel(),
				table{title: "Time per Run, by kind of tool", width: 12, height: 10,
					description: "Calls beside each other both count here, so a row can add up to more than the tools' part of a Run.",
					matrix:      &matrix{rows: "Agent", columns: "Kind", value: "Time", unit: "s", decimals: 0},
					sql: runsQuery(`, per AS (SELECT agent, count(*) AS n FROM runs GROUP BY 1)
						SELECT c.agent AS "Agent", ` + kindName + ` AS "Kind", sum(c.seconds) / max(p.n) AS "Time" FROM calls c JOIN per p ON p.agent = c.agent GROUP BY 1, 2 ORDER BY 2, 1`)}.panel(),
			}},
			{title: "How long Runs last", panels: []panel{
				barChart{title: "Runs by how long they took", width: 12, height: 9, stacked: true, label: "took", unit: "none", colours: resultColours[:4],
					description: "A peak at the right edge is the time limit of the Role, not the work.",
					sql: runsQuery(`, parts AS (SELECT result, width_bucket(work_seconds / 60, ARRAY[0, 2, 5, 10, 15, 20, 30, 45, 60]) AS place FROM runs WHERE work_seconds IS NOT NULL)
						SELECT (ARRAY['under 2 min', '2 to 5', '5 to 10', '10 to 15', '15 to 20', '20 to 30', '30 to 45', '45 to 60', 'over an hour'])[place] AS took,
							count(*) FILTER (WHERE result = 'finished') AS "Finished", count(*) FILTER (WHERE result = 'stuck') AS "Stuck", count(*) FILTER (WHERE result = 'agent_failed') AS "Agent failed", count(*) FILTER (WHERE result = 'platform_failed') AS "Platform failed"
						FROM parts WHERE place > 0 GROUP BY place ORDER BY place`)}.panel(),
				table{title: "Longest silences", width: 12, height: 9, empty: "No silence of a minute or more",
					description: "A minute or more without a tool call. The model was slow, hung, or was writing something very long.",
					columns:     runTable(column{name: "Silence", unit: "s", decimals: 1, gauge: true}, column{name: "When", unit: "dateTimeFromNow", width: 130}),
					sql: runsQuery(answers + ` SELECT ` + runCells("r") + `, a.agent AS "Agent", a.model AS "Model", a.seconds AS "Silence", a.free_at AS "When" FROM answers a JOIN runs r ON r.run_id = a.run_id
						WHERE a.seconds >= 60 ORDER BY a.seconds DESC LIMIT 50`)}.panel(),
			}},
		},
	}
}
