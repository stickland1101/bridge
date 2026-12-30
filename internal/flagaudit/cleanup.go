package flagaudit

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// CleanupDue returns delete-candidate knobs whose deadline is on or
// before date (YYYY-MM-DD), sorted by deadline then name. An
// unparseable date yields nil; no due knobs yields an empty slice.
func (r Registry) CleanupDue(date string) []Knob {
	if _, err := time.Parse("2006-01-02", date); err != nil {
		return nil
	}
	due := []Knob{}
	for _, k := range r.Knobs {
		if k.DeletableOn(date) {
			due = append(due, k)
		}
	}
	slices.SortFunc(due, func(a, b Knob) int {
		if a.Deadline != b.Deadline {
			return strings.Compare(a.Deadline, b.Deadline)
		}
		return strings.Compare(a.Name, b.Name)
	})
	return due
}

// ValidateStrict is Validate plus verdict membership and deadline
// format (YYYY-MM-DD) checks.
func (r Registry) ValidateStrict() error {
	if err := r.Validate(); err != nil {
		return err
	}
	for _, k := range r.Knobs {
		switch k.Verdict {
		case KeepConfig, KeepTuning, RegisterFlag, DeleteCandidate, Adjudicate:
		default:
			return fmt.Errorf("knob %q unknown verdict %q", k.Name, k.Verdict)
		}
		if _, err := time.Parse("2006-01-02", k.Deadline); err != nil {
			return fmt.Errorf("knob %q bad deadline %q", k.Name, k.Deadline)
		}
	}
	return nil
}
