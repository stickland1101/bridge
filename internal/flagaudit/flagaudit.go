// Package flagaudit is the machine registry for bridge knobs
// (bridge-tdd-3): every knob carries owner+exit+deadline, and
// delete-candidates are only deletable at/after their gate date.
package flagaudit

import (
	"fmt"
	"cmp"
	"slices"
	"time"
)

type Verdict string

const (
	KeepConfig      Verdict = "keep-config"
	KeepTuning      Verdict = "keep-tuning"
	RegisterFlag    Verdict = "register-flag"
	DeleteCandidate Verdict = "delete-candidate"
	Adjudicate      Verdict = "adjudicate"
)

type Knob struct {
	Name     string  `json:"name"`
	Verdict  Verdict `json:"verdict"`
	Owner    string  `json:"owner"`
	Exit     string  `json:"exit"`
	Deadline string  `json:"deadline"` // YYYY-MM-DD gate
}

type Registry struct {
	Knobs []Knob `json:"knobs"`
}

func (r Registry) Validate() error {
	seen := map[string]bool{}
	for _, k := range r.Knobs {
		if k.Name == "" || k.Owner == "" || k.Exit == "" || k.Deadline == "" {
			return fmt.Errorf("knob %q missing owner/exit/deadline", k.Name)
		}
		if seen[k.Name] {
			return fmt.Errorf("duplicate knob %q", k.Name)
		}
		seen[k.Name] = true
	}
	return nil
}

// DeletableOn reports whether the gate allows deletion on date
// (YYYY-MM-DD, lexicographic compare is chronological).
func (k Knob) DeletableOn(date string) bool {
	return k.Verdict == DeleteCandidate && date >= k.Deadline
}

func (r Registry) Counts() map[Verdict]int {
	c := map[Verdict]int{}
	for _, k := range r.Knobs {
		c[k.Verdict]++
	}
	return c
}

// CleanupDue returns delete-candidate knobs whose deadline is on/before
// date (YYYY-MM-DD), sorted by deadline then name. Invalid date -> nil.
func (r Registry) CleanupDue(date string) []Knob {
	if _, err := time.Parse("2006-01-02", date); err != nil {
		return nil
	}
	var due []Knob
	for _, k := range r.Knobs {
		if k.DeletableOn(date) {
			due = append(due, k)
		}
	}
	slices.SortFunc(due, func(a, b Knob) int {
		return cmp.Or(cmp.Compare(a.Deadline, b.Deadline), cmp.Compare(a.Name, b.Name))
	})
	return due
}

// ValidateStrict is Validate plus verdict whitelist and deadline format.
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
