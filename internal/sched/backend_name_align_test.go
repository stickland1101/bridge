package sched

import "testing"

// pin 是命名消费面：legacy placement.json / -pin agent 必须命中真实常驻后端
// unicom-win，且不能把不同后端当成同一个。
func TestFindCandidateAcceptsBackendAliases(t *testing.T) {
	cs := []Candidate{{Name: "unicom-win"}}
	for _, want := range []string{"agent", "unicom", "unicom-win", "UNICOM-WIN"} {
		c, ok := findCandidate(cs, want)
		if !ok || c.Name != "unicom-win" {
			t.Fatalf("findCandidate(%q) = %+v, %v; want unicom-win", want, c, ok)
		}
	}
	if _, ok := findCandidate(cs, "colab"); ok {
		t.Fatal("不同后端不能被别名匹配")
	}
}
