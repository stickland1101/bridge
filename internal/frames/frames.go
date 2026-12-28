// Package frames mirrors frames_validator.py (plan-0d30c734) as Go candidate.
// Local logic only: prod green requires L2+L3 evidence from 8.221.108.244
// via frozen red test; synthetic PASS != done. Missing field = FAIL (nil ptr).
package frames

var Checks = []string{"producer+delta", "sample-shape", "freshness"}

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

// Validate returns failed check names in Checks order; empty = pass.
func Validate(ev *Evidence) []string {
	if ev == nil {
		return append([]string{}, Checks...)
	}
	s := ev.Sample
	if s == nil {
		s = &Sample{}
	}
	ok := []bool{
		ev.ColabProducerEnabled != nil && *ev.ColabProducerEnabled &&
			pair(ev.FramesBefore, ev.FramesAfter, 1),
		s.ExecutorKind == "colab" && s.ExecutorID != "" && s.SessionID != "" &&
			pair(s.SeqFirst, s.SeqLast, 0) && s.TSMonotonic != nil && *s.TSMonotonic,
		ev.LastFrameAgeHours != nil && *ev.LastFrameAgeHours <= 24,
	}
	var failed []string
	for i, passed := range ok {
		if !passed {
			failed = append(failed, Checks[i])
		}
	}
	return failed
}
