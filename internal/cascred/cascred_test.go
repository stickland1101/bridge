package cascred

import (
	"testing"
	"time"
)

func TestValidOwner(t *testing.T) {
	for _, s := range []string{"session:7c3a8578", "person:kobayashi"} {
		if !ValidOwner(s) {
			t.Fatal("want valid", s)
		}
	}
	for _, s := range []string{"", "main-session", "session:", "person: ", "session:placeholder", "person:TBD", "owner:x", "session:unknown-1", "person:todo"} {
		if ValidOwner(s) {
			t.Fatal("want invalid", s)
		}
	}
}

func TestRegistryAndWindow(t *testing.T) {
	now := time.Unix(1000, 0)
	r := NewRegistry()
	if err := r.Register("main-session", now.Add(time.Hour)); err == nil {
		t.Fatal("placeholder accepted")
	}
	if err := r.Register("session:a", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := r.Register("person:b", now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := r.Owners(); len(got) != 2 || got[0] != "person:b" || got[1] != "session:a" {
		t.Fatal(got)
	}
	if !r.Registered("session:a", now) || r.Registered("person:b", now) || r.Registered("session:zz", now) {
		t.Fatal("registered mismatch")
	}
	w := NewWindow(r)
	if _, ok := w.Holder(now); ok {
		t.Fatal("empty holder")
	}
	if w.Acquire("session:zz", now, time.Minute) || w.Acquire("session:a", now, 0) {
		t.Fatal("bad acquire")
	}
	if !w.Acquire("session:a", now, time.Minute) {
		t.Fatal("acquire")
	}
	if h, ok := w.Holder(now); !ok || h != "session:a" {
		t.Fatal(h, ok)
	}
	if err := r.Register("session:c", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if w.Acquire("session:c", now, time.Minute) {
		t.Fatal("second holder")
	}
	if !w.Acquire("session:a", now, 2*time.Minute) {
		t.Fatal("renew")
	}
	if w.Release("session:c") || w.Release("") {
		t.Fatal("release non-holder")
	}
	if _, ok := w.Holder(now.Add(3 * time.Minute)); ok {
		t.Fatal("expired holder")
	}
	if !w.Acquire("session:c", now.Add(3*time.Minute), time.Minute) {
		t.Fatal("acquire after expiry")
	}
	if !w.Release("session:c") {
		t.Fatal("release holder")
	}
	if _, ok := w.Holder(now.Add(3 * time.Minute)); ok {
		t.Fatal("holder after release")
	}
}
