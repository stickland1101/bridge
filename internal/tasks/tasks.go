package tasks

import (
	"errors"
	"time"
)

type State string

const (
	Ready       State = "ready"
	Running     State = "running"
	Deliverable State = "deliverable"
	Blocked     State = "blocked"
	Unverified  State = "unverified"
)

type Row struct {
	ID       string
	State    State
	Owner    string
	Deadline string
	Round    int
	Handles  []string
}

func terminal(s State) bool { return s == Deliverable || s == Blocked || s == Unverified }
func Advance(r Row, h string) (Row, error) {
	if r.Owner == "" {
		return r, errors.New("owner required")
	}
	if _, err := time.Parse(time.RFC3339, r.Deadline); err != nil {
		return r, errors.New("deadline RFC3339 required")
	}
	if terminal(r.State) || h == "" {
		return r, nil
	}
	for _, x := range r.Handles {
		if x == h {
			return r, nil
		}
	}
	r.Handles = append(append([]string{}, r.Handles...), h)
	r.Round++
	if r.Round > 3 {
		r.State = Blocked
	} else {
		r.State = Running
	}
	return r, nil
}
