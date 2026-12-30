package supply

import "time"

type Lease struct {
	ID      string
	Healthy bool
	Expires time.Time
}
type Result struct {
	Live int
	Gap  int
}

func Reconcile(d int, l []Lease, now time.Time) Result {
	live := 0
	for _, x := range l {
		if x.Healthy && now.Before(x.Expires) {
			live++
		}
	}
	gap := d - live
	if gap < 0 {
		gap = 0
	}
	return Result{live, gap}
}
