package work

import (
	"slices"
	"strings"
)

// LabelChoice is what the Roles of a tracker item with this label use instead
// of the choices that hold for every item of its container (ADR-0223).
type LabelChoice struct {
	Label string      `json:"label"`
	Roles RoleChoices `json:"roles"`
}

// LabelChoices are tried in order: the first one whose label an item carries
// decides, and the ones after it do not count.
type LabelChoices []LabelChoice

// Fits reports whether an item with these labels carries the choice's label.
// Trackers differ in how they keep capitals, so those do not count.
func (c LabelChoice) Fits(labels []string) bool {
	return slices.ContainsFunc(labels, func(label string) bool { return SameLabel(label, c.Label) })
}

// SameLabel reports whether two labels are one to a reader.
func SameLabel(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

// Equal reports whether both hold the same choices in the same order.
func (c LabelChoices) Equal(o LabelChoices) bool {
	return slices.EqualFunc(c, o, func(a, b LabelChoice) bool { return a.Label == b.Label && a.Roles.Equal(b.Roles) })
}

// Over returns the choices for an item with these labels: those of the first
// line that fits, and usual for each Role that line does not name. It also
// returns the label that decided, empty when none did.
func (c LabelChoices) Over(usual RoleChoices, labels []string) (RoleChoices, string) {
	at := slices.IndexFunc(c, func(line LabelChoice) bool { return line.Fits(labels) })
	if at < 0 {
		return usual, ""
	}
	out := slices.Clone(c[at].Roles)
	for _, choice := range usual {
		if out.For(choice.Role).Empty() {
			out = append(out, choice)
		}
	}
	return out.Sorted(), c[at].Label
}

// WithoutInstructions returns the choices as a record of them keeps them.
func (c LabelChoices) WithoutInstructions() LabelChoices {
	out := slices.Clone(c)
	for i := range out {
		out[i].Roles = out[i].Roles.WithoutInstructions()
	}
	return out
}
