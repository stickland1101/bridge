package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/stickland1101/bridge/internal/dash"
	"github.com/stickland1101/bridge/internal/proto"
	"github.com/stickland1101/bridge/internal/server"
	"github.com/stickland1101/bridge/internal/sessionlog"
	"github.com/stickland1101/bridge/internal/sysprobe"
)

// cmdDash 在控制面跑只读面板：聚合全部后端的容量与主机画像。
//
// 它与 serve 是两种东西：serve 在执行端提供能力，dash 在控制面只看不干。
// 所以 dash 不需要 token，只认自己的 -auth；采集走各后端的 HMAC 客户端。
func cmdDash(args []string) {
	fs := flag.NewFlagSet("dash", flag.ExitOnError)
	listen := fs.String("listen", "127.0.0.1:8765", "监听地址（默认仅回环）")
	auth := fs.String("auth", "", "HTTP Basic 认证 user:pass；绑非回环地址时必填")
	interval := fs.Int("interval", 5, "采集间隔秒")
	hist := fs.Int("history", 90, "每个后端保留的趋势点数")
	procs := fs.Int("procs", 12, "每张卡片列出的进程数（0 表示不采集）")
	state := fs.String("state", defaultStatePath(), "趋势落盘文件（空表示只留内存）")
	queuePath := fs.String("queue-state", defaultQueuePath(), "heavy-queue 状态文件（空表示不展示）")
	cfg := fs.String("config", "", "后端配置文件")
	adminFile := fs.String("admin-file", defaultDashAdminFile(), "管理员账号文件（空=仅用 -auth 单账号）")
	auditFile := fs.String("audit-file", defaultDashAuditFile(), "审计日志文件")
	logsFile := fs.String("logs-file", defaultDashLogsFile(), "日志源配置文件")
	eventsFile := fs.String("events-file", sessionlog.DefaultPath(), "会话生命周期事件文件（空表示不展示会话/失败视图）")
	trustProxy := fs.Bool("trust-proxy-auth", false, "信任反向代理透传的 X-Forwarded-User（仅回环来源，用于 nginx 已做 basic auth 的场景）")
	fs.Parse(args)

	opts := dash.Options{Listen: *listen, Interval: time.Duration(*interval) * time.Second, Auth: *auth}
	if err := dash.CheckOptions(opts); err != nil {
		fmt.Fprintf(os.Stderr, "参数非法: %v\n", err)
		os.Exit(2)
	}

	rt := mustRouter(*cfg)
	localProbe := sysprobe.New()

	// 管理员/审计：账号文件不存在时自动回退到 -auth 单账号（admin），现有部署零改动。
	fbUser, fbPass, _ := strings.Cut(*auth, ":")
	adminStore, err := dash.NewAdminStore(*adminFile, *auditFile, fbUser, fbPass)
	if err != nil {
		fmt.Fprintf(os.Stderr, "加载管理员配置失败: %v\n", err)
		os.Exit(2)
	}
	// 日志源：配置不存在时自动生成默认源。
	home, _ := os.UserHomeDir()
	logStore, err := dash.NewLogStore(*logsFile, home)
	if err != nil {
		fmt.Fprintf(os.Stderr, "加载日志源配置失败: %v\n", err)
		os.Exit(2)
	}

	col := dash.New(rt, dash.Config{
		History:           *hist,
		ProcsLimit:        *procs,
		StatePath:         *state,
		QueuePath:         *queuePath,
		Version:           "v" + Version,
		AdminStore:        adminStore,
		LogStore:          logStore,
		TrustProxy:        *trustProxy,
		SessionEventsPath: *eventsFile,
		LocalSys: func() proto.SysInfo {
			return server.CollectSysInfo("local", "/")
		},
		// 本机进程表直接用 sysprobe：dash 与"local 后端"在同一台机器上，
		// 没有 serve 进程可问，走 HTTP 只会绕一圈还多一个端口。
		LocalProcs: func(limit int) proto.Procs {
			pr := localProbe.Procs(limit)
			pr.Name = "local"
			return pr
		},
	})

	srv := &http.Server{
		Addr:              *listen,
		Handler:           col.Handler(*auth),
		ReadHeaderTimeout: 10 * time.Second,
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	go col.Run(ctx, opts.Interval)

	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		fmt.Fprintf(os.Stderr, "监听 %s 失败: %v\n", *listen, err)
		os.Exit(1)
	}
	fmt.Printf("bridge dash 已启动: http://%s/  采集 %ds · 历史 %d 点 · 认证 %s\n",
		displayAddr(ln.Addr().String()), *interval, *hist, authState(*auth))
	if *state != "" {
		fmt.Printf("  趋势落盘: %s\n", *state)
	}
	if *queuePath != "" {
		fmt.Printf("  串行闸门: %s\n", *queuePath)
	}

	go func() {
		<-ctx.Done()
		shut, c2 := context.WithTimeout(context.Background(), 3*time.Second)
		defer c2()
		_ = srv.Shutdown(shut)
	}()
	if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
		fmt.Fprintf(os.Stderr, "服务退出: %v\n", err)
		os.Exit(1)
	}
}

// defaultDashAdminFile 返回管理员账号文件默认路径。
func defaultDashAdminFile() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "admins.json"
	}
	return dir + "/bridge/admins.json"
}

// defaultDashAuditFile 返回审计日志默认路径。
func defaultDashAuditFile() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "audit.jsonl"
	}
	return dir + "/bridge/audit.jsonl"
}

// defaultDashLogsFile 返回日志源配置默认路径。
func defaultDashLogsFile() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "logsources.json"
	}
	return dir + "/bridge/logsources.json"
}

// defaultStatePath 把趋势写到用户状态目录：重启面板后曲线能接上。
func defaultStatePath() string {
	dir, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return dir + "/.local/state/bridge/dash-history.jsonl"
}

// defaultQueuePath 指向既有 heavy-queue 的状态文件；文件不存在时面板自动隐藏该卡片。
func defaultQueuePath() string {
	dir, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return dir + "/memmon/queue_state.json"
}

func authState(a string) string {
	if a == "" {
		return "关闭（仅回环）"
	}
	user, _, _ := strings.Cut(a, ":")
	return "Basic " + user
}

// displayAddr 把 0.0.0.0:8765 展示成 127.0.0.1:8765，免得运维以为要访问 0.0.0.0。
func displayAddr(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return host + ":" + port
}
