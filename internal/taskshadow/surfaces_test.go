package taskshadow

import (
	"strings"
	"testing"
	"time"
)

var bt4Now = time.Unix(1800000000, 0)

func bt4Good() []SurfaceExit {
	dl := bt4Now.Add(24 * time.Hour)
	return []SurfaceExit{
		{Name: "caller", Verdict: "promoted", Owner: "o1", TrueRow: "frames:1", Samples: 25, Threshold: 20, Deadline: dl},
		{Name: "instabox", Verdict: "deleted", Owner: "o2", Deadline: dl},
		{Name: "trunk", Verdict: "promoted", Owner: "o3", TrueRow: "main:abc", Samples: 20, Threshold: 20, Deadline: dl},
		{Name: "laneqshadow", Verdict: "deleted", Owner: "o4", Deadline: dl},
	}
}

// S1 happy
func TestJudgeSurfacesExitHappy(t *testing.T) {
	ok, blockers := JudgeSurfacesExit(bt4Good(), bt4Now)
	if !ok || len(blockers) != 0 {
		t.Fatalf("ok=%v blockers=%v", ok, blockers)
	}
	if line := ShadowExitAuditLine(ok, blockers); !strings.Contains(line, "shadow_exit_ok=true") {
		t.Fatalf("audit %q", line)
	}
}

// S2 boundary: samples == threshold passes, threshold-1 fails
func TestJudgeSurfacesExitBoundary(t *testing.T) {
	e := bt4Good()
	e[0].Samples = 19
	ok, b := JudgeSurfacesExit(e, bt4Now)
	if ok || !strings.Contains(strings.Join(b, " "), "caller:samples") {
		t.Fatalf("ok=%v b=%v", ok, b)
	}
}

// S3 error: missing surface, shadow verdict, false block, no true row, no owner, unknown surface, duplicate, zero now/deadline
func TestJudgeSurfacesExitErrors(t *testing.T) {
	cases := []struct {
		mutate func([]SurfaceExit) []SurfaceExit
		want   string
	}{
		{func(e []SurfaceExit) []SurfaceExit { return e[:3] }, "laneqshadow:missing"},
		{func(e []SurfaceExit) []SurfaceExit { e[1].Verdict = "shadow"; return e }, "instabox:verdict=shadow"},
		{func(e []SurfaceExit) []SurfaceExit { e[0].FalseBlock = 1; return e }, "caller:false_block"},
		{func(e []SurfaceExit) []SurfaceExit { e[0].TrueRow = " "; return e }, "caller:true_row_missing"},
		{func(e []SurfaceExit) []SurfaceExit { e[2].Owner = ""; return e }, "trunk:owner_unset"},
		{func(e []SurfaceExit) []SurfaceExit { return append(e, SurfaceExit{Name: "extra", Verdict: "deleted", Owner: "x", Deadline: bt4Now}) }, "extra:unknown_surface"},
		{func(e []SurfaceExit) []SurfaceExit { return append(e, e[0]) }, "caller:duplicate"},
		{func(e []SurfaceExit) []SurfaceExit { e[0].Deadline = time.Time{}; return e }, "caller:deadline_unset"},
		{func(e []SurfaceExit) []SurfaceExit { e[0].Threshold = 0; return e }, "caller:threshold"},
	}
	for _, c := range cases {
		ok, b := JudgeSurfacesExit(c.mutate(bt4Good()), bt4Now)
		if ok || !strings.Contains(strings.Join(b, " "), c.want) {
			t.Fatalf("want %s got ok=%v b=%v", c.want, ok, b)
		}
	}
	if ok, b := JudgeSurfacesExit(bt4Good(), time.Time{}); ok || !strings.Contains(strings.Join(b, " "), "now_unset") {
		t.Fatalf("zero now ok=%v b=%v", ok, b)
	}
	if ok, b := JudgeSurfacesExit(nil, bt4Now); ok || len(b) != 4 {
		t.Fatalf("nil ok=%v b=%v", ok, b)
	}
}

// S5 regression: deleted surface needs no samples/true-row (exit by deletion)
func TestJudgeSurfacesExitDeletedExempt(t *testing.T) {
	e := bt4Good()
	e[1].Samples, e[1].FalseBlock = 0, 3
	if ok, b := JudgeSurfacesExit(e, bt4Now); !ok {
		t.Fatalf("deleted exempt b=%v", b)
	}
}

// property: any single-field corruption of a promoted surface never passes
func TestPropertyJudgeSurfacesExit(t *testing.T) {
	for i := 0; i < 500; i++ {
		e := bt4Good()
		switch i % 5 {
		case 0:
			e[0].Samples = i % 20
		case 1:
			e[0].FalseBlock = 1 + i%3
		case 2:
			e[2].Verdict = "shadow"
		case 3:
			e[2].TrueRow = ""
		case 4:
			e = e[:3]
		}
		if ok, _ := JudgeSurfacesExit(e, bt4Now); ok {
			t.Fatalf("iter %d passed corrupted", i)
		}
	}
}
