package mergequeue

import "testing"

func TestFIFOOrderAndSingleWriter(t *testing.T) {
	q := New()
	if !q.Enqueue("feat/a", "aaa") || !q.Enqueue("feat/b", "bbb") || !q.Enqueue("feat/c", "ccc") {
		t.Fatal("enqueue")
	}
	h, ok := q.Head()
	if !ok || h.Branch != "feat/a" || h.HeadSHA != "aaa" || h.Parked {
		t.Fatal("head", h, ok)
	}
	if !q.CanWrite("feat/a") || q.CanWrite("feat/b") || q.CanWrite("feat/c") || q.CanWrite("feat/x") {
		t.Fatal("single writer")
	}
	e, ok := q.Advance(true)
	if !ok || e.Branch != "feat/a" {
		t.Fatal("advance", e, ok)
	}
	h, _ = q.Head()
	if h.Branch != "feat/b" || !q.CanWrite("feat/b") || q.CanWrite("feat/a") {
		t.Fatal("next head", h)
	}
	d := q.Done()
	if len(d) != 1 || d[0].Branch != "feat/a" || d[0].HeadSHA != "aaa" || !d[0].Success {
		t.Fatal("done", d)
	}
}

func TestEnqueueDedup(t *testing.T) {
	q := New()
	if !q.Enqueue("feat/a", "aaa") {
		t.Fatal("first")
	}
	if q.Enqueue("feat/a", "zzz") {
		t.Fatal("dup accepted")
	}
	if len(q.List()) != 1 || q.List()[0].HeadSHA != "aaa" {
		t.Fatal("dup mutated", q.List())
	}
}

func TestHeadFailureEjects(t *testing.T) {
	q := New()
	q.Enqueue("feat/a", "aaa")
	q.Enqueue("feat/b", "bbb")
	e, ok := q.Advance(false)
	if !ok || e.Branch != "feat/a" {
		t.Fatal("eject", e, ok)
	}
	h, ok := q.Head()
	if !ok || h.Branch != "feat/b" {
		t.Fatal("head after eject", h, ok)
	}
	d := q.Done()
	if len(d) != 1 || d[0].Success {
		t.Fatal("failure recorded", d)
	}
	if _, ok := q.Advance(true); !ok {
		t.Fatal("advance b")
	}
	if _, ok := q.Head(); ok {
		t.Fatal("empty head")
	}
	if _, ok := q.Advance(true); ok {
		t.Fatal("advance empty")
	}
	if q.CanWrite("feat/b") {
		t.Fatal("write on empty")
	}
}

func TestParkSkipsAndUnparkRestores(t *testing.T) {
	q := New()
	q.Enqueue("feat/a", "aaa")
	q.Enqueue("feat/b", "bbb")
	if !q.Park("feat/a") || q.Park("feat/x") {
		t.Fatal("park")
	}
	h, ok := q.Head()
	if !ok || h.Branch != "feat/b" || q.CanWrite("feat/a") || !q.CanWrite("feat/b") {
		t.Fatal("parked head skipped", h)
	}
	if e, _ := q.Advance(true); e.Branch != "feat/b" {
		t.Fatal("advance skips parked", e)
	}
	if _, ok := q.Head(); ok {
		t.Fatal("only parked left")
	}
	if !q.Unpark("feat/a") || q.Unpark("feat/x") {
		t.Fatal("unpark")
	}
	h, ok = q.Head()
	if !ok || h.Branch != "feat/a" || h.Parked {
		t.Fatal("unparked head", h, ok)
	}
	if len(q.List()) != 1 {
		t.Fatal("list", q.List())
	}
}
