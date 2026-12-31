package taskprompt

import (
	"fmt"
	"strings"
	"time"

	"github.com/ploeg-hq/ploeg/pkg/harness"
)

func writeYourRun(b *strings.Builder, spec harness.TaskSpec) {
	l := spec.Limits
	var lines []string
	if t := timeLine(l); t != "" {
		lines = append(lines, t)
	}
	if l.BudgetUSD > 0 {
		lines = append(lines, fmt.Sprintf("Model budget: US$ %.2f for this Run. Model calls past it are refused.", l.BudgetUSD))
	}
	switch {
	case l.Round > 0 && l.MaxRounds >= l.Round:
		lines = append(lines, fmt.Sprintf("Round %d of at most %d in this Shift.", l.Round, l.MaxRounds))
	case l.Round > 0:
		lines = append(lines, fmt.Sprintf("Round %d of this Shift.", l.Round))
	}
	if len(lines) == 0 {
		return
	}
	b.WriteString("## Your Run\n\n")
	for _, line := range lines {
		b.WriteString("- ")
		b.WriteString(line)
		b.WriteString("\n")
	}
	b.WriteString("\n")
}

func timeLine(l harness.RunLimits) string {
	switch {
	case l.Time > 0 && l.Idle > 0:
		return fmt.Sprintf("Time: Ploeg stops this Run %s after your prompt starts, or after %s without activity (no output, tool call or model call). A stopped Run delivers nothing, so leave time to finish.", duration(l.Time), duration(l.Idle))
	case l.Time > 0:
		return fmt.Sprintf("Time: Ploeg stops this Run %s after your prompt starts. A stopped Run delivers nothing, so leave time to finish.", duration(l.Time))
	case l.Idle > 0:
		return fmt.Sprintf("Time: Ploeg stops this Run after %s without activity (no output, tool call or model call).", duration(l.Idle))
	}
	return ""
}

func duration(d time.Duration) string {
	if d < time.Minute {
		return plural(int(d/time.Second), "second")
	}
	return plural(int(d/time.Minute), "minute")
}

func plural(n int, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", n, unit)
}
