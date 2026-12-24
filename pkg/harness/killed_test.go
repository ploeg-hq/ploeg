package harness

import (
	"errors"
	"fmt"
	"os/exec"
	"testing"
)

func TestKilledReason(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		killed bool
	}{
		{"a process killed in the worker's own container", exec.Command("sh", "-c", "kill -9 $$").Run(), true},
		{"a process killed behind the launcher", fmt.Errorf("acp: %w", &ExitError{Code: -1, Status: "signal: killed"}), true},
		{"a shell whose command was killed", exec.Command("sh", "-c", "exit 137").Run(), true},
		{"a harness container that ended", fmt.Errorf("%w: EOF", ErrContainerLost), true},
		{"a process that failed", exec.Command("sh", "-c", "exit 1").Run(), false},
		{"a process stopped by another signal", exec.Command("sh", "-c", "kill -15 $$").Run(), false},
		{"an error that only names the signal", errors.New("signal: killed"), false},
		{"no error", nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := KilledReason(c.err) != ""; got != c.killed {
				t.Fatalf("KilledReason(%v) explained = %v, want %v", c.err, got, c.killed)
			}
		})
	}
}
