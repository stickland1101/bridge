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

func TestBatchAutoFlushAndEdges(t *testing.T) {
	d := New(2)
	var batches [][]string
	d.Subscribe("x.", nil, func(evs []Event) {
		var ids []string
		for _, e := range evs {
			ids = append(ids, e.ID)
		}
		batches = append(batches, ids)
	}, false)
	if got := d.Flush(); got != nil {
		t.Fatalf("empty flush=%v want nil", got)
	}
	if got := d.Publish(Event{ID: "a", Topic: "x.1"}); len(got) != 0 {
		t.Fatalf("first queued delivered=%v want none", got)
	}
	got := d.Publish(Event{ID: "b", Topic: "x.2"})
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("auto-flush delivered=%v want [a b]", got)
	}
	if len(batches) != 1 || len(batches[0]) != 2 {
		t.Fatalf("batches=%v", batches)
	}
	// Default batch size and predicate rejection.
	d2 := New(0)
	hit := 0
	d2.Subscribe("", func(e Event) bool { return e.Topic == "yes" }, func([]Event) { hit++ }, true)
	d2.Publish(Event{ID: "n", Topic: "no"})
	d2.Publish(Event{ID: "y", Topic: "yes"})
	if hit != 1 {
		t.Fatalf("predicate hit=%d want 1", hit)
	}
}

func TestDirectAndBatchSameEvent(t *testing.T) {
	d := New(-1)
	var direct, batched int
	d.Subscribe("t.", nil, func([]Event) { direct++ }, true)
	d.Subscribe("t.", nil, func([]Event) { batched++ }, false)
	got := d.Publish(Event{ID: "1", Topic: "t.x"})
	if len(got) != 1 || direct != 1 || batched != 0 {
		t.Fatalf("got=%v direct=%d batched=%d", got, direct, batched)
	}
	got = d.Flush()
	if len(got) != 1 || got[0] != "1" || batched != 1 {
		t.Fatalf("flush got=%v batched=%d", got, batched)
	}
	if got := d.Flush(); got != nil || batched != 1 {
		t.Fatalf("second flush got=%v batched=%d", got, batched)
	}
	// Prefix mismatch queues nothing.
	if got := d.Publish(Event{ID: "2", Topic: "u.x"}); len(got) != 0 || direct != 1 {
		t.Fatalf("mismatch got=%v direct=%d", got, direct)
	}
}

func TestFlushSkipsDirectSubscriptions(t *testing.T) {
	d := New(10)
	direct, batched := 0, 0
	d.Subscribe("t.", nil, func([]Event) { direct++ }, true)
	d.Subscribe("t.", nil, func([]Event) { batched++ }, false)
	d.Publish(Event{ID: "1", Topic: "t.x"})
	if direct != 1 || batched != 0 {
		t.Fatalf("before flush direct=%d batched=%d", direct, batched)
	}
	d.Flush()
	if direct != 1 || batched != 1 {
		t.Fatalf("after flush direct=%d batched=%d", direct, batched)
	}
}

func TestPublishTruthTable(t *testing.T) {
	// direct-only, batch-only, predicate-only, prefix-only combinations
	for _, c := range []struct {
		name         string
		prefix       string
		pred         func(Event) bool
		direct       bool
		topic        string
		wantDirect   int
		wantBatched  int
		wantReturned int
	}{
		{"direct match", "a.", nil, true, "a.x", 1, 0, 1},
		{"direct mismatch", "a.", nil, true, "b.x", 0, 0, 0},
		{"batch match", "a.", nil, false, "a.x", 0, 1, 1},
		{"batch mismatch", "a.", nil, false, "b.x", 0, 0, 0},
		{"pred reject", "a.", func(Event) bool { return false }, true, "a.x", 0, 0, 0},
		{"pred accept", "a.", func(Event) bool { return true }, false, "a.x", 0, 1, 1},
	} {
		d := New(1)
		direct, batched := 0, 0
		d.Subscribe(c.prefix, c.pred, func([]Event) {
			if c.direct {
				direct++
			} else {
				batched++
			}
		}, c.direct)
		got := d.Publish(Event{ID: "e", Topic: c.topic})
		if direct != c.wantDirect || batched != c.wantBatched || len(got) != c.wantReturned {
			t.Fatalf("%s direct=%d batched=%d returned=%v", c.name, direct, batched, got)
		}
	}
}

func TestDefaultBatchSizeIsTen(t *testing.T) {
	d := New(0)
	batches := 0
	d.Subscribe("t.", nil, func([]Event) { batches++ }, false)
	for i := 0; i < 9; i++ {
		if got := d.Publish(Event{ID: "e", Topic: "t.x"}); len(got) != 0 {
			t.Fatalf("publish %d delivered early %v", i, got)
		}
	}
	if batches != 0 {
		t.Fatalf("batches=%d before tenth", batches)
	}
	got := d.Publish(Event{ID: "e", Topic: "t.x"})
	if len(got) != 10 || batches != 1 {
		t.Fatalf("tenth got=%d batches=%d", len(got), batches)
	}
}
