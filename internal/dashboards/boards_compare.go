package dashboards

import (
	"fmt"
	"strings"
)

// versionsOfTasks are the tasks several agents built: every writing Run of a
// Work Item that has another version, summed per version.
const versionsOfTasks = `, versions AS (
	SELECT COALESCE(i.version_of, i.id) AS task, i.id AS item, i.title, r.agent, r.model, bool_and(r.result = 'finished') AS finished, sum(r.work_seconds) AS seconds,
		sum(r.read_tokens) AS read_tokens, sum(r.cost_usd) AS cost, max(r.started_at) AS at
	FROM runs r JOIN work_items i ON i.id = r.work_item_id WHERE r.writes AND r.result <> 'running' GROUP BY 1, 2, 3, 4, 5
), contests AS (SELECT * FROM versions WHERE task IN (SELECT task FROM versions GROUP BY 1 HAVING count(DISTINCT agent) > 1))`

// agentChoice offers every agent and starts at the one that takes place in how
// often they ran, so the two choices never start at the same agent.
func agentChoice(name, label string, place int) object {
	return object{
		"type": "query", "name": name, "label": label, "datasource": datasource, "definition": "", "refresh": 2, "sort": 0, "multi": false, "includeAll": false,
		"query": squeeze(fmt.Sprintf(`SELECT agent FROM (SELECT agent, row_number() OVER (ORDER BY count(*) DESC, agent) AS place
			FROM run_facts WHERE $__timeFilter(started_at) GROUP BY 1) a ORDER BY place <> %d, place`, place)),
		"options": []object{}, "current": object{}, "hide": 0,
	}
}

func sideBySide() Board {
	filters := runFilters()
	pair := func(query string) string {
		return strings.Replace(runsQuery(query), "agent IN (${agent:sqlstring})", "agent IN (${first:sqlstring}, ${second:sqlstring})", 1)
	}
	chosen := `CASE WHEN %[1]s = ${first:sqlstring} THEN 'First' ELSE 'Second' END`
	pairColours := []paint{{series: "First", colour: blue, called: "${first}"}, {series: "Second", colour: orange, called: "${second}"}}
	return Board{
		UID: "ploeg-agents-compare", Title: "Agents 6: side by side", from: "now-14d",
		variables:   append([]object{agentChoice("first", "First agent", 1), agentChoice("second", "Second agent", 2)}, filters...),
		Description: "Two agents on the same work, and every task several agents built. The two agents are chosen with First agent and Second agent; the Agent filter only counts for the tasks below.",
		rows: []row{
			{panels: []panel{
				table{title: "$first against $second", width: 24, height: 5,
					description: "Everything they did in this period, so also different work. The tasks below are a fairer test.",
					columns: []column{{name: "Runs", unit: "none", width: 70}, {name: "Finished", unit: "percentunit", gauge: true, maximum: 1}, {name: "Typical time", unit: "s", decimals: 1}, {name: "In tools", unit: "percentunit"},
						{name: "Calls per Run", unit: "none", decimals: 0}, {name: "Failed calls", unit: "percentunit", decimals: 1}, {name: "Tokens read", unit: "short", decimals: 1}, {name: "Tokens written", unit: "short", decimals: 1},
						{name: "Runs with a skill", unit: "percentunit"}, {name: "Cost per Run", unit: "currencyUSD", decimals: 2}},
					sql: pair(toolTime + `, counted AS (SELECT run_id, count(*) AS n, count(*) FILTER (WHERE failure <> '') AS failed, bool_or(skill <> '') AS skilled FROM calls GROUP BY 1)
						SELECT r.agent AS "Agent", count(*) AS "Runs", ` + ofEnded("finished") + ` AS "Finished", ` + fmt.Sprintf(median, "r.work_seconds") + ` AS "Typical time",
							sum(t.tool_seconds) / NULLIF(sum(r.work_seconds), 0) AS "In tools", avg(COALESCE(c.n, 0))::float8 AS "Calls per Run", sum(c.failed)::float8 / NULLIF(sum(c.n), 0) AS "Failed calls",
							` + fmt.Sprintf(median, "r.read_tokens") + ` AS "Tokens read", ` + fmt.Sprintf(median, "r.written_tokens") + ` AS "Tokens written", ` + fmt.Sprintf(share, "c.skilled") + ` AS "Runs with a skill", avg(r.cost_usd) AS "Cost per Run"
						FROM runs r LEFT JOIN tool_time t ON t.run_id = r.run_id LEFT JOIN counted c ON c.run_id = r.run_id GROUP BY 1 ORDER BY r.agent <> ${first:sqlstring}`)}.panel(),
			}},
			{panels: []panel{
				barChart{title: "Failed calls per hundred, by reason", width: 8, height: 10, label: "reason", unit: "none", decimals: 1, flat: true, colours: pairColours,
					sql: pair(`, per AS (SELECT agent, count(*) AS n FROM calls GROUP BY 1), counted AS (SELECT c.failure, ` + fmt.Sprintf(chosen, "c.agent") + ` AS side, 100.0 * count(*) / max(p.n) AS part FROM calls c JOIN per p ON p.agent = c.agent WHERE c.failure <> '' GROUP BY 1, 2)
						SELECT replace(failure, '_', ' ') AS reason, COALESCE(max(part) FILTER (WHERE side = 'First'), 0) AS "First", COALESCE(max(part) FILTER (WHERE side = 'Second'), 0) AS "Second" FROM counted GROUP BY 1 ORDER BY max(part)`)}.panel(),
				barChart{title: "Finished Runs, by Role", width: 8, height: 10, label: "role", unit: "percentunit", maximum: 1, colours: pairColours,
					sql: pair(`SELECT CASE WHEN role = '' THEN 'no Role' ELSE role END AS role, ` + ofEndedSide("${first:sqlstring}") + ` AS "First", ` + ofEndedSide("${second:sqlstring}") + ` AS "Second" FROM runs GROUP BY 1 ORDER BY 1`)}.panel(),
				chart{title: "Finished Runs over time", width: 8, height: 10, unit: "percentunit", maximum: 1, colours: pairColours,
					sql: pair(`SELECT ` + fmt.Sprintf(bucket, "started_at") + ` AS time, ` + ofEndedSide("${first:sqlstring}") + ` AS "First", ` + ofEndedSide("${second:sqlstring}") + ` AS "Second" FROM runs GROUP BY 1 ORDER BY 1`)}.panel(),
			}},
			{title: "The same task, built by several agents", panels: []panel{
				table{title: "Whose version was used", width: 24, height: 6, empty: "No task was built by several agents in this period",
					description: "Of the tasks more than one agent built. Used means its pull request was merged.",
					columns: []column{{name: "Tasks", unit: "none", width: 70}, {name: "Finished", unit: "percentunit", gauge: true, maximum: 1}, {name: "CI green", unit: "percentunit"}, {name: "Used", unit: "percentunit", gauge: true, maximum: 1},
						{name: "Typical time", unit: "s", decimals: 1}},
					sql: runsQuery(versionsOfTasks + ` SELECT c.agent AS "Agent", count(*) AS "Tasks", ` + fmt.Sprintf(share, "c.finished") + ` AS "Finished", ` + fmt.Sprintf(share, "p.ci_state = 'success'") + ` AS "CI green", ` + fmt.Sprintf(share, "p.state = 'merged'") + ` AS "Used", ` + fmt.Sprintf(median, "c.seconds") + ` AS "Typical time"
						FROM contests c LEFT JOIN LATERAL (SELECT state, ci_state FROM pull_requests WHERE work_item_id = c.item ORDER BY updated_at DESC LIMIT 1) p ON true GROUP BY 1 ORDER BY 5 DESC, 2 DESC`)}.panel(),
				table{title: "Every version", width: 24, height: 12, empty: "No task was built by several agents in this period",
					columns: []column{{name: "Task", width: 320}, {name: "Time", unit: "s", decimals: 1, width: 90}, {name: "Tokens read", unit: "short", decimals: 1, width: 100}, {name: "Cost", unit: "currencyUSD", decimals: 2, width: 75}, {name: "Lines", unit: "none", width: 70}, {name: "When", unit: "dateTimeFromNow", width: 120}},
					sql: runsQuery(versionsOfTasks + ` SELECT c.title AS "Task", c.agent AS "Agent", CASE WHEN c.finished THEN 'yes' ELSE 'no' END AS "Finished", c.seconds AS "Time", c.read_tokens AS "Tokens read", c.cost AS "Cost", p.additions + p.deletions AS "Lines",
							COALESCE(p.ci_state, 'none') AS "CI", COALESCE(p.state, 'none') AS "Pull request", c.at AS "When"
						FROM contests c LEFT JOIN LATERAL (SELECT state, ci_state, additions, deletions FROM pull_requests WHERE work_item_id = c.item ORDER BY updated_at DESC LIMIT 1) p ON true
						ORDER BY max(c.at) OVER (PARTITION BY c.task) DESC, c.task, c.agent LIMIT 150`)}.panel(),
			}},
			{title: "What reached the main branch", panels: []panel{
				table{title: "Pull requests per agent", width: 24, height: 9, empty: "No pull request in this period",
					description: "All work, not only tasks several agents built. A pull request counts for the agent whose writing Run worked on it last.",
					columns: []column{{name: "Pull requests", unit: "none"}, {name: "Merged", unit: "percentunit", gauge: true, maximum: 1}, {name: "Closed", unit: "percentunit"}, {name: "CI green", unit: "percentunit"},
						{name: "Writing Runs each", unit: "none", decimals: 1}, {name: "Typical size", unit: "none"}, {name: "Files", unit: "none"}, {name: "Until merged", unit: "s", decimals: 1}},
					sql: runsQuery(`, last AS (SELECT DISTINCT ON (work_item_id) work_item_id, agent, count(*) OVER (PARTITION BY work_item_id) AS runs FROM runs WHERE writes ORDER BY work_item_id, started_at DESC)
						SELECT l.agent AS "Agent", count(*) AS "Pull requests", ` + fmt.Sprintf(share, "p.state = 'merged'") + ` AS "Merged", ` + fmt.Sprintf(share, "p.state = 'closed'") + ` AS "Closed", ` + fmt.Sprintf(share, "p.ci_state = 'success'") + ` AS "CI green",
							avg(l.runs)::float8 AS "Writing Runs each", ` + fmt.Sprintf(median, "p.additions + p.deletions") + ` AS "Typical size", ` + fmt.Sprintf(median, "p.changed_files") + ` AS "Files",
							` + fmt.Sprintf(median, "EXTRACT(EPOCH FROM p.merged_at - p.first_seen_at)") + ` AS "Until merged"
						FROM pull_requests p JOIN last l ON l.work_item_id = p.work_item_id GROUP BY 1 ORDER BY 2 DESC`)}.panel(),
			}},
		},
	}
}

func ofEndedSide(agent string) string {
	return fmt.Sprintf(`(count(*) FILTER (WHERE result = 'finished' AND agent = %[1]s))::float8 / NULLIF(count(*) FILTER (WHERE %[2]s AND agent = %[1]s), 0)`, agent, ended)
}
