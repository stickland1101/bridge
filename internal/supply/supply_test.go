package supply

import (
	"testing"
	"time"
)

func TestReconcile(t *testing.T) {
	now := time.Unix(1000, 0)
	l := []Lease{{ID: "1", Healthy: true, Expires: now.Add(time.Hour)}, {ID: "2", Healthy: true, Expires: now.Add(-time.Hour)}, {ID: "3", Healthy: false, Expires: now.Add(time.Hour)}}
	r := Reconcile(5, l, now)
	if r.Live != 1 || r.Gap != 4 {
		t.Fatalf("%+v", r)
	}
	r = Reconcile(1, l, now)
	if r.Gap != 0 {
		t.Fatalf("%+v", r)
	}
}
