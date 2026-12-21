package main

// bridge sched close-zombies —— 通过 codeg 官方 HTTP API 收口 PLAN DB 僵尸会话。
//
// 默认 dry-run（只判定、写审计、不改状态）；确认无误后加 -apply 才调用
// POST /api/update_conversation_status 把满足“停长 + 双快照转录不增长 + 无活连接”
// 的 in_progress 会话置为 cancelled。禁止直接改 SQLite。

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/sched"
)

const zombieAuditMaxBytes = 16 << 20

func cmdSchedZombieClose(args []string) {
	code := runZombieClose(args, os.Stdout, os.Stderr, time.Now())
	if code != 0 {
		os.Exit(code)
	}
}

// runZombieClose 是可单测的入口（不直接 os.Exit）。
func runZombieClose(args []string, stdout, stderr io.Writer, now time.Time) int {
	fs := flag.NewFlagSet("sched close-zombies", flag.ContinueOnError)
	fs.SetOutput(stderr)
	apply := fs.Bool("apply", false, "真正调用 codeg API 把僵尸会话置为 cancelled（默认 dry-run）")
	stalledMinAge := fs.Duration("stalled-min-age", sched.DefaultZombieStalledMinAge, "会话 updated_at 与转录 mtime 都超过该时长才判僵尸（不低于 1h）")
	allowShort := fs.Bool("allow-short-thresholds", false, "测试用：允许 stalled-min-age 低于 1h")
	sampleWindow := fs.Duration("sample-window", sched.DefaultZombieSampleWindow, "两次转录快照间隔（不低于 1s）")
	allowShortWindow := fs.Bool("allow-short-window", false, "测试用：允许 sample-window 低于 1s")
	transcriptsDir := fs.String("transcripts-dir", "", "codeg acp-transcripts 根（默认 CODEG_ACP_TRANSCRIPTS 或 ~/.local/share/codeg/acp-transcripts）")
	auditPath := fs.String("audit-path", "", "审计 JSONL 路径（默认 <state-dir>/zombie-closeout.jsonl）")
	maxClose := fs.Int("max-close", sched.DefaultZombieMaxClose, "单次最多收口会话数；0=不限")
	jsonOut := fs.Bool("json", false, "输出机器可读 JSON 报告")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "sched close-zombies: 多余参数: %s\n", strings.Join(fs.Args(), " "))
		return 2
	}
	if *stalledMinAge <= 0 {
		fmt.Fprintf(stderr, "sched close-zombies: stalled-min-age 必须 > 0\n")
		return 2
	}
	if *stalledMinAge < sched.MinZombieStalledAge && !*allowShort {
		fmt.Fprintf(stderr, "sched close-zombies: stalled-min-age %s 低于安全下限，已提升到 %s\n", *stalledMinAge, sched.MinZombieStalledAge)
		*stalledMinAge = sched.MinZombieStalledAge
	}
	if *sampleWindow <= 0 {
		fmt.Fprintf(stderr, "sched close-zombies: sample-window 必须 > 0\n")
		return 2
	}
	if *sampleWindow < sched.MinZombieSampleWindow && !*allowShortWindow {
		fmt.Fprintf(stderr, "sched close-zombies: sample-window %s 低于安全下限，已提升到 %s\n", *sampleWindow, sched.MinZombieSampleWindow)
		*sampleWindow = sched.MinZombieSampleWindow
	}
	if *maxClose < 0 {
		fmt.Fprintf(stderr, "sched close-zombies: max-close 不能为负（0=不限）\n")
		return 2
	}

	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		fmt.Fprintf(stderr, "sched close-zombies: 取 home 失败: %v\n", err)
		return 1
	}
	trRoot := strings.TrimSpace(*transcriptsDir)
	if trRoot == "" {
		trRoot = strings.TrimSpace(os.Getenv("CODEG_ACP_TRANSCRIPTS"))
	}
	if trRoot == "" {
		trRoot = filepath.Join(home, ".local", "share", "codeg", "acp-transcripts")
	}
	stateDir := strings.TrimSpace(os.Getenv("BRIDGE_STATE_DIR"))
	if stateDir == "" {
		stateDir = filepath.Join(home, ".local", "state", "bridge")
	}
	audit := strings.TrimSpace(*auditPath)
	if audit == "" {
		audit = filepath.Join(stateDir, "zombie-closeout.jsonl")
	}

	api, err := sched.NewCodegAPI(home)
	if err != nil {
		fmt.Fprintf(stderr, "sched close-zombies: 构造 codeg API 客户端失败: %v\n", err)
		return 1
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	rep, cerr := sched.CloseZombieSessions(ctx, sched.ZombieCloseConfig{
		API:             api,
		TranscriptsRoot: trRoot,
		StalledMinAge:   *stalledMinAge,
		SampleWindow:    *sampleWindow,
		MaxClose:        *maxClose,
		DryRun:          !*apply,
		Now:             now,
	})
	rep.Event = "zombie-close"
	rep.TS = now.UTC().Format(time.RFC3339)
	if cerr != nil {
		rep.Warnings = append(rep.Warnings, cerr.Error())
	}

	// 无论成功失败都先落审计，失败也不改变退出码语义。
	auditErr := writeZombieAudit(audit, rep)
	if auditErr != nil {
		rep.Warnings = append(rep.Warnings, "write audit "+audit+": "+auditErr.Error())
	}
	if *jsonOut {
		if raw, merr := json.Marshal(rep); merr == nil {
			fmt.Fprintln(stdout, string(raw))
		}
	} else {
		fmt.Fprintf(stdout, "zombie-close: candidates=%d closed=%d would_close=%d verified=%d dry_run=%v skipped_live=%d skipped_growing=%d skipped_recent=%d skipped_missing_transcript=%d skipped_limit=%d\n",
			rep.Candidates, rep.Closed, rep.WouldClose, rep.Verified, rep.DryRun,
			rep.SkippedLiveConnection, rep.SkippedGrowing, rep.SkippedRecent, rep.SkippedMissingFile, rep.SkippedLimit)
		for _, a := range rep.Actions {
			suffix := ""
			if a.GitBranch != "" {
				suffix += " branch=" + a.GitBranch
			}
			if a.TranscriptPath != "" {
				suffix += fmt.Sprintf(" transcript_bytes=%d", a.TranscriptBytes)
			}
			fmt.Fprintf(stdout, "  %s conversation=%d status=%s->%s age=%ds agent=%s%s reason=%s\n",
				a.Result, a.ConversationID, a.StatusBefore, a.StatusAfter, a.AgeS, a.AgentType, suffix, a.Reason)
		}
	}
	if cerr != nil {
		fmt.Fprintf(stderr, "sched close-zombies: %v\n", cerr)
	}
	for _, w := range rep.Warnings {
		fmt.Fprintf(stderr, "  warning: %s\n", w)
	}
	if cerr != nil || auditErr != nil {
		return 1
	}
	return 0
}

func writeZombieAudit(path string, rep sched.ZombieCloseReport) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	raw, err := json.Marshal(rep)
	if err != nil {
		return err
	}
	return appendRotatingLog(path, zombieAuditMaxBytes, raw)
}
