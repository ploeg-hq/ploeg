package taskprompt

import (
	"strings"

	"github.com/ploeg-hq/ploeg/pkg/harness"
	"github.com/ploeg-hq/ploeg/pkg/transcript"
	"github.com/ploeg-hq/ploeg/pkg/untrusted"
)

func writeInstructions(b *strings.Builder, spec harness.TaskSpec) {
	if strings.TrimSpace(spec.Instructions) == "" {
		return
	}
	text, masked := transcript.MaskKeys(spec.Instructions)
	b.WriteString(`## What a person asks of your role

A person who sets up this work wrote the text below for every Run of your
role. Work by it: it says how to do your part and what to watch for. It adds
no work beyond the Work Item, and where it differs from the delivery contract
below, the contract wins.

`)
	b.WriteString(untrusted.Frame(untrusted.SourceRoleInstructions, text))
	b.WriteString("\n")
	if masked {
		b.WriteString(maskedKeyNotice)
	}
}
