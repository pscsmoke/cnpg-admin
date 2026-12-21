package change

import (
	"fmt"
	"io"
	"strings"
)

// Effect is what it takes for a changed field to take effect.
type Effect string

const (
	// Reload: PostgreSQL rereads its configuration; nothing restarts.
	Reload Effect = "reload"
	// Restart: every instance restarts, replicas first, then the primary
	// (by switchover or in place, as primaryUpdateMethod says).
	Restart Effect = "restart"
	// Rolling: the operator recreates the pods one by one, as for a
	// restart.
	Rolling Effect = "rolling update"
	// Resize: volumes grow online; nothing restarts.
	Resize Effect = "volume resize"
	// InPlace: CPU and memory change on the running pods
	// (resourcesUpdateStrategy inPlace); a pod is recreated only when its
	// node cannot resize it.
	InPlace Effect = "in-place resize"
	// None: stored only, such as a field the operator reads later.
	None Effect = ""
)

// FieldChange is one line of a diff: a field and its value before and after.
// An empty From means the field was not set; Removed means it is unset.
type FieldChange struct {
	// Field is a short path, such as "postgresql.parameters.work_mem".
	Field   string `json:"field"`
	From    string `json:"from,omitempty"`
	To      string `json:"to,omitempty"`
	Removed bool   `json:"removed,omitempty"`
	Effect  Effect `json:"effect,omitempty"`
	// Note explains anything surprising about this line.
	Note string `json:"note,omitempty"`
}

// Op says whether the line adds, changes or removes the field.
func (f FieldChange) Op() string {
	switch {
	case f.Removed:
		return "remove"
	case f.From == "":
		return "add"
	}
	return "change"
}

// WriteDiff prints a diff as -/+ lines with each line's effect, for the
// CLI and anything else that shows plain text.
func WriteDiff(w io.Writer, diff []FieldChange) {
	width := 0
	for _, d := range diff {
		width = max(width, len(d.Field))
	}
	for _, d := range diff {
		tag := ""
		if d.Effect != None {
			tag = "  [" + string(d.Effect) + "]"
		}
		switch {
		case d.Removed:
			fmt.Fprintf(w, "  - %-*s %s  (unset)%s\n", width, d.Field, d.From, tag)
		case d.From != "":
			fmt.Fprintf(w, "  - %-*s %s\n", width, d.Field, d.From)
			fallthrough
		default:
			fmt.Fprintf(w, "  + %-*s %s%s\n", width, d.Field, d.To, tag)
		}
		if d.Note != "" {
			fmt.Fprintf(w, "    %s %s\n", strings.Repeat(" ", width), d.Note)
		}
	}
}
