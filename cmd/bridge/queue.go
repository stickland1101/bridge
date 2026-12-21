package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"text/tabwriter"
	"time"

	"github.com/stickland1101/bridge/internal/taskqueue"
)

// cmdQueue 查看 bridge exec/acp-remote -wait 的跨进程票据队列。
//
//	bridge queue list [-json] [-queue PATH]
//
// 只读：不会清票据。死票据由下一次 exec/acp-remote 的 Head 自动回收。
func cmdQueue(args []string) {
	fs := flag.NewFlagSet("queue", flag.ExitOnError)
	path := fs.String("queue", taskqueue.DefaultPath(), "票据文件路径")
	jsonOut := fs.Bool("json", false, "输出 JSON")
	flagArgs, rest := splitFlags(args, "json")
	fs.Parse(flagArgs)
	sub := "list"
	if len(rest) > 0 {
		sub = rest[0]
	}
	if sub != "list" {
		fmt.Fprintln(os.Stderr, "用法: bridge queue list [-json] [-queue PATH]")
		os.Exit(2)
	}
	tickets, err := taskqueue.Open(*path).Snapshot()
	if errors.Is(err, os.ErrNotExist) {
		if *jsonOut {
			writeJSON(os.Stdout, map[string]any{"path": *path, "status": "no_data"})
		} else {
			fmt.Printf("queue: %s\nNo Data\n", *path)
		}
		return
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "bridge queue: %v\n", err)
		os.Exit(1)
	}
	if *jsonOut {
		writeJSON(os.Stdout, map[string]any{
			"path": *path, "status": "ok", "total": len(tickets), "waiters": tickets,
		})
		return
	}
	writeQueue(os.Stdout, *path, tickets)
}

func writeQueue(w io.Writer, path string, tickets []taskqueue.Ticket) {
	fmt.Fprintf(w, "queue: %s\n", path)
	if len(tickets) == 0 {
		fmt.Fprintln(w, "暂无等待任务")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "POS\tTRACE\tPID\tAGE\tPRIO\tDEADLINE\tEST_MB\tWANT\tAGENT")
	now := time.Now().UnixMilli()
	for i, t := range tickets {
		age := now - t.EnqueuedAt
		if age < 0 {
			age = 0
		}
		fmt.Fprintf(tw, "%d\t%s\t%d\t%s\t%d\t%s\t%s\t%s\t%s\n",
			i+1, t.ID, t.PID, (time.Duration(age) * time.Millisecond).Round(time.Second),
			t.Priority, fmtDeadline(t.DeadlineMS, now),
			optInt64(t.EstMB), orDash(t.Want), orDash(t.Agent))
	}
	_ = tw.Flush()
}

func fmtDeadline(ms, now int64) string {
	if ms <= 0 {
		return "-"
	}
	if ms <= now {
		return "expired"
	}
	return (time.Duration(ms-now) * time.Millisecond).Round(time.Second).String()
}
