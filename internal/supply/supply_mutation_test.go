package supply

import (
	"testing"
	"time"
)

func TestReconcileMutationBoundaries(t *testing.T) {
	now := time.Unix(1000, 0)
	l := []Lease{
		{ID: "live1", Healthy: true, Expires: now.Add(time.Second)},
		{ID: "live2", Healthy: true, Expires: now.Add(time.Hour)},
		{ID: "at-expiry", Healthy: true, Expires: now},
		{ID: "expired", Healthy: true, Expires: now.Add(-time.Second)},
		{ID: "unhealthy", Healthy: false, Expires: now.Add(time.Hour)},
	}
	if r := Reconcile(2, l, now); r.Live != 2 || r.Gap != 0 {
		t.Fatalf("desired==live: %+v", r)
	}
	if r := Reconcile(3, l, now); r.Live != 2 || r.Gap != 1 {
		t.Fatalf("desired=live+1: %+v", r)
	}
	if r := Reconcile(1, l, now); r.Live != 2 || r.Gap != 0 {
		t.Fatalf("desired<live gap floor 0: %+v", r)
	}
	if r := Reconcile(0, l, now); r.Live != 2 || r.Gap != 0 {
		t.Fatalf("desired 0: %+v", r)
	}
	if r := Reconcile(4, nil, now); r.Live != 0 || r.Gap != 4 {
		t.Fatalf("no leases: %+v", r)
	}
	if r := Reconcile(0, nil, now); r.Live != 0 || r.Gap != 0 {
		t.Fatalf("empty: %+v", r)
	}
}
