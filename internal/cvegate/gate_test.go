package cvegate

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var testImage = Image{Name: "fixture", Repository: "ghcr.io/ploeg-hq/fixture", Dockerfile: "Dockerfile"}

func fakeGrype(t *testing.T, report string, exitCode int) string {
	t.Helper()
	dir := t.TempDir()
	body := filepath.Join(dir, "report.json")
	if err := os.WriteFile(body, []byte(report), 0o644); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "grype")
	content := "#!/bin/sh\nprintf '%s\\n' \"$*\" > " + filepath.Join(dir, "args") + "\nenv > " + filepath.Join(dir, "env") + "\ncat " + body + "\nexit " + string(rune('0'+exitCode)) + "\n"
	if err := os.WriteFile(script, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	return script
}

func emptyVEX(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeVEX(t, dir, VEXDocument{Context: OpenVEXContext, ID: "https://example.invalid/vex", Author: "test", Timestamp: "2026-10-24T00:00:00Z", Version: 1, Statements: []VEXStatement{}})
	return dir
}

func writeVEX(t *testing.T, dir string, document VEXDocument) {
	t.Helper()
	raw, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(VEXPath(dir, testImage.Name), raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func request(t *testing.T, grype, vexDir string, budget Budget) Request {
	return Request{
		Grype:     grype,
		ImageRef:  "docker:ghcr.io/ploeg-hq/fixture:test",
		ImageName: testImage.Name,
		Budgets:   Budgets{Images: map[string]Budget{testImage.Name: budget}},
		Catalogue: Catalogue{Images: []Image{testImage}},
		VEXDir:    vexDir,
		OutDir:    t.TempDir(),
	}
}

const reportWithFindings = `{"source":{"type":"image"},"matches":[
 {"vulnerability":{"id":"CVE-1","severity":"Critical"}},
 {"vulnerability":{"id":"CVE-2","severity":"High"}},
 {"vulnerability":{"id":"CVE-3","severity":"High"}},
 {"vulnerability":{"id":"CVE-4","severity":"Medium"}}],
 "ignoredMatches":[{"appliedIgnoreRules":[{"namespace":"vex"}]},{"appliedIgnoreRules":[{"namespace":""}]}]}`

const cleanReport = `{"source":{"type":"image"},"matches":[],"ignoredMatches":[]}`

var zero = Budget{Mode: Enforce}

func TestFindingsOverAnEnforcedBudgetFail(t *testing.T) {
	verdict, err := Run(context.Background(), request(t, fakeGrype(t, reportWithFindings, 0), emptyVEX(t), zero))
	if err != nil {
		t.Fatal(err)
	}
	if verdict.Critical != 1 || verdict.High != 2 || verdict.Suppressed != 1 {
		t.Fatalf("counted critical=%d high=%d suppressed=%d, want 1, 2 and 1", verdict.Critical, verdict.High, verdict.Suppressed)
	}
	if verdict.Exit() != OverBudget {
		t.Fatalf("exit %d, want %d", verdict.Exit(), OverBudget)
	}
}

func TestTheVerdictNamesEachCriticalAndHighFindingWithItsFix(t *testing.T) {
	const report = `{"source":{"type":"image"},"matches":[
 {"vulnerability":{"id":"CVE-1","severity":"Critical","fix":{"versions":["2.1","3.0"]}},"artifact":{"name":"libexample","version":"2.0"}},
 {"vulnerability":{"id":"CVE-2","severity":"High","fix":{"versions":[]}},"artifact":{"name":"other","version":"1"}},
 {"vulnerability":{"id":"CVE-3","severity":"Medium"},"artifact":{"name":"quiet","version":"1"}}]}`
	verdict, err := Run(context.Background(), request(t, fakeGrype(t, report, 0), emptyVEX(t), Budget{Mode: Enforce}))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, finding := range verdict.Findings {
		got = append(got, finding.String())
	}
	want := "Critical CVE-1 in libexample 2.0 (fixed in 2.1, 3.0)\nHigh CVE-2 in other 1 (no fix)"
	if strings.Join(got, "\n") != want {
		t.Errorf("findings = %q, want %q", strings.Join(got, "\n"), want)
	}
}

func TestTheVerdictNamesEachStatementThatSuppressesNothing(t *testing.T) {
	const report = `{"source":{"type":"image"},"matches":[],"ignoredMatches":[
 {"vulnerability":{"id":"CVE-1"},"appliedIgnoreRules":[{"namespace":"vex"}]},
 {"vulnerability":{"id":"GHSA-2"},"appliedIgnoreRules":[{"namespace":"vex"}]},
 {"vulnerability":{"id":"CVE-3"},"appliedIgnoreRules":[{"namespace":""}]}]}`
	statement := func(name, status string, aliases ...string) VEXStatement {
		s := notAffected()
		s.Vulnerability = VEXVulnerability{Name: name, Aliases: aliases}
		s.Status = status
		s.ActionStatement = "Upgrade."
		return s
	}
	dir := t.TempDir()
	writeVEX(t, dir, document(statement("CVE-1", "not_affected"), statement("CVE-2", "not_affected", "GHSA-2"), statement("CVE-3", "not_affected"), statement("CVE-4", "affected")))
	verdict, err := Run(context.Background(), request(t, fakeGrype(t, report, 0), dir, zero))
	if err != nil {
		t.Fatal(err)
	}
	if len(verdict.Unused) != 1 || verdict.Unused[0] != "CVE-3" {
		t.Errorf("unused statements %v, want CVE-3 only", verdict.Unused)
	}
	if verdict.Exit() != Pass {
		t.Errorf("exit %d, want pass: a statement goes stale whenever the base image is patched", verdict.Exit())
	}
	if !strings.Contains(verdict.Markdown(), "suppress nothing in this image any more: CVE-3.") {
		t.Errorf("the summary does not name the unused statement:\n%s", verdict.Markdown())
	}
}

func TestFindingsWithinTheBudgetPass(t *testing.T) {
	verdict, err := Run(context.Background(), request(t, fakeGrype(t, reportWithFindings, 0), emptyVEX(t), Budget{Mode: Enforce, Critical: 1, High: 2}))
	if err != nil {
		t.Fatal(err)
	}
	if verdict.Exit() != Pass {
		t.Fatalf("exit %d, want pass", verdict.Exit())
	}
}

func TestWarnModeReportsWithoutFailing(t *testing.T) {
	verdict, err := Run(context.Background(), request(t, fakeGrype(t, reportWithFindings, 0), emptyVEX(t), Budget{Mode: Warn}))
	if err != nil {
		t.Fatal(err)
	}
	if !verdict.Over() || verdict.Exit() != Pass {
		t.Fatalf("over=%t exit=%d, want over and pass", verdict.Over(), verdict.Exit())
	}
}

func TestACleanScanPasses(t *testing.T) {
	r := request(t, fakeGrype(t, cleanReport, 0), emptyVEX(t), zero)
	verdict, err := Run(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	if verdict.Exit() != Pass {
		t.Fatalf("exit %d, want pass", verdict.Exit())
	}
	if _, err := os.Stat(filepath.Join(r.OutDir, "grype.json")); err != nil {
		t.Fatalf("the raw report was not kept: %v", err)
	}
}

func TestTheScanRunsWithTheVEXFileAndThePinnedDatabasePolicy(t *testing.T) {
	grype := fakeGrype(t, cleanReport, 0)
	r := request(t, grype, emptyVEX(t), zero)
	if _, err := Run(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	args, _ := os.ReadFile(filepath.Join(filepath.Dir(grype), "args"))
	if !strings.Contains(string(args), "--vex "+VEXPath(r.VEXDir, testImage.Name)) || !strings.Contains(string(args), r.ImageRef) {
		t.Fatalf("grype ran with %q", args)
	}
	environment, _ := os.ReadFile(filepath.Join(filepath.Dir(grype), "env"))
	for _, setting := range GrypeDatabasePolicy {
		if !strings.Contains(string(environment), setting+"\n") {
			t.Errorf("grype ran without %s", setting)
		}
	}
}

func TestNoVerdictWithoutAScan(t *testing.T) {
	cases := map[string]Request{
		"grype fails":             request(t, fakeGrype(t, "", 1), emptyVEX(t), zero),
		"grype is missing":        request(t, filepath.Join(t.TempDir(), "grype"), emptyVEX(t), zero),
		"output is not a report":  request(t, fakeGrype(t, "database is too old", 0), emptyVEX(t), zero),
		"report names no source":  request(t, fakeGrype(t, `{"matches":[]}`, 0), emptyVEX(t), zero),
		"the VEX file is missing": request(t, fakeGrype(t, cleanReport, 0), t.TempDir(), zero),
	}
	unlisted := request(t, fakeGrype(t, cleanReport, 0), emptyVEX(t), zero)
	unlisted.ImageName = "unlisted"
	cases["the image is not in the catalogue"] = unlisted
	unpinned := request(t, fakeGrype(t, cleanReport, 0), emptyVEX(t), zero)
	unpinned.ImageRef = "ghcr.io/ploeg-hq/fixture:latest"
	cases["the reference is a mutable tag"] = unpinned
	for name, r := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Run(context.Background(), r); err == nil {
				t.Fatal("reached a verdict")
			}
		})
	}
}

func TestReferencesAcceptedForAScan(t *testing.T) {
	digest := "@sha256:" + strings.Repeat("a", 64)
	for ref, want := range map[string]bool{
		"ghcr.io/ploeg-hq/ploegd" + digest:              true,
		"ghcr.io/ploeg-hq/ploegd:0.2.0" + digest:        true,
		"registry:localhost:5000/ploeg/ploegd" + digest: true,
		"docker:ghcr.io/ploeg-hq/ploegd:ci":             true,
		"oci-archive:dist/ploegd.tar":                   true,
		"ghcr.io/ploeg-hq/ploegd:0.2.0":                 false,
		"ghcr.io/ploeg-hq/ploegd@sha256:abc":            false,
		"dir:/":                                         false,
	} {
		if got := ValidateReference(ref) == nil; got != want {
			t.Errorf("ValidateReference(%q) accepted=%t, want %t", ref, got, want)
		}
	}
}

func TestBudgetsFallBackToTheDefaultsAndRefuseNonsense(t *testing.T) {
	budgets := Budgets{Defaults: Budget{Mode: Enforce}, Images: map[string]Budget{"named": {Mode: Warn, High: 3}}}
	if b, err := budgets.For("named"); err != nil || b.High != 3 {
		t.Fatalf("named budget %+v, %v", b, err)
	}
	if b, err := budgets.For("other"); err != nil || b.Mode != Enforce {
		t.Fatalf("default budget %+v, %v", b, err)
	}
	if _, err := (Budgets{}).For("other"); err == nil {
		t.Fatal("an image without a budget or usable defaults got one")
	}
	if (Budget{Mode: "audit"}).validate() == nil || (Budget{Mode: Enforce, High: -1}).validate() == nil {
		t.Fatal("an unknown mode or a negative budget was accepted")
	}
}

func TestThePredicateCarriesTheVerdictAdmissionChecks(t *testing.T) {
	ref := "ghcr.io/ploeg-hq/fixture@sha256:" + strings.Repeat("a", 64)
	within := Verdict{Image: "fixture", Budget: Budget{Mode: Enforce}, Suppressed: 2}.Predicate(ref)
	if within.Verdict != "pass" || within.Mode != Enforce || within.Image != ref || within.ImageName != "fixture" || within.VEXSuppressed != 2 {
		t.Fatalf("within budget: %+v", within)
	}
	over := Verdict{Image: "fixture", Budget: Budget{Mode: Warn}, High: 1}.Predicate(ref)
	if over.Verdict != "fail" || over.Mode != Warn || over.Found.High != 1 {
		t.Fatalf("over budget in warn mode must still say fail: %+v", over)
	}
	raw, err := json.Marshal(over)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"image", "imageName", "verdict", "mode", "budget", "found", "vexSuppressed", "scanner"} {
		if _, ok := fields[key]; !ok {
			t.Errorf("the predicate has no %q field: %s", key, raw)
		}
	}
}
