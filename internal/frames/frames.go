// Package frames mirrors frames_validator.py (plan-0d30c734) as Go candidate.
// Local logic only: prod green requires L2+L3 evidence from 8.221.108.244
// via frozen red test; synthetic PASS != done. Missing field = FAIL (nil ptr).
package frames

type Sample struct {
	ExecutorKind string
	ExecutorID   string
	SessionID    string
	SeqFirst     *int64
	SeqLast      *int64
	TSMonotonic  *bool
}

type Evidence struct {
	ColabProducerEnabled *bool
	FramesBefore         *int64
	FramesAfter          *int64
	Sample               *Sample
	LastFrameAgeHours    *float64
}

func pair(a, b *int64, gap int64) bool { return a != nil && b != nil && *b-*a >= gap }
func on(p *bool) bool                  { return p != nil && *p }

// checks is the single definition of check names and predicates (blue:
// table-driven, replaces parallel Checks/ok slices).
var checks = []struct {
	name string
	ok   func(*Evidence, *Sample) bool
}{
	{"producer+delta", func(ev *Evidence, _ *Sample) bool {
		return on(ev.ColabProducerEnabled) && pair(ev.FramesBefore, ev.FramesAfter, 1)
	}},
	{"sample-shape", func(_ *Evidence, s *Sample) bool {
		return s.ExecutorKind == "colab" && s.ExecutorID != "" && s.SessionID != "" &&
			pair(s.SeqFirst, s.SeqLast, 0) && on(s.TSMonotonic)
	}},
	{"freshness", func(ev *Evidence, _ *Sample) bool {
		return ev.LastFrameAgeHours != nil && *ev.LastFrameAgeHours <= 24
	}},
}

// Checks lists check names in validation order, derived from checks.
var Checks = func() []string {
	names := make([]string, len(checks))
	for i, c := range checks {
		names[i] = c.name
	}
	return names
}()

// Validate returns failed check names in Checks order; empty = pass.
func Validate(ev *Evidence) []string {
	if ev == nil {
		return append([]string{}, Checks...)
	}
	s := ev.Sample
	if s == nil {
		s = &Sample{}
	}
	var failed []string
	for _, c := range checks {
		if !c.ok(ev, s) {
			failed = append(failed, c.name)
		}
	}
	return failed
}
