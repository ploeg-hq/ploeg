package changeproof

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

const describedOrders = "| Done when | Proof | Where to see it |\n| --- | --- | --- |\n" +
	"| An order can be saved | `saves an order` | /orders |\n" +
	"| A locked order cannot be changed | `refuses a locked order` | /orders/7 |\n" +
	"| Old orders keep their number | `keeps numbers` | |\n"

func reportSchema(t *testing.T) *jsonschema.Schema {
	t.Helper()
	schema, err := jsonschema.NewCompiler().Compile("../../docs/contracts/change-proof.v1.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	return schema
}

func validates(t *testing.T, schema *jsonschema.Schema, report string) error {
	t.Helper()
	instance, err := jsonschema.UnmarshalJSON(bytes.NewReader([]byte(report)))
	if err != nil {
		t.Fatal(err)
	}
	return schema.Validate(instance)
}

func TestTheReportInTheGuideIsOnePloegReads(t *testing.T) {
	guide, err := os.ReadFile("../../docs/how-to/show-a-change-before-review.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, _ := strings.Cut(string(guide), "```json\n")
	report, _, found := strings.Cut(rest, "```")
	if !found {
		t.Fatal("the guide has no example report")
	}
	if err := validates(t, reportSchema(t), report); err != nil {
		t.Errorf("the guide's report violates the schema: %v", err)
	}
	proof, err := Read(describedOrders).WithReport([]byte(report))
	if err != nil {
		t.Fatal(err)
	}
	if !proof.Showed() || proof.Criteria[0].Result != Shown || proof.Criteria[1].Result != NotShown || proof.Criteria[2].Result != NotTried || proof.Criteria[2].Test != TestPassed {
		t.Errorf("the guide's report was read as %+v", proof)
	}
}

func TestTheSchemaAndPloegRefuseTheSameReports(t *testing.T) {
	schema := reportSchema(t)
	for name, tc := range map[string]struct {
		report string
		fine   bool
	}{
		"only a reason":              {`{"version":1,"note":"The preview did not start."}`, true},
		"a film in a directory":      {`{"version":1,"film":"films/demo.mp4"}`, true},
		"another version":            {`{"version":2}`, false},
		"no version":                 {`{}`, false},
		"a film outside":             {`{"version":1,"film":"../demo.webm"}`, false},
		"an absolute film":           {`{"version":1,"film":"/demo.webm"}`, false},
		"a page as film":             {`{"version":1,"film":"demo.html"}`, false},
		"a film as picture":          {`{"version":1,"before":"before.webm"}`, false},
		"a drawing with scripts":     {`{"version":1,"after":"after.svg"}`, false},
		"a result Ploeg cannot name": {`{"version":1,"criteria":[{"doneWhen":"An order can be saved","result":"fine"}]}`, false},
		"a test that passed":         {`{"version":1,"criteria":[{"doneWhen":"An order can be saved","result":"not_tried","test":"passed"}]}`, true},
		"a test Ploeg cannot name":   {`{"version":1,"criteria":[{"doneWhen":"An order can be saved","result":"not_tried","test":"skipped"}]}`, false},
		"a moment before the start":  {`{"version":1,"film":"d.webm","criteria":[{"doneWhen":"An order can be saved","result":"shown","seconds":-1}]}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			published := validates(t, schema, tc.report)
			_, read := Read(describedOrders).WithReport([]byte(tc.report))
			if (published == nil) != tc.fine || (read == nil) != tc.fine {
				t.Errorf("the schema says %v and Ploeg says %v, want accepted %v", published, read, tc.fine)
			}
		})
	}
}
