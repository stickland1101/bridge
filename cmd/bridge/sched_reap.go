package main

// bridge sched reap —— 回收 codeg 已断连但仍在跑的 adapter/CLI/shim。
//
// 设计：核心判定在 internal/sched/reap.go；这里只做参数/策略/日志/单例调度。
// 默认是单次执行，供 cron 每分钟调用；-watch 供用户级常驻服务使用。

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/stickland1101/bridge/internal/sched"
	"github.com/stickland1101/bridge/internal/taskqueue"
)

type reapLogLine struct {
	TS    string `json:"ts"`
	Event string `json:"event"`
	sched.ReapReport
}

func cmdSchedReap(args []string) {
	cfgPath, explicitCfg := parseReapConfigFlag(args)
	// 显式指定的策略文件不存在时必须拒绝：LoadPolicy 把“文件不存在”当成
	// 默认策略，而默认 reap 是 enabled+enforce，一个路径打错就可能按默认
	// 阈值杀进程。只有“没显式指定、走默认路径”时才允许缺省。
	if explicitCfg {
		if _, err := os.Stat(cfgPath); err != nil {
			fmt.Fprintf(os.Stderr, "sched reap: 显式策略文件 %s 不可用：%v（拒绝执行回收）\n", cfgPath, err)
			os.Exit(1)
		}
	}
	policy, perr := sched.LoadPolicy(cfgPath)
	if perr != nil {
		// 回收是破坏性操作：策略读坏时绝不能退回“默认开启、默认 enforce”，
		// 否则一个坏 JSON 就可能让 cron 按默认阈值杀进程。宁可本次不清理。
		fmt.Fprintf(os.Stderr, "sched reap: 读取策略 %s 失败：%v（拒绝使用默认策略执行回收）\n", cfgPath, perr)
		os.Exit(1)
	}

	opts := parseReapFlags(args, policy, cfgPath)
	opts.clampThresholds(policy)
	r := newReapRunner(opts, policy)

	if r.disabled(policy) {
		return
	}
	if !opts.watch {
		if err := r.runOnce(); err != nil {
			os.Exit(1)
		}
		return
	}

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()
	for {
		if err := r.runOnce(); err != nil {
			fmt.Fprintf(os.Stderr, "sched reap: %v\n", err)
		}
		select {
		case <-ticker.C:
		case <-stop:
			return
		}
	}
}

// parseReapConfigFlag 先手工扫出 -config：其余 flag 的默认值要按策略值定，
// 不能先用 flag 包解析（默认值那时还不知道）。
func parseReapConfigFlag(args []string) (cfgPath string, explicitCfg bool) {
	cfgPath = sched.DefaultPath()
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "-config" || args[i] == "--config":
			if i+1 < len(args) {
				cfgPath = args[i+1]
				explicitCfg = true
				i++
			}
		case strings.HasPrefix(args[i], "-config="):
			cfgPath = strings.TrimPrefix(args[i], "-config=")
			explicitCfg = true
		case strings.HasPrefix(args[i], "--config="):
			cfgPath = strings.TrimPrefix(args[i], "--config=")
			explicitCfg = true
		}
	}
	return cfgPath, explicitCfg
}

// reapOptions 是 sched reap 的全部命令行参数（解析后的值）。
type reapOptions struct {
	cfgPath             string
	cgroup              string
	dryRun              bool
	enforce             bool
	minAge              time.Duration
	allowShort          bool
	keepNewest          int
	scope               string
	bootstrap           bool
	noSigkill           bool
	grace               time.Duration
	maxKills            int
	noDisconnectZombies bool
	zombieMinAge        time.Duration
	noDisconnectQueued  bool
	queuedMinAge        time.Duration
	noDisconnectProbes  bool
	probeMinAge         time.Duration
	remoteQueuedMinAge  time.Duration
	statePath           string
	logPath             string
	logMax              int64
	disabledFile        string
	quiet               bool
	jsonOut             bool
	watch               bool
	interval            time.Duration
}

func parseReapFlags(args []string, policy sched.Policy, cfgPath string) reapOptions {
	fs := flag.NewFlagSet("sched reap", flag.ExitOnError)
	_ = fs.String("config", cfgPath, "sched.json 路径")
	cgroup := fs.String("cgroup", "", "codeg cgroup（默认取 sched.json local.cgroup）")
	dryRun := fs.Bool("dry-run", policy.Reap.DryRun, "只记录要杀谁，不真的发信号")
	enforce := fs.Bool("enforce", false, "覆盖 sched.json 的 dry_run，强制实际清理")
	minAge := fs.Duration("min-age", time.Duration(policy.Reap.MinAgeS)*time.Second, "残留判定阈值（不允许低于 300s）")
	allowShort := fs.Bool("allow-short-min-age", false, "测试用：允许 <300s 阈值")
	keepNewest := fs.Int("keep-newest", reapIntOr(policy.Reap.KeepNewest, 1), "始终保留最新创建的 N 个 adapter")
	scope := fs.String("scope", policy.Reap.Scope, "清理范围：wrapper（adapter/CLI/shim/mcp）或 tree（连带工具子进程）")
	bootstrap := fs.Bool("bootstrap-orphans", false, "一次性清理“从未观察到活跃”的历史孤儿；务必先 -dry-run")
	noSigkill := fs.Bool("no-sigkill", false, "只发 SIGTERM，不做 SIGKILL 兜底")
	grace := fs.Duration("grace", time.Duration(policy.Reap.GraceS)*time.Second, "SIGTERM 后等待多久再考虑 SIGKILL")
	maxKills := fs.Int("max-kills", policy.Reap.MaxKills, "单次最多处理的进程数；<=0 表示不限")
	noDisconnectZombies := fs.Bool("no-disconnect-zombies", false, "不清理 adapter 已死但 codeg 线程仍在的僵尸连接")
	zombieMinAge := fs.Duration("zombie-min-age", time.Duration(policy.Reap.ZombieMinAgeS)*time.Second, "僵尸 acp-conn 的判定阈值（不低于 60s）")
	noDisconnectQueued := fs.Bool("no-disconnect-queued", false, "不断开“adapter 空转（agent 已退出）”的排队超时连接")
	queuedMinAge := fs.Duration("queued-min-age", time.Duration(policy.Reap.QueuedTimeoutS)*time.Second, "排队超时连接的判定阈值（不低于 120s）")
	noDisconnectProbes := fs.Bool("no-disconnect-probes", false, "不断开“无会话、零消耗”的 describe 探针残留连接")
	probeMinAge := fs.Duration("probe-min-age", time.Duration(policy.Reap.ProbeMinAgeS)*time.Second, "探针残留连接的判定阈值（不低于 300s）")
	remoteQueuedMinAge := fs.Duration("remote-queued-min-age", time.Duration(policy.Reap.RemoteQueuedTimeoutS)*time.Second, "远端连接 adapter IO 静默的判定阈值（不低于 300s）")
	statePath := fs.String("state", "", "状态文件（默认 ~/.local/state/bridge/reap-state.json）")
	logPath := fs.String("log", envOr("BRIDGE_REAP_LOG", sched.DefaultReapLogPath()), "审计日志路径")
	logMax := fs.Int64("log-max-bytes", 5<<20, "日志超过多少字节后轮转为 .1；0 关闭")
	disabledFile := fs.String("disabled-file", sched.DefaultReapDisabledPath(), "开关文件；存在即不执行")
	quiet := fs.Bool("quiet", false, "不打印 stdout 摘要")
	jsonOut := fs.Bool("json", false, "stdout 输出 JSON")
	watch := fs.Bool("watch", false, "常驻循环（默认单次；cron 用单次）")
	interval := fs.Duration("interval", envDuration("BRIDGE_REAP_INTERVAL", time.Minute), "watch 模式间隔")
	fs.Parse(args)

	if *enforce {
		*dryRun = false
	}
	return reapOptions{
		cfgPath: cfgPath, cgroup: *cgroup, dryRun: *dryRun, enforce: *enforce,
		minAge: *minAge, allowShort: *allowShort, keepNewest: *keepNewest,
		scope: *scope, bootstrap: *bootstrap, noSigkill: *noSigkill,
		grace: *grace, maxKills: *maxKills,
		noDisconnectZombies: *noDisconnectZombies, zombieMinAge: *zombieMinAge,
		noDisconnectQueued: *noDisconnectQueued, queuedMinAge: *queuedMinAge,
		noDisconnectProbes: *noDisconnectProbes, probeMinAge: *probeMinAge,
		remoteQueuedMinAge: *remoteQueuedMinAge, statePath: *statePath,
		logPath: *logPath, logMax: *logMax, disabledFile: *disabledFile,
		quiet: *quiet, jsonOut: *jsonOut, watch: *watch, interval: *interval,
	}
}

// clampThresholds 把各判定阈值夹到安全下限（-allow-short-min-age 只放
// 测试用），并把 <=0 的阈值回填策略值；scope 只认 tree，其余一律 wrapper。
func (o *reapOptions) clampThresholds(policy sched.Policy) {
	if o.minAge < 300*time.Second && !o.allowShort {
		fmt.Fprintf(os.Stderr, "sched reap: min-age %s 低于安全下限，已提升到 300s\n", o.minAge.String())
		o.minAge = 300 * time.Second
	}
	if o.zombieMinAge <= 0 {
		o.zombieMinAge = time.Duration(policy.Reap.ZombieMinAgeS) * time.Second
	}
	if o.zombieMinAge < 60*time.Second && !o.allowShort {
		fmt.Fprintf(os.Stderr, "sched reap: zombie-min-age %s 低于安全下限，已提升到 60s\n", o.zombieMinAge.String())
		o.zombieMinAge = 60 * time.Second
	}
	if o.queuedMinAge <= 0 {
		o.queuedMinAge = time.Duration(policy.Reap.QueuedTimeoutS) * time.Second
	}
	if o.queuedMinAge < 120*time.Second && !o.allowShort {
		fmt.Fprintf(os.Stderr, "sched reap: queued-min-age %s 低于安全下限，已提升到 120s\n", o.queuedMinAge.String())
		o.queuedMinAge = 120 * time.Second
	}
	if o.remoteQueuedMinAge <= 0 {
		o.remoteQueuedMinAge = time.Duration(policy.Reap.RemoteQueuedTimeoutS) * time.Second
	}
	if o.remoteQueuedMinAge < 300*time.Second && !o.allowShort {
		fmt.Fprintf(os.Stderr, "sched reap: remote-queued-min-age %s 低于安全下限，已提升到 300s\n", o.remoteQueuedMinAge.String())
		o.remoteQueuedMinAge = 300 * time.Second
	}
	if o.probeMinAge <= 0 {
		o.probeMinAge = time.Duration(policy.Reap.ProbeMinAgeS) * time.Second
	}
	if o.probeMinAge < 300*time.Second && !o.allowShort {
		fmt.Fprintf(os.Stderr, "sched reap: probe-min-age %s 低于安全下限，已提升到 300s\n", o.probeMinAge.String())
		o.probeMinAge = 300 * time.Second
	}
	if o.scope != sched.ReapScopeTree {
		o.scope = sched.ReapScopeWrapper
	}
	if o.cgroup == "" {
		o.cgroup = policy.Local.CgroupPath
	}
	if o.cgroup == "" {
		o.cgroup = sched.DefaultReapCgroup
	}
	if o.statePath == "" {
		o.statePath = sched.DefaultReapStatePath()
	}
	if o.interval <= 0 {
		o.interval = time.Minute
	}
}

// reapRunner 是一次（或 watch 循环里每一次）回收执行的共享状态。
type reapRunner struct {
	opts     reapOptions
	cfg      sched.ReapConfig
	cgroup   string
	reserve  int64
	interval time.Duration
}

func newReapRunner(o reapOptions, policy sched.Policy) *reapRunner {
	r := &reapRunner{opts: o, cgroup: o.cgroup, interval: o.interval}
	r.reserve = policy.Local.MemReserveMB
	if r.reserve < 0 {
		r.reserve = 0
	}
	r.cfg = sched.ReapConfig{
		CgroupPath:          o.cgroup,
		MinAge:              o.minAge,
		KeepNewest:          o.keepNewest,
		Scope:               o.scope,
		DryRun:              o.dryRun,
		BootstrapOrphans:    o.bootstrap,
		Grace:               o.grace,
		Sigkill:             !o.noSigkill && reapBoolOr(policy.Reap.Sigkill, true),
		MaxKills:            o.maxKills,
		StatePath:           o.statePath,
		LeaseAdapterPIDs:    loadLeaseAdapterPIDs(),
		DisconnectZombies:   !o.noDisconnectZombies && reapBoolOr(policy.Reap.DisconnectZombies, true),
		ZombieMinAge:        o.zombieMinAge,
		DisconnectQueued:    !o.noDisconnectQueued && reapBoolOr(policy.Reap.DisconnectQueued, true),
		QueuedTimeout:       o.queuedMinAge,
		DisconnectProbes:    !o.noDisconnectProbes && reapBoolOr(policy.Reap.DisconnectProbes, true),
		ProbeMinAge:         o.probeMinAge,
		RemoteQueuedTimeout: o.remoteQueuedMinAge,
		WaitingTokens:       taskqueue.Open("").WaitingTokenSet,
	}
	return r
}

// disabled 检查两个停用开关：disabled-file 存在，或 sched.json
// reap.enabled=false。停用时只记一条审计日志，不执行回收。
func (r *reapRunner) disabled(policy sched.Policy) bool {
	if _, err := os.Stat(r.opts.disabledFile); err == nil {
		logReapEvent(r.opts.logPath, r.opts.logMax, "disabled", sched.ReapReport{})
		if !r.opts.quiet {
			fmt.Fprintf(os.Stderr, "sched reap: 已禁用（存在 %s）\n", r.opts.disabledFile)
		}
		return true
	}
	if policy.Reap.Enabled != nil && !*policy.Reap.Enabled {
		logReapEvent(r.opts.logPath, r.opts.logMax, "disabled", sched.ReapReport{})
		if !r.opts.quiet {
			fmt.Fprintln(os.Stderr, "sched reap: 已禁用（sched.json reap.enabled=false）")
		}
		return true
	}
	return false
}

// runOnce 做一次回收：前后各拍一张本地快照，算 headroom/adapters 变化，
// 记审计日志并打印摘要。
func (r *reapRunner) runOnce() error {
	before := sched.SnapshotLocal(r.cgroup)
	rep, err := sched.ReapCodegAdapters(r.cfg)
	after := sched.SnapshotLocal(r.cgroup)
	rep.HeadroomBeforeMB = before.HeadroomMB(r.reserve)
	rep.HeadroomAfterMB = after.HeadroomMB(r.reserve)
	rep.AdapterBefore = before.AdapterCount
	rep.AdapterAfter = after.AdapterCount
	rep.CLIBefore = before.CLICount
	rep.CLIAfter = after.CLICount
	if err != nil {
		rep.Error = err.Error()
		logReapEvent(r.opts.logPath, r.opts.logMax, "error", rep)
		return err
	}
	logReapEvent(r.opts.logPath, r.opts.logMax, "reap", rep)
	if !r.opts.quiet {
		if r.opts.jsonOut {
			printReapJSON(rep)
		} else {
			fmt.Printf("sched reap: codeg=%d groups=%d active=%d eligible=%d killed=%d sigkilled=%d skipped=%d zombies=%d queued=%d disconnected=%d headroom=%dMB->%dMB adapters=%d->%d dry_run=%v\n",
				rep.CodegPID, rep.Groups, rep.Active, rep.Eligible, rep.Killed, rep.Sigkilled, rep.Skipped,
				rep.Zombies, rep.Queued, rep.Disconnected,
				rep.HeadroomBeforeMB, rep.HeadroomAfterMB, rep.AdapterBefore, rep.AdapterAfter, rep.DryRun)
			for _, a := range rep.Actions {
				tid := ""
				if a.TID > 0 {
					tid = fmt.Sprintf(" tid=%d", a.TID)
				}
				fmt.Printf("  %s pid=%d comm=%s age=%ds uuid=%s%s%s\n",
					a.Signal, a.PID, a.Comm, a.AgeS, a.UUID, tid, reapLeaseSuffix(a.LeaseKey))
			}
			for _, w := range rep.Warnings {
				fmt.Fprintf(os.Stderr, "  warning: %s\n", w)
			}
		}
	}
	return nil
}

func loadLeaseAdapterPIDs() map[int]string {
	out := map[int]string{}
	leases, _, err := sched.OpenStore("").Snapshot()
	if err != nil {
		return out
	}
	for _, l := range leases {
		if l.AdapterPID > 0 {
			out[l.AdapterPID] = l.Key
		}
	}
	return out
}

func logReapEvent(path string, maxBytes int64, event string, rep sched.ReapReport) {
	line := reapLogLine{TS: time.Now().Format(time.RFC3339), Event: event, ReapReport: rep}
	data, err := json.Marshal(line)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sched reap: marshal log: %v\n", err)
		return
	}
	if err := appendRotatingLog(path, maxBytes, data); err != nil {
		fmt.Fprintf(os.Stderr, "sched reap: write log %s: %v\n", path, err)
	}
}

func printReapJSON(rep sched.ReapReport) {
	line := reapLogLine{TS: time.Now().Format(time.RFC3339), Event: "reap", ReapReport: rep}
	data, err := json.Marshal(line)
	if err != nil {
		return
	}
	fmt.Println(string(data))
}

func appendRotatingLog(path string, maxBytes int64, line []byte) error {
	if path == "" {
		return nil
	}
	if maxBytes > 0 {
		if fi, err := os.Stat(path); err == nil && fi.Size() >= maxBytes {
			_ = os.Rename(path, path+".1")
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(line, '\n'))
	return err
}

func reapLeaseSuffix(key string) string {
	if key == "" {
		return ""
	}
	return " lease=" + key
}

func reapIntOr(p *int, def int) int {
	if p != nil {
		return *p
	}
	return def
}

func reapBoolOr(p *bool, def bool) bool {
	if p != nil {
		return *p
	}
	return def
}
