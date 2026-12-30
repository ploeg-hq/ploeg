package changeproof

import (
	"reflect"
	"strings"
	"testing"
)

const described = "## What\n\nOrders can be saved.\n\n## Done when\n\n" +
	"| Done when | Proof | Where to see it |\r\n| --- | --- | --- |\r\n" +
	"| A planner saves an order | `saves an order` | as \"Planner\", /orders, click \"New order\", \"Order saved\" |\n" +
	"| Totals are right for A \\| B | `adds both` | - |\n" +
	"\n**Not changed:** the export\nMade up: the customer \"Halderink\"\n\n## Notes\n\nMade up: not this one\n"

func TestReadFindsTheCriteriaWithTheirProof(t *testing.T) {
	want := Proof{
		Criteria: []Criterion{
			{DoneWhen: "A planner saves an order", Proof: "`saves an order`", Where: `as "Planner", /orders, click "New order", "Order saved"`},
			{DoneWhen: "Totals are right for A | B", Proof: "`adds both`"},
		},
		NotChanged: "the export",
		MadeUp:     `the customer "Halderink"`,
	}
	if got := Read(described); !reflect.DeepEqual(got, want) {
		t.Errorf("Read = %+v\nwant %+v", got, want)
	}
}

func TestReadIsEmptyWithoutTheTable(t *testing.T) {
	for name, description := range map[string]string{
		"no table":             "## What\n\nDone when it works.",
		"another table":        "| File | Lines |\n| --- | --- |\n| a.go | 3 |",
		"headings without row": "| Done when | Proof | Where to see it |",
		"an empty description": "",
		"a table without rows": "| Done when | Proof | Where to see it |\n| --- | --- | --- |\n",
	} {
		t.Run(name, func(t *testing.T) {
			if got := Read(description); !got.Empty() {
				t.Errorf("Read = %+v, want nothing", got)
			}
		})
	}
}

func TestReadKeepsALongTableReadable(t *testing.T) {
	table := "| Done when | Proof | Where to see it |\n| --- | --- | --- |\n" + strings.Repeat("| "+strings.Repeat("é", 2*maxCell)+" | p | w |\n", 2*maxCriteria)
	got := Read(table)
	if len(got.Criteria) != maxCriteria || len([]rune(got.Criteria[0].DoneWhen)) != maxCell {
		t.Errorf("%d criteria of %d characters, want %d of %d", len(got.Criteria), len([]rune(got.Criteria[0].DoneWhen)), maxCriteria, maxCell)
	}
}

func TestWithReportAnswersTheCriteriaWithTheSameWords(t *testing.T) {
	p := Read(described)
	got, err := p.WithReport([]byte(`{"version":1,"film":"demo.webm","before":"before.png","after":"after.png","note":"Made on\nthe preview","criteria":[
		{"doneWhen":"Something nobody asked for","result":"shown"},
		{"doneWhen":"**a planner** saves  an order","result":"shown","seconds":12.5,"picture":"scenes/01.png"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if got.Film != "demo.webm" || got.Before != "before.png" || got.After != "after.png" || got.Note != "Made on the preview" || !got.Showed() {
		t.Errorf("proof = %+v", got)
	}
	if len(got.Criteria) != 2 {
		t.Fatalf("%d criteria, want the two of the pull request", len(got.Criteria))
	}
	first, second := got.Criteria[0], got.Criteria[1]
	if first.Result != Shown || first.Seconds == nil || *first.Seconds != 12.5 || first.Picture != "scenes/01.png" || first.DoneWhen != "A planner saves an order" {
		t.Errorf("first = %+v", first)
	}
	if second.Result != "" {
		t.Errorf("second = %+v, want no result: the report does not name it", second)
	}
	if p.Film != "" || p.Criteria[0].Result != "" {
		t.Error("the report changed the proof it was added to")
	}
}

func TestWithReportAnswersACriterionWithALink(t *testing.T) {
	table := "| Done when | Proof | Where to see it |\n| --- | --- | --- |\n| The page links to [the terms](https://example.com/terms) | `links` | - |\n"
	for name, doneWhen := range map[string]string{
		"without its address": "The page links to the terms",
		"as it was written":   "The page links to [the terms](https://example.com/terms)",
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Read(table).WithReport([]byte(`{"version":1,"film":"demo.webm","criteria":[{"doneWhen":"` + doneWhen + `","result":"shown"}]}`))
			if err != nil {
				t.Fatal(err)
			}
			if got.Criteria[0].Result != Shown {
				t.Errorf("result = %q, want %q", got.Criteria[0].Result, Shown)
			}
		})
	}
}

func TestACriterionWithoutAPageIsAnsweredByItsTest(t *testing.T) {
	for name, tc := range map[string]struct {
		test   TestResult
		showed bool
	}{
		"its test passed":   {TestPassed, true},
		"its test failed":   {TestFailed, true},
		"its test not run":  {TestNotRun, false},
		"no test looked at": {"", false},
	} {
		t.Run(name, func(t *testing.T) {
			row := `{"doneWhen":"A planner saves an order","result":"not_tried"`
			if tc.test != "" {
				row += `,"test":"` + string(tc.test) + `"`
			}
			got, err := Read(described).WithReport([]byte(`{"version":1,"criteria":[` + row + `}]}`))
			if err != nil {
				t.Fatal(err)
			}
			if c := got.Criteria[0]; c.Test != tc.test || c.Result != NotTried {
				t.Errorf("criterion = %+v, want the test %q and nothing claimed about the browser", c, tc.test)
			}
			if got.Showed() != tc.showed {
				t.Errorf("Showed = %v, want %v", got.Showed(), tc.showed)
			}
		})
	}
}

func TestAReportCanSayWhyThereIsNoFilm(t *testing.T) {
	got, err := Read(described).WithReport([]byte(`{"version":1,"note":"the preview did not start"}`))
	if err != nil || got.Showed() || got.Note != "the preview did not start" || len(got.Criteria) != 2 {
		t.Errorf("proof = %+v, %v", got, err)
	}
}

func TestWithReportRefusesWhatItCannotTrust(t *testing.T) {
	for name, raw := range map[string]string{
		"not JSON":               `film`,
		"another version":        `{"version":2}`,
		"an unknown result":      `{"version":1,"criteria":[{"doneWhen":"a","result":"fine"}]}`,
		"an unknown test result": `{"version":1,"criteria":[{"doneWhen":"a","result":"not_tried","test":"green"}]}`,
		"a path upwards":         `{"version":1,"film":"../secret.webm"}`,
		"an absolute path":       `{"version":1,"before":"/etc/a.png"}`,
		"a page as a picture":    `{"version":1,"after":"after.html"}`,
		"a picture as the film":  `{"version":1,"film":"demo.png"}`,
		"a second without film":  `{"version":1,"criteria":[{"doneWhen":"a","result":"shown","seconds":3}]}`,
		"a second before zero":   `{"version":1,"film":"demo.webm","criteria":[{"doneWhen":"a","result":"shown","seconds":-3}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			p := Read(described)
			got, err := p.WithReport([]byte(raw))
			if err == nil || !reflect.DeepEqual(got, p) {
				t.Errorf("WithReport = %+v, %v; want a refusal that leaves the proof as it was", got, err)
			}
		})
	}
}

func TestFileKnowsOnlyTheFilesOfTheProof(t *testing.T) {
	p := Proof{Film: "demo.webm", Criteria: []Criterion{{DoneWhen: "a"}, {DoneWhen: "b", Picture: "scenes/02.png"}}}
	for name, want := range map[string]string{
		"film": "change-proof/demo.webm", "criterion-2": "change-proof/scenes/02.png",
		"criterion-1": "", "criterion-3": "", "before": "", "demo.webm": "", "report.json": "",
	} {
		if got := p.File(name); got != want {
			t.Errorf("File(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestMediaType(t *testing.T) {
	for name, want := range map[string]string{"demo.webm": "video/webm", "a/b.PNG": "image/png", "page.html": "", "": ""} {
		if got := MediaType(name); got != want {
			t.Errorf("MediaType(%q) = %q, want %q", name, got, want)
		}
	}
}
