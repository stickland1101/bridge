package eventdispatch

import (
	"reflect"
	"testing"
)

// S1 happy + S2 boundary: P0 direct, batch flush exactly at batch_size,
// level-1 topic prefix filters other.x (ported from test_event_dispatch.py).
func TestTwoLevelFilterBatchDirect(t *testing.T) {
	var got, batched []int
	d := New(2)
	d.Subscribe("task.", func(e Event) bool { return e.Prio == "P0" },
		func(evs []Event) { for _, e := range evs { got = append(got, e.ID) } }, true)
	d.Subscribe("task.", nil,
		func(evs []Event) { for _, e := range evs { batched = append(batched, e.ID) } }, false)
	d.Publish(Event{ID: 1, Topic: "task.done", Prio: "P0"})
	d.Publish(Event{ID: 2, Topic: "task.done", Prio: "P2"})
	d.Publish(Event{ID: 3, Topic: "other.x", Prio: "P0"})
	if !reflect.DeepEqual(got, []int{1}) {
		t.Fatalf("direct got=%v want [1]", got)
	}
	if !reflect.DeepEqual(batched, []int{1, 2}) {
		t.Fatalf("batched=%v want [1 2]", batched)
	}
}

// S3 error/predicate: P2 not direct-delivered; empty flush delivers nothing.
func TestPredicateAndEmptyFlush(t *testing.T) {
	d := New(10)
	var got []int
	d.Subscribe("task.", func(e Event) bool { return e.Prio == "P0" },
		func(evs []Event) { for _, e := range evs { got = append(got, e.ID) } }, true)
	if out := d.Publish(Event{ID: 7, Topic: "task.done", Prio: "P2"}); len(out) != 0 {
		t.Fatalf("P2 delivered=%v want none", out)
	}
	if out := d.Flush(); len(out) != 0 || len(got) != 0 {
		t.Fatalf("empty flush out=%v got=%v", out, got)
	}
	// Flush after batch below size delivers pending in publish order.
	d2 := New(10)
	var batched []int
	d2.Subscribe("task.", nil,
		func(evs []Event) { for _, e := range evs { batched = append(batched, e.ID) } }, false)
	d2.Publish(Event{ID: 4, Topic: "task.a"})
	d2.Publish(Event{ID: 5, Topic: "task.b"})
	if out := d2.Flush(); !reflect.DeepEqual(out, []int{4, 5}) {
		t.Fatalf("flush out=%v want [4 5]", out)
	}
	if !reflect.DeepEqual(batched, []int{4, 5}) {
		t.Fatalf("batched=%v want [4 5]", batched)
	}
}

// Mutation hardening: batch boundary, grouping order, predicate on batch.
func TestBatchBoundaryAndGrouping(t *testing.T) {
	d := New(3)
	var a, b []int
	aCalls := 0
	d.Subscribe("task.", nil, func(evs []Event) { aCalls++; for _, e := range evs { a = append(a, e.ID) } }, false)
	d.Subscribe("task.", func(e Event) bool { return e.Prio == "P0" },
		func(evs []Event) { for _, e := range evs { b = append(b, e.ID) } }, false)
	// 1 pending for a only (P2 fails b predicate): below batch_size, no flush.
	if out := d.Publish(Event{ID: 1, Topic: "task.x", Prio: "P2"}); len(out) != 0 || len(a) != 0 {
		t.Fatalf("below batch out=%v a=%v", out, a)
	}
	// P0 adds 2 pending (a+b) reaching exactly 3: flush, a first-seen group first.
	out := d.Publish(Event{ID: 2, Topic: "task.x", Prio: "P0"})
	if !reflect.DeepEqual(a, []int{1, 2}) || !reflect.DeepEqual(b, []int{2}) {
		t.Fatalf("a=%v b=%v", a, b)
	}
	if aCalls != 1 {
		t.Fatalf("a handler calls=%d want 1 grouped batch", aCalls)
	}
	if !reflect.DeepEqual(out, []int{1, 2, 2}) {
		t.Fatalf("out=%v want [1 2 2]", out)
	}
	// After flush pending empty; second flush is a no-op.
	if out := d.Flush(); len(out) != 0 {
		t.Fatalf("second flush out=%v", out)
	}
	// Empty prefix matches every topic; non-matching prefix matches none.
	d2 := New(1)
	var c []int
	d2.Subscribe("", nil, func(evs []Event) { for _, e := range evs { c = append(c, e.ID) } }, true)
	d2.Subscribe("zzz.", nil, func(evs []Event) { c = append(c, 99) }, true)
	d2.Publish(Event{ID: 9, Topic: "anything"})
	if !reflect.DeepEqual(c, []int{9}) {
		t.Fatalf("c=%v want [9]", c)
	}
}
