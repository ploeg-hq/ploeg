package dashboards

import "maps"

const (
	blue   = "#338ced"
	orange = "#e76624"
	aqua   = "#00a888"
	good   = "#0aac23"
	warn   = "#fbb315"
	bad    = "#dc3c3d"
	muted  = "#898781"
	violet = "#9887ef"
)

// resultColours gives every result of a Run the same colour on every board.
var resultColours = []paint{
	{series: "Finished", colour: good}, {series: "Stuck", colour: warn}, {series: "Agent failed", colour: bad}, {series: "Platform failed", colour: muted}, {series: "Taken over", colour: violet}, {series: "Running", colour: blue},
}

const resultName = `CASE result WHEN 'finished' THEN 'Finished' WHEN 'stuck' THEN 'Stuck' WHEN 'agent_failed' THEN 'Agent failed'
	WHEN 'platform_failed' THEN 'Platform failed' WHEN 'yielded' THEN 'Taken over' ELSE 'Running' END`

type paint struct {
	series, colour string
	called         string
}

func target(sql, format string) object {
	return object{"refId": "A", "datasource": datasource, "editorMode": "code", "rawQuery": true, "rawSql": sql, "format": format}
}

func body(kind, title, description, sql, format string, options, defaults object, overrides []object) object {
	if overrides == nil {
		overrides = []object{}
	}
	return object{
		"type": kind, "title": title, "description": description, "datasource": datasource, "targets": []object{target(sql, format)},
		"options": options, "fieldConfig": object{"defaults": defaults, "overrides": overrides},
	}
}

type number struct {
	title, description, sql, unit string
	decimals                      int
	width                         int
}

func (n number) panel() panel {
	width := n.width
	if width == 0 {
		width = 4
	}
	defaults := object{"unit": n.unit, "decimals": n.decimals, "noValue": "no data", "color": object{"mode": "fixed", "fixedColor": "text"}}
	return panel{width: width, height: 4, body: body("stat", n.title, n.description, n.sql, "table", object{
		"reduceOptions": object{"calcs": []string{"lastNotNull"}, "fields": "", "values": false}, "orientation": "auto", "textMode": "value",
		"wideLayout": true, "colorMode": "value", "graphMode": "none", "justifyMode": "center",
	}, defaults, nil)}
}

type word struct {
	title, description, sql string
	width                   int
	field                   string
	links                   []object
}

func (w word) panel() panel {
	fields := "/.*/"
	if w.field != "" {
		fields = "/^" + w.field + "$/"
	}
	defaults := object{"noValue": "no data", "color": object{"mode": "fixed", "fixedColor": "text"}}
	if w.links != nil {
		defaults["links"] = w.links
	}
	return panel{width: w.width, height: 4, body: body("stat", w.title, w.description, w.sql, "table", object{
		"reduceOptions": object{"calcs": []string{"lastNotNull"}, "fields": fields, "values": false}, "orientation": "auto", "textMode": "value",
		"wideLayout": true, "colorMode": "none", "graphMode": "none", "justifyMode": "center", "text": object{"valueSize": 20},
	}, defaults, nil)}
}

type chart struct {
	title, description, sql, unit string
	stacked, bars                 bool
	colours                       []paint
	width, height                 int
	maximum                       float64
	decimals                      int
}

func (c chart) panel() panel {
	custom := object{"lineWidth": 2, "fillOpacity": 0, "showPoints": "auto", "pointSize": 7, "drawStyle": "line", "lineInterpolation": "linear",
		"spanNulls": true, "axisSoftMin": 0, "barAlignment": 1, "barWidthFactor": 0.85}
	if c.bars {
		custom["drawStyle"], custom["fillOpacity"], custom["lineWidth"], custom["showPoints"] = "bars", 85, 0, "never"
	}
	if c.stacked {
		custom["stacking"] = object{"mode": "normal", "group": "A"}
	}
	defaults := object{"unit": c.unit, "decimals": c.decimals, "noValue": "no data", "custom": custom, "min": 0, "color": object{"mode": "fixed", "fixedColor": blue}}
	if c.maximum > 0 {
		defaults["max"] = c.maximum
	}
	return panel{width: c.width, height: c.height, body: body("timeseries", c.title, c.description, c.sql, "time_series", object{
		"legend":  object{"displayMode": "list", "placement": "bottom", "showLegend": len(c.colours) != 1},
		"tooltip": object{"mode": "multi", "sort": "desc"},
	}, defaults, painted(c.colours))}
}

func painted(colours []paint) []object {
	var out []object
	for _, c := range colours {
		properties := []object{{"id": "color", "value": object{"mode": "fixed", "fixedColor": c.colour}}}
		if c.called != "" {
			properties = append(properties, object{"id": "displayName", "value": c.called})
		}
		out = append(out, object{"matcher": object{"id": "byName", "options": c.series}, "properties": properties})
	}
	return out
}

type barChart struct {
	title, description, sql, unit string
	label                         string
	stacked, flat                 bool
	colours                       []paint
	width, height                 int
	maximum                       float64
	decimals                      int
	values                        bool
}

func (c barChart) panel() panel {
	orientation, stacking, show := "vertical", "none", "never"
	if c.flat {
		orientation = "horizontal"
	}
	if c.stacked {
		stacking = "normal"
	}
	if c.values {
		show = "always"
	}
	defaults := object{"unit": c.unit, "decimals": c.decimals, "noValue": "no data", "min": 0, "color": object{"mode": "fixed", "fixedColor": blue},
		"custom": object{"fillOpacity": 85, "lineWidth": 0, "axisSoftMin": 0}}
	if c.maximum > 0 {
		defaults["max"] = c.maximum
	}
	return panel{width: c.width, height: c.height, body: body("barchart", c.title, c.description, c.sql, "table", object{
		"orientation": orientation, "xField": c.label, "stacking": stacking, "showValue": show, "barWidth": 0.8, "groupWidth": 0.75, "barRadius": 0.1,
		"legend":  object{"displayMode": "list", "placement": "bottom", "showLegend": len(c.colours) > 1},
		"tooltip": object{"mode": "multi", "sort": "none"}, "xTickLabelSpacing": 0,
	}, defaults, painted(c.colours))}
}

type column struct {
	name     string
	unit     string
	decimals int
	width    int
	heat     bool
	gauge    bool
	hidden   bool
	run      bool
	state    bool
	maximum  float64
}

type table struct {
	title, description, sql string
	columns                 []column
	matrix                  *matrix
	width, height           int
	empty                   string
}

type matrix struct {
	rows, columns, value string
	unit                 string
	decimals             int
	labelWidth           int
	maximum              float64
}

// runLink opens the board of one Run. A table with a Run column also has the
// hidden columns from and to, so the board opens on the time of that Run.
var runLink = []object{{"title": "Open this Run", "url": "/d/" + oneRunUID + "?var-run=${__value.raw}&from=${__data.fields.from}&to=${__data.fields.to}"}}

func (c column) override() object {
	properties := []object{}
	set := func(id string, value any) { properties = append(properties, object{"id": id, "value": value}) }
	if c.unit != "" {
		set("unit", c.unit)
		set("decimals", c.decimals)
	}
	if c.width > 0 {
		set("custom.width", c.width)
	}
	if c.hidden {
		set("custom.hidden", true)
	}
	if c.run {
		set("links", runLink)
		set("custom.width", 80)
		set("unit", "none")
	}
	if c.heat || c.gauge {
		set("min", 0)
		if c.maximum > 0 {
			set("max", c.maximum)
		} else {
			set("fieldMinMax", true)
		}
	}
	if c.heat {
		set("color", object{"mode": "continuous-blues"})
		set("custom.cellOptions", object{"type": "color-background", "mode": "basic"})
	}
	if c.gauge {
		set("color", object{"mode": "fixed", "fixedColor": blue})
		set("custom.cellOptions", object{"type": "gauge", "mode": "basic", "valueDisplayMode": "text"})
	}
	if c.state {
		options := object{}
		for i, p := range resultColours {
			options[p.series] = object{"text": p.series, "color": p.colour, "index": i}
		}
		set("mappings", []object{{"type": "value", "options": options}})
		set("custom.cellOptions", object{"type": "color-text"})
	}
	return object{"matcher": object{"id": "byName", "options": c.name}, "properties": properties}
}

func (t table) panel() panel {
	defaults := object{"custom": object{"align": "auto", "cellOptions": object{"type": "auto"}, "filterable": false, "minWidth": 60},
		"color": object{"mode": "fixed", "fixedColor": "text"}, "noValue": ""}
	overrides := []object{
		{"matcher": object{"id": "byRegexp", "options": ".*"}, "properties": []object{{"id": "noValue", "value": ""}}},
		column{name: "Agent", width: 185}.override(), column{name: "Model", width: 125}.override(), column{name: "Because", width: 145}.override(),
	}
	var transformations []object
	for _, c := range t.columns {
		overrides = append(overrides, c.override())
	}
	if m := t.matrix; m != nil {
		transformations = append(transformations, object{"id": "groupingToMatrix",
			"options": object{"columnField": m.columns, "rowField": m.rows, "valueField": m.value, "emptyValue": "null"}})
		heat := column{unit: m.unit, decimals: m.decimals, heat: true, maximum: m.maximum}.override()
		for _, p := range heat["properties"].([]object) {
			if id := p["id"].(string); id == "custom.cellOptions" {
				defaults["custom"].(object)["cellOptions"] = p["value"]
			} else {
				defaults[id] = p["value"]
			}
		}
		defaults["custom"].(object)["wrapHeaderText"] = true
		width := m.labelWidth
		if width == 0 {
			width = 190
		}
		overrides = append(overrides, object{"matcher": object{"id": "byName", "options": m.rows + "\\" + m.columns}, "properties": []object{
			{"id": "custom.width", "value": width}, {"id": "custom.cellOptions", "value": object{"type": "auto"}},
			{"id": "color", "value": object{"mode": "fixed", "fixedColor": "text"}}, {"id": "displayName", "value": m.rows}}})
	}
	out := body("table", t.title, t.description, t.sql, "table", object{"showHeader": true, "cellHeight": "sm", "footer": object{"show": false}}, defaults, overrides)
	if t.empty != "" {
		out["fieldConfig"].(object)["defaults"].(object)["noValue"] = t.empty
	}
	if transformations != nil {
		out["transformations"] = transformations
	}
	return panel{width: t.width, height: t.height, body: out}
}

func note(text string, width, height int) panel {
	return panel{width: width, height: height, body: object{"type": "text", "title": "", "transparent": true,
		"options": object{"mode": "markdown", "content": text}}}
}

func with(p panel, more object) panel {
	maps.Copy(p.body, more)
	return p
}
