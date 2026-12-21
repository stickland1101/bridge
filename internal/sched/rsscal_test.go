package sched

import (
	"bytes"
	"fmt"
	"hash/fnv"
	"reflect"
	"strings"
	"testing"
	"time"
)

func rssSeedPolicy() Policy {
	p := DefaultPolicy()
	p.Remote.EstMB = map[string]int64{"claude": 300, "pi": 200, "qoder": 410, "codex": 120, "default": 300}
	p.Plateau = &PlateauPolicy{
		Enabled: boolPtr(true), PlateauCostMB: 100, PlateauWindowS: 180,
		SteadyCostMB: 16, HeadroomGateMB: 184, CalibrateIntervalS: 15,
		WakeRateS: 45, WakeBurst: 2,
	}
	return p
}

// mkSamples 造 n 条同一键的样本；age 决定相位（默认窗口 180s）。
// 进程/会话标识按内容哈希生成，保证不同批次不会被去重逻辑误合并。
func mkSamples(n int, rss int64, ageS float64, class, lane string) []RSSSample {
	tag := fmt.Sprintf("%s/%s/%v/%d", class, lane, ageS, rss)
	h := fnv.New32a()
	_, _ = h.Write([]byte(tag))
	base := int(h.Sum32()%1_000_000)*1000 + 1
	out := make([]RSSSample, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, NormalizeRSSSample(RSSSample{
			AtMS: int64(base + i), Session: tag, Agent: class, Lane: lane,
			PID: base + i, StartTicks: uint64(base + i),
			AgeS: ageS, RSSMB: rss, OK: rss > 0, Source: "proc",
		}))
	}
	return out
}

// 相位边界与 PlateauPolicy.window() 同口径：W-1 平台期，W 稳态；
// 年龄未知（<0）不猜相位。
func TestRSSPhaseBoundaries(t *testing.T) {
	p := PlateauPolicy{PlateauWindowS: 180}
	cases := []struct {
		age  float64
		want string
	}{
		{0, RSSPhasePlateau}, {179.999, RSSPhasePlateau},
		{180, RSSPhaseSteady}, {181, RSSPhaseSteady},
		{-1, ""},
	}
	for _, c := range cases {
		if got := PhaseForAge(c.age, p); got != c.want {
			t.Errorf("PhaseForAge(%v)=%q, want %q", c.age, got, c.want)
		}
	}
	// sched.json 改窗口后必须生效：60s 窗口下 90s 已是稳态。
	short := PlateauPolicy{PlateauWindowS: 60}
	if got := PhaseForAge(90, short); got != RSSPhaseSteady {
		t.Errorf("窗口 60s 时 age=90 应为 steady，实际 %q", got)
	}
}

// 归一化：class/lane 派生只允许一份实现，且对已归一化样本幂等。
func TestRSSNormalizeAndAttribution(t *testing.T) {
	s := NormalizeRSSSample(RSSSample{
		Agent: " Claude-3 ", Lane: "BUILD-GO", AgeS: 10, RSSMB: 300, OK: true,
	})
	if s.Version != RSSSampleVersion || s.Class != "claude" || s.Lane != LaneBuildGo {
		t.Errorf("归一化失败: %+v", s)
	}
	if s.Attribution != RSSAttrUnattributed {
		t.Errorf("未给归因时应落 unattributed，实际 %q", s.Attribution)
	}
	if again := NormalizeRSSSample(s); !reflect.DeepEqual(s, again) {
		t.Errorf("归一化应幂等:\n first=%+v\nsecond=%+v", s, again)
	}

	unknown := NormalizeRSSSample(RSSSample{Agent: "pi", Lane: "GPU", AgeS: 1, RSSMB: 10, OK: true})
	if unknown.Lane != "" || unknown.RawLane != "GPU" {
		t.Errorf("未知 lane 应落未声明并保留原值，实际 lane=%q raw=%q", unknown.Lane, unknown.RawLane)
	}
	if again := NormalizeRSSSample(unknown); !reflect.DeepEqual(unknown, again) {
		t.Errorf("含 raw_lane 的样本归一化应幂等: %+v vs %+v", unknown, again)
	}
}

// p90 用 nearest-rank（不插值）：n=10 取第 9 大，n=20 取第 18 大。
func TestRSSSummarizeP90NearestRank(t *testing.T) {
	vals := make([]int64, 20)
	for i := range vals {
		vals[i] = int64(i + 1)
	}
	if got := nearestRank(vals, 0.90); got != 18 {
		t.Errorf("n=20 p90 应为 18（nearest-rank），实际 %d", got)
	}
	if got := nearestRank(vals[:10], 0.90); got != 9 {
		t.Errorf("n=10 p90 应为 9，实际 %d", got)
	}
	if got := nearestRank([]int64{7}, 0.90); got != 7 {
		t.Errorf("n=1 p90 应为唯一样本 7，实际 %d", got)
	}
	if got := nearestRank([]int64{5, 5, 5, 5}, 0.90); got != 5 {
		t.Errorf("同值 p90 应为 5，实际 %d", got)
	}
	if got := nearestRank(nil, 0.90); got != 0 {
		t.Errorf("空集应返回 0，实际 %d", got)
	}

	rep := SummarizeRSS(rssSeedPolicy(), mkSamples(20, 300, 10, "pi", LaneBuildGo), 20)
	if len(rep.Keys) != 1 || rep.Keys[0].P90MB != 300 || rep.Keys[0].P50MB != 300 {
		t.Errorf("同值样本汇总错误: %+v", rep.Keys)
	}
}

// 样本不足只报告不采纳：adopted 保持播种值，不因为 5 个点就改画像。
func TestRSSSummarizeMinSamplesFallback(t *testing.T) {
	p := rssSeedPolicy() // pi 静态 EstMB=200
	rep := SummarizeRSS(p, mkSamples(19, 900, 10, "pi", LaneBuildGo), RSSMinSamplesDefault)
	s := rep.Keys[0]
	if s.N != 19 || s.Calibrated || s.AdoptedMB != 200 {
		t.Errorf("19 样本应回退播种值 200 且不采纳: %+v", s)
	}
	if s.Reason != RSSReasonTooFew {
		t.Errorf("reason 应为 %q，实际 %q", RSSReasonTooFew, s.Reason)
	}
	if s.P90MB != 900 {
		t.Errorf("p90 仍应如实报告 900，实际 %d", s.P90MB)
	}
}

// 防低估：实测 p90 低于 agent 静态 EstMB 时夹到播种值并标记 under_seed；
// 高于播种值时采纳实测值（校准目的就是替换 MEM-1 的 1.5 系数）。
func TestRSSSummarizeClampToSeed(t *testing.T) {
	p := rssSeedPolicy()
	low := SummarizeRSS(p, mkSamples(20, 150, 10, "pi", LaneBuildGo), 20).Keys[0]
	if !low.UnderSeed || low.Calibrated || low.AdoptedMB != 200 || low.Reason != RSSReasonClamped {
		t.Errorf("p90=150 < 播种 200 应夹到 200 且标记 under_seed: %+v", low)
	}
	high := SummarizeRSS(p, mkSamples(20, 420, 10, "pi", LaneBuildGo), 20).Keys[0]
	if high.UnderSeed || !high.Calibrated || high.AdoptedMB != 420 || high.Reason != RSSReasonAdopted {
		t.Errorf("p90=420 > 播种 200 应采纳 420: %+v", high)
	}
}

// 分相位 p90 各自独立达到门槛才给出：平台期 19 点 + 稳态 20 点时，
// 只有稳态 p90 有效，平台期留 0（不得当 0MB 用）。
func TestRSSSummarizePhaseP90(t *testing.T) {
	samples := append(
		mkSamples(20, 100, 10, "pi", LaneBuildGo),    // 平台期
		mkSamples(20, 16, 200, "pi", LaneBuildGo)..., // 稳态
	)
	rep := SummarizeRSS(rssSeedPolicy(), samples, 20)
	s := rep.Keys[0]
	if s.PlateauN != 20 || s.SteadyN != 20 || s.UnknownPhaseN != 0 {
		t.Errorf("相位计数错误: %+v", s)
	}
	if s.P90PlateauMB != 100 || s.P90SteadyMB != 16 {
		t.Errorf("分相位 p90 错误: plateau=%d steady=%d", s.P90PlateauMB, s.P90SteadyMB)
	}

	short := append(
		mkSamples(19, 100, 10, "pi", LaneBuildGo),
		mkSamples(20, 16, 200, "pi", LaneBuildGo)...,
	)
	s = SummarizeRSS(rssSeedPolicy(), short, 20).Keys[0]
	if s.P90PlateauMB != 0 || s.P90SteadyMB != 16 {
		t.Errorf("平台期不足 20 点应留 0，实际 plateau=%d steady=%d", s.P90PlateauMB, s.P90SteadyMB)
	}

	// 年龄未知的样本只进总 p90，不冒充任何相位。
	unknown := mkSamples(3, 250, -1, "pi", LaneAudit)
	s = SummarizeRSS(rssSeedPolicy(), unknown, 20).Keys[0]
	if s.UnknownPhaseN != 3 || s.PlateauN != 0 || s.SteadyN != 0 {
		t.Errorf("未知相位应单独计数: %+v", s)
	}
}

// 失败样本与重复投递：失败不记 0MB，重复只算一次（先到者胜）。
func TestRSSDedupAndRejects(t *testing.T) {
	base := NormalizeRSSSample(RSSSample{
		AtMS: 5000, Session: "s1", Agent: "pi", Lane: LaneAudit,
		PID: 42, StartTicks: 77, AgeS: 10, RSSMB: 300, OK: true,
	})
	dup := base
	dup.RSSMB = 999 // 同一时刻同一进程的冲突值按重复丢弃

	failed := NormalizeRSSSample(RSSSample{
		AtMS: 5001, Session: "s1", Agent: "pi", Lane: LaneAudit,
		PID: 43, StartTicks: 78, AgeS: 10, RSSMB: 0, OK: false, Err: "exit",
	})
	zero := NormalizeRSSSample(RSSSample{
		AtMS: 5002, Session: "s1", Agent: "pi", Lane: LaneAudit,
		PID: 44, StartTicks: 79, AgeS: 10, RSSMB: 0, OK: true,
	})

	rep := SummarizeRSS(rssSeedPolicy(), []RSSSample{base, dup, failed, zero}, 1)
	if rep.Accepted != 1 || rep.Duplicates != 1 || rep.Rejected != 2 {
		t.Errorf("计数错误: accepted=%d duplicates=%d rejected=%d", rep.Accepted, rep.Duplicates, rep.Rejected)
	}
	if rep.Keys[0].MaxMB != 300 {
		t.Errorf("重复样本不应抬高 p90/max，实际 max=%d", rep.Keys[0].MaxMB)
	}
}

// JSONL 是采集与汇总之间的唯一接口：写读往返不丢字段，读取端对未知
// 字段宽容、对版本严格。
func TestRSSJSONLRoundTrip(t *testing.T) {
	in := append(
		mkSamples(2, 300, 10, "claude", LaneBuildGo),
		NormalizeRSSSample(RSSSample{
			AtMS: 9000, Session: "s9", Agent: "pi", Lane: "GPU",
			PID: 9, StartTicks: 90, AgeS: -1, RSSMB: 250, OK: true, Source: "remote_procs",
		}),
	)
	var buf bytes.Buffer
	if err := WriteRSSSamples(&buf, in); err != nil {
		t.Fatalf("写 JSONL 失败: %v", err)
	}
	if n := strings.Count(buf.String(), "\n"); n != len(in) {
		t.Fatalf("应一行一条，实际 %d 行", n)
	}
	out, err := ReadRSSSamples(&buf)
	if err != nil {
		t.Fatalf("读 JSONL 失败: %v", err)
	}
	if !reflect.DeepEqual(in, out) {
		t.Errorf("往返不一致:\n in=%+v\nout=%+v", in, out)
	}

	// 未知字段容忍（向前兼容）。
	if _, err := ReadRSSSamples(strings.NewReader(
		`{"v":1,"agent":"pi","rss_mb":10,"ok":true,"at_ms":1,"future_field":1}` + "\n")); err != nil {
		t.Errorf("未知字段不应报错: %v", err)
	}
	// 版本缺失/不支持必须报错并带行号。
	if _, err := ReadRSSSamples(strings.NewReader("\n{\"agent\":\"pi\"}\n")); err == nil ||
		!strings.Contains(err.Error(), "line 2") {
		t.Errorf("缺版本应报 line 2，实际 %v", err)
	}
	if _, err := ReadRSSSamples(strings.NewReader(`{"v":2,"agent":"pi","rss_mb":1,"ok":true}`)); err == nil {
		t.Errorf("v=2 应报不支持")
	}
}

// 未知 lane 归入未声明桶（与准入 ProfileMB 语义一致），但在报告里可见。
func TestRSSUnknownLaneVisibility(t *testing.T) {
	samples := append(
		mkSamples(10, 200, 10, "pi", ""),
		mkSamples(10, 200, 10, "pi", "CUDA")...,
	)
	rep := SummarizeRSS(rssSeedPolicy(), samples, 1)
	if rep.UnknownLane != 10 {
		t.Errorf("未知 lane 计数应为 10，实际 %d", rep.UnknownLane)
	}
	if len(rep.Keys) != 1 || rep.Keys[0].Lane != "" || rep.Keys[0].N != 20 {
		t.Errorf("未声明与未知 lane 应合入同一桶: %+v", rep.Keys)
	}
}

// /proc environ 只认精确键名，同键后值覆盖前值；非法 est 归零。
func TestRSSParseLaneEnv(t *testing.T) {
	env := []byte("PATH=/bin\x00BRIDGE_LANE=audit\x00BRIDGE_EST_MB=300\x00BRIDGE_LANE=build-go\x00")
	lane, est := ParseLaneEnv(env)
	if lane != "build-go" || est != 300 {
		t.Errorf("解析错误: lane=%q est=%d", lane, est)
	}
	lane, est = ParseLaneEnv([]byte("BRIDGE_EST_MB=abc\x00BRIDGE_LANE_X=1\x00"))
	if lane != "" || est != 0 {
		t.Errorf("非法值应归零: lane=%q est=%d", lane, est)
	}
	if lane, est = ParseLaneEnv(nil); lane != "" || est != 0 {
		t.Errorf("空 environ 应返回零值: %q %d", lane, est)
	}
}

// 报告顺序固定（class, lane），同输入重复汇总逐字节一致——便于 diff/回放。
func TestRSSSummarizeDeterministicOrdering(t *testing.T) {
	samples := append(
		mkSamples(2, 300, 10, "qoder", LanePytest),
		mkSamples(2, 200, 10, "pi", LaneCrawl)...,
	)
	samples = append(samples, mkSamples(2, 300, 10, "pi", LaneAudit)...)
	rep := SummarizeRSS(rssSeedPolicy(), samples, 1)
	var got []string
	for _, k := range rep.Keys {
		got = append(got, k.Class+"/"+k.Lane)
	}
	want := []string{"pi/audit", "pi/crawl", "qoder/pytest"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("顺序应为 %v，实际 %v", want, got)
	}
	again := SummarizeRSS(rssSeedPolicy(), samples, 1)
	if !reflect.DeepEqual(rep, again) {
		t.Errorf("同输入汇总应可复现")
	}
}

// 采集映射：AdapterProc 的 (age,rss) → 采样记录的 (phase,rss,ok) 一步到位，
// 0MB 扫描结果必须落 OK=false，不能当成功样本。
func TestRSSSampleFromAdapter(t *testing.T) {
	at := time.Unix(1765000000, 0)
	s := SampleFromAdapter(at, "sid-1", "claude", "test-go", "", "proc",
		AdapterProc{PID: 7, StartTicks: 70, AgeS: 10, RSSMB: 320}, PlateauPolicy{})
	if !s.Valid() || s.Class != "claude" || s.Lane != LaneTestGo ||
		s.Phase != RSSPhasePlateau || s.AtMS != at.UnixMilli() ||
		s.Attribution != RSSAttrEnvelope {
		t.Errorf("映射错误: %+v", s)
	}
	empty := SampleFromAdapter(at, "sid-1", "claude", "test-go", "", "proc",
		AdapterProc{PID: 8, StartTicks: 80, AgeS: 10, RSSMB: 0}, PlateauPolicy{})
	if empty.Valid() || empty.OK {
		t.Errorf("0MB 扫描应标 OK=false: %+v", empty)
	}
	unattr := SampleFromAdapter(at, "sid-2", "pi", "", "", "proc",
		AdapterProc{PID: 9, StartTicks: 90, AgeS: 1, RSSMB: 200}, PlateauPolicy{})
	if unattr.Attribution != RSSAttrUnattributed || unattr.Lane != "" {
		t.Errorf("无 lane 应落 unattributed: %+v", unattr)
	}
}
