package frames

import "testing"

func ptr[T any](v T) *T { return &v }

func good() *Evidence {
	return &Evidence{
		ColabProducerEnabled: ptr(true), FramesBefore: ptr(int64(10)), FramesAfter: ptr(int64(13)),
		Sample: &Sample{ExecutorKind: "colab", ExecutorID: "e1", SessionID: "s1",
			SeqFirst: ptr(int64(1)), SeqLast: ptr(int64(3)), TSMonotonic: ptr(true)},
		LastFrameAgeHours: ptr(1.5),
	}
}

func has(failed []string, name string) bool {
	for _, f := range failed {
		if f == name {
			return true
		}
	}
	return false
}

func TestGood(t *testing.T) {
	if f := Validate(good()); len(f) != 0 {
		t.Fatalf("want pass, got %v", f)
	}
}
func TestDelta0(t *testing.T) {
	ev := good()
	ev.FramesAfter = ptr(int64(10))
	if !has(Validate(ev), "producer+delta") {
		t.Fatal("want producer+delta fail")
	}
}
func TestKind(t *testing.T) {
	ev := good()
	ev.Sample.ExecutorKind = "kaggle"
	if !has(Validate(ev), "sample-shape") {
		t.Fatal("want sample-shape fail")
	}
}
func TestSeqBack(t *testing.T) {
	ev := good()
	ev.Sample.SeqLast = ptr(int64(0))
	if !has(Validate(ev), "sample-shape") {
		t.Fatal("want sample-shape fail")
	}
}
func TestStale(t *testing.T) {
	ev := good()
	ev.LastFrameAgeHours = ptr(25.0)
	if !has(Validate(ev), "freshness") {
		t.Fatal("want freshness fail")
	}
}
func TestMissingUnknown(t *testing.T) {
	if len(Validate(&Evidence{})) == 0 || len(Validate(nil)) != len(Checks) {
		t.Fatal("missing must fail all")
	}
}

func TestBoundaries(t *testing.T) {
	ev := good(); ev.LastFrameAgeHours = ptr(24.0); ev.FramesAfter = ptr(int64(11)); ev.Sample.SeqLast = ptr(int64(1))
	if f := Validate(ev); len(f) != 0 { t.Fatalf("boundary want pass, got %v", f) }
	ev.LastFrameAgeHours = ptr(24.0001)
	if !has(Validate(ev), "freshness") { t.Fatal("age>24 want freshness fail") }
}
