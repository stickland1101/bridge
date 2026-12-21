package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/proto"
	"github.com/stickland1101/bridge/internal/router"
)

// cmdSession 是会话生命周期的观察与管理入口。
//
//	bridge session ps              列出各执行端上的每一条会话及其生命周期状态
//	bridge session kill <id>       按 id（或唯一前缀）销毁一条会话
//	bridge session list            各后端的会话容量
//	bridge session status          各后端的会话韧性配置（保活/排队）
//
// ps / kill 走签名端点 /v1/sessions；list / status 只用免签名的 /v1/health。
func cmdSession(args []string) {
	const usage = "用法: bridge session ps|kill <id>|list|status [-config PATH] [-backend NAME]"
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	sub := args[0]
	fs := flag.NewFlagSet("session "+sub, flag.ExitOnError)
	cfgPath := fs.String("config", "", "后端配置文件")
	backend := fs.String("backend", "", "只看/只操作这个后端")
	flags, rest := splitFlags(args[1:])
	fs.Parse(flags)

	switch sub {
	case "list", "status":
		cmdSessionHealth(*cfgPath, sub)
	case "ps":
		if !cmdSessionPS(*cfgPath, *backend) {
			os.Exit(1)
		}
	case "kill":
		if len(rest) != 1 {
			fmt.Fprintln(os.Stderr, "用法: bridge session kill <id> [-backend NAME]")
			os.Exit(2)
		}
		if err := cmdSessionKill(*cfgPath, *backend, rest[0]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	default:
		fmt.Fprintf(os.Stderr, "未知 session 子命令: %s\n%s\n", sub, usage)
		os.Exit(2)
	}
}

// remoteBackends 返回要操作的远端后端（可按名字过滤）。
func remoteBackends(rt *router.Router, only string) []client.Backend {
	var out []client.Backend
	for _, b := range rt.Config().Backends {
		if b.Local || (only != "" && b.Name != only) {
			continue
		}
		out = append(out, b)
	}
	return out
}

// cmdSessionPS 打印每个执行端上的会话表。全部后端都查询成功返回 true。
func cmdSessionPS(cfgPath, only string) bool {
	rt, _ := loadRouterForView(cfgPath)
	backends := remoteBackends(rt, only)
	if len(backends) == 0 {
		fmt.Fprintln(os.Stderr, "无远端执行端（no-executor，未分流）；会话均在本地运行。")
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	ok := true
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "BACKEND\tID\tSTATE\tPID\tAGE\tATTACH\tDETAIL\tOUT\tSTDIN\tCWD\tCMD")
	for _, b := range backends {
		ss := client.New(b).Sessions(ctx)
		if ss.ErrText != "" {
			ok = false
			fmt.Fprintf(w, "%s\t-\tERR\t-\t-\t-\t%s\t-\t-\t-\t-\n", b.Name, clipErr(ss.ErrText))
			continue
		}
		if len(ss.List) == 0 {
			fmt.Fprintf(w, "%s\t-\t(无会话 %d/%d)\t-\t-\t-\t-\t-\t-\t-\t-\n", b.Name, ss.Running, ss.Max)
			continue
		}
		for _, x := range ss.List {
			id := x.ID
			if id == "" {
				id = "-"
			}
			pid := "-"
			if x.PID > 0 {
				pid = fmt.Sprint(x.PID)
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%d\t%s\t%d/%d\t%d\t%s\t%s\n",
				b.Name, id, x.State, pid, shortDur(x.AgeS), x.Attaches, sessionDetail(x),
				x.OutAcked, x.OutSeq, x.StdinOff, x.Cwd, clipCmd(x.Cmd, 48))
		}
	}
	w.Flush()
	return ok
}

// sessionDetail 给出当前状态下最值得看的那一项。
func sessionDetail(x proto.SessionInfo) string {
	switch x.State {
	case "QUEUED":
		return fmt.Sprintf("排队第 %d 位", x.QueuePos)
	case "SUSPENDED":
		if x.Frozen {
			// 冻结中：进程保活但已 SIGSTOP，不占槽位；重连立刻解冻续传。
			return fmt.Sprintf("断线 %s，已冻结保活，%s 后回收", shortDur(x.DetachedS), shortDur(x.GraceLeftS))
		}
		return fmt.Sprintf("断线 %s，%s 后回收", shortDur(x.DetachedS), shortDur(x.GraceLeftS))
	case "EXITED":
		if x.ExitCode != nil {
			return fmt.Sprintf("已退出 code=%d，待取走", *x.ExitCode)
		}
		return "已退出，待取走"
	case "ACTIVE":
		if !x.Resumable {
			return "直通（断开即回收）"
		}
		if x.Attaches > 1 {
			return fmt.Sprintf("已重连 %d 次", x.Attaches-1)
		}
		return "已连接"
	}
	return "-"
}

func shortDur(sec int64) string {
	switch {
	case sec < 0:
		return "-"
	case sec < 60:
		return fmt.Sprintf("%ds", sec)
	case sec < 3600:
		return fmt.Sprintf("%dm%02ds", sec/60, sec%60)
	default:
		return fmt.Sprintf("%dh%02dm", sec/3600, sec%3600/60)
	}
}

func clipCmd(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// cmdSessionKill 按 id 或唯一前缀销毁一条会话。
func cmdSessionKill(cfgPath, only, want string) error {
	rt, _ := loadRouterForView(cfgPath)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	type hit struct {
		b  client.Backend
		id string
	}
	var hits []hit
	var errs []string
	for _, b := range remoteBackends(rt, only) {
		ss := client.New(b).Sessions(ctx)
		if ss.ErrText != "" {
			errs = append(errs, b.Name+": "+ss.ErrText)
			continue
		}
		for _, x := range ss.List {
			if x.ID == "" || x.State == "QUEUED" {
				continue // 排队中的还没有进程，客户端断开即离队
			}
			if x.ID == want {
				hits = []hit{{b, x.ID}}
				break
			}
			if strings.HasPrefix(x.ID, want) {
				hits = append(hits, hit{b, x.ID})
			}
		}
	}
	switch {
	case len(hits) == 0 && len(errs) > 0:
		return fmt.Errorf("未找到会话 %q（部分后端查询失败：%s）", want, strings.Join(errs, "; "))
	case len(hits) == 0:
		return fmt.Errorf("未找到会话 %q", want)
	case len(hits) > 1:
		var ids []string
		for _, h := range hits {
			ids = append(ids, h.b.Name+"/"+h.id)
		}
		return fmt.Errorf("前缀 %q 匹配到多条会话，请写全：%s", want, strings.Join(ids, ", "))
	}
	h := hits[0]
	if err := client.New(h.b).KillSession(ctx, h.id); err != nil {
		return fmt.Errorf("销毁 %s/%s 失败: %w", h.b.Name, h.id, err)
	}
	fmt.Printf("已销毁会话 %s/%s\n", h.b.Name, h.id)
	return nil
}

func cmdSessionHealth(cfgPath, sub string) {
	rt, _ := loadRouterForView(cfgPath)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// 用 All 展示所有配置的后端（含不健康者），可观测应完整而非只列健康节点。
	rows := rt.All(ctx)
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	if sub == "list" {
		fmt.Fprintln(w, "BACKEND\tHOST\tSESSIONS\tMAX\tACTIVE\tSUSPENDED\tQUEUED\tMAXJOBS\tRESUME\tGRACE_S\tQUEUE_S\tLATENCY_MS")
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
				fmt.Fprintf(w, "%s\t-\t-\t-\t-\t-\t-\t-\t-\t-\t-\tERR:%s\n", b.Name, clipErr(errText))
			} else {
				fmt.Fprintf(w, "%s\t-\t-\t-\t-\t-\t-\t-\tERR:%s\n", b.Name, clipErr(errText))
			}
			continue
		}
		if sub == "list" {
			fmt.Fprintf(w, "%s\t%s\t%d\t%d\t%d\t%d\t%d\t%d\t%v\t%d\t%d\t%d\n",
				b.Name, h.Host, h.Sessions, h.MaxSessions, h.Active, h.Suspended, h.Queued, h.MaxJobs,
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
