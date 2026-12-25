package shiftengine

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

func added(paths ...string) provider.ChangedPaths {
	var changed provider.ChangedPaths
	for _, path := range paths {
		changed.Paths = append(changed.Paths, provider.ChangedPath{Path: path, Status: provider.PathAdded})
	}
	return changed
}

func diffAdding(path, line string) []byte {
	return []byte("diff --git a/" + path + " b/" + path + "\n--- a/" + path + "\n+++ b/" + path + "\n@@ -1 +1,2 @@\n const a = 1;\n+" + line + "\n")
}

func TestAPullRequestThatAddsAKeyIsNamed(t *testing.T) {
	stripe := "sk_live_" + strings.Repeat("4eC39HqLyj", 2)
	for name, tc := range map[string]struct {
		changed provider.ChangedPaths
		diff    []byte
		want    []string
	}{
		"by the file's name":            {added(".env", "config/.env.production", "deploy/id_ed25519", "tls/server.key"), nil, []string{"`.env`", "`config/.env.production`", "`deploy/id_ed25519`", "`tls/server.key`"}},
		"by what a line holds":          {added("src/pay.js"), diffAdding("src/pay.js", "const key = '"+stripe+"';"), []string{"`src/pay.js`"}},
		"once when both say so":         {added(".env"), diffAdding(".env", "KEY="+stripe), []string{"`.env`"}},
		"an example without values":     {added(".env.example", ".env.dist"), diffAdding(".env.example", "KEY="), nil},
		"a development database":        {added("compose.yaml"), diffAdding("compose.yaml", "url: postgres://app:app@db/app"), nil},
		"a file that was there already": {provider.ChangedPaths{Paths: []provider.ChangedPath{{Path: ".env", Status: provider.PathModified}}}, nil, nil},
		"a file it takes away":          {provider.ChangedPaths{Paths: []provider.ChangedPath{{Path: ".env", Status: provider.PathDeleted}}}, nil, nil},
		"ordinary work":                 {added("src/keyboard.js", "docs/environment.md"), diffAdding("src/keyboard.js", "const key = event.key;"), nil},
	} {
		t.Run(name, func(t *testing.T) {
			if got := addsUnwantedFiles(tc.changed, tc.diff); !slices.Equal(got.Secrets, tc.want) || len(got.Installed) != 0 {
				t.Errorf("named = %+v, want the secrets %q", got, tc.want)
			}
		})
	}
}

func TestInstalledPackagesAreCountedPerDirectory(t *testing.T) {
	changed := added("src/a.js", "node_modules/left-pad/index.js", "node_modules/left-pad/server.key", "api/.venv/lib/six.py")
	got := addsUnwantedFiles(changed, nil)
	if want := []string{"`api/.venv/` (1 file)", "`node_modules/` (2 files)"}; !slices.Equal(got.Installed, want) || len(got.Secrets) != 0 {
		t.Errorf("named = %+v, want the directories %q and no secrets", got, want)
	}

	changed.Truncated = true
	if got := addsUnwantedFiles(changed, nil); !slices.Contains(got.Installed, "`node_modules/` (at least 2 files)") {
		t.Errorf("named = %q, want it to say that the forge listed only a part", got.Installed)
	}
}

func TestALongListOfUnwantedFilesIsCut(t *testing.T) {
	var paths []string
	for i := range maxNamedUnwantedFiles + 3 {
		paths = append(paths, fmt.Sprintf("tls/%02d.pem", i))
	}
	if got := addsUnwantedFiles(added(paths...), nil).Secrets; len(got) != maxNamedUnwantedFiles+1 || got[len(got)-1] != "and 3 more" {
		t.Errorf("named = %q, want ten and how many more", got)
	}
}

func TestTheUsageReportOpensWithWhatShouldNotBeMerged(t *testing.T) {
	checks := ForgeChecks{Weakened: []string{"`.gitlab-ci.yml` (modified)"}, Unwanted: unwantedFiles{Secrets: []string{"`.env`"}, Installed: []string{"`node_modules/` (60 files)"}}}
	body := usageReport(usageReportInput{Checks: checks, Evidence: Evidence{Result: "passed"}})
	order := []string{"adds what looks like a password or key.** Look at `.env`.", "adds installed packages.** They rarely belong in a repository: `node_modules/` (60 files).", "changes its own checks", "Verification: passed"}
	at := -1
	for _, part := range order {
		next := strings.Index(body, part)
		if next <= at {
			t.Fatalf("report = %q, want %q after what came before it", body, part)
		}
		at = next
	}
	if quiet := usageReport(usageReportInput{}); strings.Contains(quiet, "password or key") || strings.Contains(quiet, "installed packages") {
		t.Errorf("an ordinary pull request gets a warning: %q", quiet)
	}
}
