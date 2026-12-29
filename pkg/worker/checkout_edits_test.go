package worker

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

// The files a Run changed are found whether it committed them or not, without
// ignored files, and without what others landed when it rebased onto them.
func TestCheckoutEdits_FindWhatTheRunChanged(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		out, err := runGit(context.Background(), dir, "", "", append([]string{"-c", "user.name=agent", "-c", "user.email=agent@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	write := func(name, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q", "-b", "main")
	write(".gitignore", "*.pyc\n")
	write("shop/main.py", "one\n")
	write("shop/hours.py", "one\n")
	git("add", ".")
	git("commit", "-qm", "start")
	head := func() string {
		out, err := runGit(context.Background(), dir, "", "", "rev-parse", "HEAD")
		if err != nil {
			t.Fatal(err)
		}
		return string(out[:len(out)-1])
	}
	start := head()
	git("update-ref", "refs/remotes/origin/main", start)
	edits := checkoutEdits{dir: dir, base: "main", start: start}
	expect := func(when string, want ...string) {
		t.Helper()
		got, err := edits.files(context.Background())
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: %q, %v, want %q", when, got, err, want)
		}
	}
	expect("an untouched checkout")
	write("shop/main.py", "two\n")
	write("shop/een bestand.py", "new\n")
	write("shop/main.pyc", "ignored\n")
	expect("changes nobody committed", "shop/een bestand.py", "shop/main.py")
	write("shop/photo.png", "\x00\x01")
	write("shop/long.py", strings.Repeat("line of code\n", work.MaxPatchRunes))
	shows := func(when string, want ...work.FileEdit) {
		t.Helper()
		got, err := edits.patches(context.Background(), []string{"shop/main.py", "shop/een bestand.py", "shop/hours.py", "shop/photo.png", "shop/main.pyc", "gone.py"})
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%s shows %+v, %v", when, got, err)
		}
	}
	edited := []work.FileEdit{{Path: "shop/main.py", Patch: "--- a/shop/main.py\n+++ b/shop/main.py\n@@ -1 +1 @@\n-one\n+two\n"},
		{Path: "shop/een bestand.py", Patch: "--- /dev/null\n+++ b/shop/een bestand.py\t\n@@ -0,0 +1 @@\n+new\n"},
		{Path: "shop/hours.py"}, {Path: "shop/photo.png"}, {Path: "shop/main.pyc"}, {Path: "gone.py"}}
	shows("a change nobody committed", edited...)
	if long, err := edits.patches(context.Background(), []string{"shop/long.py"}); err != nil || len(long[0].Patch) > work.MaxPatchRunes || !strings.HasSuffix(long[0].Patch, "+line of code\n(the rest is not shown)") {
		t.Errorf("a long file is shown as %d characters, %v", len(long[0].Patch), err)
	}
	for _, name := range []string{"shop/photo.png", "shop/long.py"} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	git("checkout", "-qb", "work")
	git("add", ".")
	git("commit", "-qm", "work")
	expect("a commit", "shop/een bestand.py", "shop/main.py")

	git("checkout", "-q", "main")
	write("shop/hours.py", "landed\n")
	git("commit", "-qam", "landed")
	git("update-ref", "refs/remotes/origin/main", head())
	git("checkout", "-q", "work")
	git("rebase", "-q", "main")
	expect("a rebase onto what others landed", "shop/een bestand.py", "shop/main.py")
	shows("a rebase onto what others landed", edited...)
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(dir), workerGitDirPattern)); len(left) != 0 {
		t.Errorf("the worker left repositories behind: %v", left)
	}
}

// A change that keeps a file's size, made in the second in which git last wrote
// the index, is found however long afterwards the worker looks.
func TestCheckoutEdits_FindAChangeMadeInTheSecondOfTheIndex(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := runGit(context.Background(), dir, "", "", append([]string{"-c", "user.name=agent", "-c", "user.email=agent@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	file, second := filepath.Join(dir, "price.py"), time.Now().Add(-time.Hour).Truncate(time.Second)
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(file, second, second); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q", "-b", "main")
	write("one\n")
	git("add", ".")
	git("commit", "-qm", "start")
	write("two\n")
	if err := os.Chtimes(filepath.Join(dir, ".git", "index"), second, second); err != nil {
		t.Fatal(err)
	}
	got, err := checkoutEdits{dir: dir, base: "main", start: git("rev-parse", "HEAD")}.files(context.Background())
	if err != nil || !slices.Equal(got, []string{"price.py"}) {
		t.Errorf("changed files: %q, %v, want price.py", got, err)
	}
}
