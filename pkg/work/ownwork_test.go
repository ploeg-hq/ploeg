package work

import "testing"

func TestAPersonsBranchNamesTheTaskAndTheWork(t *testing.T) {
	RegisterReferenceNamer("clickup", func(id string) string { return "CU-" + id })
	t.Cleanup(func() { RegisterReferenceNamer("clickup", nil) })
	for name, tc := range map[string]struct {
		item WorkItem
		want string
	}{
		"a tracker task":           {WorkItem{ID: "101", Provider: "vikunja", ExternalID: "624", Title: "Round half-cent totals"}, "own/vik-624-round-half-cent-totals"},
		"a named reference":        {WorkItem{ID: "101", Provider: "clickup", ExternalID: "86abc", Title: "Één café"}, "own/cu-86abc-een-cafe"},
		"no tracker":               {WorkItem{ID: "101", Provider: ProviderManual, ExternalID: "workbench:req-1", Title: "Fix it"}, "own/work-item-101-fix-it"},
		"a title without letters":  {WorkItem{ID: "101", Provider: "vikunja", ExternalID: "624", Title: "???"}, "own/vik-624"},
		"a long title is cut":      {WorkItem{ID: "7", Provider: ProviderManual, Title: "Round the totals of every order the same way, always"}, "own/work-item-7-round-the-totals-of-every-order-the-same"},
		"a reference no forge has": {WorkItem{ID: "7", Provider: "vikunja", ExternalID: "a/b c", Title: "x"}, "own/work-item-7-x"},
	} {
		if got := OwnBranch(tc.item); got != tc.want {
			t.Errorf("%s: OwnBranch = %q, want %q", name, got, tc.want)
		}
		if got := OwnBranch(tc.item); !ValidBranch(got) {
			t.Errorf("%s: %q is not a valid branch", name, got)
		}
	}
}

func TestABranchNameIsSafeForGitAndAShell(t *testing.T) {
	for _, good := range []string{"own/vik-624-round", "feature/a.b_c+d", "PROJ-1", "fix#12"} {
		if !ValidBranch(good) {
			t.Errorf("%q was refused", good)
		}
	}
	for _, bad := range []string{"", "-x", "/x", "x/", "x..y", "x//y", "x.lock", "a.lock/b", "a/.b", "a b", "a;b", "a$(b)", "x.", "a\nb", "a~1", "a^", "a:b"} {
		if ValidBranch(bad) {
			t.Errorf("%q was accepted", bad)
		}
	}
}
