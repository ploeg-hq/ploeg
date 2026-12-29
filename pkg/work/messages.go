package work

import "time"

// What a Run's agent may say while it works (ADR-0220): how many messages, how
// long one is, and how long the name of the Work Item it is for.
const (
	MaxRunMessages     = 12
	MaxRunMessageRunes = 2000
	MaxAddresseeRunes  = 64
)

// What a Run shows of the files another Run changes too: how many files, and
// how long the patch of one is.
const (
	MaxFileEdits  = 5
	MaxPatchRunes = 4000
)

// MaxPlannedPaths is how many planned paths Ploeg keeps per Shift (ADR-0123).
const MaxPlannedPaths = 100

// CatchUpWhileWorking is the checkpoint of a change an agent was told during
// its turn, and DeliveryMessage how it got there: at its next step.
const (
	CatchUpWhileWorking = "while_working"
	DeliveryMessage     = "message"
)

// BoardOverlap is the kind of a change that names another active Shift whose
// files this Run also changes or plans to change.
const BoardOverlap = "overlapping_work"

// BoardTellOthers is the kind of a change that asks a Run's agent, once, to
// say what the agents beside it need to know.
const BoardTellOthers = "tell_others"

// OutboxFileEnv names the file an agent appends to while it works: what it
// says to other agents and which files it plans to change.
const OutboxFileEnv = "PLOEG_OUTBOX_FILE"

// RunMessage is one thing a Run's agent says to the agents of other Work Items
// while it works. Key is unique within the Run, so resending it changes
// nothing. To names a Work Item as the agent was shown it; empty is whoever it
// concerns.
type RunMessage struct {
	Key  string `json:"key"`
	To   string `json:"to,omitempty"`
	Text string `json:"text"`
}

// FileEdit is how a Run changed one file so far, as a patch against the commit
// its work stands on. An empty Patch says that the file is as it was.
type FileEdit struct {
	Path  string `json:"path"`
	Patch string `json:"patch"`
}

// RunMessagesRequest is the body of POST /api/v1/runs/{token}/messages: what
// the agent said and which files it plans to change since the last request, and
// the Cite of each change the agent was told while it worked. PlannedPaths
// nil says nothing new; empty takes the plan back. Changed says that the
// checkout holds changes of this Run, and Edits shows those that ploegd asked
// for.
type RunMessagesRequest struct {
	Said         []RunMessage `json:"said,omitempty"`
	PlannedPaths []string     `json:"plannedPaths,omitzero"`
	Changed      bool         `json:"changed,omitempty"`
	Edits        []FileEdit   `json:"edits,omitempty"`
	Told         []string     `json:"told,omitempty"`
}

// RunMessagesResponse is what the agent should be told while it works and has
// not been told yet, oldest first. EditsOf names the files another Run changes
// too; the Run shows its own edits of them in its next requests.
type RunMessagesResponse struct {
	Changes []BoardChange `json:"changes"`
	EditsOf []string      `json:"editsOf,omitempty"`
}

// SaidMessage is a RunMessage as Ploeg keeps it, with the Run that said it.
type SaidMessage struct {
	ID      string    `json:"id"`
	RunID   string    `json:"runId"`
	ShiftID *string   `json:"shiftId"`
	Role    string    `json:"role"`
	Round   int       `json:"round"`
	To      string    `json:"to"`
	Text    string    `json:"text"`
	SaidAt  time.Time `json:"saidAt"`
}
