package main

// executor-link 子命令是"执行端链路"的配置驱动通用入口，退役写死旧执行端的
// tunnel（-R 18991/18996）与 path-mirror（entrypoint-path-mirror.sh 写死主机）。
//
//	bridge executor-link check [-config FILE]   解析并校验配置，打印解析后的目标
//	bridge executor-link print [-config FILE]   打印每个目标解析后的 ssh 参数（不执行）
//	bridge executor-link run   [-config FILE]   起服务：逐目标自愈链路，空目标空转
//
// 目标清单 / 转发规则 / 路径镜像全走配置文件；无目标时服务空转且健康；单目标
// 失败按目标隔离、独立退避，不拖垮其他目标与服务本身。默认子命令是 run。

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/stickland1101/bridge/internal/executorlink"
)

// defaultExecutorLinkConfig 是默认配置路径（可用 -config 或 BRIDGE_EXECUTOR_LINK 覆盖）。
func defaultExecutorLinkConfig() string {
	if p := os.Getenv("BRIDGE_EXECUTOR_LINK"); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "executor-link.yaml"
	}
	return filepath.Join(home, ".config", "bridge", "executor-link.yaml")
}

func cmdExecutorLink(args []string) {
	const usage = "用法: bridge executor-link check|print|run [-config FILE] [-json]"
	sub := "run"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub = args[0]
		args = args[1:]
	}
	fs := flag.NewFlagSet("executor-link "+sub, flag.ExitOnError)
	configPath := fs.String("config", defaultExecutorLinkConfig(), "链路配置文件（默认 ~/.config/bridge/executor-link.yaml 或 BRIDGE_EXECUTOR_LINK）")
	jsonOut := fs.Bool("json", false, "JSON 输出")
	fs.Parse(args)

	cfg, err := executorlink.LoadFile(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "读取链路配置失败: %v\n", err)
		os.Exit(1)
	}

	switch sub {
	case "check":
		if *jsonOut {
			_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"ok": true, "config": *configPath, "targets": cfg.Targets})
			return
		}
		if len(cfg.Targets) == 0 {
			fmt.Printf("配置 %s 无目标（服务将空转且健康）\n", *configPath)
			return
		}
		fmt.Printf("配置 %s 合法（%d 个目标）\n", *configPath, len(cfg.Targets))
		for _, t := range cfg.Targets {
			fmt.Printf("  - %s  %s:%d  forwards=%d mirrors=%d\n",
				t.Name, t.Host, t.Port, len(t.Forwards), len(t.PathMirrors))
		}
	case "print":
		printExecutorLinkArgs(cfg, *jsonOut)
	case "run":
		runExecutorLink(cfg)
	default:
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
}

func printExecutorLinkArgs(cfg executorlink.Config, jsonOut bool) {
	if jsonOut {
		type row struct {
			Name   string              `json:"name"`
			Tunnel []string            `json:"tunnel"`
			Mirror [][]string          `json:"mirror,omitempty"`
		}
		rows := make([]row, 0, len(cfg.Targets))
		for _, t := range cfg.Targets {
			r := row{Name: t.Name, Tunnel: executorlink.TunnelArgs(t, "")}
			for _, m := range t.PathMirrors {
				r.Mirror = append(r.Mirror, executorlink.MirrorArgs(t, "", m))
			}
			rows = append(rows, r)
		}
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"targets": rows})
		return
	}
	if len(cfg.Targets) == 0 {
		fmt.Println("无目标（服务空转且健康）")
		return
	}
	for _, t := range cfg.Targets {
		fmt.Printf("[%s] tunnel:\n  ssh %s\n", t.Name, strings.Join(executorlink.TunnelArgs(t, ""), " "))
		for _, m := range t.PathMirrors {
			fmt.Printf("  mirror %s -> %s:\n    ssh %s\n", m.Src, m.Dst, strings.Join(executorlink.MirrorArgs(t, "", m), " "))
		}
	}
}

func runExecutorLink(cfg executorlink.Config) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	r := executorlink.New(cfg, executorlink.Options{
		Logf: func(format string, a ...any) {
			fmt.Fprintf(os.Stderr, format+"\n", a...)
		},
	})
	if len(cfg.Targets) == 0 {
		fmt.Fprintln(os.Stderr, "executor-link: 无目标，空转（健康）；Ctrl-C 退出")
	}
	if err := r.Run(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "executor-link 退出: %v\n", err)
		os.Exit(1)
	}
}