package dash

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/logx"
	"github.com/stickland1101/bridge/internal/sched"
)

func captureDashLogger() (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	return logx.New(&buf, slog.LevelDebug), &buf
}

func newSchedAdmissionCollector(t *testing.T) (*Collector, string) {
	t.Helper()
	dir := t.TempDir()
	policy, leases := writeSchedBase(t, dir)
	writeFile(t, policy, `{"mode":"observe","plateau":{"calibrate_interval_s":15}}`)
	cfg := Config{History: 5, SchedPolicyPath: policy, LeasesPath: leases}
	isolateColabStatePaths(t, &cfg)
	c := New(loadRouter(t, ""), cfg)
	return c, dir
}

// 复用同一个 Manager：连续多次 Refresh 只应触发一次 15s 校准，且
// adapters/ledger_mb 来自真实非零样本而不是 0。
func TestCollectSchedReusesCalibrationAndNonZero(t *testing.T) {
	c, _ := newSchedAdmissionCollector(t)
	logger, buf := captureDashLogger()
	c.schedLogger = logger
	calls := 0
	c.schedUsage = func() sched.LocalUsage {
		calls++
		return sched.LocalUsage{
			MemAvailMB:   1200,
			ScanFilter:   "全机（测试）",
			AdapterCount: 1,
			Adapters: []sched.AdapterProc{
				{PID: 4242, StartTicks: 7, AgeS: 20, RSSMB: 90},
			},
		}
	}
	for i := 0; i < 3; i++ {
		c.Refresh(context.Background())
		if i == 0 {
			first := c.Snapshot().Sched
			if first == nil || first.LocalAdapters != 1 || first.AdaptersStatus != "ok" ||
				first.AdaptersScope != "全机（测试）" || first.Admission == nil ||
				first.Admission.LedgerMB != 90 {
				t.Fatalf("首轮调度账本应为非零实测 90: %+v", first)
			}
		}
	}
	if calls != 3 {
		t.Fatalf("三轮 Refresh 应调用 usage 3 次，实际 %d", calls)
	}
	snap := c.Snapshot()
	st := snap.Sched
	if st == nil || st.LocalAdapters != 1 || st.AdaptersStatus != "ok" ||
		st.AdaptersScope != "全机（测试）" || st.Admission == nil || st.Admission.LedgerMB <= 0 {
		t.Fatalf("调度账本应非零且数据源 ok: %+v", st)
	}
	if st.LocalCLI != 0 || st.Admission.MemStatus != "ok" {
		t.Fatalf("无用源字段不符: %+v", st)
	}
	if got := strings.Count(buf.String(), `"event":"sched_admission_calibrate"`); got != 1 {
		t.Fatalf("3 轮 Refresh 应只校准 1 次，实际 %d 次:\n%s", got, buf.String())
	}
	line := buf.String()
	for _, want := range []string{
		`"interval_s":15`, `"adapters":1`, `"ledger_mb":90`,
		`"source_status":"ok"`, `"source":"proc"`,
	} {
		if !strings.Contains(line, want) {
			t.Fatalf("校准日志缺少 %s: %s", want, line)
		}
	}
}

// 缺省路径必须接全机 /proc（pid:host），而不是 dash 容器自己的 cgroup。
func TestCollectSchedDefaultSourceIsHostWide(t *testing.T) {
	c, _ := newSchedAdmissionCollector(t)
	logger, _ := captureDashLogger()
	c.schedLogger = logger
	c.Refresh(context.Background())
	st := c.Snapshot().Sched
	if st == nil {
		t.Fatal("sched 未采集")
	}
	if st.AdaptersScope != "全机（面板宿主口径）" || st.AdaptersStatus != "ok" {
		t.Fatalf("默认 adapter 源应为全机 /proc: scope=%q status=%q err=%q",
			st.AdaptersScope, st.AdaptersStatus, st.AdaptersErr)
	}
	if st.Admission == nil || st.Admission.AdaptersStatus != "ok" || st.Admission.MemStatus != "ok" {
		t.Fatalf("admission 源状态不符: %+v", st.Admission)
	}
	t.Logf("real host smoke: local_adapters=%d shims=%d plateau=%d ledger_mb=%d shim_mb=%d scope=%q status=%q mem_avail_mb=%d",
		st.LocalAdapters, st.Admission.Shims, st.Admission.PlateauAdapters, st.Admission.LedgerMB,
		st.Admission.ShimMB, st.AdaptersScope, st.AdaptersStatus, st.MemAvailMB)
	env := envelopeBySource(t, c.Snapshot().DataSources, "sched_adapters")
	if env.Status != DataSourceStatusOK || !env.Observed || !strings.Contains(env.Scope, "全机") {
		t.Fatalf("sched_adapters 信封应为 ok 且带全机口径: %+v", env)
	}
}

// 扫描失败/内存未知时显式 Error/No Data，不把缺失伪装成真实 0。
func TestCollectSchedExplicitDegradation(t *testing.T) {
	c, _ := newSchedAdmissionCollector(t)
	logger, buf := captureDashLogger()
	c.schedLogger = logger
	c.schedUsage = func() sched.LocalUsage {
		return sched.LocalUsage{ScanFailed: true, ScanErr: "proc unavailable"}
	}
	c.Refresh(context.Background())
	st := c.Snapshot().Sched
	if st == nil {
		t.Fatal("sched 未采集")
	}
	if st.LocalAdapters != 0 || st.AdaptersStatus != "error" ||
		!strings.Contains(st.AdaptersErr, "proc unavailable") {
		t.Fatalf("扫描失败应显式 error: %+v", st)
	}
	if st.Admission == nil || st.Admission.AdaptersStatus != "error" ||
		st.Admission.MemStatus != "no_data" || st.Admission.ProjectedMB != -1 {
		t.Fatalf("admission 降级状态不符: %+v", st.Admission)
	}
	line := buf.String()
	for _, want := range []string{
		`"fallback":"book"`, `"source_status":"error"`,
		`"mem_status":"no_data"`, `"interval_s":15`,
	} {
		if !strings.Contains(line, want) {
			t.Fatalf("降级日志缺少 %s: %s", want, line)
		}
	}
	env := envelopeBySource(t, c.Snapshot().DataSources, "sched_adapters")
	if env.Status != DataSourceStatusError || !strings.Contains(env.Error, "proc unavailable") {
		t.Fatalf("sched_adapters 扫描失败应显式 error: %+v", env)
	}
}

// 只有聚合 adapter 数、没有逐进程明细时不能报 ok/0；必须显式 no_data，
// 并保持校准日志按 15s 节流只输出一次。
func TestCollectSchedMissingAdapterDetailFailsLoud(t *testing.T) {
	c, _ := newSchedAdmissionCollector(t)
	logger, buf := captureDashLogger()
	c.schedLogger = logger
	c.schedUsage = func() sched.LocalUsage {
		return sched.LocalUsage{
			MemAvailMB:   1200,
			ScanFilter:   "全机（测试）",
			AdapterCount: 2,
		}
	}
	for i := 0; i < 3; i++ {
		c.Refresh(context.Background())
	}
	st := c.Snapshot().Sched
	if st == nil {
		t.Fatal("sched 未采集")
	}
	if st.AdaptersStatus != "no_data" || !strings.Contains(st.AdaptersErr, "detail") {
		t.Fatalf("缺逐进程明细应显式 no_data: %+v", st)
	}
	if st.Admission == nil || st.Admission.AdaptersStatus != "no_data" ||
		!strings.Contains(st.Admission.AdaptersErr, "detail") {
		t.Fatalf("admission 也应显式 no_data: %+v", st.Admission)
	}
	env := envelopeBySource(t, c.Snapshot().DataSources, "sched_adapters")
	if env.Status != DataSourceStatusNoData || !env.Expected {
		t.Fatalf("sched_adapters 信封应为显式 no_data: %+v", env)
	}
	if got := strings.Count(buf.String(), `"event":"sched_admission_calibrate"`); got != 1 {
		t.Fatalf("3 轮 Refresh 应只校准 1 次，实际 %d 次:\n%s", got, buf.String())
	}
	for _, want := range []string{
		`"fallback":"no_data"`, `"source_status":"no_data"`, `"interval_s":15`,
	} {
		if !strings.Contains(buf.String(), want) {
			t.Fatalf("no_data 校准日志缺少 %s: %s", want, buf.String())
		}
	}
}

// 只有 shim（远端会话在控制面的常驻部分）时，admission 不能是全 0：
// shim 的实测 RSS 必须进账本，数据源仍为 ok。
func TestCollectSchedShimOnlyIsNotZero(t *testing.T) {
	c, _ := newSchedAdmissionCollector(t)
	logger, buf := captureDashLogger()
	c.schedLogger = logger
	c.schedUsage = func() sched.LocalUsage {
		return sched.LocalUsage{
			MemAvailMB: 1200,
			ScanFilter: "全机（测试）",
			AdapterMB:  80,
			Adapters: []sched.AdapterProc{
				{PID: 9001, StartTicks: 3, AgeS: 600, RSSMB: 80, Shim: true},
			},
		}
	}
	c.Refresh(context.Background())
	st := c.Snapshot().Sched
	if st == nil || st.Admission == nil {
		t.Fatal("sched 未采集")
	}
	if st.LocalAdapters != 0 {
		t.Fatalf("shim 不应占 node adapter 名额: %+v", st)
	}
	if st.AdaptersStatus != "ok" || st.Admission.Shims != 1 ||
		st.Admission.ShimMB != 80 || st.Admission.LedgerMB != 80 ||
		st.Admission.Adapters != 1 || st.Admission.NodeAdapters != 0 {
		t.Fatalf("shim-only admission 应为 ok 且非零: status=%+v admission=%+v",
			st, st.Admission)
	}
	t.Logf("shim-only smoke: node_adapters=%d shims=%d plateau=%d ledger_mb=%d shim_mb=%d status=%q",
		st.LocalAdapters, st.Admission.Shims, st.Admission.PlateauAdapters,
		st.Admission.LedgerMB, st.Admission.ShimMB, st.AdaptersStatus)
	for _, want := range []string{`"adapters":1`, `"node_adapters":0`, `"shims":1`, `"shim_mb":80`} {
		if !strings.Contains(buf.String(), want) {
			t.Fatalf("校准日志缺少 %s: %s", want, buf.String())
		}
	}
}
