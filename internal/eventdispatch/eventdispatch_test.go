package eventdispatch

import "testing"

func TestDirectAndBatch(t *testing.T) {
	d := New(2)
	var direct, batched []string
	d.Subscribe("a.", nil, func(evs []Event) {
		for _, e := range evs {
			direct = append(direct, e.ID)
		}
	}, true)
	d.Subscribe("a.", func(e Event) bool { return e.ID != "skip" }, func(evs []Event) {
		for _, e := range evs {
			batched = append(batched, e.ID)
		}
	}, false)
	if got := d.Publish(Event{ID: "1", Topic: "a.x"}); len(got) != 1 || got[0] != "1" {
		t.Fatalf("direct delivered=%v", got)
	}
	d.Publish(Event{ID: "skip", Topic: "a.x"})
	d.Flush()
	if len(batched) != 1 || batched[0] != "1" {
		t.Fatalf("batched=%v want [1]", batched)
	}
	if got := d.Publish(Event{ID: "2", Topic: "b.x"}); len(got) != 0 {
		t.Fatalf("unmatched delivered=%v", got)
	}
	if len(direct) != 2 {
		t.Fatalf("direct=%v", direct)
	}
}
