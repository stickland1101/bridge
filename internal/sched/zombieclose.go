package sched

// codeg 会话级僵尸收口：
//
// 背景（PLAN DB 僵尸会话 5663/5699）：codeg 的 conversation 行停在
// in_progress 已数十小时，双快照转录不增长，且 acp_list_connections 里没有
// 任何活连接；旧的 sched reap 只能断开仍挂在连接表里的连接，对这种"行还在
// in_progress、连接早已消失"的会话够不着。codeg_sessions 也没有 cancel 子命令。
//
// 安全收口路径走 codeg 官方 HTTP API `POST /api/update_conversation_status`
// （status="cancelled"），不直接改 SQLite。为避免误杀活会话，必须同时满足：
//   1. conversation.status == "in_progress"；
//   2. updated_at 已停长 >= StalledMinAge；
//   3. 转录文件存在且 mtime 也已停长 >= StalledMinAge；
//   4. 间隔 SampleWindow 的两次 stat 中，文件大小与 mtime 完全不变
//      （"双快照未增长"；增长即跳过）；
//   5. acp_list_connections 中没有任何连接绑定到该 conversation（无活连接）。
//
// 任一信息读不到（API 错误、转录缺失/不可读、时间缺失）一律 fail-closed 跳过，
// 不猜测、不批量误杀。收口动作幂等：已 cancelled 的会话不在 in_progress 结果里，
// 重复执行不会再触发更新；每次调用前复核状态与连接，更新后再读回校验。

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	// DefaultZombieStalledMinAge 是默认"停长"阈值。样本 5663/5699 已停长 ~36h；
	// 6h 留足余量避免把仍在长跑但尚无新输出的正常会话误判为僵尸。
	DefaultZombieStalledMinAge = 6 * time.Hour
	MinZombieStalledAge        = time.Hour
	// DefaultZombieSampleWindow 是双快照的默认间隔。
	DefaultZombieSampleWindow = 30 * time.Second
	MinZombieSampleWindow     = time.Second
	// DefaultZombieMaxClose 是单次收口的最大会话数，防止 API 异常时批量误伤。
	DefaultZombieMaxClose = 5
)

// ZombieConversationAPI 是僵尸收口所需的最小 codeg API 集合，便于单测注入。
type ZombieConversationAPI interface {
	ListAllConversations(ctx context.Context, status string) ([]CodegConversationSummary, error)
	ListConnections(ctx context.Context) ([]CodegConnection, error)
	GetSessionSnapshot(ctx context.Context, connectionID string) (*CodegSessionSnapshot, error)
	UpdateConversationStatus(ctx context.Context, conversationID int64, status string) error
}

// ZombieCloseConfig 是一次收口的输入。
type ZombieCloseConfig struct {
	API             ZombieConversationAPI
	TranscriptsRoot string
	StalledMinAge   time.Duration
	SampleWindow    time.Duration
	MaxClose        int
	DryRun          bool

	// 测试注入点。
	Now   time.Time
	Sleep func(time.Duration)
}

// ZombieCloseAction 记录单个候选会话的判定/动作，供审计 JSONL 使用。
type ZombieCloseAction struct {
	ConversationID  int64  `json:"conversation_id"`
	ExternalID      string `json:"external_id,omitempty"`
	AgentType       string `json:"agent_type,omitempty"`
	FolderID        int    `json:"folder_id,omitempty"`
	GitBranch       string `json:"git_branch,omitempty"`
	StatusBefore    string `json:"status_before,omitempty"`
	StatusAfter     string `json:"status_after,omitempty"`
	AgeS            int64  `json:"age_s,omitempty"`
	TranscriptPath  string `json:"transcript_path,omitempty"`
	TranscriptBytes int64  `json:"transcript_bytes,omitempty"`
	Reason          string `json:"reason,omitempty"`
	Result          string `json:"result"`
}

// ZombieCloseReport 是一次收口的完整报告；CLI 直接把它序列化为审计行。
type ZombieCloseReport struct {
	TS                    string              `json:"ts,omitempty"`
	Event                 string              `json:"event,omitempty"`
	DryRun                bool                `json:"dry_run"`
	Candidates            int                 `json:"candidates"`
	Closed                int                 `json:"closed"`
	WouldClose            int                 `json:"would_close"`
	Verified              int                 `json:"verified"`
	SkippedLiveConnection int                 `json:"skipped_live_connection"`
	SkippedGrowing        int                 `json:"skipped_growing"`
	SkippedRecent         int                 `json:"skipped_recent"`
	SkippedMissingFile    int                 `json:"skipped_missing_transcript"`
	SkippedNotInProgress  int                 `json:"skipped_not_in_progress"`
	SkippedLimit          int                 `json:"skipped_limit"`
	Actions               []ZombieCloseAction `json:"actions,omitempty"`
	Warnings              []string            `json:"warnings,omitempty"`
}

// CloseZombieSessions 收口满足安全条件的 codeg in_progress 僵尸会话。
func CloseZombieSessions(ctx context.Context, cfg ZombieCloseConfig) (ZombieCloseReport, error) {
	rep := ZombieCloseReport{DryRun: cfg.DryRun}
	if cfg.Now.IsZero() {
		cfg.Now = time.Now()
	}
	rep.TS = cfg.Now.UTC().Format(time.RFC3339)
	if cfg.Sleep == nil {
		cfg.Sleep = time.Sleep
	}
	if cfg.API == nil {
		return rep, fmt.Errorf("zombie close: codeg API is nil")
	}
	if strings.TrimSpace(cfg.TranscriptsRoot) == "" {
		return rep, fmt.Errorf("zombie close: transcripts root is empty")
	}
	if cfg.StalledMinAge <= 0 {
		return rep, fmt.Errorf("zombie close: stalled min age must be > 0")
	}
	if cfg.SampleWindow <= 0 {
		return rep, fmt.Errorf("zombie close: sample window must be > 0")
	}
	if cfg.MaxClose < 0 {
		return rep, fmt.Errorf("zombie close: max close must be >= 0")
	}
	if cfg.MaxClose == 0 {
		cfg.MaxClose = DefaultZombieMaxClose
	}

	convs, err := cfg.API.ListAllConversations(ctx, "in_progress")
	if err != nil {
		return rep, fmt.Errorf("zombie close: %w", err)
	}
	rep.Candidates = len(convs)
	if len(convs) == 0 {
		return rep, nil
	}

	live, err := zombieLiveConversations(ctx, cfg.API)
	if err != nil {
		return rep, fmt.Errorf("zombie close: %w", err)
	}

	sort.Slice(convs, func(i, j int) bool {
		if !convs[i].UpdatedAt.Equal(convs[j].UpdatedAt) {
			return convs[i].UpdatedAt.Before(convs[j].UpdatedAt)
		}
		return convs[i].ID < convs[j].ID
	})

	planned := 0
	for _, c := range convs {
		act := ZombieCloseAction{
			ConversationID: c.ID,
			ExternalID:     c.ExternalID,
			AgentType:      c.AgentType,
			FolderID:       c.FolderID,
			GitBranch:      c.GitBranch,
			StatusBefore:   c.Status,
		}
		if strings.TrimSpace(c.Status) != "in_progress" {
			rep.SkippedNotInProgress++
			act.Result = "skipped_not_in_progress"
			act.Reason = "status is not in_progress"
			rep.Actions = append(rep.Actions, act)
			continue
		}
		if live[c.ID] {
			rep.SkippedLiveConnection++
			act.Result = "skipped_live_connection"
			act.Reason = "live ACP connection bound to conversation"
			rep.Actions = append(rep.Actions, act)
			continue
		}
		if c.ExternalID == "" {
			rep.SkippedMissingFile++
			act.Result = "skipped_missing_transcript"
			act.Reason = "conversation has no external_id; cannot prove transcript non-growth"
			rep.Actions = append(rep.Actions, act)
			continue
		}
		age := cfg.Now.Sub(c.UpdatedAt)
		if c.UpdatedAt.IsZero() || age < cfg.StalledMinAge {
			rep.SkippedRecent++
			act.Result = "skipped_recent"
			act.Reason = "conversation updated_at is missing or not stalled long enough"
			act.AgeS = int64(age / time.Second)
			rep.Actions = append(rep.Actions, act)
			continue
		}
		act.AgeS = int64(age / time.Second)

		tpath := zombieTranscriptPath(cfg.TranscriptsRoot, c.AgentType, c.ExternalID)
		if tpath == "" {
			rep.SkippedMissingFile++
			act.Result = "skipped_missing_transcript"
			act.Reason = "transcript file not found (or invalid external_id)"
			rep.Actions = append(rep.Actions, act)
			continue
		}
		st1, err := os.Stat(tpath)
		if err != nil || !st1.Mode().IsRegular() {
			rep.SkippedMissingFile++
			act.Result = "skipped_missing_transcript"
			act.Reason = "transcript stat failed"
			if err != nil {
				act.Reason = "transcript stat failed: " + err.Error()
			}
			rep.Actions = append(rep.Actions, act)
			continue
		}
		act.TranscriptPath = tpath
		act.TranscriptBytes = st1.Size()
		// 转录最近仍有写入也不能当僵尸：DB 行可能只是没更新 updated_at，
		// 但转录说明 agent 还在产出，宁可漏收口也不误杀。
		if cfg.Now.Sub(st1.ModTime()) < cfg.StalledMinAge {
			rep.SkippedRecent++
			act.Result = "skipped_recent"
			act.Reason = "transcript mtime is newer than stalled threshold"
			rep.Actions = append(rep.Actions, act)
			continue
		}
		if planned >= cfg.MaxClose {
			rep.SkippedLimit++
			act.Result = "skipped_limit"
			act.Reason = fmt.Sprintf("max close limit %d reached", cfg.MaxClose)
			rep.Actions = append(rep.Actions, act)
			continue
		}

		// 双快照：间隔 SampleWindow 后再 stat + 复核状态/活连接。
		cfg.Sleep(cfg.SampleWindow)
		st2, err := os.Stat(tpath)
		if err != nil || !st2.Mode().IsRegular() {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("conversation %d: transcript disappeared during sample window: %v", c.ID, err))
			act.Result = "skipped_missing_transcript"
			act.Reason = "transcript disappeared during sample window"
			rep.Actions = append(rep.Actions, act)
			continue
		}
		act.TranscriptBytes = st2.Size()
		if st2.Size() != st1.Size() || !st2.ModTime().Equal(st1.ModTime()) {
			rep.SkippedGrowing++
			act.Result = "skipped_growing"
			act.Reason = "transcript grew between two snapshots"
			rep.Actions = append(rep.Actions, act)
			continue
		}

		// 复核：采样窗口内状态必须仍是 in_progress，且仍无活连接。
		nowConvs, err := cfg.API.ListAllConversations(ctx, "in_progress")
		if err != nil {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("conversation %d: recheck list failed: %v", c.ID, err))
			act.Result = "skipped_recheck_error"
			act.Reason = "recheck list conversations failed"
			rep.Actions = append(rep.Actions, act)
			continue
		}
		stillInProgress := false
		for _, nc := range nowConvs {
			if nc.ID == c.ID && strings.TrimSpace(nc.Status) == "in_progress" {
				stillInProgress = true
				break
			}
		}
		if !stillInProgress {
			rep.SkippedNotInProgress++
			act.Result = "skipped_not_in_progress"
			act.Reason = "status changed during sample window"
			rep.Actions = append(rep.Actions, act)
			continue
		}
		liveNow, err := zombieLiveConversations(ctx, cfg.API)
		if err != nil {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("conversation %d: recheck connections failed: %v", c.ID, err))
			act.Result = "skipped_recheck_error"
			act.Reason = "recheck live connections failed"
			rep.Actions = append(rep.Actions, act)
			continue
		}
		if liveNow[c.ID] {
			rep.SkippedLiveConnection++
			act.Result = "skipped_live_connection"
			act.Reason = "live ACP connection appeared during sample window"
			rep.Actions = append(rep.Actions, act)
			continue
		}

		if cfg.DryRun {
			planned++
			rep.WouldClose++
			act.StatusAfter = "cancelled"
			act.Result = "dry-run"
			act.Reason = "all zombie criteria met; would cancel via /api/update_conversation_status"
			rep.Actions = append(rep.Actions, act)
			continue
		}

		if err := cfg.API.UpdateConversationStatus(ctx, c.ID, "cancelled"); err != nil {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("conversation %d: cancel failed: %v", c.ID, err))
			act.Result = "error"
			act.Reason = err.Error()
			rep.Actions = append(rep.Actions, act)
			continue
		}
		planned++
		act.StatusAfter = "cancelled"
		act.Result = "cancelled"
		act.Reason = "zombie: stalled + transcript non-growing + no live connection"
		rep.Closed++

		// 更新后回读校验；读回失败或状态不符要留 warning，不谎报 verified。
		all, verr := cfg.API.ListAllConversations(ctx, "")
		if verr != nil {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("conversation %d: verify list failed: %v", c.ID, verr))
		} else {
			ok := false
			for _, v := range all {
				if v.ID == c.ID && strings.TrimSpace(v.Status) == "cancelled" {
					ok = true
					break
				}
			}
			if ok {
				rep.Verified++
			} else {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("conversation %d: status is not cancelled after update", c.ID))
			}
		}
		rep.Actions = append(rep.Actions, act)
	}
	return rep, nil
}

// zombieLiveConversations 通过现有的 acp_list_connections + 每条连接的快照
// 构造"当前仍被活连接绑定的 conversation id"集合。任何一条快照读失败都
// 整体报错 fail-closed——读不到连接归属时不能证明"无活连接"。
func zombieLiveConversations(ctx context.Context, api ZombieConversationAPI) (map[int64]bool, error) {
	conns, err := api.ListConnections(ctx)
	if err != nil {
		return nil, fmt.Errorf("list codeg connections: %w", err)
	}
	live := map[int64]bool{}
	for _, c := range conns {
		snap, err := api.GetSessionSnapshot(ctx, c.ID)
		if err != nil {
			return nil, fmt.Errorf("snapshot connection %s: %w", c.ID, err)
		}
		if snap != nil && snap.ConversationID != nil {
			live[*snap.ConversationID] = true
		}
	}
	return live, nil
}

// zombieTranscriptPath 按 codeg 布局 <root>/<registry-id>/<external-id>.jsonl
// 查找转录。custom agent 的 registry id 就是 wire 去掉 custom: 前缀；内置 agent
// 用 codeg-history 的 registry 映射。首选路径不存在时，再在 root 下扫一层目录
// 找同名文件（覆盖历史/版本差异），不做递归全盘扫描。
func zombieTranscriptPath(root, agentType, externalID string) string {
	root = strings.TrimSpace(root)
	externalID = strings.TrimSpace(externalID)
	if root == "" || externalID == "" {
		return ""
	}
	if externalID != filepath.Base(externalID) || strings.ContainsAny(externalID, `/\`) || externalID == "." || externalID == ".." {
		return ""
	}
	filename := externalID + ".jsonl"
	if dir := zombieAgentRegistryID(agentType); dir != "" {
		if dir == filepath.Base(dir) && dir != "." && dir != ".." {
			p := filepath.Join(root, dir, filename)
			if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() {
				return p
			}
		}
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		p := filepath.Join(root, e.Name(), filename)
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() {
			return p
		}
	}
	return ""
}

// zombieAgentRegistryID 把 codeg wire agent_type 映射到 acp-transcripts 目录名。
func zombieAgentRegistryID(agentType string) string {
	s := strings.TrimSpace(agentType)
	s = strings.TrimPrefix(s, "custom:")
	switch s {
	case "claude_code":
		return "claude-acp"
	case "codex":
		return "codex-acp"
	case "gemini":
		return "gemini"
	case "open_claw":
		return "openclaw-acp"
	case "open_code":
		return "opencode"
	case "cline":
		return "cline"
	case "hermes":
		return "hermes"
	case "code_buddy":
		return "codebuddy-code"
	case "kimi_code":
		return "kimi-code"
	case "pi":
		return "pi-acp"
	case "grok":
		return "grok-build"
	case "cursor":
		return "cursor"
	case "deepseek":
		return "deepseek-acp"
	case "qoder":
		return "qoder-cli"
	case "antigravity":
		return "antigravity-acp"
	case "kiro":
		return "kiro-cli"
	case "zcode":
		return "codeg-zcode-acp"
	case "trae":
		return "codeg-trae-cli"
	case "command_code":
		return "codeg-command-code"
	case "minimax_code":
		return "codeg-minimax-code"
	}
	return s
}
