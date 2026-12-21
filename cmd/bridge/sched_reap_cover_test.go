package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/sched"
)

func TestParseReapConfigFlag(t *testing.T) {
	def := sched.DefaultPath()
	cases := []struct {
		args     []string
		wantPath string
		wantExp  bool
	}{
		{nil, def, false},
		{[]string{"-config", "/x/sched.json"}, "/x/sched.json", true},
		{[]string{"--config", "/x/sched.json"}, "/x/sched.json", true},
		{[]string{"-config=/x/sched.json"}, "/x/sched.json", true},
		{[]string{"--config=/x/sched.json"}, "/x/sched.json", true},
		{[]string{"-config"}, def, false},
		{[]string{"-dry-run", "-config", "/y.json"}, "/y.json", true},
		{[]string{"-config", "/a.json", "-config", "/b.json"}, "/b.json", true},
	}
	for _, c := range cases {
		got, exp := parseReapConfigFlag(c.args)
		if got != c.wantPath || exp != c.wantExp {
			t.Fatalf("parseReapConfigFlag(%v)=(%q,%v) want (%q,%v)", c.args, got, exp, c.wantPath, c.wantExp)
		}
	}
}

func TestParseReapFlagsDefaults(t *testing.T) {
	policy := sched.DefaultPolicy()
	dir := t.TempDir()
	t.Setenv("BRIDGE_REAP_LOG", filepath.Join(dir, "reap.log"))
	opts := parseReapFlags(nil, policy, "/x/sched.json")
	if opts.cfgPath != "/x/sched.json" {
		t.Fatalf("cfgPath=%q", opts.cfgPath)
	}
	if opts.dryRun != policy.Reap.DryRun {
		t.Fatalf("dryRun=%v want %v", opts.dryRun, policy.Reap.DryRun)
	}
	if opts.minAge != time.Duration(policy.Reap.MinAgeS)*time.Second {
		t.Fatalf("minAge=%v want %v", opts.minAge, time.Duration(policy.Reap.MinAgeS)*time.Second)
	}
	if opts.keepNewest != reapIntOr(policy.Reap.KeepNewest, 1) {
		t.Fatalf("keepNewest=%d", opts.keepNewest)
	}
	if opts.scope != policy.Reap.Scope {
		t.Fatalf("scope=%q want %q", opts.scope, policy.Reap.Scope)
	}
	if opts.grace != time.Duration(policy.Reap.GraceS)*time.Second {
		t.Fatalf("grace=%v", opts.grace)
	}
	if opts.maxKills != policy.Reap.MaxKills {
		t.Fatalf("maxKills=%d want %d", opts.maxKills, policy.Reap.MaxKills)
	}
	if opts.zombieMinAge != time.Duration(policy.Reap.ZombieMinAgeS)*time.Second {
		t.Fatalf("zombieMinAge=%v", opts.zombieMinAge)
	}
	if opts.queuedMinAge != time.Duration(policy.Reap.QueuedTimeoutS)*time.Second {
		t.Fatalf("queuedMinAge=%v", opts.queuedMinAge)
	}
	if opts.remoteQueuedMinAge != time.Duration(policy.Reap.RemoteQueuedTimeoutS)*time.Second {
		t.Fatalf("remoteQueuedMinAge=%v", opts.remoteQueuedMinAge)
	}
	if opts.logPath != filepath.Join(dir, "reap.log") {
		t.Fatalf("logPath 应取 BRIDGE_REAP_LOG，得到 %q", opts.logPath)
	}
	if opts.watch || opts.quiet || opts.jsonOut || opts.enforce {
		t.Fatalf("默认布尔标志应为 false: %+v", opts)
	}
}

func TestParseReapFlagsOverrides(t *testing.T) {
	policy := sched.DefaultPolicy()
	opts := parseReapFlags([]string{
		"-dry-run=true", "-enforce", "-min-age", "10m", "-allow-short-min-age",
		"-keep-newest", "3", "-scope", "tree", "-bootstrap-orphans", "-no-sigkill",
		"-grace", "5s", "-max-kills", "2", "-no-disconnect-zombies", "-zombie-min-age", "90s",
		"-no-disconnect-queued", "-queued-min-age", "150s", "-remote-queued-min-age", "400s",
		"-state", "/tmp/st.json", "-log", "/tmp/r.log", "-log-max-bytes", "100",
		"-disabled-file", "/tmp/off", "-quiet", "-json", "-watch", "-interval", "30s",
	}, policy, "/x/sched.json")
	if !opts.enforce || opts.dryRun {
		t.Fatalf("enforce 应把 dryRun 关掉: enforce=%v dryRun=%v", opts.enforce, opts.dryRun)
	}
	if opts.minAge != 10*time.Minute || !opts.allowShort {
		t.Fatalf("minAge/allowShort 不对: %v %v", opts.minAge, opts.allowShort)
	}
	if opts.keepNewest != 3 || opts.scope != "tree" || !opts.bootstrap || !opts.noSigkill {
		t.Fatalf("keepNewest/scope/bootstrap/noSigkill 不对: %+v", opts)
	}
	if opts.grace != 5*time.Second || opts.maxKills != 2 {
		t.Fatalf("grace/maxKills 不对: %v %d", opts.grace, opts.maxKills)
	}
	if !opts.noDisconnectZombies || opts.zombieMinAge != 90*time.Second {
		t.Fatalf("zombie 分支不对: %+v", opts)
	}
	if !opts.noDisconnectQueued || opts.queuedMinAge != 150*time.Second || opts.remoteQueuedMinAge != 400*time.Second {
		t.Fatalf("queued 分支不对: %+v", opts)
	}
	if opts.statePath != "/tmp/st.json" || opts.logPath != "/tmp/r.log" || opts.logMax != 100 {
		t.Fatalf("路径/日志字段不对: %+v", opts)
	}
	if opts.disabledFile != "/tmp/off" || !opts.quiet || !opts.jsonOut || !opts.watch || opts.interval != 30*time.Second {
		t.Fatalf("watch/quiet/json/interval 不对: %+v", opts)
	}
}

func TestNewReapRunner(t *testing.T) {
	policy := sched.DefaultPolicy()
	policy.Local.MemReserveMB = 0
	o := reapOptions{
		cgroup: "cg", dryRun: true, minAge: 300 * time.Second, keepNewest: 2,
		scope: "tree", grace: 5 * time.Second, maxKills: 3,
		zombieMinAge: 60 * time.Second, queuedMinAge: 120 * time.Second,
		remoteQueuedMinAge: 300 * time.Second, statePath: "/tmp/st.json",
		interval: time.Minute,
	}
	r := newReapRunner(o, policy)
	if r.reserve != 0 {
		t.Fatalf("reserve<=0 时不应回填固定值 300，得到 %d", r.reserve)
	}
	if r.cgroup != "cg" || r.interval != time.Minute {
		t.Fatalf("cgroup/interval 不对: %q %v", r.cgroup, r.interval)
	}
	cfg := r.cfg
	if cfg.CgroupPath != "cg" || cfg.MinAge != 300*time.Second || cfg.KeepNewest != 2 ||
		cfg.Scope != "tree" || !cfg.DryRun || cfg.Grace != 5*time.Second || cfg.MaxKills != 3 {
		t.Fatalf("cfg 基本字段不对: %+v", cfg)
	}
	if !cfg.Sigkill || !cfg.DisconnectZombies || !cfg.DisconnectQueued {
		t.Fatalf("默认指针 nil 时 Sigkill/Disconnect 应为 true: %+v", cfg)
	}
	if cfg.ZombieMinAge != 60*time.Second || cfg.QueuedTimeout != 120*time.Second ||
		cfg.RemoteQueuedTimeout != 300*time.Second || cfg.StatePath != "/tmp/st.json" {
		t.Fatalf("cfg 阈值字段不对: %+v", cfg)
	}

	policy.Local.MemReserveMB = 500
	o2 := o
	o2.noSigkill = true
	o2.noDisconnectZombies = true
	o2.noDisconnectQueued = true
	r2 := newReapRunner(o2, policy)
	if r2.reserve != 500 {
		t.Fatalf("reserve 应取策略值 500，得到 %d", r2.reserve)
	}
	if r2.cfg.Sigkill || r2.cfg.DisconnectZombies || r2.cfg.DisconnectQueued {
		t.Fatalf("noSigkill/noDisconnect 应关掉对应开关: %+v", r2.cfg)
	}
}

func TestReapRunnerDisabled(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "reap.log")
	off := filepath.Join(dir, "off")
	if err := os.WriteFile(off, []byte(""), 0o600); err != nil {
		t.Fatal(err)
	}
	policy := sched.DefaultPolicy()
	r := newReapRunner(reapOptions{disabledFile: off, logPath: logPath, logMax: 1 << 20}, policy)
	if !r.disabled(policy) {
		t.Fatalf("disabled-file 存在时应停用")
	}
	raw, err := os.ReadFile(logPath)
	if err != nil || !strings.Contains(string(raw), `"event":"disabled"`) {
		t.Fatalf("停用时应记 disabled 审计日志: raw=%s err=%v", raw, err)
	}

	off2 := filepath.Join(dir, "off2")
	r2 := newReapRunner(reapOptions{disabledFile: off2, logPath: logPath, logMax: 1 << 20, quiet: true}, policy)
	if r2.disabled(policy) {
		t.Fatalf("无开关文件且策略启用时不应停用")
	}

	f := false
	policy.Reap.Enabled = &f
	r3 := newReapRunner(reapOptions{disabledFile: off2, logPath: logPath, logMax: 1 << 20, quiet: true}, policy)
	if !r3.disabled(policy) {
		t.Fatalf("reap.enabled=false 时应停用")
	}
}

func TestReapRunnerRunOnce(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "reap.log")
	policy := sched.DefaultPolicy()
	o := reapOptions{
		cgroup: "/nonexistent-cgroup-xyz", dryRun: true, minAge: 300 * time.Second,
		keepNewest: 1, scope: "wrapper", grace: 5 * time.Second, maxKills: 10,
		zombieMinAge: 60 * time.Second, queuedMinAge: 120 * time.Second,
		remoteQueuedMinAge: 300 * time.Second, statePath: filepath.Join(dir, "state.json"),
		logPath: logPath, logMax: 1 << 20, disabledFile: filepath.Join(dir, "off"),
		quiet: true,
	}
	r := newReapRunner(o, policy)
	err := r.runOnce()
	raw, rerr := os.ReadFile(logPath)
	if rerr != nil {
		t.Fatalf("runOnce 应写审计日志: %v", rerr)
	}
	if err != nil {
		if !strings.Contains(string(raw), `"event":"error"`) {
			t.Fatalf("出错时应记 error 事件: %s", raw)
		}
		return
	}
	if !strings.Contains(string(raw), `"event":"reap"`) {
		t.Fatalf("成功时应记 reap 事件: %s", raw)
	}
}

func TestReapRunnerRunOncePrints(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "reap.log")
	policy := sched.DefaultPolicy()
	mk := func(jsonOut bool) *reapRunner {
		return newReapRunner(reapOptions{
			cgroup: "/nonexistent-cgroup-xyz", dryRun: true, minAge: 300 * time.Second,
			keepNewest: 1, scope: "wrapper", grace: 5 * time.Second, maxKills: 10,
			zombieMinAge: 60 * time.Second, queuedMinAge: 120 * time.Second,
			remoteQueuedMinAge: 300 * time.Second, statePath: filepath.Join(dir, "state.json"),
			logPath: logPath, logMax: 1 << 20, disabledFile: filepath.Join(dir, "off"),
			jsonOut: jsonOut,
		}, policy)
	}
	r := mk(true)
	out := captureStdout(t, func() { _ = r.runOnce() })
	if out != "" && !strings.Contains(out, `"event":"reap"`) {
		t.Fatalf("json 模式输出应为 reap 事件 JSON:\n%s", out)
	}
	r2 := mk(false)
	out2 := captureStdout(t, func() { _ = r2.runOnce() })
	if out2 != "" && !strings.Contains(out2, "sched reap:") {
		t.Fatalf("文本模式应打印摘要:\n%s", out2)
	}
}

func TestLoadLeaseAdapterPIDs(t *testing.T) {
	m := loadLeaseAdapterPIDs()
	if m == nil {
		t.Fatalf("应返回非 nil map")
	}
	for pid, key := range m {
		if pid <= 0 || key == "" {
			t.Fatalf("lease adapter 记录不对: %d=%q", pid, key)
		}
	}
}

func TestLogReapEventAndPrintJSON(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "reap.log")
	logReapEvent(path, 1<<20, "reap", sched.ReapReport{})
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var line reapLogLine
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(raw))), &line); err != nil {
		t.Fatalf("日志行应为合法 JSON: %v", err)
	}
	if line.Event != "reap" || line.TS == "" {
		t.Fatalf("日志行字段不对: %+v", line)
	}
	logReapEvent("", 1<<20, "reap", sched.ReapReport{}) // 空路径：静默成功

	out := captureStdout(t, func() { printReapJSON(sched.ReapReport{}) })
	var line2 reapLogLine
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &line2); err != nil {
		t.Fatalf("printReapJSON 应输出合法 JSON: %v\n%s", err, out)
	}
	if line2.Event != "reap" {
		t.Fatalf("printReapJSON 事件不对: %+v", line2)
	}
}

func TestAppendRotatingLog(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.log")
	if err := appendRotatingLog("", 100, []byte("x")); err != nil {
		t.Fatalf("空路径应返回 nil: %v", err)
	}
	if err := appendRotatingLog(path, 0, []byte("first\n")); err != nil {
		t.Fatal(err)
	}
	if err := appendRotatingLog(path, 6, []byte("second\n")); err != nil {
		t.Fatal(err)
	}
	// maxBytes=6：first\n 占 6 字节，第二次写前应轮转到 .1。
	if _, err := os.Stat(path + ".1"); err != nil {
		t.Fatalf("超过上限应轮转出 .1: %v", err)
	}
	raw, _ := os.ReadFile(path)
	if !strings.Contains(string(raw), "second") {
		t.Fatalf("轮转后新文件应含 second: %s", raw)
	}
	raw1, _ := os.ReadFile(path + ".1")
	if !strings.Contains(string(raw1), "first") {
		t.Fatalf(".1 应含 first: %s", raw1)
	}
}

func TestReapSmallHelpers(t *testing.T) {
	if reapLeaseSuffix("") != "" || reapLeaseSuffix("k") != " lease=k" {
		t.Fatalf("reapLeaseSuffix 不对")
	}
	one := 7
	if reapIntOr(nil, 1) != 1 || reapIntOr(&one, 1) != 7 {
		t.Fatalf("reapIntOr 不对")
	}
	b := false
	if reapBoolOr(nil, true) != true || reapBoolOr(&b, true) != false {
		t.Fatalf("reapBoolOr 不对")
	}
}
