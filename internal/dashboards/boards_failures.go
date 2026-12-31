package dashboards

import "fmt"

var familyColours = []paint{{series: "The agent asked wrong", colour: blue}, {series: "Its surroundings refused", colour: orange}, {series: "The command itself failed", colour: aqua}}

func failures() Board {
	return Board{
		UID: "ploeg-agents-failures", Title: "Agents 2: what goes wrong", from: "now-7d", variables: runFilters(),
		Description: "Every tool call that failed and why: the agent asked wrong, its image or network refused, or the command itself failed. What the first two show can be repaired by whoever builds the image, the skills or the policy.",
		rows: []row{
			{panels: []panel{
				number{title: "Tool calls", sql: runsQuery(`SELECT count(*) FROM calls`)}.panel(),
				number{title: "Failed", unit: "percentunit", decimals: 1, sql: runsQuery(`SELECT ` + fmt.Sprintf(share, `failure <> ''`) + ` FROM calls`)}.panel(),
				number{title: "Refused by its own tools", unit: "none", description: "Calls with arguments the tool does not take, or to a tool that does not exist. These never reach the command.",
					sql: runsQuery(`SELECT count(*) FROM calls WHERE failure IN ('invalid_arguments', 'unknown_tool')`)}.panel(),
				number{title: "Missing programs", unit: "none", description: "Calls to a program the agent's image does not have.",
					sql: runsQuery(`SELECT count(*) FROM calls WHERE missing_program <> ''`)}.panel(),
				number{title: "Time in failed calls", unit: "s", decimals: 1, description: "Only the calls themselves. The answer of the model that has to repair it comes on top.",
					sql: runsQuery(`SELECT sum(seconds) FROM calls WHERE failure <> ''`)}.panel(),
				number{title: "Runs without a failure", unit: "percentunit", sql: runsQuery(`SELECT ` + fmt.Sprintf(share, `run_id NOT IN (SELECT run_id FROM calls WHERE failure <> '')`) + ` FROM runs`)}.panel(),
			}},
			{panels: []panel{
				chart{title: "Failed calls per hundred, by who can repair it", width: 12, height: 9, bars: true, stacked: true, colours: familyColours, unit: "none", decimals: 1,
					sql: runsQuery(`, per AS (SELECT ` + fmt.Sprintf(bucket, "started_at") + ` AS time, count(*) AS n, count(*) FILTER (WHERE ` + askedWrong + `) AS asked, count(*) FILTER (WHERE ` + wasRefused + `) AS refused, count(*) FILTER (WHERE failure <> '') AS failed FROM calls GROUP BY 1)
						SELECT time, 100.0 * asked / n AS "The agent asked wrong", 100.0 * refused / n AS "Its surroundings refused", 100.0 * (failed - asked - refused) / n AS "The command itself failed" FROM per ORDER BY time`)}.panel(),
				table{title: "Failed calls per hundred, by reason and agent", width: 12, height: 9, empty: "Nothing failed in this period",
					description: "Darker is more often. Read a row to see how one agent differs from the others.",
					matrix:      &matrix{rows: "Agent", columns: "Reason", value: "Calls", unit: "none", decimals: 1, maximum: 5},
					sql: runsQuery(`, per AS (SELECT agent, count(*) AS n FROM calls GROUP BY 1)
						SELECT c.agent AS "Agent", replace(c.failure, '_', ' ') AS "Reason", 100.0 * count(*) / max(p.n) AS "Calls"
						FROM calls c JOIN per p ON p.agent = c.agent WHERE c.failure <> '' GROUP BY 1, 2 ORDER BY 2, 1`)}.panel(),
			}},
			{title: "What the image and the tools lack", panels: []panel{
				table{title: "Programs an image does not have", width: 12, height: 9, empty: "No agent missed a program",
					description: "Add the program to the image, or tell the agent in the repository's instructions what to use instead.",
					columns:     []column{{name: "Calls", unit: "none", gauge: true}, {name: "Runs", unit: "none", width: 70}, {name: "Last seen", unit: "dateTimeFromNow", width: 130}},
					sql: runsQuery(`SELECT missing_program AS "Program", agent AS "Agent", agent_version AS "Version", count(*) AS "Calls", count(DISTINCT run_id) AS "Runs", max(started_at) AS "Last seen"
						FROM calls WHERE missing_program <> '' GROUP BY 1, 2, 3 ORDER BY 4 DESC LIMIT 50`)}.panel(),
				table{title: "Calls the agent's own tool refused", width: 12, height: 9, empty: "No tool refused a call",
					description: "The model sent something the tool does not take. The same tool and version again and again is a fault in the agent or its prompt, not in the task.",
					columns: []column{{name: "Refused", unit: "none", width: 80}, {name: "Of its calls", unit: "percentunit", decimals: 1, heat: true, maximum: 0.2}, {name: "Runs", unit: "none", width: 70},
						{name: "Last seen", unit: "dateTimeFromNow", width: 130}},
					sql: runsQuery(`SELECT tool AS "Tool", agent AS "Agent", agent_version AS "Version", count(*) FILTER (WHERE failure IN ('invalid_arguments', 'unknown_tool')) AS "Refused",
							` + fmt.Sprintf(share, `failure IN ('invalid_arguments', 'unknown_tool')`) + ` AS "Of its calls", count(DISTINCT run_id) FILTER (WHERE failure IN ('invalid_arguments', 'unknown_tool')) AS "Runs",
							max(started_at) FILTER (WHERE failure IN ('invalid_arguments', 'unknown_tool')) AS "Last seen"
						FROM calls GROUP BY 1, 2, 3 HAVING count(*) FILTER (WHERE failure IN ('invalid_arguments', 'unknown_tool')) > 0 ORDER BY 4 DESC LIMIT 50`)}.panel(),
			}},
			{title: "What it costs", panels: []panel{
				table{title: "Commands that fail most", width: 12, height: 9, empty: "No command failed",
					columns: []column{{name: "Calls", unit: "none", width: 70}, {name: "Failed", unit: "percentunit", decimals: 1, heat: true, maximum: 0.4}, {name: "Time lost", unit: "s", decimals: 1}},
					sql: runsQuery(`SELECT program AS "Command", count(*) AS "Calls", ` + fmt.Sprintf(share, `failure <> ''`) + ` AS "Failed", COALESCE(sum(seconds) FILTER (WHERE failure <> ''), 0) AS "Time lost",
							replace(mode() WITHIN GROUP (ORDER BY NULLIF(failure, '')), '_', ' ') AS "Mostly because"
						FROM calls WHERE program <> '' GROUP BY 1 HAVING count(*) FILTER (WHERE failure <> '') > 0 ORDER BY count(*) FILTER (WHERE failure <> '') DESC LIMIT 30`)}.panel(),
				barChart{title: "Do Runs with more failed calls end worse?", width: 12, height: 9, label: "part", unit: "percentunit", maximum: 1, values: true, colours: []paint{{series: "Finished", colour: good}},
					description: "Runs by the share of their calls that failed, and how many of them finished. Both can have the same cause: a hard task.",
					sql: runsQuery(`, per AS (SELECT r.run_id, r.result, count(c.run_id) AS n, count(*) FILTER (WHERE c.failure <> '') AS failed FROM runs r LEFT JOIN calls c ON c.run_id = r.run_id WHERE r.result <> 'running' GROUP BY 1, 2),
						parts AS (SELECT result, CASE WHEN failed = 0 THEN 1 WHEN failed::float8 / n < 0.05 THEN 2 WHEN failed::float8 / n < 0.1 THEN 3 WHEN failed::float8 / n < 0.2 THEN 4 ELSE 5 END AS place FROM per)
						SELECT (ARRAY['none', 'under 5%', '5 to 10%', '10 to 20%', '20% or more'])[place] || ' (' || count(*) || ' Runs)' AS part, ` + fmt.Sprintf(share, `result = 'finished'`) + ` AS "Finished"
						FROM parts GROUP BY place ORDER BY place`)}.panel(),
			}},
			{title: "One by one", panels: []panel{
				table{title: "Runs that kept failing on the same thing", width: 24, height: 8, empty: "No Run failed three times in a row on one tool",
					description: "Three or more failed calls in a row with the same tool and command.",
					columns:     runTable(column{name: "In a row", unit: "none", width: 80}, column{name: "Took", unit: "s", decimals: 1, width: 90}, column{name: "When", unit: "dateTimeFromNow", width: 130}),
					sql: runsQuery(`, marked AS (SELECT *, row_number() OVER (PARTITION BY run_id ORDER BY seq) - row_number() OVER (PARTITION BY run_id, tool, program, failure <> '' ORDER BY seq) AS streak FROM calls),
						streaks AS (SELECT run_id, tool, program, count(*) AS n, mode() WITHIN GROUP (ORDER BY failure) AS reason, min(started_at) AS began, max(finished_at) AS ended
							FROM marked WHERE failure <> '' GROUP BY run_id, tool, program, streak HAVING count(*) >= 3)
						SELECT ` + runCells("r") + `, r.agent AS "Agent", s.tool AS "Tool", s.program AS "Command", replace(s.reason, '_', ' ') AS "Because", s.n AS "In a row",
							EXTRACT(EPOCH FROM s.ended - s.began)::float8 AS "Took", s.began AS "When"
						FROM streaks s JOIN runs r ON r.run_id = s.run_id ORDER BY s.n DESC, s.began DESC LIMIT 50`)}.panel(),
				table{title: "Latest failed calls", width: 24, height: 10, empty: "Nothing failed in this period",
					columns: runTable(column{name: "When", unit: "dateTimeFromNow", width: 130}, column{name: "Exit code", unit: "none", width: 85}, column{name: "Took", unit: "s", decimals: 1, width: 80}),
					sql: runsQuery(`SELECT ` + runCells("r") + `, r.agent AS "Agent", c.tool AS "Tool", c.program AS "Command", replace(c.failure, '_', ' ') AS "Because", c.exit_code AS "Exit code", c.seconds AS "Took", c.started_at AS "When"
						FROM calls c JOIN runs r ON r.run_id = c.run_id WHERE c.failure <> '' ORDER BY c.started_at DESC LIMIT 100`)}.panel(),
			}},
		},
	}
}
