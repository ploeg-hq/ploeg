package dashboards

import "fmt"

func contextUse() Board {
	return Board{
		UID: "ploeg-agents-context", Title: "Agents 4: what the model reads", from: "now-7d", variables: runFilters(),
		Description: "What an agent puts in front of the model: tokens read again and again, how full its context gets, and which tool output fills it. Agents report this themselves; an empty cell means the agent does not say.",
		rows: []row{
			{panels: []panel{
				number{title: "Read in a typical Run", unit: "short", decimals: 1, description: "Tokens. Every turn sends the whole conversation again, so this grows much faster than the conversation.",
					sql: runsQuery(`SELECT ` + fmt.Sprintf(median, "read_tokens") + ` FROM runs`)}.panel(),
				number{title: "Written in a typical Run", unit: "short", decimals: 1, sql: runsQuery(`SELECT ` + fmt.Sprintf(median, "written_tokens") + ` FROM runs`)}.panel(),
				number{title: "Read from the cache", unit: "percentunit", description: "Of the tokens read by Runs that report it. Cached text answers faster and costs less.",
					sql: runsQuery(`SELECT sum(cached_tokens)::float8 / NULLIF(sum(read_tokens), 0) FROM runs WHERE cached_tokens IS NOT NULL AND read_tokens IS NOT NULL`)}.panel(),
				number{title: "Fullest context", unit: "short", decimals: 0, description: "Tokens in the conversation at its longest, in a typical Run.",
					sql: runsQuery(`SELECT ` + fmt.Sprintf(median, "peak_context_tokens") + ` FROM runs`)}.panel(),
				number{title: "Tool output in a typical Run", unit: "decbytes", decimals: 0, sql: runsQuery(`, per AS (SELECT run_id, sum(output_bytes) AS n FROM calls GROUP BY 1) SELECT ` + fmt.Sprintf(median, "n") + ` FROM per`)}.panel(),
				number{title: "Runs without tokens", unit: "percentunit", description: "Everything on this board except tool output leaves these Runs out.",
					sql: runsQuery(`SELECT ` + fmt.Sprintf(share, `read_tokens IS NULL`) + ` FROM runs WHERE ` + ended)}.panel(),
			}},
			{panels: []panel{
				table{title: "Per agent and model", width: 24, height: 11,
					description: "Typical values: half of the Runs have less. Tokens read per token written says how much an agent reads to write one line.",
					columns: []column{{name: "Runs", unit: "none", width: 70}, {name: "Report tokens", unit: "percentunit", width: 110}, {name: "Read", unit: "short", decimals: 1, heat: true}, {name: "Written", unit: "short", decimals: 1},
						{name: "Read per written", unit: "none", decimals: 0}, {name: "From cache", unit: "percentunit", gauge: true, maximum: 1}, {name: "Fullest context", unit: "short", decimals: 0},
						{name: "Of its window", unit: "percentunit", gauge: true, maximum: 1}, {name: "Turns", unit: "none"}, {name: "Cost", unit: "currencyUSD", decimals: 2}},
					sql: runsQuery(`SELECT agent AS "Agent", model AS "Model", count(*) AS "Runs", ` + fmt.Sprintf(share, "read_tokens IS NOT NULL") + ` AS "Report tokens", ` + fmt.Sprintf(median, "read_tokens") + ` AS "Read", ` + fmt.Sprintf(median, "written_tokens") + ` AS "Written",
							sum(read_tokens)::float8 / NULLIF(sum(written_tokens), 0) AS "Read per written", (sum(cached_tokens) FILTER (WHERE read_tokens IS NOT NULL))::float8 / NULLIF(sum(read_tokens) FILTER (WHERE cached_tokens IS NOT NULL), 0) AS "From cache",
							` + fmt.Sprintf(median, "peak_context_tokens") + ` AS "Fullest context", ` + fmt.Sprintf(median, "peak_context_tokens::float8 / context_window_tokens") + ` AS "Of its window",
							` + fmt.Sprintf(median, "turns") + ` AS "Turns", avg(cost_usd) AS "Cost"
						FROM runs GROUP BY 1, 2 ORDER BY 3 DESC`)}.panel(),
			}},
			{title: "Over time", panels: []panel{
				chart{title: "Tokens read per Run", width: 12, height: 9, unit: "short", decimals: 1, colours: []paint{{series: "Half of the Runs", colour: blue}, {series: "One in ten reads more", colour: orange}},
					sql: runsQuery(`, per AS (SELECT ` + fmt.Sprintf(bucket, "started_at") + ` AS time, ` + fmt.Sprintf(median, "read_tokens") + ` AS half, ` + fmt.Sprintf(p90, "read_tokens") + ` AS most FROM runs WHERE read_tokens IS NOT NULL GROUP BY 1)
						SELECT time, half AS "Half of the Runs", most AS "One in ten reads more" FROM per ORDER BY time`)}.panel(),
				chart{title: "Part that came from the cache", width: 12, height: 9, unit: "percentunit", maximum: 1, colours: []paint{{series: "From the cache", colour: blue}},
					description: "A sudden drop means the start of the prompt changes every turn, or the model server lost its cache.",
					sql: runsQuery(`SELECT ` + fmt.Sprintf(bucket, "started_at") + ` AS time, sum(cached_tokens)::float8 / NULLIF(sum(read_tokens), 0) AS "From the cache" FROM runs
						WHERE cached_tokens IS NOT NULL AND read_tokens IS NOT NULL GROUP BY 1 ORDER BY 1`)}.panel(),
			}},
			{title: "What fills the context", panels: []panel{
				table{title: "Tools and commands by what they answer", width: 12, height: 11,
					description: "Four bytes are about one token. Output that comes early in a Run is read again in every turn after it.",
					columns:     []column{{name: "Calls", unit: "none", width: 70}, {name: "Of all output", unit: "percentunit", decimals: 1, gauge: true}, {name: "Typical answer", unit: "decbytes", decimals: 1}, {name: "One in ten longer than", unit: "decbytes", decimals: 1, width: 160}, {name: "Longest", unit: "decbytes", decimals: 1}},
					sql: runsQuery(`SELECT CASE WHEN program <> '' THEN program ELSE tool END AS "Tool or command", count(*) AS "Calls", sum(output_bytes)::float8 / NULLIF(sum(sum(output_bytes)) OVER (), 0) AS "Of all output",
							` + fmt.Sprintf(median, "output_bytes") + ` AS "Typical answer", ` + fmt.Sprintf(p90, "output_bytes") + ` AS "One in ten longer than", max(output_bytes) AS "Longest"
						FROM calls GROUP BY 1 ORDER BY 3 DESC LIMIT 30`)}.panel(),
				table{title: "Longest answers of a tool", width: 12, height: 11,
					columns: runTable(column{name: "Output", unit: "decbytes", decimals: 1, gauge: true}, column{name: "When", unit: "dateTimeFromNow", width: 130}),
					sql: runsQuery(`SELECT ` + runCells("r") + `, r.agent AS "Agent", c.tool AS "Tool", c.program AS "Command", c.output_bytes AS "Output", c.started_at AS "When"
						FROM calls c JOIN runs r ON r.run_id = c.run_id ORDER BY c.output_bytes DESC LIMIT 50`)}.panel(),
			}},
			{title: "Does a full context hurt?", panels: []panel{
				barChart{title: "Finished Runs by how full the context got", width: 12, height: 9, label: "part", unit: "percentunit", maximum: 1, values: true, colours: []paint{{series: "Finished", colour: good}},
					description: "Only Runs that report how full their context got.",
					sql: runsQuery(`, parts AS (SELECT result, width_bucket(peak_context_tokens, ARRAY[0, 25000, 50000, 100000, 150000]) AS place FROM runs WHERE peak_context_tokens IS NOT NULL AND ` + ended + `)
						SELECT (ARRAY['under 25K', '25 to 50K', '50 to 100K', '100 to 150K', 'over 150K'])[place] || ' (' || count(*) || ' Runs)' AS part, ` + fmt.Sprintf(share, `result = 'finished'`) + ` AS "Finished"
						FROM parts WHERE place > 0 GROUP BY place ORDER BY place`)}.panel(),
				table{title: "Runs that read the most", width: 12, height: 9,
					columns: runTable(column{name: "Read", unit: "short", decimals: 1, gauge: true}, column{name: "Turns", unit: "none", width: 70}, column{name: "Cost", unit: "currencyUSD", decimals: 2, width: 90}, column{name: "Result", state: true}),
					sql: runsQuery(`SELECT ` + runCells("r") + `, r.agent AS "Agent", r.role AS "Role", r.read_tokens AS "Read", r.turns AS "Turns", r.cost_usd AS "Cost", ` + resultName + ` AS "Result"
						FROM runs r WHERE r.read_tokens IS NOT NULL ORDER BY r.read_tokens DESC LIMIT 50`)}.panel(),
			}},
		},
	}
}
