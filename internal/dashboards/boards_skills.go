package dashboards

import "fmt"

const offers = `, offered AS (
	SELECT r.run_id, r.agent, r.result, s.name, s.source, s.comes_from FROM runs r JOIN run_offered_skills s ON s.run_id = r.run_id
), opened AS (SELECT run_id, agent, skill AS name, min(started_at) AS at, min(seq) AS seq FROM calls WHERE skill <> '' GROUP BY 1, 2, 3)`

const sourceName = `CASE source WHEN 'ploeg' THEN 'Ploeg itself' WHEN 'registry' THEN 'Skill bundle' WHEN 'plugin' THEN 'Plugin' WHEN 'repository' THEN 'The repository' ELSE source END`

func skills() Board {
	return Board{
		UID: "ploeg-agents-skills", Title: "Agents 5: skills and tools", from: "now-14d", variables: runFilters(),
		Description: "What an agent was given to work with, and what it used. A skill nobody opens still takes room in every prompt.",
		rows: []row{
			{panels: []panel{
				number{title: "Skills offered per Run", unit: "none", decimals: 0, sql: runsQuery(offers + ` SELECT count(*)::float8 / NULLIF(count(DISTINCT run_id), 0) FROM offered`)}.panel(),
				number{title: "Opened per Run", unit: "none", decimals: 1, sql: runsQuery(offers + ` SELECT (SELECT count(*) FROM opened)::float8 / NULLIF(count(DISTINCT run_id), 0) FROM offered`)}.panel(),
				number{title: "Runs that opened none", unit: "percentunit", description: "Of the Runs that were offered at least one.",
					sql: runsQuery(offers + ` SELECT ` + fmt.Sprintf(share, `NOT EXISTS (SELECT 1 FROM opened o WHERE o.run_id = f.run_id)`) + ` FROM (SELECT DISTINCT run_id FROM offered) f`)}.panel(),
				number{title: "Skills nobody opened", unit: "none", description: "Offered to at least one Run in this period and opened by none.",
					sql: runsQuery(offers + ` SELECT count(DISTINCT name) FROM offered f WHERE NOT EXISTS (SELECT 1 FROM opened o WHERE o.name = f.name)`)}.panel(),
				number{title: "Opened before a change", unit: "percentunit", description: "A skill that is opened after the agent changed a file comes too late to steer it.",
					sql: runsQuery(offers + `, changed AS (SELECT run_id, min(started_at) AS at FROM calls WHERE kind = 'edit' GROUP BY 1)
						SELECT ` + fmt.Sprintf(share, `c.at IS NULL OR o.at < c.at`) + ` FROM opened o LEFT JOIN changed c ON c.run_id = o.run_id`)}.panel(),
				number{title: "Tool sets used", unit: "percentunit", description: "Of every tool set connected to a Run, how many the agent called at least once.",
					sql: runsQuery(toolSets + ` SELECT ` + fmt.Sprintf(share, "used") + ` FROM sets`)}.panel(),
			}},
			{panels: []panel{
				table{title: "Every skill", width: 24, height: 13, empty: "No Run says which skills it was offered",
					description: "Skills that were offered often and opened never stand on top: remove them, or rewrite the description that should make an agent open them.",
					columns:     []column{{name: "Offered to", unit: "none", width: 95}, {name: "Opened by", unit: "none", width: 95}, {name: "Opened", unit: "percentunit", gauge: true, maximum: 1}, {name: "Last opened", unit: "dateTimeFromNow", width: 130}},
					sql: runsQuery(offers + ` SELECT f.name AS "Skill", ` + sourceName + ` AS "From", f.comes_from AS "Where", count(DISTINCT f.run_id) AS "Offered to", count(DISTINCT o.run_id) AS "Opened by",
							count(DISTINCT o.run_id)::float8 / count(DISTINCT f.run_id) AS "Opened", max(o.at) AS "Last opened"
						FROM offered f LEFT JOIN opened o ON (o.run_id, o.name) = (f.run_id, f.name) GROUP BY 1, 2, 3 ORDER BY 6, 4 DESC, 1 LIMIT 200`)}.panel(),
				table{title: "Which agent opens skills", width: 24, height: 10, empty: "No agent opened a skill",
					description: "Share of the Runs offered the skill that opened it. One agent that opens nothing cannot see the skills or was not told about them.",
					matrix:      &matrix{rows: "Skill", columns: "Agent", value: "Opened", unit: "percentunit", maximum: 1, labelWidth: 260},
					sql: runsQuery(offers + ` SELECT f.name AS "Skill", f.agent AS "Agent", count(DISTINCT o.run_id)::float8 / count(DISTINCT f.run_id) AS "Opened"
						FROM offered f LEFT JOIN opened o ON (o.run_id, o.name) = (f.run_id, f.name) WHERE f.name IN (SELECT name FROM opened) GROUP BY 1, 2 ORDER BY 2, 1`)}.panel(),
			}},
			{title: "Does it help?", panels: []panel{
				table{title: "Runs that opened a skill against Runs that did not", width: 14, height: 7,
					description: "Only Runs that were offered skills. This shows that two things go together, not that one causes the other: a Run that dies early opens nothing.",
					columns: []column{{name: "Runs", unit: "none", width: 70}, {name: "Finished", unit: "percentunit", gauge: true, maximum: 1}, {name: "Failed calls", unit: "percentunit", decimals: 1}, {name: "Typical time", unit: "s", decimals: 1},
						{name: "Tokens read", unit: "short", decimals: 1}},
					sql: runsQuery(offers + `, wrong AS (SELECT run_id, count(*) AS n, count(*) FILTER (WHERE failure <> '') AS failed FROM calls GROUP BY 1)
						SELECT CASE WHEN r.run_id IN (SELECT run_id FROM opened) THEN 'Opened a skill' ELSE 'Opened none' END AS "Group", count(*) AS "Runs", ` + ofEnded("finished") + ` AS "Finished",
							sum(w.failed)::float8 / NULLIF(sum(w.n), 0) AS "Failed calls", ` + fmt.Sprintf(median, "r.work_seconds") + ` AS "Typical time", ` + fmt.Sprintf(median, "r.read_tokens") + ` AS "Tokens read"
						FROM runs r LEFT JOIN wrong w ON w.run_id = r.run_id WHERE r.run_id IN (SELECT run_id FROM offered) GROUP BY 1 ORDER BY 1 DESC`)}.panel(),
				table{title: "Opened, but not on the list of what was offered", width: 10, height: 7, empty: "None",
					description: "The agent found a skill Ploeg did not give it, for example in its image or in the repository.",
					columns:     []column{{name: "Runs", unit: "none", width: 70}, {name: "Last opened", unit: "dateTimeFromNow", width: 130}},
					sql: runsQuery(offers + ` SELECT o.name AS "Skill", o.agent AS "Agent", count(*) AS "Runs", max(o.at) AS "Last opened" FROM opened o
						WHERE EXISTS (SELECT 1 FROM offered f WHERE f.run_id = o.run_id) AND NOT EXISTS (SELECT 1 FROM offered f WHERE (f.run_id, f.name) = (o.run_id, o.name)) GROUP BY 1, 2 ORDER BY 3 DESC LIMIT 30`)}.panel(),
			}},
			{title: "Tools", panels: []panel{
				table{title: "Connected tool sets", width: 24, height: 7, empty: "No tool sets were connected",
					description: "MCP servers and access groups of the model gateway. Calls are recognised by the name of the set in the name of the tool.",
					columns:     []column{{name: "Connected to", unit: "none", width: 110}, {name: "Used by", unit: "none", width: 80}, {name: "Used", unit: "percentunit", gauge: true, maximum: 1}},
					sql: runsQuery(toolSets + ` SELECT name AS "Tool set", CASE source WHEN 'gateway' THEN 'Model gateway' ELSE 'Registered' END AS "Through", count(*) AS "Connected to", count(*) FILTER (WHERE used) AS "Used by", ` + fmt.Sprintf(share, "used") + ` AS "Used"
						FROM sets GROUP BY 1, 2 ORDER BY 3 DESC, 1 LIMIT 50`)}.panel(),
				table{title: "Calls per Run, by tool", width: 24, height: 13,
					description: "Every agent names its tools differently: Read, read and file_editor do the same.",
					matrix:      &matrix{rows: "Tool", columns: "Agent", value: "Calls", unit: "none", decimals: 1, labelWidth: 260},
					sql: runsQuery(`, per AS (SELECT agent, count(*) AS n FROM runs GROUP BY 1), often AS (SELECT tool FROM calls GROUP BY 1 ORDER BY count(*) DESC LIMIT 25)
						SELECT c.tool AS "Tool", c.agent AS "Agent", count(*)::float8 / max(p.n) AS "Calls" FROM calls c JOIN per p ON p.agent = c.agent WHERE c.tool IN (SELECT tool FROM often) GROUP BY 1, 2 ORDER BY 2, 1`)}.panel(),
			}},
		},
	}
}

// toolSets are the tool sets every Run was connected to and whether it called
// one of their tools. The name of a set is part of the names of its tools.
const toolSets = `, called AS (SELECT DISTINCT run_id, replace(lower(tool), '-', '_') AS tool FROM calls), sets AS (
	SELECT t.run_id, t.name, t.source, COALESCE(bool_or(strpos(c.tool, replace(lower(t.name), '-', '_')) > 0), false) AS used
	FROM runs r JOIN run_offered_tools t ON t.run_id = r.run_id LEFT JOIN called c ON c.run_id = r.run_id GROUP BY 1, 2, 3
)`
