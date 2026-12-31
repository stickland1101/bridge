package sched

import (
	"bytes"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/logx"
)

// DASH-SCHED-ADMISSION regression: deployed agents launch adapters through
// node (pi-acp-pkg.cjs / codex-acp dist/index.js) or native package binaries
// (codebuddy, command-code, agy_acp_server.par). Only recognizing bare
// pi-acp/claude-agent-acp made the ledger report adapters=0 / ledger_mb=0 for
// live host adapters.
func TestAdapterArgvRecognizesPackagedPiAndNativeAdapters(t *testing.T) {
	for _, tc := range []struct {
		name string
		argv []string
	}{
		{"packaged pi cjs", []string{"node", "/work/pi-acp-pkg.cjs"}},
		{"packaged pi cjs with node flags", []string{"node", "--no-warnings", "/work/pi-acp-pkg.cjs"}},
		{"codex acp node entry", []string{"node", "/work/codexacp/node_modules/@agentclientprotocol/codex-acp/dist/index.js"}},
		{"codex acp with loader flag", []string{"node", "--experimental-strip-types", "/work/codexacp/node_modules/@agentclientprotocol/codex-acp/dist/index.js"}},
		{"antigravity par via python flags", []string{"python3", "-u", "/work/antigravity/agy_acp_server.par"}},
		{"env wrapped node adapter", []string{"env", "FOO=1", "node", "--no-warnings", "/work/pi-acp-pkg.cjs"}},
		{"codebuddy native", []string{"/work/codebuddy/node_modules/.bin/codebuddy"}},
		{"command-code native", []string{"/work/commandcode/node_modules/.bin/command-code"}},
		{"antigravity par", []string{"/work/antigravity/agy_acp_server.par"}},
	} {
		if !isAdapterArgv(tc.argv) {
			t.Errorf("%s: isAdapterArgv(%q) = false, want true", tc.name, tc.argv)
		}
	}
	// CLI binaries must stay classified as CLI even when their install path
	// contains an adapter package name.
	claudeCLI := []string{"/home/collin/.codeg/npm-global/lib/node_modules/claude-agent-acp/node_modules/.bin/claude"}
	if isAdapterArgv(claudeCLI) {
		t.Fatalf("claude CLI must not be counted as adapter: %q", claudeCLI)
	}
	if isAdapterArgv([]string{"node", "/work/arbitrary.js"}) {
		t.Fatal("unrelated node script must not be counted as adapter")
	}
}

// DASH-SCHED-ADMISSION regression: when a scan reports aggregate adapter count
// but no per-process detail, the ledger cannot derive age/RSS. It must fail
// loud as no_data instead of claiming source_status=ok with adapters=0 /
// ledger_mb=0, and must preserve previously observed ledger points.
func TestAdmissionMissingAdapterDetailIsNoDataAndPreservesLedger(t *testing.T) {
	t0 := time.Unix(1_800_000_000, 0)
	p := DefaultPolicy().plateau()
	var buf bytes.Buffer
	l := NewAdmissionLedger("", p)
	l.Logger = logx.New(&buf, slog.LevelDebug)

	good := LocalUsage{
		MemAvailMB:   1200,
		ScanFilter:   "全机（测试）",
		AdapterCount: 1,
		Adapters: []AdapterProc{
			{PID: 4242, StartTicks: 7, AgeS: 20, RSSMB: 90},
		},
	}
	if snap := l.Refresh(good, t0); snap.TotalMB != 90 || snap.Adapters != 1 {
		t.Fatalf("good sample ledger mismatch: %+v", snap)
	}

	missing := LocalUsage{
		MemAvailMB:   1200,
		ScanFilter:   "全机（测试）",
		AdapterCount: 2,
		Adapters:     nil,
	}
	st := l.Status(missing, 0, t0.Add(5*time.Second))
	if st.AdaptersStatus != "no_data" {
		t.Fatalf("missing adapter detail must be no_data, got status=%q err=%q (%+v)",
			st.AdaptersStatus, st.AdaptersErr, st)
	}
	if !strings.Contains(st.AdaptersErr, "detail") || !strings.Contains(st.SampleErr, "detail") {
		t.Fatalf("no_data must explain missing detail: adapters_err=%q sample_err=%q",
			st.AdaptersErr, st.SampleErr)
	}
	if st.Adapters != 1 || st.LedgerMB <= 0 {
		t.Fatalf("previous ledger point must be preserved, not zeroed: %+v", st)
	}

	// A fresh ledger with only aggregate count must not present ok/0.
	fresh := NewAdmissionLedger("", p)
	fresh.Logger = logx.New(&bytes.Buffer{}, slog.LevelDebug)
	fst := fresh.Status(missing, 0, t0)
	if fst.AdaptersStatus != "no_data" || !strings.Contains(fst.AdaptersErr, "detail") {
		t.Fatalf("aggregate-only scan must fail loud: %+v", fst)
	}
	if fresh.snapshotLocked(t0, true).Adapters != 0 {
		t.Fatal("test setup: fresh ledger should have no points")
	}
}

// DASH-SCHED-ADMISSION-ADAPTERS regression: a bridge shim is the local
// resident part of a remote (e.g. colab) session. It must reach the ledger as
// its own measured-RSS point instead of only bumping the aggregate AdapterMB,
// otherwise an active remote fleet shows adapters=0 / plateau=0 / ledger_mb=0.
func TestAdmissionShimDetailCountsTowardLedger(t *testing.T) {
	t0 := time.Unix(1_800_000_000, 0)
	p := DefaultPolicy().plateau()
	l := NewAdmissionLedger("", p)
	l.Logger = logx.New(&bytes.Buffer{}, slog.LevelDebug)
	usage := LocalUsage{
		MemAvailMB: 1200,
		ScanFilter: "全机（测试）",
		AdapterMB:  80,
		Adapters: []AdapterProc{
			{PID: 9001, StartTicks: 3, AgeS: 600, RSSMB: 80, Shim: true},
		},
	}
	snap := l.Refresh(usage, t0)
	if snap.Adapters != 0 || snap.Shims != 1 || snap.PlateauN != 0 ||
		snap.ShimMB != 80 || snap.TotalMB != 80 {
		t.Fatalf("shim must be a non-zero non-plateau ledger point: %+v", snap)
	}
	st := l.Status(usage, 0, t0.Add(time.Second))
	if st.AdaptersStatus != "ok" || st.LedgerMB != 80 ||
		st.Shims != 1 || st.ShimMB != 80 || st.PlateauAdapters != 0 {
		t.Fatalf("shim-only source must stay ok with non-zero ledger: %+v", st)
	}
	// admission 的 adapters 是“adapter 类进程总数”，shim 也是其中一种；
	// node_adapters 保留旧口径（shim 不占 node 名额），避免两个概念再混淆。
	if st.Adapters != 1 || st.NodeAdapters != 0 {
		t.Fatalf("shim must count in adapter total but not node adapters: %+v", st)
	}
}

// DASH-SCHED-ADMISSION regression: 校准日志的抑制状态必须跨进程共享，
// 且 RSS 的小幅抖动不能每轮都触发一条完整日志；真实阶跃仍要可见。
func TestCalibrationLogSuppressesRSSDriftWithinBucket(t *testing.T) {
	p := DefaultPolicy().plateau()
	now := time.Unix(1_800_000_000, 0)
	usage := func(rss int64) LocalUsage {
		return LocalUsage{
			MemAvailMB: 1200,
			ScanFilter: "全机（测试）",
			Adapters: []AdapterProc{
				{PID: 4242, StartTicks: 7, AgeS: 20, RSSMB: rss},
			},
		}
	}
	var buf bytes.Buffer
	l := NewAdmissionLedger("", p)
	l.Logger = logx.New(&buf, slog.LevelDebug)
	fullLines := func() int {
		return strings.Count(buf.String(), `"msg":"sched admission ledger calibrated"`)
	}

	l.Status(usage(877), 0, now)
	// 同一 adapter、同一档位的小幅 RSS 漂移：不能再来一条完整日志。
	l.Status(usage(880), 0, now.Add(15*time.Second))
	if got := fullLines(); got != 1 {
		t.Fatalf("RSS 小幅漂移应被抑制，完整日志=%d:\n%s", got, buf.String())
	}
	if !strings.Contains(buf.String(), `"summary":true`) {
		t.Fatalf("抑制后应留一条计数汇总:\n%s", buf.String())
	}
	// 跨过 64MB 档位是真实变化，必须重新打。
	l.Status(usage(940), 0, now.Add(30*time.Second))
	if got := fullLines(); got != 2 {
		t.Fatalf("RSS 阶跃应重新打日志，完整日志=%d:\n%s", got, buf.String())
	}
}

// Aggregate adapter/shim memory without per-process detail is still missing
// data, not a healthy zero.
func TestAdmissionAggregateAdapterMBWithoutDetailIsNoData(t *testing.T) {
	t0 := time.Unix(1_800_000_000, 0)
	p := DefaultPolicy().plateau()
	l := NewAdmissionLedger("", p)
	l.Logger = logx.New(&bytes.Buffer{}, slog.LevelDebug)
	usage := LocalUsage{MemAvailMB: 1200, ScanFilter: "全机（测试）", AdapterMB: 80}
	st := l.Status(usage, 0, t0)
	if st.AdaptersStatus != "no_data" || !strings.Contains(st.AdaptersErr, "detail") {
		t.Fatalf("aggregate-only adapter MB must fail loud: %+v", st)
	}
}

// 辅助进程：被父测试以 `bridge shim ...` 的 argv 拉起，常驻到被杀。
func TestBridgeShimHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_BRIDGE_SHIM_HELPER") != "1" {
		return
	}
	for {
		time.Sleep(time.Hour)
	}
}

// DASH-SCHED-ADMISSION-ADAPTERS regression: a real shim-shaped process must
// appear in Adapters as Shim=true (with RSS), not just in AdapterMB. Uses a
// symlink named "bridge" to the test binary plus a helper process.
func TestScanCountsBridgeShimDetail(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses /proc and a bridge-named process")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "bridge")
	if err := os.Symlink(exe, link); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(link, "-test.run=^TestBridgeShimHelperProcess$", "shim")
	cmd.Env = append(os.Environ(), "GO_WANT_BRIDGE_SHIM_HELPER=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	deadline := time.Now().Add(2 * time.Second)
	for {
		u := SnapshotLocalAllProcs("")
		var got *AdapterProc
		nonShim := 0
		for i := range u.Adapters {
			a := &u.Adapters[i]
			if a.Shim {
				if a.PID == cmd.Process.Pid {
					got = a
				}
				continue
			}
			nonShim++
		}
		// RSS may lag process start (proc stat readable before RSS is
		// populated); keep polling until deadline instead of failing on
		// the first sighting with RSSMB<=0 (CI flake run 52839563098).
		if got != nil && got.RSSMB > 0 && u.AdapterMB > 0 {
			if u.AdapterCount != nonShim {
				t.Fatalf("shim must not inflate AdapterCount: count=%d non_shim_detail=%d",
					u.AdapterCount, nonShim)
			}
			t.Logf("bridge shim pid=%d rss_mb=%d adapter_mb=%d adapter_count=%d non_shim_detail=%d",
				got.PID, got.RSSMB, u.AdapterMB, u.AdapterCount, nonShim)
			return
		}
		if time.Now().After(deadline) {
			if got != nil {
				t.Fatalf("shim detail RSS never populated before deadline: proc=%+v usage_mb=%d",
					*got, u.AdapterMB)
			}
			t.Fatalf("bridge shim pid %d not found in adapter detail: %+v",
				cmd.Process.Pid, u.Adapters)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
