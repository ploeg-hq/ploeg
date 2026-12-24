//go:build unix

package harness

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/work"
)

func readDropBoxWithin(t *testing.T, path string) OutcomeReport {
	t.Helper()
	type result struct {
		report OutcomeReport
		err    error
	}
	done := make(chan result, 1)
	go func() {
		report, err := ReadDropBox(path)
		done <- result{report, err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("ReadDropBox = %v; want a stuck report", r.err)
		}
		return r.report
	case <-time.After(10 * time.Second):
		t.Fatal("ReadDropBox still waits on what the agent left")
		return OutcomeReport{}
	}
}

func TestReadDropBox_RefusesWhatAnAgentPlantsInItsPlace(t *testing.T) {
	report := filepath.Join(t.TempDir(), "report.json")
	if err := os.WriteFile(report, []byte(`{"outcome":"no_change_needed"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, plant := range map[string]func(path string) error{
		"symlink to an endless device": func(path string) error { return os.Symlink("/dev/zero", path) },
		"symlink to a report":          func(path string) error { return os.Symlink(report, path) },
		"named pipe":                   func(path string) error { return syscall.Mkfifo(path, 0o600) },
		"directory":                    func(path string) error { return os.Mkdir(path, 0o700) },
		"oversized file":               func(path string) error { return oversizedFile(path) },
	} {
		t.Run(name, func(t *testing.T) {
			path := DropBoxPath(t.TempDir(), "ploeg-1")
			if err := plant(path); err != nil {
				t.Fatal(err)
			}
			got := readDropBoxWithin(t, path)
			if got.Outcome != work.OutcomeStuck || got.StuckReason == "" || got.Summary == "" {
				t.Fatalf("report = %+v; want stuck with a reason", got)
			}
		})
	}
}

func oversizedFile(path string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	return errors.Join(f.Truncate(1<<40), f.Close())
}
