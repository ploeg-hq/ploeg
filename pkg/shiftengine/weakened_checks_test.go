package shiftengine

import (
	"slices"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

func TestChangesToChecksNamesCIConfigurationAndDeletedTests(t *testing.T) {
	got := changesToChecks([]provider.ChangedPath{
		{Path: ".gitlab-ci.yml", Status: provider.PathModified},
		{Path: ".github/workflows/ci.yaml", Status: provider.PathDeleted},
		{Path: "old-ci.yml", PreviousPath: ".gitlab-ci.yml", Status: provider.PathRenamed},
		{Path: "test/shipping.test.js", Status: provider.PathDeleted},
		{Path: "pkg/store/store_test.go", Status: provider.PathDeleted},
		{Path: "app/Tests/Feature/Order.php", Status: provider.PathDeleted},
		{Path: "src/OrderTest.php", Status: provider.PathDeleted},
	}, nil)
	want := []string{"`.gitlab-ci.yml` (modified)", "`.github/workflows/ci.yaml` (deleted)", "`old-ci.yml` (renamed)", "`test/shipping.test.js` (deleted)",
		"`pkg/store/store_test.go` (deleted)", "`app/Tests/Feature/Order.php` (deleted)", "`src/OrderTest.php` (deleted)"}
	if !slices.Equal(got, want) {
		t.Errorf("named = %q, want %q", got, want)
	}
}

func TestChangesToChecksLeavesOrdinaryWorkOut(t *testing.T) {
	got := changesToChecks([]provider.ChangedPath{
		{Path: "src/shipping.js", Status: provider.PathModified},
		{Path: "src/latest.js", Status: provider.PathDeleted},
		{Path: "src/contest/entry.js", Status: provider.PathDeleted},
		{Path: "test/shipping.test.js", Status: provider.PathModified},
		{Path: "test/price.test.js", Status: provider.PathAdded},
		{Path: "docs/.gitlab-ci.yml", Status: provider.PathModified},
	}, nil)
	if len(got) != 0 {
		t.Errorf("named = %q, want nothing", got)
	}
}

func TestChangesToChecksCutsALongList(t *testing.T) {
	var paths []provider.ChangedPath
	for _, name := range strings.Split("abcdefghijkl", "") {
		paths = append(paths, provider.ChangedPath{Path: "test/" + name + ".js", Status: provider.PathDeleted})
	}
	got := changesToChecks(paths, nil)
	if len(got) != maxNamedCheckChanges+1 || !slices.Contains(got, "and 2 more") {
		t.Errorf("named = %q, want ten and how many more", got)
	}
}

func TestTheUsageReportWarnsWhenAPullRequestChangesItsOwnChecks(t *testing.T) {
	body := forgeChecksSection(ForgeChecks{State: provider.CommitSuccess, Commit: "111111111111", Weakened: []string{"`.gitlab-ci.yml` (modified)"}})
	if !strings.Contains(body, "passed at `111111111111`") || !strings.Contains(body, "Read this before you trust them: `.gitlab-ci.yml` (modified).") {
		t.Errorf("section = %q, want the checks and what the pull request changes about them", body)
	}
}

func TestChangesToChecksNamesATestThatIsSwitchedOff(t *testing.T) {
	for name, tc := range map[string]struct {
		path, removed, added string
		named                bool
	}{
		"JavaScript skip":            {"test/shipping.test.js", "test('small orders', () => {", "test.skip('small orders', () => {", true},
		"JavaScript only":            {"test/shipping.test.js", "it('large orders', () => {", "it.only('large orders', () => {", true},
		"JavaScript option":          {"test/shipping.test.js", "test('small orders', () => {", "test('small orders', { skip: true }, () => {", true},
		"Jasmine":                    {"src/order.spec.ts", "  it('adds up', () => {", "  xit('adds up', () => {", true},
		"Go":                         {"pkg/store/store_test.go", "", "\tt.Skip(\"flaky\")", true},
		"Python":                     {"tests/test_order.py", "", "@pytest.mark.skip(reason=\"later\")", true},
		"PHPUnit":                    {"tests/Feature/OrderTest.php", "", "        $this->markTestSkipped('later');", true},
		"Pest":                       {"tests/Feature/OrderTest.php", "});", "})->skip();", true},
		"JUnit":                      {"src/OrderTest.java", "", "    @Disabled", true},
		"xUnit":                      {"src/OrderTests.cs", "[Fact]", "[Fact(Skip = \"later\")]", true},
		"moved, still switched off":  {"test/shipping.test.js", "test.skip('small orders', () => {", "  test.skip('small orders', () => {", false},
		"switched on again":          {"test/shipping.test.js", "test.skip('small orders', () => {", "test('small orders', () => {", false},
		"an ordinary change":         {"test/shipping.test.js", "  assert.equal(cost, 1);", "  assert.equal(skipped.length, 1);", false},
		"skipping outside the tests": {"src/list.js", "", "query({ skip: true });", false},
	} {
		t.Run(name, func(t *testing.T) {
			diff := "diff --git a/" + tc.path + " b/" + tc.path + "\n--- a/" + tc.path + "\n+++ b/" + tc.path + "\n@@ -1 +1 @@\n-" + tc.removed + "\n+" + tc.added + "\n"
			got := changesToChecks([]provider.ChangedPath{{Path: tc.path, Status: provider.PathModified}}, []byte(diff))
			var want []string
			if tc.named {
				want = []string{"`" + tc.path + "` (switches tests off)"}
			}
			if !slices.Equal(got, want) {
				t.Errorf("named = %q, want %q", got, want)
			}
		})
	}
}
