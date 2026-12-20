package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// dispatchDecisionLog 是派发路径的结构化决策日志（落盘 + stderr 镜像）。
//
// 背景：acp-remote 的 stderr 不被 codeg 日志捕获，r.logf 又只在 -log 时
// 输出；一次派发失败后很难还原它在 spawn / capability / checkout / sync
// 各阶段到底做了什么决策、为什么失败。这里仿 openTurnRetryLog 的口径，
// 把决策无条件追加到 tasks.jsonl 同目录的 dispatch-decision.log（tasks
// 关闭时退回 ~/.local/state/bridge/dispatch-decision.log），每行都是
// key=value 结构，风险字段统一 redactSecrets。
//
// 失败决策（outcome=fail/error/fatal/blocked/quarantine/refuse/next 等）
// 必须带非空 error_code；调用方漏传时兜底为 unclassified_failure，绝不
// 输出 error_code=- 的失败行。
type dispatchDecisionLog struct {
	path  string
	trace string
}

var dispatchDecisionMu sync.Mutex

const (
	decisionFailureFallback = "unclassified_failure"
	remoteFailureFallback   = "remote_session_failed"
	localFailureFallback    = "local_adapter_failed"
)

// openDispatchDecisionLog 解析落盘路径并返回日志句柄。写盘失败不致命
// （仍输出到 stderr），与 openTurnRetryLog 的 fail-open 口径一致。
func openDispatchDecisionLog(tasksPath, trace string) *dispatchDecisionLog {
	path := ""
	if tl := strings.TrimSpace(tasksPath); tl != "" && tl != "off" && tl != "0" {
		if dir := filepath.Dir(tl); dir != "." && dir != "" {
			path = filepath.Join(dir, "dispatch-decision.log")
		}
	}
	if path == "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			path = filepath.Join(home, ".local", "state", "bridge", "dispatch-decision.log")
		}
	}
	return &dispatchDecisionLog{path: path, trace: trace}
}

func decisionFailureOutcome(outcome string) bool {
	switch outcome {
	case "fail", "error", "fatal", "blocked", "quarantine", "refuse", "next", "not_ready":
		return true
	}
	return false
}

func (d *dispatchDecisionLog) recordf(stage, outcome, errCode, format string, args ...any) {
	if d == nil {
		return
	}
	stage = strings.TrimSpace(stage)
	if stage == "" {
		stage = "dispatch"
	}
	outcome = strings.TrimSpace(outcome)
	errCode = strings.TrimSpace(errCode)
	if errCode == "" {
		if decisionFailureOutcome(outcome) {
			errCode = decisionFailureFallback
		} else {
			errCode = "-"
		}
	}
	detail := ""
	if strings.TrimSpace(format) != "" {
		detail = redactSecrets(fmt.Sprintf(format, args...))
	}
	line := fmt.Sprintf("[dispatch-decision] %s trace=%s stage=%s outcome=%s error_code=%s",
		time.Now().Format(time.RFC3339), d.trace, stage, outcome, errCode)
	if detail != "" {
		line += " " + detail
	}
	line += "\n"
	if d.path != "" {
		dispatchDecisionMu.Lock()
		if err := os.MkdirAll(filepath.Dir(d.path), 0o755); err == nil {
			if f, oerr := os.OpenFile(d.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); oerr == nil {
				if _, werr := f.WriteString(line); werr != nil {
					fmt.Fprintf(os.Stderr, "[dispatch-decision] WRITE-ERR path=%s err=%v\n", d.path, werr)
				}
				_ = f.Close()
			} else {
				fmt.Fprintf(os.Stderr, "[dispatch-decision] WRITE-ERR path=%s err=%v\n", d.path, oerr)
			}
		} else {
			fmt.Fprintf(os.Stderr, "[dispatch-decision] WRITE-ERR path=%s err=%v\n", d.path, err)
		}
		dispatchDecisionMu.Unlock()
	}
	_, _ = fmt.Fprint(os.Stderr, line)
}

// normalizeFailureCode 保证失败落账永远带非空 error_code；成功（code=0）
// 保持空码，不伪造失败字段。
func normalizeFailureCode(code int, errCode, backend string) string {
	errCode = strings.TrimSpace(errCode)
	if code == 0 || errCode != "" {
		return errCode
	}
	if backend == "local" {
		return localFailureFallback
	}
	return remoteFailureFallback
}

func (r *acpRunner) decisionf(stage, outcome, errCode, format string, args ...any) {
	if r == nil || r.decision == nil {
		return
	}
	// Thread the codeg external_id through every decision line once it is
	// known, so a spawn failure and its verdict row correlate by trace and
	// conversation id. Never take dispatchMu here: refuseDispatch calls
	// decisionf while already holding it.
	if cid := r.conversationID(); cid != "" {
		format += " conversation_id=%s"
		args = append(args, cid)
	}
	r.decision.recordf(stage, outcome, errCode, format, args...)
}
