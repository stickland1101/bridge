package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/stickland1101/bridge/internal/sched"
	"github.com/stickland1101/bridge/internal/taskqueue"
)

// normalizeSchedKey 把命令行参数补成完整的 key。
// 以 / 或 . 开头的按目录规则（cwd:<absolute-path>），否则按会话 id（sid:<id>）。
func normalizeSchedKey(k string) string {
	k = strings.TrimSpace(k)
	if strings.Contains(k, ":") {
		return k
	}
	if strings.HasPrefix(k, "/") || strings.HasPrefix(k, ".") || strings.ContainsRune(k, filepath.Separator) {
		// 真实 key 来自 os.Getwd()，一定是绝对路径；相对路径必须先转绝对，
		// 否则 clear/forget 永远匹配不到。
		if abs, err := filepath.Abs(k); err == nil {
			k = abs
		}
		return "cwd:" + filepath.Clean(k)
	}
	return "sid:" + k
}

// cmdSched 是调度器的观察入口。
//
//	bridge sched status            本地水位、策略、租约
//	bridge sched leases            当前租约表
//	bridge sched colab             Colab 租约/准入/冷却（调度模块视图）
//	bridge sched why <key>         解释“这条会话会怎么放”（dry-run，不写租约）
//	bridge sched drain <backend>   排空：停止接新会话（-for 30m -reason ...）
//	bridge sched resume <backend>  取消排空
func cmdSched(args []string) {
	const usage = "用法: bridge sched status|policy|leases|affinity|colab|why <key>|clear <key>|forget <key>|gc|drain <backend>|resume <backend>|reap [-dry-run] [-min-age 300s] [-scope wrapper|tree] [-watch] [-config PATH]|close-zombies [-apply] [-stalled-min-age 6h] [-sample-window 30s]|ibx-shadow register|record|status|exit"
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	sub := args[0]
	if sub == "ibx-shadow" {
		cmdSchedIBXShadow(args[1:])
		return
	}
	if sub == "reap" {
		cmdSchedReap(args[1:])
		return
	}
	if sub == "close-zombies" {
		cmdSchedZombieClose(args[1:])
		return
	}
	fs := flag.NewFlagSet("sched "+sub, flag.ExitOnError)
	cfgPath := fs.String("config", "", "后端配置文件")
	agent := fs.String("agent", "claude", "agent 类型")
	cwd := fs.String("cwd", "", "工作目录")
	pin := fs.String("pin", "", "模拟放置规则：local 或后端名")
	resume := fs.Bool("resume", false, "按恢复会话预测（持久 affinity 生效）")
	noAffinity := fs.Bool("no-affinity", false, "忽略持久 affinity")
	full := fs.Bool("full", false, "显示完整会话 id（affinity 列表默认脱敏）")
	drainFor := fs.Duration("for", 30*time.Minute, "排空时长（drain 子命令）")
	reason := fs.String("reason", "", "排空原因（drain 子命令）")
	jsonOut := fs.Bool("json", false, "policy: 输出 JSON")
	flags, rest := splitFlags(args[1:], "resume", "no-affinity", "full", "json")
	fs.Parse(flags)

	policy, mgr := loadSchedPolicy(&logger{})
	// 生命周期日志 schema：排空/恢复的结构化行走 stderr（stdout 保持人类行）。
	mgr.Lifecyclef = func(l sched.LifecycleLog) { fmt.Fprintln(os.Stderr, l.LogLine()) }
	switch sub {
	case "policy":
		path := strings.TrimSpace(*cfgPath)
		if path == "" {
			path = sched.DefaultPath()
		}
		p, err := sched.LoadPolicy(path)
		if err != nil {
			fmt.Fprintln(os.Stderr, "读取策略失败:", err)
			os.Exit(1)
		}
		dyn := p.EffectiveDynamic()
		if *jsonOut {
			view := p
			view.Dynamic = &dyn
			writeJSON(os.Stdout, map[string]any{"ok": true, "config": path, "policy": view})
			return
		}
		fmt.Printf("policy: %s\n", path)
		fmt.Printf("mode: %s\n", p.Mode)
		fmt.Printf("dynamic: capacity=%d breaker_enabled=%v window=%s min_samples=%d failure_ratio=%.2f cooldown=%s\n",
			dyn.Capacity, dyn.Breaker.IsEnabled(),
			time.Duration(dyn.Breaker.WindowS)*time.Second,
			dyn.Breaker.MinSamples, dyn.Breaker.FailureRatio,
			time.Duration(dyn.Breaker.CooldownS)*time.Second)
	case "colab":
		printSchedColab(*cfgPath, &policy, mgr, *agent, *cwd)
	case "drain":
		if len(rest) != 1 {
			fmt.Fprintln(os.Stderr, usage)
			os.Exit(2)
		}
		backend := rest[0]
		if err := mgr.ColabDrain(backend, *drainFor, *reason); err != nil {
			fmt.Fprintln(os.Stderr, "排空失败:", err)
			os.Exit(1)
		}
		fmt.Printf("已排空 %s：%s 内不再接新会话（%s）\n", backend,
			drainFor.String(), firstNonEmpty(*reason, "manual"))
	case "resume":
		if len(rest) != 1 {
			fmt.Fprintln(os.Stderr, usage)
			os.Exit(2)
		}
		backend := rest[0]
		if err := mgr.ColabResume(backend); err != nil {
			fmt.Fprintln(os.Stderr, "取消排空失败:", err)
			os.Exit(1)
		}
		fmt.Printf("已恢复 %s：允许接新会话\n", backend)
	case "status":
		printSchedStatus(policy, mgr)
	case "leases":
		printSchedLeases(mgr)
	case "affinity":
		printSchedAffinity(mgr, *full)
	case "why":
		if len(rest) != 1 {
			fmt.Fprintln(os.Stderr, usage)
			os.Exit(2)
		}
		key := normalizeSchedKey(rest[0])
		whySched(*cfgPath, &policy, mgr, key, *agent, *cwd, *pin, *resume, *noAffinity)
	case "clear":
		if len(rest) != 1 {
			fmt.Fprintln(os.Stderr, usage)
			os.Exit(2)
		}
		key := normalizeSchedKey(rest[0])
		if !mgr.Has(key) {
			fmt.Fprintln(os.Stderr, "未找到租约或亲和:", key)
			os.Exit(1)
		}
		if err := mgr.Clear(key); err != nil {
			fmt.Fprintln(os.Stderr, "清除租约失败:", err)
			os.Exit(1)
		}
		fmt.Println("已清除（租约+亲和）:", key)
	case "forget":
		if len(rest) != 1 {
			fmt.Fprintln(os.Stderr, usage)
			os.Exit(2)
		}
		key := normalizeSchedKey(rest[0])
		if !mgr.HasAffinity(key) {
			fmt.Fprintln(os.Stderr, "未找到亲和:", key)
			os.Exit(1)
		}
		if err := mgr.ForgetAffinity(key); err != nil {
			fmt.Fprintln(os.Stderr, "清除亲和失败:", err)
			os.Exit(1)
		}
		fmt.Println("已清除亲和:", key)
	case "gc":
		n, err := mgr.Reap()
		if err != nil {
			fmt.Fprintln(os.Stderr, "回收租约失败:", err)
			os.Exit(1)
		}
		na, aerr := mgr.PruneAffinity()
		if aerr != nil {
			fmt.Fprintln(os.Stderr, "回收亲和失败:", aerr)
			os.Exit(1)
		}
		fmt.Printf("回收完成，剩余 %d 条租约，%d 条亲和\n", n, na)
	default:
		fmt.Fprintf(os.Stderr, "未知 sched 子命令: %s\n%s\n", sub, usage)
		os.Exit(2)
	}
}

func printSchedStatus(policy sched.Policy, mgr *sched.Manager) {
	st := mgr.Status()
	u := st.Usage
	cg := u.Cgroup
	fmt.Printf("mode:        %s\n", policy.Mode)
	fmt.Printf("policy:      %s\n", sched.DefaultPath())
	fmt.Printf("leases:      %s\n", mgr.Store.Path())
	if st.AffinityPath != "" {
		fmt.Printf("affinity:    %s (%d 条)\n", st.AffinityPath, len(st.Affinities))
	}
	fmt.Printf("cgroup:      %s\n", orDash(cg.Path))
	if !cg.Readable() {
		// 读不到时整栏都不可信：显示 "-"，绝不显示 0MB（那会让人以为
		// 这个 cgroup 一点内存都没用）。
		fmt.Printf("memory:      current=- working=- high=- max=- headroom=%s（cgroup 读不到，headroom 按宿主内存）\n",
			mbOrDash(st.HeadroomMB))
		fmt.Printf("events:      high=- max=- oom_kill=-\n")
		fmt.Printf("pressure:    some10=- full10=-\n")
		fmt.Printf("cgroup note: %s\n", cg.Unknown)
	} else {
		if cg.Note != "" {
			fmt.Printf("cgroup note: %s\n", cg.Note)
		}
		fmt.Printf("memory:      current=%dMB working=%dMB high=%s max=%s headroom=%s\n",
			cg.CurrentMB, cg.WorkingMB, mbOrUnset(cg.HighMB), mbOrUnset(cg.MaxMB), mbOrDash(st.HeadroomMB))
		fmt.Printf("events:      high=%d max=%d oom_kill=%d\n", cg.HighEvents, cg.MaxEvents, cg.OOMKills)
		fmt.Printf("pressure:    some10=%.2f%% full10=%.2f%%\n", cg.PressureSome10, cg.PressureFull10)
	}
	fmt.Printf("host:        mem_avail=%dMB load1=%.2f cpu=%d\n", u.MemAvailMB, u.Load1, u.CPU)
	fmt.Printf("local procs: agents=%d(%dMB) adapters=%d(%dMB) filter=%s\n",
		u.CLICount, u.CLIMB, u.AdapterCount, u.AdapterMB, orDash(u.ScanFilter))
	if u.ScanErr != "" {
		fmt.Printf("procs note:  %s\n", u.ScanErr)
	}
	fmt.Printf("budget:      max_local_cli=%d reserve=%dMB safety=%dMB adapter_cap=memory-only (max_local_adapters=%d ignored)\n",
		policy.Local.MaxLocalCLI, policy.Local.MemReserveMB, policy.Local.SafetyMB, policy.Local.MaxLocalAdapters)
	ad := st.Admission
	fmt.Printf("admission:   enabled=%v ledger=%dMB plateau_adapters=%d projected=%s tokens=%.2f/%d gate=%dMB reserve=%dMB fallback=%d\n",
		ad.Enabled, ad.LedgerMB, ad.PlateauAdapters, mbOrDash(ad.ProjectedMB),
		ad.Tokens, ad.WakeBurst, ad.GateMB, ad.ReserveMB, ad.Fallback)
	fmt.Printf("queue:       waiting=%s path=%s\n", schedQueueLen(), taskqueue.DefaultPath())
	fmt.Printf("agents:      ")
	keys := make([]string, 0, len(policy.Agents))
	for k := range policy.Agents {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for i, k := range keys {
		if i > 0 {
			fmt.Print("; ")
		}
		a := policy.Agents[k]
		fmt.Printf("%s(home=%s spill=%s remote=%s)", k, a.Home, a.Spill, a.RemoteMode)
	}
	fmt.Println()
	fmt.Printf("leases live: %d\n", len(st.Leases))
	cp := policy.Colab
	fmt.Printf("colab:       enabled=%v require_lease=%v drain_before=%s min_remaining=%s rotation_lead=%s reserve=%d load/cpu=%.2f mem<=%.0f%% fail=%d/%s affinity=%s\n",
		cp.IsEnabled(), cp.RequiresLease(), time.Duration(cp.DrainBeforeS)*time.Second,
		time.Duration(cp.MinRemainingS)*time.Second, time.Duration(cp.RotationLeadS)*time.Second,
		cp.Reserved(), cp.MaxLoadPerCPU,
		cp.MaxMemUsedPct, cp.FailureThreshold,
		time.Duration(cp.FailureCooldownS)*time.Second, cp.AffinityScope)
	if mgr.Colab != nil {
		fmt.Printf("colab state: lease=%s control=%s health=%s\n",
			mgr.Colab.LeasePath, mgr.Colab.ControlPath, mgr.Colab.HealthPath)
		for _, l := range mgr.Colab.ColabLeases() {
			fmt.Printf("  lease %-10s id=%-14s status=%-8s role=%-6s draining=%v expires=%s wait_reason=%s\n",
				l.Backend, orDash(l.ID), orDash(l.Status), orDash(l.Role), l.Draining, expiryText(l.ExpiresAt, time.Now()),
				colabLeaseWaitReason(l, mgr.Colab.Control[l.Backend], mgr.Colab.Health[l.Backend], time.Now(), cp.MinRemainingS))
		}
		for name, ctl := range mgr.Colab.Control {
			if ctl.DrainUntil > time.Now().Unix() {
				fmt.Printf("  drain %-10s until=%s reason=%s\n",
					name, time.Unix(ctl.DrainUntil, 0).Format(time.RFC3339), orDash(ctl.Reason))
			}
		}
		for name, h := range mgr.Colab.Health {
			if h.CooldownUntil > time.Now().Unix() || h.ConsecutiveFailures > 0 {
				fmt.Printf("  health %-9s failures=%d cooldown=%s err=%s\n",
					name, h.ConsecutiveFailures,
					expiryText(h.CooldownUntil, time.Now()), orDash(h.LastError))
			}
		}
	}
}

// schedQueueLen is an observation, not a queue maintenance operation.
func schedQueueLen() string {
	tickets, err := taskqueue.Open(taskqueue.DefaultPath()).Snapshot()
	if errors.Is(err, os.ErrNotExist) {
		return "No Data"
	}
	if err != nil {
		return "Error"
	}
	return fmt.Sprint(len(tickets))
}

func printSchedLeases(mgr *sched.Manager) {
	list, _, err := mgr.Store.Snapshot()
	if err != nil {
		fmt.Fprintln(os.Stderr, "读取租约失败:", err)
		os.Exit(1)
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "KEY\tAGENT\tMODE\tBACKEND\tPID\tADAPTER\tAGE\tEST_LOCAL\tEST_REMOTE\tSESSION")
	now := time.Now().Unix()
	for _, l := range list {
		sess := "-"
		if l.SessionID != "" {
			sess = truncateID(l.SessionID)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%d\t%d\t%s\t%dMB\t%dMB\t%s\n",
			l.Key, l.Agent, l.Mode, l.Backend, l.PID, l.AdapterPID,
			time.Duration(now-l.CreatedAt)*time.Second, l.EstLocalMB, l.EstRemoteMB, sess)
	}
	w.Flush()
}

func printSchedAffinity(mgr *sched.Manager, full bool) {
	list, err := mgr.Affinity.List()
	if err != nil {
		fmt.Fprintln(os.Stderr, "读取亲和失败:", err)
		os.Exit(1)
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "KEY\tAGENT\tBACKEND\tCWD\tAGE\tUPDATED\tSESSION")
	now := time.Now().Unix()
	for _, a := range list {
		age := time.Duration(now-a.CreatedAt) * time.Second
		updated := time.Duration(now-a.UpdatedAt) * time.Second
		key := a.Key
		if !full {
			key = redactSchedKey(key)
		}
		sess := "-"
		// SessionID 在 v1 不写；将来写入了也默认脱敏。
		if a.SessionID != "" {
			sess = truncateID(a.SessionID)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", key, a.Agent, a.Backend, a.Cwd, age, updated, sess)
	}
	w.Flush()
}

// redactSchedKey 隐藏 sid: 的完整 id：它与可推导的 command id 组合后接近凭据。
func redactSchedKey(key string) string {
	if id := strings.TrimPrefix(key, "sid:"); id != key {
		return "sid:" + truncateID(id)
	}
	return key
}

func truncateID(id string) string {
	if len(id) <= 8 {
		if len(id) <= 2 {
			return "…"
		}
		return id[:len(id)/2] + "…"
	}
	return id[:8] + "…"
}

func whySched(cfgPath string, policy *sched.Policy, mgr *sched.Manager, key, agent, cwd, pin string, resume, noAffinity bool) {
	rt := mustRouter(cfgPath)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if cwd == "" {
		var err error
		cwd, err = os.Getwd()
		if err != nil {
			// 取不到 cwd 时不静默留空：Decide 会拿空 Cwd 算亲和键，
			// 排障时看起来像"用户没传 cwd"，必须记一笔。
			fmt.Fprintf(os.Stderr, "sched why: 取当前目录失败：%v（cwd 留空）\n", err)
		}
	}
	// dry-run：强制 observe，Decide 只预测不写租约。
	mgr.Policy.Mode = sched.ModeObserve
	cands := buildSchedCandidates(ctx, rt, agent, mgr)
	d, err := mgr.Decide(sched.Request{
		Key:                key,
		Agent:              agent,
		Cwd:                cwd,
		Pin:                pin,
		RemoteCapable:      remoteCapable(ctx, rt, agent),
		Candidates:         cands,
		ConfiguredBackends: configuredBackends(rt),
		Resume:             resume,
		IgnoreAffinity:     noAffinity,
		EstRemoteMB:        policy.RemoteCost(agent),
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "决策失败:", err)
		os.Exit(1)
	}
	fmt.Printf("key:        %s\n", key)
	fmt.Printf("agent:      %s (class=%s)\n", agent, sched.Class(agent))
	fmt.Printf("pin:        %q\n", pin)
	fmt.Printf("resume:     %v\n", resume)
	if a, ok := mgr.AffinityFor(key); ok && !noAffinity {
		fmt.Printf("affinity:   %s (agent=%s runtime=%s updated=%d)\n",
			a.Backend, a.Agent, orDash(a.RuntimeID), a.UpdatedAt)
	} else {
		fmt.Printf("affinity:   -\n")
	}
	fmt.Printf("would be:   %s / %s\n", d.PredictedMode, d.PredictedBackend)
	fmt.Printf("reason:     %s\n", strings.TrimPrefix(d.Reason, "observe: "))
	waitCode := waitReasonOrOK(d.WaitReason)
	fmt.Printf("wait_reason: %s（%s）\n", waitCode, sched.WaitReasonText(waitCode))
	fmt.Printf("wait:       %s（原因：%s）\n", mgr.WaitFor(d), waitCode)
	fmt.Printf("local:      headroom=%s cli=%d adapters=%d working=%s\n",
		mbOrDash(d.LocalHeadroomMB), d.LocalCLICount, d.LocalAdapters,
		workingMBText(d.LocalWorkingMB, d.LocalWorkingKnown))
	if len(d.Ordered) > 0 {
		fmt.Printf("remote order: %v\n", d.Ordered)
	}
	if len(d.Rejected) > 0 {
		names := make([]string, 0, len(d.Rejected))
		for name := range d.Rejected {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			fmt.Printf("rejected %-12s %s code=%s\n", name, d.Rejected[name], orDash(d.RejectedCode[name]))
		}
	}
	for _, c := range cands {
		line := fmt.Sprintf("backend %-12s ok=%v sessions=%d/%d mem_avail=%dMB working=%s high=%s max=%s load=%.2f cpu=%d can_%s=%v kind=%s",
			c.Name, c.Healthy, c.Sessions, c.MaxSessions, c.MemAvailMB,
			workingMBText(c.MemWorkingMB, c.CgroupKnown),
			cgroupLimitText(c.MemHighMB, c.CgroupKnown), cgroupLimitText(c.MemMaxMB, c.CgroupKnown),
			c.Load1, c.CPU, sched.Class(agent), c.CanAgent, orDash(c.Kind))
		if code, ok := d.RejectedCode[c.Name]; ok && code != "" {
			line += " wait=" + code
		}
		fmt.Println(line)
		if c.IsLeasedRuntime() {
			adm := mgr.ColabAdmission(c, time.Now())
			fmt.Printf("        %s runtime=%s id=%s lease=%s expires=%s remaining=%s admit=%v reason=%s wait_reason=%s\n",
				c.LeaseKind(), orDash(c.RuntimeKind), orDash(c.RuntimeID), orDash(c.LeaseStatus),
				expiryText(c.LeaseExpiresAt, time.Now()), remainingText(adm.RemainingS),
				adm.Admitted, adm.Reason, waitReasonOrOK(adm.Code))
			// 广义成本派发（P3-H2，影子）对照：新旧两套分数 + 成本分项。
			// 即使开关未开也打印（前缀 shadow-off），仅观测，不影响决策。
			cb, enabled := mgr.CostBreakdownFor(c, time.Now())
			fmt.Printf("        cost[%s]: old_score=%.4f new_score=%.4f hazard=%.5f/min eff_min=%.2f tau=%.2f queue=%.3f hazard_pen=%.2f cold=%.2f pack=%.2f tier_w=%.2f(%s) provider_w=%.2f guardrail=%v age=%.1fm slots=%d\n",
				shadowTag(enabled), cb.OldScore, cb.Score, cb.HazardPerMin, cb.ExpectedEffectiveMin,
				cb.TauCost, cb.QueueCost, cb.HazardPenalty, cb.ColdStartPenalty, cb.PackReward,
				cb.TierWeight, orDash(c.Tier), cb.ProviderWeight, cb.Guardrailed, cb.AgeMin, cb.Slots)
		} else if c.IsResidentRuntime() {
			// resident：健康/负载/内存/槽位归一化结论（不裸露原始探活错误）。
			fmt.Printf("        %s\n", mgr.ResidentWhy(c, policy.RemoteCost(agent)))
		}
	}
}

// shadowTag 标记 sched why 里广义成本打分的影子状态：开=影子开关生效
// （floor.include_leased_pools=true），关=仅预览、不影响现行排序。
func shadowTag(enabled bool) string {
	if enabled {
		return "shadow"
	}
	return "shadow-off"
}

// printSchedColab 是 Colab 调度模块的运维视图：租约、准入、排空、冷却。
func printSchedColab(cfgPath string, policy *sched.Policy, mgr *sched.Manager, agent, cwd string) {
	rt := mustRouter(cfgPath)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cp := policy.Colab
	fmt.Printf("policy:     enabled=%v require_lease=%v drain_before=%s min_remaining=%s reserve=%d\n",
		cp.IsEnabled(), cp.RequiresLease(), time.Duration(cp.DrainBeforeS)*time.Second,
		time.Duration(cp.MinRemainingS)*time.Second, cp.Reserved())
	fmt.Printf("            load/cpu<=%.2f mem<=%.0f%% fail=%d cooldown=%s affinity=%s\n",
		cp.MaxLoadPerCPU, cp.MaxMemUsedPct, cp.FailureThreshold,
		time.Duration(cp.FailureCooldownS)*time.Second, cp.AffinityScope)
	if mgr.Colab != nil {
		fmt.Printf("state:      lease=%s\n            control=%s\n            health=%s\n",
			mgr.Colab.LeasePath, mgr.Colab.ControlPath, mgr.Colab.HealthPath)
	}

	cands := buildSchedCandidates(ctx, rt, agent, mgr)
	now := time.Now()
	if mgr.Colab != nil {
		rot := mgr.Colab.RotationView(now, cp.RotationLeadS)
		if rot.Active != nil {
			fmt.Printf("rotation:   active=%s role=%s draining=%v expires=%s\n",
				rot.Active.Backend, orDash(rot.Active.Role), rot.Active.Draining,
				expiryText(rot.Active.ExpiresAt, now))
		}
		if rot.Warm != nil {
			fmt.Printf("rotation:   warm=%s role=%s status=%s ready=%v expires=%s\n",
				rot.Warm.Backend, orDash(rot.Warm.Role), orDash(rot.Warm.Status),
				rot.WarmReady(now), expiryText(rot.Warm.ExpiresAt, now))
		} else if rot.WarmExpected {
			fmt.Printf("rotation:   warm=拉起中（active 剩余 < %s，文件里暂无 warm）\n",
				time.Duration(cp.RotationLeadS)*time.Second)
		}
	}
	found := false
	for _, c := range cands {
		if !c.IsColab() {
			continue
		}
		found = true
		adm := mgr.ColabAdmission(c, now)
		fmt.Printf("backend %-10s healthy=%v runtime=%s id=%s accelerator=%s\n",
			c.Name, c.Healthy, orDash(c.RuntimeKind), orDash(c.RuntimeID), orDash(c.Accelerator))
		fmt.Printf("  lease:    status=%s expires=%s remaining=%s\n",
			orDash(firstNonEmpty(adm.Lease.Status, c.LeaseStatus)),
			expiryText(nonZero(adm.Lease.ExpiresAt, c.LeaseExpiresAt), now),
			remainingText(adm.RemainingS))
		fmt.Printf("  capacity: sessions=%d/%d load=%.2f cpu=%d mem=%d/%dMB\n",
			c.Sessions, c.MaxSessions, c.Load1, c.CPU, c.MemAvailMB, c.MemTotalMB)
		fmt.Printf("  admit:    %v reason=%s wait_reason=%s\n", adm.Admitted, adm.Reason, waitReasonOrOK(adm.Code))
		if adm.Drain.DrainUntil > now.Unix() {
			fmt.Printf("  drain:    until=%s reason=%s\n",
				time.Unix(adm.Drain.DrainUntil, 0).Format(time.RFC3339), orDash(adm.Drain.Reason))
		}
		if adm.Health.ConsecutiveFailures > 0 {
			fmt.Printf("  health:   failures=%d cooldown=%s err=%s\n",
				adm.Health.ConsecutiveFailures, expiryText(adm.Health.CooldownUntil, now),
				orDash(adm.Health.LastError))
		}
	}
	if !found {
		fmt.Println("没有已挂载的 Colab 执行端（relay/lease 未在线）")
	}

	// 即使执行端离线，也把 admin 发布的租约和排空开关列出来，排障时能区分
	// “引擎没挂上”和“租约停了”。
	if mgr.Colab != nil {
		for _, l := range mgr.Colab.ColabLeases() {
			fmt.Printf("lease %-10s id=%s status=%s role=%s draining=%v endpoint=%s expires=%s\n",
				l.Backend, orDash(l.ID), orDash(l.Status), orDash(l.Role), l.Draining, orDash(l.Endpoint),
				expiryText(l.ExpiresAt, now))
		}
		for name, ctl := range mgr.Colab.Control {
			if ctl.DrainUntil > now.Unix() {
				fmt.Printf("drain %-10s until=%s reason=%s\n", name,
					time.Unix(ctl.DrainUntil, 0).Format(time.RFC3339), orDash(ctl.Reason))
			}
		}
	}
}

func orDash(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "-"
	}
	return s
}

// waitReasonOrOK 把空原因码显示成 ok（不排队的决策 WaitReason 为 ""）。
func waitReasonOrOK(code string) string {
	if strings.TrimSpace(code) == "" {
		return sched.WaitReasonOK
	}
	return code
}

// colabLeaseWaitReason 从租约/排空/冷却快照推导 wait_reason（status 视图
// 不做探测，只读已落盘的状态；检查顺序与 ColabAdmission 一致）。
func colabLeaseWaitReason(l sched.ColabLease, ctl sched.ColabControl, h sched.ColabHealth, now time.Time, minRemainingS int) string {
	status := strings.ToLower(strings.TrimSpace(l.Status))
	if status == "" {
		return sched.WaitReasonLeaseUnknown
	}
	if status != "active" {
		return sched.WaitReasonLeaseExpired
	}
	if l.Degraded {
		return sched.WaitReasonLeaseDegraded
	}
	if l.Draining {
		return sched.WaitReasonLeaseDraining
	}
	if l.ExpiresAt > 0 {
		if remain := l.ExpiresAt - now.Unix(); remain <= 0 {
			return sched.WaitReasonLeaseExpired
		} else if remain < int64(minRemainingS) {
			return sched.WaitReasonLeaseExpiring
		}
	}
	if ctl.DrainUntil > now.Unix() {
		return sched.WaitReasonLeaseDraining
	}
	if h.CooldownUntil > now.Unix() {
		return sched.WaitReasonCooldown
	}
	return sched.WaitReasonOK
}

// mbOrDash 把余量数字渲染成显示串：-1 表示"未知/没有约束"，显示 "-"，
// 不能显示成 -1MB 或 0MB。
func mbOrDash(mb int64) string {
	if mb < 0 {
		return "-"
	}
	return fmt.Sprintf("%dMB", mb)
}

// mbOrUnset 渲染 cgroup 的 high/max：0 表示内核里是 "max"（未设上限），
// 显示 "max" 而不是 "0MB"，避免被读成"上限为 0"。
func mbOrUnset(mb int64) string {
	if mb <= 0 {
		return "max"
	}
	return fmt.Sprintf("%dMB", mb)
}

// workingMBText 渲染 cgroup 工作集。known=false 表示读不到（执行端 cgroup
// 解析失败/旧执行端不报），显示 "-" 而不是 0MB。
func workingMBText(mb int64, known bool) string {
	if !known {
		return "-"
	}
	return fmt.Sprintf("%dMB", mb)
}

// cgroupLimitText 渲染执行端的 high/max。读不到显示 "-"；读到但为 0
// 表示内核里是 "max"（执行端没设限），显示 "max" 而不是 "0MB"。
func cgroupLimitText(mb int64, known bool) string {
	if !known {
		return "-"
	}
	return mbOrUnset(mb)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func nonZero(vals ...int64) int64 {
	for _, v := range vals {
		if v > 0 {
			return v
		}
	}
	return 0
}

func expiryText(ts int64, now time.Time) string {
	if ts <= 0 {
		return "none"
	}
	at := time.Unix(ts, 0).Format("2006-01-02T15:04:05")
	left := ts - now.Unix()
	if left <= 0 {
		return at + "（已过期）"
	}
	return at + "（剩 " + remainingText(left) + "）"
}

func remainingText(sec int64) string {
	if sec < 0 {
		return "unknown"
	}
	return (time.Duration(sec) * time.Second).Round(time.Second).String()
}
