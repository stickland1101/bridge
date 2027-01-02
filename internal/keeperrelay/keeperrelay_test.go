package keeperrelay

import (
	"strings"
	"testing"
)

const slimBody = "唯一一次 exec 跑 keeper_tick.py --batch；全部 SEND 包同一并行工具块发完；REPORT 原样抄回，不改字。"

func TestS1SlimBodyPasses(t *testing.T) {
	r := ValidateBody(slimBody)
	if !r.Slim || len(r.Violations) != 0 {
		t.Fatalf("want slim, got %+v", r)
	}
}

func TestS2BoundaryEmpty(t *testing.T) {
	if r := ValidateBody(""); r.Slim || len(r.Violations) == 0 {
		t.Fatalf("empty body must not pass: %+v", r)
	}
	s := CompareRound(Round{}, Round{})
	if !s.ZeroDiff() || s.DiffCount != 0 {
		t.Fatalf("empty rounds zero diff: %+v", s)
	}
}

func TestS3JudgingOrSpawnBlocked(t *testing.T) {
	for _, bad := range []string{
		slimBody + " 判读 envelope verdict",
		slimBody + " spawn subagent 修代码",
		slimBody + " ssh 新端部署 merge main",
		slimBody + " 改 task-table 状态",
	} {
		if r := ValidateBody(bad); r.Slim || len(r.Violations) == 0 {
			t.Fatalf("must block %q: %+v", bad, r)
		}
	}
	// 缺任一保留动作也不瘦身合格
	for _, miss := range []string{"exec SEND", "exec REPORT", "SEND REPORT"} {
		if r := ValidateBody(miss); r.Slim {
			t.Fatalf("missing action must block %q", miss)
		}
	}
}

func TestS4S6ShadowZeroDiffVerbatimReport(t *testing.T) {
	legacy := Round{Sends: []string{"a包", "b包"}, Report: "REPORT 真行done1"}
	relay := Round{Sends: []string{"b包", "a包"}, Report: "REPORT 真行done1"}
	s := CompareRound(legacy, relay)
	if !s.ZeroDiff() || !strings.Contains(s.Line(), "keeper_relay_shadow_diff") || !strings.Contains(s.Line(), "diff_count=0") {
		t.Fatalf("shadow line: %s", s.Line())
	}
	if relay.Report != legacy.Report {
		t.Fatal("REPORT must be verbatim")
	}
}

func TestS5AlteredReportDiff(t *testing.T) {
	s := CompareRound(Round{Sends: []string{"a"}, Report: "REPORT x"},
		Round{Sends: []string{"a", "c"}, Report: "REPORT y"})
	if s.ZeroDiff() || s.DiffCount != 2 {
		t.Fatalf("want diff 2 (send c + report): %+v", s)
	}
}

func TestS7CutoverOnlyAfterZeroDiffRounds(t *testing.T) {
	zero := Shadow{DiffCount: 0, Collected: true}
	if d := DecideCutover(nil, 2); d.Cutover || d.State != "not_collected" {
		t.Fatalf("no data no cutover: %+v", d)
	}
	if d := DecideCutover([]Shadow{zero}, 2); d.Cutover || d.State != "d2_shadow" {
		t.Fatalf("insufficient rounds: %+v", d)
	}
	if d := DecideCutover([]Shadow{zero, zero}, 2); !d.Cutover || d.State != "d3_relay" {
		t.Fatalf("zero diff cutover: %+v", d)
	}
	if d := DecideCutover([]Shadow{zero, {DiffCount: 1, Collected: true}}, 2); d.Cutover || !d.Rollback {
		t.Fatalf("diff rollback to local judging: %+v", d)
	}
	if d := DecideCutover([]Shadow{zero, zero}, 0); d.Cutover {
		t.Fatalf("min<=0 never cutover: %+v", d)
	}
}

func TestS8UncollectedNeutral(t *testing.T) {
	s := Shadow{}
	if s.ZeroDiff() {
		t.Fatal("uncollected must not claim zero diff")
	}
	if !strings.Contains(s.Line(), "not_collected") || strings.Contains(s.Line(), "diff_count=0") {
		t.Fatalf("neutral line: %s", s.Line())
	}
}
