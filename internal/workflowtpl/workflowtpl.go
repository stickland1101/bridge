// Package workflowtpl is the declarative red-green-blue workflow template:
// data layer only (intent/constraints/criteria snapshot in workflow.yaml),
// control flow stays a code state machine. Colors are machine-issued from
// the step definition; an executor's claimed color/report never signs.
package workflowtpl

import (
	"bytes"
	_ "embed"
	"fmt"
	"slices"

	"gopkg.in/yaml.v3"
)

//go:embed red-green-blue.yaml
var TemplateYAML []byte

type Step struct {
	ID    string   `yaml:"id"`
	Color string   `yaml:"color"`
	Gate  string   `yaml:"gate"`
	Next  []string `yaml:"next"`
}

type Definition struct {
	Format    int      `yaml:"format"`
	Name      string   `yaml:"name"`
	MaxRounds int      `yaml:"max_rounds"`
	Steps     []Step   `yaml:"steps"`
	Outcomes  []string `yaml:"outcomes"`
}

type Run struct {
	Step    string
	Round   int
	Outcome string // "", or terminal deliverable|blocked|unverified
}

// Closed sets as ordered slices: single source, deterministic iteration.
var (
	colors         = []string{"red", "green", "blue"}
	outcomes       = []string{"deliverable", "blocked", "unverified"}
	blockedReasons = []string{"no_handle", "credential", "dependency_wait", "human_gate", "expired"}
)

func Parse(b []byte) (Definition, error) {
	var d Definition
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&d); err != nil {
		return Definition{}, fmt.Errorf("workflowtpl parse: %w", err)
	}
	return d, nil
}

func ValidateGraph(d Definition) error {
	if d.Format != 1 {
		return fmt.Errorf("format must be 1, got %d", d.Format)
	}
	if d.MaxRounds < 1 || d.MaxRounds > 3 {
		return fmt.Errorf("max_rounds must be 1..3 (bounded), got %d", d.MaxRounds)
	}
	if len(d.Steps) == 0 {
		return fmt.Errorf("no steps")
	}
	ids := map[string]bool{}
	seenColor := map[string]bool{}
	for _, s := range d.Steps {
		if s.ID == "" || ids[s.ID] {
			return fmt.Errorf("duplicate or empty step id %q", s.ID)
		}
		ids[s.ID] = true
		if !slices.Contains(colors, s.Color) {
			return fmt.Errorf("step %s: bad color %q", s.ID, s.Color)
		}
		seenColor[s.Color] = true
		if s.Gate == "" {
			return fmt.Errorf("step %s: gate required (machine criteria, not prose)", s.ID)
		}
	}
	for _, c := range colors {
		if !seenColor[c] {
			return fmt.Errorf("missing %s step (blue is mandatory, no fake done)", c)
		}
	}
	for _, s := range d.Steps {
		for _, n := range s.Next {
			if !ids[n] {
				return fmt.Errorf("step %s: unknown next %q", s.ID, n)
			}
		}
	}
	if len(d.Outcomes) == 0 {
		return fmt.Errorf("no outcomes")
	}
	for _, o := range d.Outcomes {
		if !slices.Contains(outcomes, o) {
			return fmt.Errorf("bad outcome %q (three states only, no fourth)", o)
		}
	}
	return nil
}

func (d Definition) step(id string) (Step, bool) {
	for _, s := range d.Steps {
		if s.ID == id {
			return s, true
		}
	}
	return Step{}, false
}

func Pick(d Definition, color string) []Step {
	var out []Step
	for _, s := range d.Steps {
		if s.Color == color {
			out = append(out, s)
		}
	}
	return out
}

// Advance is the pure state machine: pass follows next (empty next =
// deliverable), fail increments the round in place, reaching the bounded
// round limit trips the breaker to blocked. No fourth state exists.
func Advance(d Definition, r Run, verdict string) (Run, error) {
	if r.Outcome != "" {
		return r, fmt.Errorf("run already terminal: %s", r.Outcome)
	}
	s, ok := d.step(r.Step)
	if !ok {
		return r, fmt.Errorf("unknown step %q", r.Step)
	}
	switch verdict {
	case "pass":
		if len(s.Next) == 0 {
			r.Outcome = "deliverable"
			return r, nil
		}
		r.Step = s.Next[0]
		return r, nil
	case "fail":
		r.Round++
		if CheckBreaker(d, r.Round) {
			r.Outcome = "blocked"
		}
		return r, nil
	case "blocked":
		r.Outcome = "blocked"
		return r, nil
	case "unverified":
		r.Outcome = "unverified"
		return r, nil
	default:
		return r, fmt.Errorf("bad verdict %q", verdict)
	}
}

// CheckBreaker trips when the round reaches MaxRounds: with the bounded
// 3-round limit, round 3 is already terminal-blocked, round 2 is not.
func CheckBreaker(d Definition, round int) bool {
	return round >= d.MaxRounds
}

// SignColor machine-issues the color from the step definition; the
// executor's claimed color is deliberately ignored.
func SignColor(d Definition, stepID, _ string) (string, error) {
	s, ok := d.step(stepID)
	if !ok {
		return "", fmt.Errorf("unknown step %q", stepID)
	}
	return s.Color, nil
}

func ValidBlockedReason(s string) bool { return slices.Contains(blockedReasons, s) }
