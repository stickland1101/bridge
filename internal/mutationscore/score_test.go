package mutationscore

import "testing"

func TestScore(t *testing.T) {
	cases := []struct {
		killed, total int
		want          float64
	}{{0, 0, 1}, {5, 0, 1}, {0, 4, 0}, {1, 2, 0.5}, {3, 4, 0.75}, {4, 4, 1}, {1, 4, 0.25}}
	for _, c := range cases {
		if got := Score(c.killed, c.total); got != c.want {
			t.Errorf("Score(%d,%d)=%v want %v", c.killed, c.total, got, c.want)
		}
	}
}

func TestGate(t *testing.T) {
	cases := []struct {
		score, threshold float64
		survived         int
		enforce, want    bool
	}{
		{0.9, 0.8, 0, true, true},   // above threshold, none survived
		{0.8, 0.8, 0, true, true},   // equal threshold passes (boundary)
		{0.79, 0.8, 0, true, false}, // below threshold blocks
		{0.9, 0.8, 1, true, false},  // survived blocks despite score
		{0.8, 0.8, 1, true, false},  // equal + survived blocks
		{0.79, 0.8, 1, true, false}, // both bad blocks
		{0, 0.8, 1, false, true},    // shadow never blocks
		{0, 0.8, 0, false, true},
		{0.9, 0.8, 0, false, true},
		{1, 1, 0, true, true},
		{0.99, 1, 0, true, false},
	}
	for _, c := range cases {
		if got := Gate(c.score, c.threshold, c.survived, c.enforce); got != c.want {
			t.Errorf("Gate(%v,%v,%d,%v)=%v want %v", c.score, c.threshold, c.survived, c.enforce, got, c.want)
		}
	}
}

func TestWindow(t *testing.T) {
	if Window(19, false) || !Window(20, false) || !Window(21, false) || Window(20, true) || Window(0, false) {
		t.Fatal("window boundary")
	}
}
