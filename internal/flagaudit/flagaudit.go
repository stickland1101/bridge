// Package flagaudit is the machine registry for bridge knobs
// (bridge-tdd-3): every knob carries owner+exit+deadline, and
// delete-candidates are only deletable at/after their gate date.
package flagaudit

import "fmt"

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
