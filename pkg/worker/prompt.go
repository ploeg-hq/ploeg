package worker

import (
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/taskprompt"
	"github.com/ploeg-hq/ploeg/pkg/work"
)

const (
	contextDirEnv        = taskprompt.ContextDirEnv
	knowledgeDirEnv      = taskprompt.KnowledgeDirEnv
	maxContextIndexBytes = taskprompt.MaxContextIndexBytes
	maxBriefingBytes     = taskprompt.MaxBriefingBytes
	taskTextFileName     = "task-text.md"
)

// ComposePrompt renders the task prompt (taskprompt.Compose).
func ComposePrompt(spec harness.TaskSpec, writes bool, priorPR string, branchExists bool) string {
	return taskprompt.Compose(spec, writes, priorPR, branchExists)
}

// ComposePlannerPrompt renders a planner's prompt (taskprompt.ComposePlanner).
func ComposePlannerPrompt(spec harness.TaskSpec) string {
	return taskprompt.ComposePlanner(spec)
}

func taskPrompt(spec harness.TaskSpec, planner, writes bool, priorPR string, branchExists bool) string {
	return taskprompt.ForRun(spec, planner, writes, priorPR, branchExists)
}

func openSpecValidateCommand(id string) string { return taskprompt.OpenSpecValidateCommand(id) }

func runTimeout(cfg Config, claimed *ClaimResponse) time.Duration {
	return work.RoleChoice{MaxMinutes: claimed.MaxMinutes}.Time(cfg.HarnessTimeout)
}

func runLimits(cfg Config, adapter harness.Adapter, claimed *ClaimResponse, budget float64) harness.RunLimits {
	limits := harness.RunLimits{
		Time:      runTimeout(cfg, claimed),
		Idle:      max(cfg.HarnessIdleTimeout, 0),
		BudgetUSD: max(budget, 0),
		Round:     claimed.Round,
		MaxRounds: claimed.MaxRounds,
	}
	if limiter, ok := adapter.(harness.PromptLimiter); ok {
		prompt, idle := limiter.PromptLimits()
		if prompt > 0 && (limits.Time == 0 || prompt < limits.Time) {
			limits.Time = prompt
		}
		limits.Idle = max(idle, time.Duration(0))
	}
	return limits
}
