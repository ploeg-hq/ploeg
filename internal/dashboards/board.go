// Package dashboards builds the Grafana dashboards about the agents Ploeg
// runs. The Helm chart ships the generated JSON; `mise run dashboards` writes
// it again after a change here.
package dashboards

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// DatasourceUID is the uid the generated dashboards use for Ploeg's database.
// The chart replaces it with the uid of the installation's own data source.
const DatasourceUID = "ploeg-db"

// Tag links the dashboards to each other.
const Tag = "ploeg-agents"

type object = map[string]any

// Board is one dashboard.
type Board struct {
	UID         string
	Title       string
	Description string
	variables   []object
	rows        []row
	from        string
}

type row struct {
	title  string
	panels []panel
}

type panel struct {
	body   object
	width  int
	height int
}

const gridWidth = 24

// JSON is the dashboard as Grafana imports it.
func (b Board) JSON() ([]byte, error) {
	var panels []object
	id, y := 0, 0
	add := func(body object, x, w, h int) {
		id++
		body["id"] = id
		body["gridPos"] = object{"x": x, "y": y, "w": w, "h": h}
		panels = append(panels, body)
	}
	for _, r := range b.rows {
		if r.title != "" {
			add(object{"type": "row", "title": r.title, "collapsed": false, "panels": []object{}}, 0, gridWidth, 1)
			y++
		}
		x, tallest := 0, 0
		for _, p := range r.panels {
			if x+p.width > gridWidth {
				y += tallest
				x, tallest = 0, 0
			}
			add(p.body, x, p.width, p.height)
			x += p.width
			tallest = max(tallest, p.height)
		}
		y += tallest
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	err := enc.Encode(object{
		"uid": b.UID, "title": b.Title, "description": b.Description, "tags": []string{"ploeg", Tag},
		"schemaVersion": 41, "version": 1, "editable": true, "graphTooltip": 1, "timezone": "browser", "weekStart": "",
		"time": object{"from": b.from, "to": "now"}, "timepicker": object{}, "refresh": "", "fiscalYearStartMonth": 0,
		"annotations": object{"list": []object{}}, "templating": object{"list": b.variables},
		"links": []object{{"type": "dashboards", "tags": []string{Tag}, "title": "Agents", "asDropdown": true, "includeVars": true,
			"keepTime": true, "targetBlank": false, "icon": "external link", "tooltip": "", "url": ""}},
		"panels": panels,
	})
	if err != nil {
		return nil, fmt.Errorf("encoding %s: %w", b.UID, err)
	}
	return out.Bytes(), nil
}

var datasource = object{"type": "grafana-postgresql-datasource", "uid": DatasourceUID}

func choice(name, label, column string) object {
	return object{
		"type": "query", "name": name, "label": label, "datasource": datasource,
		"query":      fmt.Sprintf("SELECT DISTINCT %s FROM run_facts WHERE $__timeFilter(started_at) ORDER BY 1", column),
		"definition": "", "refresh": 2, "sort": 1, "multi": true, "includeAll": true, "allValue": column,
		"current": object{"selected": true, "text": []string{"All"}, "value": []string{"$__all"}}, "options": []object{}, "hide": 0,
	}
}

func bucketChoice() object {
	option := func(value string) object {
		return object{"selected": value == "day", "text": value, "value": value}
	}
	return object{
		"type": "custom", "name": "per", "label": "Per", "query": "hour,day,week", "multi": false, "includeAll": false,
		"current": option("day"), "options": []object{option("hour"), option("day"), option("week")}, "hide": 0,
	}
}

func runFilters() []object {
	return []object{
		choice("agent", "Agent", "agent"), choice("model", "Model", "model"),
		choice("team", "Team", "team"), choice("role", "Role", "role"), bucketChoice(),
	}
}
