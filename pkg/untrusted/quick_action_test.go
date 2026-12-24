package untrusted

import "testing"

func TestQuickActionFindsEveryLineGitLabCouldRun(t *testing.T) {
	for name, text := range map[string]string{
		"the whole text":            "/close",
		"a later line":              "Looks good.\n\n/approve\n",
		"with an argument":          "/target_branch main",
		"in capitals":               "/CLOSE",
		"after a carriage return":   "Looks good.\n\r/close",
		"with carriage returns":     "/cl\rose\r\n",
		"before a tab":              "/close\t",
		"before a vertical tab":     "/close\v\n",
		"a command unknown to here": "/some-new_command2 now",
	} {
		if _, found := QuickAction(text); !found {
			t.Errorf("%s: %q passed as harmless", name, text)
		}
		if line, found := QuickAction(WithoutQuickActions(text)); found {
			t.Errorf("%s: %q still holds the quick action %q after escaping", name, text, line)
		}
	}
}

func TestQuickActionLeavesOrdinaryTextAlone(t *testing.T) {
	for _, text := range []string{
		"",
		"Read /etc/hosts and call /healthz.",
		"/usr/local/bin is not on the path",
		"// a comment\n/* another */",
		"- /healthz answers 200",
		"`/close` closes a merge request",
		"and/or\n",
	} {
		if line, found := QuickAction(text); found {
			t.Errorf("%q: %q was taken for a quick action", text, line)
		}
		if got := WithoutQuickActions(text); got != text {
			t.Errorf("%q was rewritten to %q", text, got)
		}
	}
}

func TestWithoutQuickActionsKeepsTheTextReadable(t *testing.T) {
	got := WithoutQuickActions("Findings:\r\n/approve this\r\nSee /etc/hosts\n/close")
	want := "Findings:\n\\/approve this\nSee /etc/hosts\n\\/close"
	if got != want {
		t.Errorf("escaped to %q, want %q", got, want)
	}
}
