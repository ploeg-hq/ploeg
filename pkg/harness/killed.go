package harness

import (
	"errors"
	"strings"
	"syscall"
)

// ErrContainerLost ends a process whose container ended under it.
var ErrContainerLost = errors.New("the harness container ended")

const shellKillExitCode = 128 + int(syscall.SIGKILL)

// KilledReason explains a process that the system ended at once: a kill
// signal, or the loss of its container. The kernel does both when memory runs
// out. It is empty for every other error, and it cannot tell a kill that Ploeg
// asked for, so callers rule those out first.
func KilledReason(err error) string {
	if !killed(err) {
		return ""
	}
	return "The system killed the agent before it finished. The usual cause is memory: the agent, its build or its tests needed more than the container may use. An administrator can raise executor.workerResources, for every Team or for one Role."
}

func killed(err error) bool {
	if errors.Is(err, ErrContainerLost) {
		return true
	}
	code, coded := ExitCode(err)
	return coded && (code == shellKillExitCode || code < 0 && strings.Contains(err.Error(), "signal: "+syscall.SIGKILL.String()))
}
