package main

// executor 子命令是"执行端接入"的唯一入口。
//
//	bridge executor ls                     已接入的执行端（策略 / 配置 / 漂移）
//	bridge executor show <name>            单个执行端的策略推导结果（含 relay 命令）
//	bridge executor apply [-name N] [-dry-run]
//	                                       把策略同步进 backends.json / sched.json
//	bridge executor check                  比对策略与配置，有漂移则退出码 1
//	bridge executor relay [-name colab] [-all] [-control FILE] [-status FILE] [-print]
//	                                       用策略参数起 relay（token 实时读）；-all 单进程托管全部 group
//	bridge executor onboard -provider <p> -name <n> [-backend-port][-relay-port][-dry-run]
//	                                       随接随用：生成 resident 策略/token 并渲染注册路由与 bootstrap 包
//	bridge executor offboard -name <n> [-dry-run]
//	                                       摘除：排空→等会话迁移→注销后端/relay 组→吊销 token
//
// 边界：策略文件由执行端侧（如 colab-lab）写，bridge 只负责把它变成控制面的
// backends.json / sched.json / relay 参数。执行端不需要知道这些文件的存在。

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/execstate"
	"github.com/stickland1101/bridge/internal/executor"
	"github.com/stickland1101/bridge/internal/relayctl"
	"github.com/stickland1101/bridge/internal/stateowner"
)

func cmdExecutor(args []string) {
	const usage = "用法: bridge executor ls|show <name>|apply|check|relay|onboard|offboard [-dir DIR] [-name NAME] [-provider P] [-lease-file FILE] [-backend-port N] [-relay-port N] [-all] [-control FILE] [-status FILE] [-dry-run] [-no-mode] [-print] [-json]"
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	sub := args[0]
	fs := flag.NewFlagSet("executor "+sub, flag.ExitOnError)
	dir := fs.String("dir", "", "策略目录（默认 ~/.config/bridge/executors）")
	name := fs.String("name", "", "只处理这一份策略")
	backendsPath := fs.String("config", "", "backends.json 路径")
	schedPath := fs.String("sched", "", "sched.json 路径")
	dryRun := fs.Bool("dry-run", false, "只报告，不写文件")
	noMode := fs.Bool("no-mode", false, "不补 sched.json 的 mode")
	printOnly := fs.Bool("print", false, "只打印 relay 参数，不启动")
	ifIdle := fs.Bool("if-idle", false, "端口已在监听就安静退出 0（cron 用：没坏就不动）")
	allGroups := fs.Bool("all", false, "一个进程启动全部 relay group（每条 listen.relay 一条注册入口）")
	controlPath := fs.String("control", relayctl.DefaultControlPath(), "relay group 控制文件（面板写入，relay 读取）")
	statusPath := fs.String("status", relayctl.DefaultStatusPath(), "relay group 状态文件（relay 写入，面板读取）")
	bridgeDB := fs.String("bridge-db", bridgedb.WriteConfiguredPath("relay"), "统一 DB 路径（phase 1 可选镜像；空表示关闭，JSON 仍是权威）")
	bridgeDBSocket := fs.String("bridge-db-socket", os.Getenv(stateowner.SocketEnv), "单写者 Unix socket（非空则不直连 SQLite；JSON 仍是权威）")
	maxConns := fs.Int("max-conns", 0, "每个后端端口的并发连接上限（0=不设上限）")
	policyRefresh := fs.Duration("policy-refresh", 2*time.Second, "策略目录重扫间隔；0 只在启动与注册时扫")
	eventsPath := fs.String("executor-events", execstate.DefaultEventsPath(), "执行端死亡事件流（JSONL，异常断开时追加）")
	deadPath := fs.String("executor-dead", execstate.DefaultDeadPath(), "执行端死亡标记文件（relay 写，sched 读）")
	jsonOut := fs.Bool("json", false, "JSON 输出")
	// onboard/offboard 专用旗标（定义在共用 FlagSet 上，其它子命令忽略）。
	obProvider := fs.String("provider", "", "onboard: 厂商/供应商名（如 prized、instabox）")
	obLeaseFile := fs.String("lease-file", "", "onboard: 租约文件；给了就生成 kind=leased 策略（如 InstaBox）")
	obBackendPort := fs.Int("backend-port", 0, "onboard: relay 后端端口（0 按厂商默认/顺延分配）")
	obRelayPort := fs.Int("relay-port", 0, "onboard: relay 监听端口（0 按厂商默认/顺延分配）")
	obTokenFile := fs.String("token-file", "", "onboard: token 文件路径（默认 ~/.config/bridge/<name>.token）")
	obRelayHost := fs.String("relay-host", "", "onboard: 执行端 -connect 主机名（默认 code.stickland.top）")
	obRoots := fs.String("roots", "", "onboard: roots 逗号分隔（默认 /work,/tmp）")
	obAgents := fs.String("agents", "", "onboard: agents 逗号分隔（默认按厂商）")
	obMaxConcurrent := fs.Int("max-concurrent", 0, "onboard: 并发/会话上限（0=不设上限）")
	obPriority := fs.Int("priority", 0, "onboard: 优先级（默认 100）")
	obProfile := fs.String("profile", "", "onboard: bootstrap profile（vm-systemd|kernel-blocking|docker|windows，默认 vm-systemd）")
	obPiVersion := fs.String("pi-version", "", "onboard: bootstrap 的 pi 版本")
	obArtifacts := fs.String("artifacts-manifest", "", "onboard: bootstrap 的 artifacts 清单")
	obProvisioner := fs.String("provisioner", "", "onboard: provisioner 元数据")
	obInstanceID := fs.String("instance-id", "", "onboard: instance_id 元数据")
	obRegion := fs.String("region", "", "onboard: 区域（状态 schema region）")
	obSize := fs.String("size", "", "onboard: 规格（状态 schema size）")
	obTimeout := fs.Duration("timeout", 5*time.Minute, "offboard: 排空等待上限（超时强制摘除）")
	tunnelFlags := addTunnelTuningFlags(fs)
	fs.Parse(args[1:])

	polDir := *dir
	if polDir == "" {
		polDir = executor.DefaultDir()
	}
	opts := executor.Options{
		BackendsPath: *backendsPath,
		SchedPath:    *schedPath,
		DryRun:       *dryRun,
		NoMode:       *noMode,
	}

	// onboard/offboard 在 loadPolicies 之前分流：onboard 造新策略、offboard
	// 按名读单份，都不该被「目录里至少要有一份策略」的前置检查挡住。
	switch sub {
	case "onboard":
		o := executor.OnboardOptions{
			Provider: *obProvider, Name: *name, LeaseFile: *obLeaseFile,
			BackendPort: *obBackendPort, RelayPort: *obRelayPort,
			TokenFile: *obTokenFile, RelayHost: *obRelayHost,
			Roots: splitComma(*obRoots), Agents: splitComma(*obAgents),
			MaxConcurrent: *obMaxConcurrent, Priority: *obPriority,
			Bootstrap:   executor.Bootstrap{Profile: *obProfile, PiVersion: *obPiVersion, ArtifactsManifest: *obArtifacts},
			Provisioner: *obProvisioner, InstanceID: *obInstanceID, Region: *obRegion, Size: *obSize,
		}
		runExecutorOnboard(polDir, opts, o, *jsonOut)
		return
	case "offboard":
		runExecutorOffboard(polDir, opts, *name, *controlPath, *obTimeout, *jsonOut)
		return
	}

	pols, err := loadPolicies(polDir, *name)
	if err != nil {
		fmt.Fprintf(os.Stderr, "读取策略失败: %v\n", err)
		os.Exit(1)
	}

	switch sub {
	case "ls":
		printExecutorList(pols, opts, *jsonOut)
	case "show":
		if len(pols) != 1 {
			fmt.Fprintf(os.Stderr, "show 需要唯一一份策略（可用 -name 指定），当前 %d 份\n", len(pols))
			os.Exit(2)
		}
		printExecutorShow(pols[0], opts)
	case "apply":
		results, err := executor.Apply(pols, opts)
		if err != nil {
			fmt.Fprintf(os.Stderr, "apply 失败: %v\n", err)
			os.Exit(1)
		}
		printApplyResults(results, *dryRun, *jsonOut)
	case "check":
		drift, err := executor.Check(pols, opts)
		if err != nil {
			fmt.Fprintf(os.Stderr, "check 失败: %v\n", err)
			os.Exit(1)
		}
		if *jsonOut {
			_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"drift": drift, "ok": len(drift) == 0})
		} else if len(drift) == 0 {
			fmt.Printf("配置与策略一致（%d 个执行端）\n", len(pols))
		} else {
			fmt.Println("配置已漂移（执行 bridge executor apply 修复）：")
			for _, d := range drift {
				fmt.Println("  -", d)
			}
		}
		if len(drift) > 0 {
			os.Exit(1)
		}
	case "relay":
		// relay 是“一个进程、多个 backend”，也可以是“一个进程、多个 group”：
		// 每个 listen.relay 端口是一条独立隧道入口，有自己的 token 与后端集合。
		// -all 一次启动全部 group；-name 仍只启动该执行端所在的那一条。
		all, err := executor.LoadDir(polDir)
		if err != nil {
			fmt.Fprintln(os.Stderr, "读取策略失败:", err)
			os.Exit(1)
		}
		ports := executor.RelayPorts(all)
		if len(ports) == 0 {
			fmt.Fprintf(os.Stderr, "%s 下没有带 listen.relay 的策略\n", polDir)
			os.Exit(2)
		}

		selected := all
		if !*allGroups {
			relayPort := 0
			switch {
			case len(ports) == 1:
				// 所有执行端共用一条隧道：默认就用它（多账号最常见的情形）
				relayPort = ports[0]
			case len(pols) == 1:
				relayPort = pols[0].Listen.Relay
			default:
				fmt.Fprintf(os.Stderr, "有多条隧道入口，用 -name 指定一个执行端或用 -all 启动全部：%v\n", ports)
				os.Exit(2)
			}
			if relayPort == 0 {
				fmt.Fprintln(os.Stderr, "选中的策略没有可用的 listen.relay")
				os.Exit(2)
			}
			selected = executor.RelayGroup(all, relayPort)
			ports = []int{relayPort}
		}

		if *printOnly {
			for _, port := range ports {
				argv, err := executor.RelayArgsFor(executor.RelayGroup(all, port))
				if err != nil {
					fmt.Fprintln(os.Stderr, "拼 relay 参数失败:", err)
					os.Exit(1)
				}
				fmt.Println(strings.Join(argv, " "))
			}
			return
		}
		if *ifIdle && allPortsListening(ports) {
			// 已经是活的：不动它。cron 每分钟跑一次，不能每次都重启。
			fmt.Printf("%v 已在监听（%d 个 group），跳过\n", ports, len(ports))
			return
		}
		// 直接进多 group 主循环：参数全部来自策略，命令行里不再有端口/密钥。
		runRelayGroups(selected, relayGroupOptions{
			PolicyDir:      polDir,
			ControlPath:    *controlPath,
			StatusPath:     *statusPath,
			BridgeDBPath:   *bridgeDB,
			BridgeDBSocket: *bridgeDBSocket,
			MaxConns:       *maxConns,
			PolicyRefresh:  *policyRefresh,
			EventsPath:     *eventsPath,
			DeadPath:       *deadPath,
			Tunnel:         tunnelFlags.options(),
		})
	default:
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
}

// loadPolicies 读取策略；-name 时只读那一份（便于灰度接入单个执行端）。
func loadPolicies(dir, name string) ([]executor.Policy, error) {
	if name != "" {
		p, err := executor.Load(filepath.Join(dir, name+".json"))
		if err != nil {
			return nil, err
		}
		return []executor.Policy{p}, nil
	}
	pols, err := executor.LoadDir(dir)
	if err != nil {
		return nil, err
	}
	if len(pols) == 0 {
		return nil, fmt.Errorf("%s 下没有 *.json 策略", dir)
	}
	return pols, nil
}

func printExecutorList(pols []executor.Policy, opts executor.Options, jsonOut bool) {
	drift, driftErr := executor.Check(pols, opts)
	driftSet := map[string]bool{}
	for _, d := range drift {
		if i := strings.Index(d, ":"); i > 0 {
			driftSet[d[:i]] = true
		}
	}
	if jsonOut {
		type row struct {
			executor.Policy
			Drift bool   `json:"drift"`
			Error string `json:"error,omitempty"`
		}
		rows := make([]row, 0, len(pols))
		for _, p := range pols {
			r := row{Policy: p, Drift: driftSet[p.Name]}
			if driftErr != nil {
				r.Error = driftErr.Error()
			}
			rows = append(rows, r)
		}
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"executors": rows})
		return
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "名字\t类型\t后端地址\trelay 监听\t会话\t密钥\t配置")
	for _, p := range pols {
		state := "已同步"
		if driftSet[p.Name] {
			state = "漂移"
		}
		if driftErr != nil {
			state = "未知"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%d 字符\t%s\n",
			p.Name, kindLabel(p), p.BackendURL(), p.RelayListen(),
			p.MaxConcurrent, p.SecretLen(), state)
	}
	tw.Flush()
	if driftErr != nil {
		fmt.Fprintf(os.Stderr, "（无法比对配置：%v）\n", driftErr)
	}
	for _, d := range drift {
		fmt.Println("  漂移:", d)
	}
}

func kindLabel(p executor.Policy) string {
	if p.IsLeasedRuntime() {
		return p.Kind
	}
	if p.Provider != "" {
		return "常驻/" + p.Provider
	}
	return "常驻"
}

func printExecutorShow(p executor.Policy, opts executor.Options) {
	opts.DryRun = true
	changes, checkErr := executor.Check([]executor.Policy{p}, opts)
	fmt.Printf("策略    %s/%s.json\n", executor.DefaultDir(), p.Name)
	fmt.Printf("类型    %s\n", kindLabel(p))
	if p.Provider != "" {
		fmt.Printf("厂商    %s（register 路径按此推导）\n", p.Provider)
	}
	if rp := p.RegisterPath(); rp != executor.DefaultRegisterPath {
		fmt.Printf("注册    %s\n", rp)
	}
	if p.Bootstrap.Profile != "" {
		fmt.Printf("启动包  profile=%s pi_version=%s artifacts=%s\n", p.Bootstrap.Profile, p.Bootstrap.PiVersion, p.Bootstrap.ArtifactsManifest)
	}
	fmt.Printf("后端    %s（backends.json 里的 url）\n", p.EffectiveBackendURL())
	if p.ProxyURL() != "" {
		fmt.Printf("代理    %s（colab_proxy :19000，直连回退 %s）\n", p.ProxyURL(), p.BackendURL())
	}
	fmt.Printf("relay   -listen %s -backend %s\n", p.RelayListen(), p.RelayBackendArg())
	if p.IsColab() {
		fmt.Printf("轮转    relay 同时挂：%s\n", strings.Join(executor.ColabRelayBackendArgs(), " "))
	}
	fmt.Printf("密钥    %s（%d 字符）\n", p.TokenFile, p.SecretLen())
	if p.LeaseFile != "" {
		fmt.Printf("租约    %s\n", p.LeaseFile)
	}
	if p.Tunnel != "" {
		fmt.Printf("隧道    %s（执行端自己拨）\n", p.Tunnel)
	}
	if len(p.Roots) > 0 {
		fmt.Printf("根目录  %s\n", strings.Join(p.Roots, ", "))
	}
	if p.Sessions.Max > 0 {
		fmt.Printf("会话    max=%d idle=%s（须与执行端 -max-sessions 一致）\n", p.Sessions.Max, p.Sessions.Idle)
	}
	if len(p.Sched) > 0 {
		raw, _ := json.Marshal(p.Sched)
		fmt.Printf("调度    %s（写入 sched.json 的 colab 段）\n", raw)
	}
	fmt.Printf("启动    bridge %s\n", strings.Join(p.RelayArgs(), " "))
	if checkErr != nil {
		// Check 出错时 changes 为 nil：绝不能把"比对失败"报成"已同步"。
		fmt.Printf("配置    无法比对：%v\n", checkErr)
		return
	}
	if len(changes) == 0 {
		fmt.Println("配置    已同步")
		return
	}
	fmt.Println("配置    待同步：")
	for _, c := range changes {
		fmt.Println("  -", c)
	}
}

func printApplyResults(results []executor.Result, dryRun, jsonOut bool) {
	if jsonOut {
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"dry_run": dryRun, "results": results})
		return
	}
	changed := 0
	for _, r := range results {
		if !r.Changed {
			if !dryRun {
				fmt.Printf("%-10s 无变化\n", r.Name)
			}
			continue
		}
		changed++
		verb := "已更新"
		if dryRun {
			verb = "将更新"
		}
		fmt.Printf("%-10s %s\n", r.Name, verb)
		for _, c := range r.Changes {
			fmt.Printf("  - %s: %s\n", c.Target, c.Detail)
		}
	}
	if changed == 0 && dryRun {
		fmt.Printf("配置与策略一致（%d 个执行端）\n", len(results))
	}
}
