package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"text/tabwriter"
	"time"
)

// cmdSession 是会话生命周期的可观测入口（P0）。
//
// 子命令：
//
//	bridge session list   列出各后端的会话容量与可恢复会话状态
//	bridge session status 汇总会话韧性配置（保活/排队/replay）
//
// 复用现有 /v1/health 免签名端点，零新增协议、对 server 零侵入。
// 设计文档 §8/§9 的 P0「先能看见」。
func cmdSession(args []string) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "用法: bridge session list|status [-config PATH]")
		os.Exit(2)
	}
	sub := args[0]
	fs := flag.NewFlagSet("session "+sub, flag.ExitOnError)
	cfgPath := fs.String("config", "", "后端配置文件")
	fs.Parse(args[1:])

	switch sub {
	case "list", "status":
		cmdSessionHealth(*cfgPath, sub)
	default:
		fmt.Fprintf(os.Stderr, "未知 session 子命令: %s\n", sub)
		os.Exit(2)
	}
}

func cmdSessionHealth(cfgPath, sub string) {
	rt := mustRouter(cfgPath)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// 用 All 展示所有配置的后端（含不健康者），可观测应完整而非只列健康节点。
	rows := rt.All(ctx)
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	if sub == "list" {
		fmt.Fprintln(w, "BACKEND\tHOST\tSESSIONS\tMAX\tACTIVE\tJOBS\tMAXJOBS\tRESUME\tGRACE_S\tQUEUE_S\tLATENCY_MS")
	} else {
		fmt.Fprintln(w, "BACKEND\tSESSION\tRESUME\tGRACE_S\tREPLAY_SESSIONS\tQUEUE_WAIT_S\tIDLE_S\tNOTE")
	}

	var anyRemote bool
	for _, row := range rows {
		b, h := row.Backend, row.Health
		if b.Local {
			continue
		}
		anyRemote = true
		if h.ErrText != "" || !h.OK {
			errText := h.ErrText
			if errText == "" {
				errText = "unhealthy"
			}
			if sub == "list" {
				fmt.Fprintf(w, "%s\t-\t-\t-\t-\t-\t-\t-\t-\t-\tERR:%s\n", b.Name, clipErr(errText))
			} else {
				fmt.Fprintf(w, "%s\t-\t-\t-\t-\t-\t-\tERR:%s\n", b.Name, clipErr(errText))
			}
			continue
		}
		if sub == "list" {
			fmt.Fprintf(w, "%s\t%s\t%d\t%d\t%d\t%d\t%d\t%v\t%d\t%d\t%d\n",
				b.Name, h.Host, h.Sessions, h.MaxSessions, h.Active, h.Active, h.MaxJobs,
				h.SessionResume, h.SessionGraceS, h.SessionQueueWaitS, h.LatencyM)
		} else {
			note := "legacy"
			if h.SessionResume {
				note = "R1-enabled"
			}
			if h.SessionQueueWaitS > 0 {
				note += "+queue"
			}
			fmt.Fprintf(w, "%s\t%v\t%v\t%d\t%d\t%d\t%d\t%s\n",
				b.Name, h.Session, h.SessionResume, h.SessionGraceS,
				h.ResumableSessions, h.SessionQueueWaitS, h.SessionIdleS, note)
		}
	}
	w.Flush()
	if !anyRemote {
		fmt.Fprintln(os.Stderr, "无远端执行端（no-executor，未分流）；会话均在本地运行。")
	}
}

func clipErr(s string) string {
	if len(s) > 40 {
		return s[:40]
	}
	return s
}
