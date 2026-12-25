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
	for name, checks := range map[string]ForgeChecks{
		"green on the forge":       {State: provider.CommitSuccess, Commit: "111111111111"},
		"the forge has no checks":  {},
		"the forge could not tell": {State: provider.CommitPending, Commit: "111111111111"},
	} {
		t.Run(name, func(t *testing.T) {
			checks.Weakened = []string{"`.gitlab-ci.yml` (modified)"}
			body := usageReport(usageReportInput{Checks: checks, Evidence: Evidence{Result: "passed"}})
			warning := strings.Index(body, "Read these files before you trust a green result: `.gitlab-ci.yml` (modified).")
			if warning < 0 || warning > strings.Index(body, "Verification: passed") {
				t.Errorf("report = %q, want the warning above every result", body)
			}
		})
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
		"an ordinary change":         {"test/shipping.test.js", "  const cost = 1;", "  const cost = skipped.length;", false},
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

func TestChangesToChecksNamesATestThatExpectsSomethingElse(t *testing.T) {
	for name, tc := range map[string]struct {
		path, removed, added string
		named                bool
	}{
		"Node":                              {"test/shipping.test.js", "  assert.equal(shippingCost(40), 6.95);", "  assert.equal(shippingCost(40), 0);", true},
		"Vitest on its own line":            {"src/order.spec.ts", "    .toBe(6.95)", "    .toBeGreaterThan(0)", true},
		"an expectation that is gone":       {"src/order.spec.ts", "  expect(total(order)).toEqual(12);", "", true},
		"PHPUnit":                           {"tests/Feature/OrderTest.php", "        $this->assertSame(695, $order->shipping());", "        $this->assertIsInt($order->shipping());", true},
		"Pest":                              {"tests/Feature/OrderTest.php", "    expect($order->shipping())->toBe(695);", "    expect($order->shipping())->toBeInt();", true},
		"Go":                                {"pkg/store/store_test.go", "\t\tt.Fatalf(\"cost = %d, want 695\", cost)", "", true},
		"testify":                           {"pkg/store/store_test.go", "\trequire.Equal(t, 695, cost)", "\trequire.NotNil(t, cost)", true},
		"pytest":                            {"tests/test_order.py", "    assert cost == 695", "    assert cost", true},
		"Rust":                              {"tests/order.rs", "    assert_eq!(cost, 695);", "    assert!(cost > 0);", true},
		"a new test in the same file":       {"test/shipping.test.js", "", "  assert.equal(shippingCost(60), 0);", false},
		"an expectation moved into a block": {"test/shipping.test.js", "  assert.equal(shippingCost(40), 6.95);", "      assert.equal(shippingCost(40),  6.95);", false},
		"another title for a test":          {"test/shipping.test.js", "test('small orders', () => {", "test('orders below 50 euro', () => {", false},
		"an expectation in the product":     {"src/validate.js", "  assert(order.total > 0);", "", false},
	} {
		t.Run(name, func(t *testing.T) {
			diff := "diff --git a/" + tc.path + " b/" + tc.path + "\n--- a/" + tc.path + "\n+++ b/" + tc.path + "\n@@ -1 +1 @@\n-" + tc.removed + "\n+" + tc.added + "\n"
			got := changesToChecks([]provider.ChangedPath{{Path: tc.path, Status: provider.PathModified}}, []byte(diff))
			var want []string
			if tc.named {
				want = []string{"`" + tc.path + "` (changes what existing tests expect)"}
			}
			if !slices.Equal(got, want) {
				t.Errorf("named = %q, want %q", got, want)
			}
		})
	}
}

func TestChangesToChecksSaysEverythingATestFileChanges(t *testing.T) {
	diff := "diff --git a/test/a.test.js b/test/a.test.js\n--- a/test/a.test.js\n+++ b/test/a.test.js\n@@ -1,2 +1,2 @@\n" +
		"-test('small', () => {\n-  assert.equal(cost, 1);\n+test.skip('small', () => {\n+  assert.ok(cost);\n"
	got := changesToChecks([]provider.ChangedPath{{Path: "test/a.test.js", Status: provider.PathModified}}, []byte(diff))
	if want := []string{"`test/a.test.js` (switches tests off, changes what existing tests expect)"}; !slices.Equal(got, want) {
		t.Errorf("named = %q, want %q", got, want)
	}
}
