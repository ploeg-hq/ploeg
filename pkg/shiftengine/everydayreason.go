package shiftengine

import (
	"fmt"
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/store"
	"github.com/ploeg-hq/ploeg/pkg/untrusted"
)

// inOwnWords is why the work ended for the person who wrote the task, who
// knows no Shifts, Rounds or Roles.
var inOwnWords = map[string]string{
	reasonFixCap:            "The reviewing agent kept asking for changes, and Ploeg stops after a set number of corrections.",
	reasonPoolHeld:          "Ploeg does not know yet what the finished work cost, so it starts nothing more. Whoever runs Ploeg must look at the model gateway.",
	reasonWriterFailed:      "The agent failed each time it tried, before it delivered anything. Whoever runs Ploeg must look at why.",
	reasonInfraFailed:       "The agent was cut off each time before it could finish. That is not about this task: whoever runs Ploeg must look at the platform.",
	reasonSharedBudgetSpent: "The agents cannot use their model, because a spending limit for more than this task is reached. Whoever runs Ploeg must raise or reset it.",
	reasonCredentialLeak:    "The agent's work showed a password or key, so Ploeg stopped. Whoever runs Ploeg must replace that key before the task is assigned again.",
}

// handedOver reports a Shift that ran to its end. Its notice opens with that,
// so it needs no reason.
func (n trackerNotice) handedOver() bool {
	return n.reason == closeMessage(reasonApproved) || n.reason == closeMessage(reasonPlanExhausted)
}

// why is the reason a notice gives, and own Ploeg's wording of it for whoever
// runs Ploeg, "" where the notice holds that already.
func (n trackerNotice) why() (why, own string) {
	reason := strings.TrimPrefix(n.reason, "shift stopped: ")
	switch everyday := inOwnWords[n.closeReason]; {
	case n.handedOver() || len(n.questions) > 0 || n.takenBack:
		return "", ""
	case everyday != "":
		return everyday, reason
	case n.budget != nil:
		return taskBudget(*n.budget), budgetSummary(*n.budget)
	case n.stuck != nil && strings.TrimSpace(n.stuck.StuckReason) != "":
		return "", reason
	}
	return reason, ""
}

// taskBudget states what the money of a task went to, without the pool and
// the reservations behind it.
func taskBudget(l store.ShiftLedger) string {
	return fmt.Sprintf("The budget of this task is %s and %s of it is spent. What is left cannot pay for the next step.", usd(l.Budget), usd(l.Spent))
}

func runsFooter(n trackerNotice, own string) string {
	var parts []string
	if own != "" {
		parts = append(parts, "For whoever runs Ploeg: "+untrusted.PlainText(clipped(strings.TrimRight(oneLine(own), "."), maxStuckReasonRunes))+".")
	}
	if n.runs > 0 {
		parts = append(parts, fmt.Sprintf("%d agent run(s) across %d round(s).", n.runs, n.rounds))
	}
	if len(parts) == 0 {
		return ""
	}
	return "\n<sub>" + strings.Join(parts, " ") + "</sub>"
}
