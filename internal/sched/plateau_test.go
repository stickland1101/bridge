package sched

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/logx"
	"github.com/stickland1101/bridge/internal/sysprobe"
)

func plateauTestPolicy() PlateauPolicy {
	p := PlateauPolicy{
		Enabled:            boolPtr(true),
		PlateauCostMB:      100,
		PlateauWindowS:     180,
		SteadyCostMB:       16,
		HeadroomGateMB:     184,
		CalibrateIntervalS: 15,
		WakeRateS:          45,
		WakeBurst:          2,
	}
	return p
}

func captureLogger() (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	return logx.New(&buf, slog.LevelDebug), &buf
}

func ledgerUsage(memAvail int64, adapters ...AdapterProc) LocalUsage {
	return LocalUsage{MemAvailMB: memAvail, Adapters: adapters, ScanFilter: "test-cgroup"}
}

// 179s/180s/181s：年龄 < W 才算平台期，180s 整必须已进入稳态。
func TestPlateauCostAgeBoundaries(t *testing.T) {
	p := plateauTestPolicy()
	cases := []struct {
		age  time.Duration
		want int64
	}{
		{0, 100},
		{179 * time.Second, 100},
		{180 * time.Second, 16},
		{181 * time.Second, 16},
		{10 * time.Minute, 16},
	}
	for _, c := range cases {
		if got := p.CostForAge(c.age); got != c.want {
			t.Errorf("CostForAge(%s)=%d, want %d", c.age, got, c.want)
		}
	}
}

// 突发重叠：多个仍在平台期的 adapter 在途成本叠加后，投影可用被吃穿。
func TestPlateauBurstOverlapProjection(t *testing.T) {
	p := plateauTestPolicy()
	logger, buf := captureLogger()
	l := NewAdmissionLedger("", p)
	l.Logger = logger
	now := time.Unix(1_800_000_000, 0)

	// base = 800 - 150 = 650；本次新 adapter 100；门 184。
	one := ledgerUsage(800, AdapterProc{PID: 1, StartTicks: 1, AgeS: 10})
	res := l.Admit(AdmitRequest{Kind: AdmissionKindDispatch, ReserveMB: 150, CostMB: 100, Now: now}, one)
	if !res.Admitted {
		t.Fatalf("1 个平台期 adapter 应可准入: %+v", res)
	}
	if res.LedgerMB != 100 || res.PlateauN != 1 || res.ProjectedMB != 550 {
		t.Fatalf("账本/投影不符: ledger=%d plateau=%d projected=%d", res.LedgerMB, res.PlateauN, res.ProjectedMB)
	}

	// 4 个平台期 adapter：在途 400，投影 250，再减本次 100 = 150 < 184。
	many := ledgerUsage(800,
		AdapterProc{PID: 1, StartTicks: 1, AgeS: 10},
		AdapterProc{PID: 2, StartTicks: 2, AgeS: 20},
		AdapterProc{PID: 3, StartTicks: 3, AgeS: 30},
		AdapterProc{PID: 4, StartTicks: 4, AgeS: 40},
	)
	// 用新实例隔离上一次准入留下的在途预留，单独验证 4 个平台期重叠。
	l2 := NewAdmissionLedger("", p)
	l2.Logger = logger
	res = l2.Admit(AdmitRequest{Kind: AdmissionKindDispatch, ReserveMB: 150, CostMB: 100, Now: now}, many)
	if res.Admitted || res.Reason != AdmitReasonPlateauBudget {
		t.Fatalf("重叠平台期应拒绝: %+v", res)
	}
	if res.LedgerMB != 400 || res.PlateauN != 4 || res.ProjectedMB != 250 {
		t.Fatalf("重叠投影不符: %+v", res)
	}
	if !strings.Contains(buf.String(), `"event":"sched_admission_reject"`) ||
		!strings.Contains(buf.String(), `"reason":"plateau_budget"`) {
		t.Fatalf("缺少结构化拒绝日志: %s", buf.String())
	}

	// 过了窗口按稳态计：10 个老 adapter 只记 160MB，仍可准入。
	old := make([]AdapterProc, 0, 10)
	for i := 0; i < 10; i++ {
		old = append(old, AdapterProc{PID: 100 + i, StartTicks: uint64(i + 1), AgeS: 200})
	}
	l3 := NewAdmissionLedger("", p)
	l3.Logger = logger
	res = l3.Admit(AdmitRequest{Kind: AdmissionKindDispatch, ReserveMB: 150, CostMB: 100, Now: now},
		ledgerUsage(800, old...))
	if !res.Admitted || res.LedgerMB != 160 {
		t.Fatalf("稳态不应按平台期计: %+v", res)
	}
}

// 同一瞬间的第二个派发即使 /proc 里还看不到第一个 adapter，也必须被在途
// 预留挡住；预留过期后（adapter 已可见或派发已失败）恢复。
func TestPlateauInflightReservationBlocksBurst(t *testing.T) {
	p := plateauTestPolicy()
	path := filepath.Join(t.TempDir(), "sched-admission.json")
	now := time.Unix(1_800_000_000, 0)
	u := ledgerUsage(500) // 两个派发都扫到空 /proc
	req := AdmitRequest{Kind: AdmissionKindDispatch, ID: "a", ReserveMB: 150, CostMB: 100, Now: now}

	l1 := NewAdmissionLedger(path, p)
	l1.Logger, _ = captureLogger()
	if r := l1.Admit(req, u); !r.Admitted {
		t.Fatalf("第一个派发应准入: %+v", r)
	}
	l2 := NewAdmissionLedger(path, p)
	l2.Logger, _ = captureLogger()
	req.ID = "b"
	if r := l2.Admit(req, u); r.Admitted || r.Reason != AdmitReasonPlateauBudget || r.LedgerMB != 100 {
		t.Fatalf("第二个派发应被在途预留挡住: %+v", r)
	}
	// 预留 TTL = max(2*calibrate_interval, 10s) = 30s。
	req.Now = now.Add(31 * time.Second)
	if r := l2.Admit(req, u); !r.Admitted {
		t.Fatalf("预留过期后应恢复: %+v", r)
	}
}

// 预留对应的 adapter 一旦出现在 /proc，预留必须被抵消，不能“实时 100MB +
// 预留 100MB”重复计费。
func TestPlateauReservationReconciledWithLiveScan(t *testing.T) {
	p := plateauTestPolicy()
	path := filepath.Join(t.TempDir(), "sched-admission.json")
	now := time.Unix(1_800_000_000, 0)
	l := NewAdmissionLedger(path, p)
	l.Logger, _ = captureLogger()
	req := AdmitRequest{Kind: AdmissionKindDispatch, ID: "a", ReserveMB: 150, CostMB: 100, Now: now}
	if r := l.Admit(req, ledgerUsage(600)); !r.Admitted {
		t.Fatalf("首个派发应准入: %+v", r)
	}
	live := []AdapterProc{{PID: 42, AgeS: 5}}
	if st := l.Status(ledgerUsage(600, live...), 150, now); st.LedgerMB != 100 ||
		st.Adapters != 1 || st.PlateauAdapters != 1 {
		t.Fatalf("adapter 可见后预留应被抵消: %+v", st)
	}
	req.ID = "b"
	r := l.Admit(req, ledgerUsage(600, live...))
	if !r.Admitted || r.LedgerMB != 100 || r.Adapters != 1 {
		t.Fatalf("第二个派发不应被重复计费挡住: %+v", r)
	}
}

func TestPlateauHeadroomGate(t *testing.T) {
	p := plateauTestPolicy()
	l := NewAdmissionLedger("", p)
	l.Logger, _ = captureLogger()
	now := time.Unix(1_800_000_000, 0)
	// base = 300-150 = 150，即使账本为空也不够 184。
	res := l.Admit(AdmitRequest{Kind: AdmissionKindDispatch, ReserveMB: 150, CostMB: 100, Now: now},
		ledgerUsage(300))
	if res.Admitted || res.Reason != AdmitReasonHeadroomGate {
		t.Fatalf("headroom 门应拒绝: %+v", res)
	}

	// MemAvailable 未知：没有遥测时不凭预设成本拒绝。
	res = l.Admit(AdmitRequest{Kind: AdmissionKindDispatch, ReserveMB: 150, CostMB: 100, Now: now},
		ledgerUsage(0))
	if !res.Admitted {
		t.Fatalf("MemAvailable 未知不应自设准入上限: %+v", res)
	}
}

// 唤醒令牌桶：2 个可立即用，第 3 个排队 45s，随后每 45s 补 1 个。
func TestPlateauWakeTokenBucket(t *testing.T) {
	p := plateauTestPolicy()
	path := filepath.Join(t.TempDir(), "sched-admission.json")
	now := time.Unix(1_800_000_000, 0)
	u := ledgerUsage(2000)
	newLedger := func() *AdmissionLedger {
		l := NewAdmissionLedger(path, p)
		l.Logger, _ = captureLogger()
		return l
	}
	admit := func(at time.Time) AdmitResult {
		return newLedger().Admit(AdmitRequest{
			Kind: AdmissionKindWake, ReserveMB: 150, CostMB: 100, QueueWait: 30 * time.Second, Now: at,
		}, u)
	}

	if r := admit(now); !r.Admitted {
		t.Fatalf("第 1 个唤醒应准入: %+v", r)
	}
	if r := admit(now); !r.Admitted {
		t.Fatalf("第 2 个唤醒应准入: %+v", r)
	}
	r := admit(now)
	if r.Admitted || r.Reason != AdmitReasonTokenBucket || !r.Queue {
		t.Fatalf("空桶应排队: %+v", r)
	}
	if r.Wait != 45*time.Second || r.WaitReason != WaitReasonTokenBucket {
		t.Fatalf("等待时长/原因不符: wait=%s reason=%s", r.Wait, r.WaitReason)
	}
	// 44s 还不够 1 个令牌。
	if r := admit(now.Add(44 * time.Second)); r.Admitted || r.Reason != AdmitReasonTokenBucket {
		t.Fatalf("44s 不应补出令牌: %+v", r)
	}
	// 45s 补 1 个。
	if r := admit(now.Add(45 * time.Second)); !r.Admitted {
		t.Fatalf("45s 应补 1 个令牌: %+v", r)
	}
	if r := admit(now.Add(45 * time.Second)); r.Admitted {
		t.Fatalf("补出的令牌只应够一次: %+v", r)
	}
	// 跨进程持久化：新实例在 +90s 仍能读到累计补充。
	if r := admit(now.Add(90 * time.Second)); !r.Admitted {
		t.Fatalf("90s 应再补 1 个: %+v", r)
	}
}

func TestPlateauCalibrationFallback(t *testing.T) {
	p := plateauTestPolicy()
	logger, buf := captureLogger()
	l := NewAdmissionLedger("", p)
	l.Logger = logger
	now := time.Unix(1_800_000_000, 0)

	// 实测 RSS=90 < 记账 100：校准后按实测。
	st := l.Status(ledgerUsage(2000, AdapterProc{PID: 1, StartTicks: 1, AgeS: 10, RSSMB: 90}), 150, now)
	if st.LedgerMB != 90 || st.Fallback != 0 {
		t.Fatalf("实测校准未生效: %+v", st)
	}

	// 采样失败：回退年龄→成本（平台期 100），并记 fallback 日志。
	u := ledgerUsage(2000, AdapterProc{PID: 1, StartTicks: 1, AgeS: 10, RSSMB: 0})
	st = l.Status(u, 150, now.Add(16*time.Second))
	if st.LedgerMB != 100 || st.Fallback != 1 {
		t.Fatalf("采样失败应回退记账值: %+v", st)
	}
	if !strings.Contains(buf.String(), `"fallback":"book"`) {
		t.Fatalf("缺少采样失败日志: %s", buf.String())
	}

	// 整机扫描失败：保留上次账本（已前进到稳态），不把在途成本清零。
	u.ScanFailed = true
	u.ScanErr = "boom"
	st = l.Status(u, 150, now.Add(600*time.Second))
	if st.LedgerMB != 16 {
		t.Fatalf("扫描失败应保留账本并按年龄回退: %+v", st)
	}
}

// 未显式配置时不得向 sched.json 新增 plateau 段（生成器输出保持不变）。
func TestPlateauConfigOmittedWhenUnset(t *testing.T) {
	raw, err := json.Marshal(DefaultPolicy())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"plateau"`) {
		t.Fatalf("默认策略不应输出 plateau 段: %s", raw)
	}
	pp := plateauTestPolicy()
	p := DefaultPolicy()
	p.Plateau = &pp
	raw, err = json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"plateau"`) {
		t.Fatalf("显式配置应输出 plateau 段: %s", raw)
	}
}

func TestPlateauConfigDefaultsAndOverride(t *testing.T) {
	d := DefaultPolicy().plateau()
	if d.PlateauCostMB != 0 || d.PlateauWindowS != 180 || d.SteadyCostMB != 0 ||
		d.HeadroomGateMB != 0 || d.CalibrateIntervalS != 15 || d.WakeRateS != 0 || d.WakeBurst != 0 {
		t.Fatalf("默认值应为不设自设上限/估算（保留相位窗口/采样间隔）: %+v", d)
	}
	if !d.IsEnabled() {
		t.Fatal("plateau 默认应开启")
	}

	path := filepath.Join(t.TempDir(), "sched.json")
	raw := `{
	  "mode": "enforce",
	  "plateau": {
	    "enabled": true,
	    "plateau_cost_mb": 120,
	    "plateau_window_s": 240,
	    "steady_cost_mb": 20,
	    "headroom_gate_mb": 160,
	    "calibrate_interval_s": 5,
	    "wake_rate_s": 60,
	    "wake_burst": 3
	  }
	}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := LoadPolicy(path)
	if err != nil {
		t.Fatal(err)
	}
	q := p.plateau()
	if q.PlateauCostMB != 120 || q.PlateauWindowS != 240 || q.SteadyCostMB != 20 ||
		q.HeadroomGateMB != 160 || q.CalibrateIntervalS != 5 || q.WakeRateS != 60 || q.WakeBurst != 3 {
		t.Fatalf("配置覆盖未生效: %+v", q)
	}
	if q.CostForAge(239*time.Second) != 120 || q.CostForAge(240*time.Second) != 20 {
		t.Fatalf("覆盖窗口边界不符: %+v", q)
	}
}

// 账本启用时，enforce 派发在真实 MemAvailable 下仍走同一套投影；observe 不拒绝。
func TestPlateauDispatchEnforceAndObserve(t *testing.T) {
	p := testPolicy()
	p.Mode = ModeEnforce
	pp := plateauTestPolicy()
	p.Plateau = &pp
	u := LocalUsage{
		MemAvailMB:   600,
		Cgroup:       sysprobe.CgroupStats{Unknown: "test"},
		CPU:          2,
		AdapterCount: 4,
		Adapters: []AdapterProc{
			{PID: 1, StartTicks: 1, AgeS: 5},
			{PID: 2, StartTicks: 2, AgeS: 6},
			{PID: 3, StartTicks: 3, AgeS: 7},
			{PID: 4, StartTicks: 4, AgeS: 8},
		},
	}
	p.Local.MemReserveMB = 150
	m, _ := newTestManager(t, p, u)
	m.Policy.Plateau = p.Plateau
	t.Setenv("BRIDGE_ADMISSION", filepath.Join(t.TempDir(), "sched-admission.json"))

	d, err := m.Decide(Request{Key: "sid:p", Agent: "claude", RemoteCapable: true,
		Candidates: []Candidate{testCandidate("agent", 2600, 1800, 500)}})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionQueue || d.WaitReason != WaitReasonPlateauBudget {
		t.Fatalf("enforce 下平台期应排队: mode=%s reason=%s wait=%s", d.Mode, d.Reason, d.WaitReason)
	}
	// 排队决策不能留下幽灵预留：账本只应包含 4 个实时 adapter。
	if st := m.AdmissionStatus(time.Now()); st.LedgerMB != 400 {
		t.Fatalf("排队后账本不应含预留: %+v", st)
	}

	p.Mode = ModeObserve
	m.Policy.Mode = ModeObserve
	d, err = m.Decide(Request{Key: "sid:p2", Agent: "claude", RemoteCapable: true,
		Candidates: []Candidate{testCandidate("agent", 2600, 1800, 500)}})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode == DecisionQueue && d.WaitReason == WaitReasonPlateauBudget {
		t.Fatalf("observe 不应因平台期拒绝: %+v", d)
	}
}

// Status 必须带出 sched status 需要的五组字段。
func TestPlateauAdmissionStatus(t *testing.T) {
	p := testPolicy()
	pp := plateauTestPolicy()
	p.Plateau = &pp
	p.Local.MemReserveMB = 150
	m, _ := newTestManager(t, p, LocalUsage{MemAvailMB: 800, Adapters: []AdapterProc{
		{PID: 1, StartTicks: 1, AgeS: 10, RSSMB: 100},
		{PID: 2, StartTicks: 2, AgeS: 200, RSSMB: 16},
	}})
	t.Setenv("BRIDGE_ADMISSION", filepath.Join(t.TempDir(), "sched-admission.json"))
	st := m.AdmissionStatus(time.Unix(1_800_000_000, 0))
	if st.LedgerMB != 116 || st.PlateauAdapters != 1 || st.ProjectedMB != 534 {
		t.Fatalf("状态字段不符: %+v", st)
	}
	if st.Tokens != 2 || st.GateMB != 184 || st.ReserveMB != 150 {
		t.Fatalf("令牌/门限字段不符: %+v", st)
	}
	// 配置 JSON 可完整序列化（不落盘、不改 generator 输出）。
	if _, err := json.Marshal(st); err != nil {
		t.Fatal(err)
	}
}

func TestPlateauCalibrationIntervalDedupAndNonZero(t *testing.T) {
	p := plateauTestPolicy()
	logger, buf := captureLogger()
	l := NewAdmissionLedger("", p)
	l.Logger = logger
	now := time.Unix(1_800_000_000, 0)
	usage := ledgerUsage(2000, AdapterProc{PID: 1, StartTicks: 1, AgeS: 10, RSSMB: 90})

	for _, dt := range []time.Duration{0, 5 * time.Second, 14 * time.Second} {
		st := l.Status(usage, 150, now.Add(dt))
		// 每轮实时 RSS 都直接计量；校准日志按 15s 节流。
		wantLedger := int64(90)
		if st.LedgerMB != wantLedger || st.Adapters != 1 || st.PlateauAdapters != 1 {
			t.Fatalf("dt=%s 账本应保留非零值: %+v", dt, st)
		}
		if st.AdaptersStatus != "ok" || st.ScanFilter != "test-cgroup" || st.MemStatus != "ok" {
			t.Fatalf("dt=%s 数据源状态不符: %+v", dt, st)
		}
	}
	if got := strings.Count(buf.String(), `"event":"sched_admission_calibrate"`); got != 1 {
		t.Fatalf("15s 窗口内应只校准 1 次，实际 %d 次:\n%s", got, buf.String())
	}
	line := buf.String()
	for _, want := range []string{
		`"source_status":"ok"`, `"scan_filter":"test-cgroup"`,
		`"interval_s":15`, `"adapters":1`, `"plateau_adapters":1`,
		`"ledger_mb":90`, `"mem_status":"ok"`,
	} {
		if !strings.Contains(line, want) {
			t.Fatalf("校准日志缺少 %s: %s", want, line)
		}
	}

	// 到点后必须再校准一次（证明节流不是永不校准）。
	st := l.Status(usage, 150, now.Add(15*time.Second))
	if st.LedgerMB != 90 {
		t.Fatalf("到点校准后账本不符: %+v", st)
	}
	if got := strings.Count(buf.String(), `"event":"sched_admission_calibrate"`); got != 2 {
		t.Fatalf("到 15s 应累计 2 次校准，实际 %d 次:\n%s", got, buf.String())
	}
}

func TestPlateauCalibrationFailLoudSourceStatus(t *testing.T) {
	p := plateauTestPolicy()
	logger, buf := captureLogger()
	l := NewAdmissionLedger("", p)
	l.Logger = logger
	now := time.Unix(1_800_000_000, 0)
	good := ledgerUsage(2000, AdapterProc{PID: 1, StartTicks: 1, AgeS: 10, RSSMB: 90})
	if st := l.Status(good, 150, now); st.LedgerMB != 90 {
		t.Fatalf("初始校准失败: %+v", st)
	}

	// 整机扫描失败：保留上次在途账本并显式 error，不把 adapters/ledger 清零。
	broken := ledgerUsage(2000, AdapterProc{PID: 1, StartTicks: 1, AgeS: 16})
	broken.ScanFailed = true
	broken.ScanErr = "read /proc: permission denied"
	st := l.Status(broken, 150, now.Add(16*time.Second))
	if st.LedgerMB != 100 || st.Adapters != 1 || st.Fallback != 1 ||
		st.AdaptersStatus != "error" || !strings.Contains(st.AdaptersErr, "permission denied") {
		t.Fatalf("扫描失败应保留账本并显式报错: %+v", st)
	}
	line := buf.String()
	for _, want := range []string{
		`"fallback":"book"`, `"source_status":"error"`,
		`"source_err":"read /proc: permission denied"`, `"interval_s":15`,
		`"adapters":1`, `"ledger_mb":100`,
	} {
		if !strings.Contains(line, want) {
			t.Fatalf("扫描失败日志缺少 %s: %s", want, line)
		}
	}

	// 数据源未接通（零值 LocalUsage）：不能伪装成正常 0，也不能清空账本。
	st = l.Status(LocalUsage{MemAvailMB: 2000}, 150, now.Add(32*time.Second))
	if st.AdaptersStatus != "no_data" || !strings.Contains(st.AdaptersErr, "not attached") ||
		st.LedgerMB != 100 || st.Adapters != 1 {
		t.Fatalf("未接通数据源应显式 no_data 且保留账本: %+v", st)
	}
	if !strings.Contains(buf.String(), `"fallback":"no_data"`) ||
		!strings.Contains(buf.String(), `"source_status":"no_data"`) {
		t.Fatalf("缺少 no_data 显式日志: %s", buf.String())
	}

	// cgroup 未知退回全机是降级而非静默正常。
	degraded := ledgerUsage(2000, AdapterProc{PID: 1, StartTicks: 1, AgeS: 10, RSSMB: 80})
	degraded.ScanErr = "cgroup 读不到，进程计数退回全机口径"
	degraded.ScanFilter = "全机（cgroup 未知）"
	st = l.Status(degraded, 150, now.Add(48*time.Second))
	if st.AdaptersStatus != "degraded" || st.LedgerMB != 80 {
		t.Fatalf("降级源状态不符: %+v", st)
	}
	if !strings.Contains(buf.String(), `"source_status":"degraded"`) ||
		!strings.Contains(buf.String(), `"fallback":"all_procs"`) {
		t.Fatalf("缺少降级显式日志: %s", buf.String())
	}

	// 内存读不到：显式 no_data / -1，绝不当成有余量。
	noMem := ledgerUsage(0, AdapterProc{PID: 1, StartTicks: 1, AgeS: 10, RSSMB: 80})
	st = l.Status(noMem, 150, now.Add(64*time.Second))
	if st.MemStatus != "no_data" || st.HeadroomMB != -1 || st.ProjectedMB != -1 {
		t.Fatalf("未知内存应显式 no_data/-1: %+v", st)
	}
	if !strings.Contains(buf.String(), `"mem_status":"no_data"`) {
		t.Fatalf("缺少 mem_status=no_data 日志: %s", buf.String())
	}
}

// 同一状态重复校准只保留首条 + 一条计数汇总；状态变化必须重新打。
func TestPlateauCalibrationSuppressesUnchangedState(t *testing.T) {
	p := plateauTestPolicy()
	logger, buf := captureLogger()
	l := NewAdmissionLedger("", p)
	l.Logger = logger
	now := time.Unix(1_800_000_000, 0)
	usage := ledgerUsage(2000, AdapterProc{PID: 1, StartTicks: 1, AgeS: 10, RSSMB: 90})

	for i := 0; i < 100; i++ {
		l.Status(usage, 150, now.Add(time.Duration(i)*p.calibrateEvery()))
	}
	if got := strings.Count(buf.String(), `"event":"sched_admission_calibrate"`); got > 2 {
		t.Fatalf("同状态重复 100 次应 ≤2 行校准日志，实际 %d 行:\n%s", got, buf.String())
	}
	if !strings.Contains(buf.String(), `"summary":true`) {
		t.Fatalf("抑制后应留一条计数汇总:\n%s", buf.String())
	}
	before := strings.Count(buf.String(), `"event":"sched_admission_calibrate"`)

	changed := ledgerUsage(2000, AdapterProc{PID: 1, StartTicks: 1, AgeS: 10, RSSMB: 140})
	l.Status(changed, 150, now.Add(101*p.calibrateEvery()))
	if after := strings.Count(buf.String(), `"event":"sched_admission_calibrate"`); after <= before {
		t.Fatalf("状态变化必须再打日志: before=%d after=%d\n%s", before, after, buf.String())
	}
}

// 错误首条不能吞；同错误重复时最多一条汇总，且汇总仍带错误原文。
func TestPlateauCalibrationErrorSummaryNotSwallowed(t *testing.T) {
	p := plateauTestPolicy()
	logger, buf := captureLogger()
	l := NewAdmissionLedger("", p)
	l.Logger = logger
	now := time.Unix(1_800_000_000, 0)
	broken := ledgerUsage(2000, AdapterProc{PID: 1, StartTicks: 1, AgeS: 16})
	broken.ScanFailed = true
	broken.ScanErr = "read /proc: permission denied"

	for i := 0; i < 100; i++ {
		l.Status(broken, 150, now.Add(time.Duration(i)*p.calibrateEvery()))
	}
	if !strings.Contains(buf.String(), `"source_err":"read /proc: permission denied"`) {
		t.Fatalf("错误首条被吞:\n%s", buf.String())
	}
	if got := strings.Count(buf.String(), `"source_status":"error"`); got > 2 {
		t.Fatalf("同错误重复 100 次应 ≤2 行，实际 %d 行:\n%s", got, buf.String())
	}
	before := strings.Count(buf.String(), `"event":"sched_admission_calibrate"`)
	good := ledgerUsage(2000, AdapterProc{PID: 1, StartTicks: 1, AgeS: 10, RSSMB: 90})
	l.Status(good, 150, now.Add(101*p.calibrateEvery()))
	if after := strings.Count(buf.String(), `"event":"sched_admission_calibrate"`); after <= before {
		t.Fatalf("错误恢复必须再打日志: before=%d after=%d\n%s", before, after, buf.String())
	}
}

// 未显式配置时不得向 sched.json 新增 dynamic 段（期0只读默认 0=不限）。
func TestDynamicConfigOmittedWhenUnsetAndEffectiveDefaults(t *testing.T) {
	p := DefaultPolicy()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"dynamic"`) {
		t.Fatalf("默认策略不应输出 dynamic 段: %s", raw)
	}
	d := p.EffectiveDynamic()
	if d.Capacity != 0 || d.Breaker.WindowS <= 0 || d.Breaker.MinSamples <= 0 ||
		d.Breaker.FailureRatio <= 0 || d.Breaker.FailureRatio > 1 || d.Breaker.CooldownS <= 0 || !d.Breaker.IsEnabled() {
		t.Fatalf("dynamic 生效默认值不符: %+v", d)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "sched.json")
	if err := os.WriteFile(path, []byte(`{"mode":"observe","dynamic":{"capacity":7,"breaker":{"enabled":true,"window_s":60,"min_samples":5,"failure_ratio":0.6,"cooldown_s":120}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	q, err := LoadPolicy(path)
	if err != nil {
		t.Fatal(err)
	}
	eq := q.EffectiveDynamic()
	if eq.Capacity != 7 || eq.Breaker.WindowS != 60 || eq.Breaker.MinSamples != 5 ||
		eq.Breaker.FailureRatio != 0.6 || eq.Breaker.CooldownS != 120 {
		t.Fatalf("dynamic 覆写未生效: %+v", eq)
	}
}
