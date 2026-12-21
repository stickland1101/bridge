package dash

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/sched"
)

const (
	// transcriptFreshAfter 与 cmd/bridge/agent.go 的 -stale-after 默认值一致：
	// 只有最近仍在增长（mtime 在窗口内）且尾部不是 turn_end 的转录才算 live。
	transcriptFreshAfter = 15 * time.Minute
	registryEventScope   = "sessions.jsonl 有界事件尾部 + shim 存活判断（逻辑会话；不含转录）"
	codegConnectionScope = "codeg /api/acp_list_connections（按连接 ID 去重；不含转录）"
	reconcileScope       = "独立观测：事件 registry、Relay 执行端 agents、Codeg ACP 连接；只比较计数/存在性，不证明身份一致，不相加；缺失不按 0"
)

// SessionTranscripts 是磁盘转录（codeg acp-transcripts）的 live 统计。
// 只把最近新鲜且尾部未收敛（不是 turn_end，且不是仅 usage_update）的
// .jsonl 算 live；.jsonl.gz 是已归档的settled转录，永不参与。
type SessionTranscripts struct {
	Known          bool             `json:"known"`
	Status         string           `json:"status,omitempty"`
	Path           string           `json:"path,omitempty"`
	Live           int64            `json:"live"`
	Fresh          int64            `json:"fresh,omitempty"`
	Settled        int64            `json:"settled,omitempty"`
	UsageOnly      int64            `json:"usage_only,omitempty"`
	StaleSkipped   int64            `json:"stale_skipped,omitempty"`
	ArchiveSkipped int64            `json:"archive_skipped,omitempty"`
	Unreadable     int64            `json:"unreadable,omitempty"`
	StaleSession   int64            `json:"stale_session_skipped,omitempty"`
	Deduped        int64            `json:"deduped,omitempty"`
	LiveByPool     map[string]int64 `json:"live_by_pool,omitempty"`
	LiveIDs        []string         `json:"live_ids,omitempty"`
	poolIDs        map[string]string
	UpdatedAt      int64  `json:"updated_at,omitempty"`
	AgeS           *int64 `json:"age_s,omitempty"`
	Error          string `json:"error,omitempty"`
	Scope          string `json:"scope"`
	Detail         string `json:"detail,omitempty"`
}

// CodegConnections is an API observation, never supplemented by transcripts.
type CodegConnections struct {
	Known     bool   `json:"known"`
	Status    string `json:"status"`
	Count     *int64 `json:"count,omitempty"`
	RawRows   int64  `json:"raw_rows,omitempty"`
	Deduped   int64  `json:"deduped,omitempty"`
	UpdatedAt int64  `json:"updated_at,omitempty"`
	AgeS      *int64 `json:"age_s,omitempty"`
	Error     string `json:"error,omitempty"`
	Scope     string `json:"scope"`
	Detail    string `json:"detail,omitempty"`
}

// ReconcileSource contains a current count for ok, a last known count for
// stale, and no count for no_data/error.
type ReconcileSource struct {
	Key       string           `json:"key"`
	Label     string           `json:"label"`
	Status    string           `json:"status"`
	Count     *int64           `json:"count,omitempty"`
	Unit      string           `json:"unit"`
	ByPool    map[string]int64 `json:"by_pool,omitempty"`
	UpdatedAt int64            `json:"updated_at,omitempty"`
	AgeS      *int64           `json:"age_s,omitempty"`
	Stale     bool             `json:"stale,omitempty"`
	Scope     string           `json:"scope"`
	Detail    string           `json:"detail,omitempty"`
	Error     string           `json:"error,omitempty"`
}

// ReconcileCheck 是一条两源比较；存在性/数值失配为 mismatch（UI 红标），
// 任一源缺失、报错或过期导致无法比较为 degraded（UI 红标降级说明）。
type ReconcileCheck struct {
	Key     string `json:"key"`
	Left    string `json:"left"`
	Right   string `json:"right"`
	Kind    string `json:"kind"`
	Status  string `json:"status"` // ok | mismatch | degraded
	LeftN   *int64 `json:"left_count,omitempty"`
	RightN  *int64 `json:"right_count,omitempty"`
	Delta   *int64 `json:"delta,omitempty"`
	Message string `json:"message"`
}

// SessionReconciliation 是三源会话对账结果。各源口径不同，只比较、
// 绝不相加；Mismatch/Degraded 任一为真时 UI 必须显式红标。
type SessionReconciliation struct {
	OK        bool              `json:"ok"`
	Mismatch  bool              `json:"mismatch"`
	Degraded  bool              `json:"degraded"`
	Summary   string            `json:"summary"`
	Scope     string            `json:"scope"`
	UpdatedAt int64             `json:"updated_at"`
	AgeS      *int64            `json:"age_s,omitempty"`
	Sources   []ReconcileSource `json:"sources"`
	Checks    []ReconcileCheck  `json:"checks"`
}

func cloneSessionTranscripts(tr *SessionTranscripts) *SessionTranscripts {
	if tr == nil {
		return nil
	}
	out := *tr
	if tr.LiveByPool != nil {
		out.LiveByPool = make(map[string]int64, len(tr.LiveByPool))
		for k, v := range tr.LiveByPool {
			out.LiveByPool[k] = v
		}
	}
	out.LiveIDs = append([]string{}, tr.LiveIDs...)
	if tr.poolIDs != nil {
		out.poolIDs = make(map[string]string, len(tr.poolIDs))
		for k, v := range tr.poolIDs {
			out.poolIDs[k] = v
		}
	}
	if tr.AgeS != nil {
		v := *tr.AgeS
		out.AgeS = &v
	}
	return &out
}

func cloneCodegConnections(c *CodegConnections) *CodegConnections {
	if c == nil {
		return nil
	}
	out := *c
	if c.Count != nil {
		out.Count = ptrInt64(*c.Count)
	}
	if c.AgeS != nil {
		v := *c.AgeS
		out.AgeS = &v
	}
	return &out
}

func cloneSessionReconciliation(rc *SessionReconciliation) *SessionReconciliation {
	if rc == nil {
		return nil
	}
	out := *rc
	if rc.AgeS != nil {
		v := *rc.AgeS
		out.AgeS = &v
	}
	out.Sources = make([]ReconcileSource, len(rc.Sources))
	for i := range rc.Sources {
		s := rc.Sources[i]
		if s.Count != nil {
			v := *s.Count
			s.Count = &v
		}
		if s.AgeS != nil {
			v := *s.AgeS
			s.AgeS = &v
		}
		if s.ByPool != nil {
			byPool := make(map[string]int64, len(s.ByPool))
			for k, v := range s.ByPool {
				byPool[k] = v
			}
			s.ByPool = byPool
		}
		out.Sources[i] = s
	}
	out.Checks = make([]ReconcileCheck, len(rc.Checks))
	for i := range rc.Checks {
		c := rc.Checks[i]
		if c.LeftN != nil {
			v := *c.LeftN
			c.LeftN = &v
		}
		if c.RightN != nil {
			v := *c.RightN
			c.RightN = &v
		}
		if c.Delta != nil {
			v := *c.Delta
			c.Delta = &v
		}
		out.Checks[i] = c
	}
	return &out
}

// transcriptDir 解析转录目录：显式配置 > KeeperSnapshot 路径 > 环境变量 >
// 默认 ~/.local/share/codeg/acp-transcripts。
func (c *Collector) transcriptDir() string {
	if c == nil {
		return ""
	}
	if p := strings.TrimSpace(c.cfg.TranscriptsDir); p != "" {
		return p
	}
	if c.cfg.KeeperSnapshot != nil {
		if p := strings.TrimSpace(c.cfg.KeeperSnapshot.TranscriptsPath); p != "" {
			return p
		}
	}
	if p := strings.TrimSpace(os.Getenv("CODEG_ACP_TRANSCRIPTS")); p != "" {
		return p
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".local", "share", "codeg", "acp-transcripts")
	}
	return ""
}

// transcriptTailKind 读取转录尾部最后一条有效记录的类型。
// 跳过尾部的 usage_update（仅用量事件不代表新回合）；遇到 turn_end 或
// 其它事件即返回。返回 ok=false 表示空文件/不可解析。
func transcriptTailKind(path string) (kind string, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() <= 0 {
		return "", false
	}
	const maxTail = 128 * 1024
	start := st.Size() - maxTail
	if start < 0 {
		start = 0
	}
	buf := make([]byte, st.Size()-start)
	if _, err := f.ReadAt(buf, start); err != nil && !errors.Is(err, io.EOF) {
		return "", false
	}
	lines := strings.Split(string(buf), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" || !strings.HasPrefix(line, "{") {
			continue
		}
		var rec struct {
			K             string `json:"k"`
			Kind          string `json:"kind"`
			Type          string `json:"type"`
			SessionUpdate string `json:"sessionUpdate"`
			Update        struct {
				SessionUpdate string `json:"sessionUpdate"`
			} `json:"update"`
			Params struct {
				Update struct {
					SessionUpdate string `json:"sessionUpdate"`
				} `json:"update"`
			} `json:"params"`
			P struct {
				SessionUpdate string `json:"sessionUpdate"`
				Kind          string `json:"kind"`
			} `json:"p"`
		}
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			return "", false
		}
		k := strings.TrimSpace(rec.K)
		if k == "" {
			k = strings.TrimSpace(rec.Kind)
		}
		if k == "" {
			k = strings.TrimSpace(rec.SessionUpdate)
		}
		if k == "" {
			k = strings.TrimSpace(rec.Update.SessionUpdate)
		}
		if k == "" {
			k = strings.TrimSpace(rec.Params.Update.SessionUpdate)
		}
		if k == "" {
			k = strings.TrimSpace(rec.Type)
		}
		if k == "" {
			k = strings.TrimSpace(rec.P.SessionUpdate)
		}
		if k == "" {
			k = strings.TrimSpace(rec.P.Kind)
		}
		if k == "" {
			continue
		}
		if (k == "update" || k == "session/update") && strings.TrimSpace(rec.P.SessionUpdate) == "usage_update" {
			k = "usage_update"
		}
		if k == "usage_update" {
			kind = k
			ok = true
			continue
		}
		return k, true
	}
	return kind, ok
}

func transcriptPoolForID(poolByID map[string]string, rawID string) string {
	id := strings.ToLower(strings.TrimSpace(rawID))
	if p := poolByID[id]; p != "" {
		return p
	}
	return OverviewPoolLocal
}

// scanTranscriptSessions 扫描转录目录（递归：每个 agent 一个子目录）。
// 规则与 cmd/bridge/agent.go 的 liveFromTranscripts 对齐：mtime 新鲜且
// 尾部不是 turn_end；另按本任务口径排除仅 usage_update 的尾部。
func scanTranscriptSessions(dir string, now time.Time, staleAfter time.Duration, poolByID map[string]string, staleIDs ...map[string]bool) *SessionTranscripts {
	out := &SessionTranscripts{
		Status:    DataSourceStatusNoData,
		Path:      dir,
		poolIDs:   map[string]string{},
		UpdatedAt: now.Unix(),
		Scope:     "codeg acp-transcripts 磁盘转录（.jsonl；按会话 UUID/文件名去重；mtime 新鲜且尾部非 turn_end/仅 usage_update；.jsonl.gz 归档永不计数）",
	}
	// 只在扫描成功（Known）时发布逐池数字：目录缺失/不可读时带 0 的
	// live_by_pool 会被误读成“观测到 0 个会话”。已知为空才是可信的 0。
	byPool := map[string]int64{}
	for _, pool := range overviewPoolOrder {
		byPool[pool] = 0
	}
	if strings.TrimSpace(dir) == "" {
		out.Detail = "未配置转录目录（CODEG_ACP_TRANSCRIPTS）"
		return out
	}
	st, err := os.Stat(dir)
	if err != nil {
		if os.IsNotExist(err) {
			out.Detail = "转录目录不存在: " + dir
			return out
		}
		out.Status = DataSourceStatusError
		out.Error = err.Error()
		out.Detail = "读取转录目录失败"
		return out
	}
	if !st.IsDir() {
		out.Status = DataSourceStatusError
		out.Error = "转录路径不是目录: " + dir
		return out
	}
	if staleAfter <= 0 {
		staleAfter = transcriptFreshAfter
	}
	seen := map[string]bool{}
	var maxMtime int64
	err = filepath.WalkDir(dir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			out.Unreadable++
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		name := d.Name()
		lower := strings.ToLower(name)
		if !strings.HasSuffix(lower, ".jsonl") {
			if strings.HasSuffix(lower, ".jsonl.gz") || strings.HasSuffix(lower, ".gz") {
				out.ArchiveSkipped++
			}
			return nil
		}
		info, infoErr := d.Info()
		if infoErr != nil || !info.Mode().IsRegular() {
			out.Unreadable++
			return nil
		}
		rawID := strings.TrimSuffix(name, filepath.Ext(name))
		key := strings.ToLower(strings.TrimSpace(rawID))
		if key == "" {
			out.Unreadable++
			return nil
		}
		if info.ModTime().Unix() > maxMtime {
			maxMtime = info.ModTime().Unix()
		}
		if len(staleIDs) > 0 && staleIDs[0][key] {
			out.StaleSession++
			return nil
		}
		if now.Sub(info.ModTime()) > staleAfter {
			out.StaleSkipped++
			return nil
		}
		kind, readable := transcriptTailKind(path)
		if !readable {
			out.Unreadable++
			out.Settled++
			return nil
		}
		if kind == "turn_end" {
			out.Settled++
			return nil
		}
		if kind == "usage_update" {
			out.UsageOnly++
			return nil
		}
		out.Fresh++
		if seen[key] {
			out.Deduped++
			return nil
		}
		seen[key] = true
		out.Live++
		pool := transcriptPoolForID(poolByID, rawID)
		byPool[pool]++
		out.poolIDs[key] = pool
		out.LiveIDs = append(out.LiveIDs, rawID)
		return nil
	})
	if err != nil {
		out.Status = DataSourceStatusError
		out.Known = false
		out.Error = err.Error()
		out.Live = 0
		out.LiveByPool = nil
		out.LiveIDs = nil
		out.poolIDs = map[string]string{}
		return out
	}
	out.Status = DataSourceStatusOK
	out.Known = true
	out.LiveByPool = byPool
	if maxMtime > 0 {
		out.UpdatedAt = maxMtime
		out.AgeS = dataSourceAge(now.Unix(), maxMtime)
	} else {
		out.AgeS = dataSourceAge(now.Unix(), now.Unix())
	}
	sort.Strings(out.LiveIDs)
	out.Detail = fmt.Sprintf("live=%d fresh=%d settled=%d usage_only=%d stale_skipped=%d stale_session=%d archive_skipped=%d unreadable=%d deduped=%d",
		out.Live, out.Fresh, out.Settled, out.UsageOnly, out.StaleSkipped, out.StaleSession, out.ArchiveSkipped, out.Unreadable, out.Deduped)
	return out
}

// mergeTranscriptsIntoRegistry 把转录新发现的活会话按实例 UUID 与事件流
// 已计会话去重后并入 SessionRegistry：重叠只计一次，新增补进对应池，
// 不重复计同名会话。
func mergeTranscriptsIntoRegistry(reg *SessionRegistry, tr *SessionTranscripts, now int64) *SessionRegistry {
	if reg == nil {
		if tr == nil || !tr.Known {
			return nil
		}
		reg = &SessionRegistry{
			Known:          true,
			TranscriptOnly: true,
			LiveByPool:     map[string]int64{},
			LiveByBackend:  map[string]int64{},
		}
		for _, pool := range overviewPoolOrder {
			reg.LiveByPool[pool] = 0
		}
	}
	if tr == nil || !tr.Known {
		if reg.UpdatedAt == 0 && now > 0 {
			reg.UpdatedAt = now
			reg.AgeS = dataSourceAge(now, now)
		}
		return reg
	}
	if reg.LiveByPool == nil {
		reg.LiveByPool = map[string]int64{}
	}
	if reg.LiveByBackend == nil {
		reg.LiveByBackend = map[string]int64{}
	}
	seen := map[string]bool{}
	stale := map[string]bool{}
	for _, id := range reg.StaleSIDs {
		stale[normalizeSessionID(id)] = true
	}
	for _, id := range reg.seenIDs {
		seen[normalizeSessionID(id)] = true
	}
	if len(seen) == 0 {
		for _, id := range reg.LiveIDs {
			seen[normalizeSessionID(id)] = true
		}
	}
	reg.TranscriptLive = int64(0)
	reg.TranscriptAdded = 0
	reg.TranscriptOverlap = 0
	for _, rawID := range tr.LiveIDs {
		key := strings.ToLower(strings.TrimSpace(rawID))
		if key == "" || stale[key] {
			continue
		}
		if seen[key] {
			reg.TranscriptOverlap++
			continue
		}
		seen[key] = true
		reg.TranscriptAdded++
		reg.Live++
		pool := transcriptPoolForID(map[string]string{}, rawID)
		// 用转录统计里的池归属（scan 已按事件 SID 映射）。
		if tr.poolIDs != nil {
			if p := tr.poolIDs[key]; p != "" {
				pool = p
			}
		}
		reg.LiveByPool[pool]++
		reg.LiveByBackend["local"]++
		reg.LiveIDs = append(reg.LiveIDs, rawID)
		reg.seenIDs = append(reg.seenIDs, key)
	}
	reg.TranscriptLive = tr.Live
	if tr.UpdatedAt > reg.UpdatedAt {
		reg.UpdatedAt = tr.UpdatedAt
	}
	if now > 0 {
		if reg.UpdatedAt == 0 {
			reg.UpdatedAt = now
		}
		reg.AgeS = dataSourceAge(now, reg.UpdatedAt)
	}
	return reg
}

// collectCodegConnections reads only the API and deduplicates connection IDs.
func collectCodegConnections(ctx context.Context, api sched.CodegConnectionAPI, now int64) *CodegConnections {
	out := &CodegConnections{Status: DataSourceStatusNoData, Scope: codegConnectionScope}
	if api == nil {
		home, err := os.UserHomeDir()
		if err == nil && home != "" {
			if discovered, derr := sched.NewCodegAPI(home); derr == nil {
				api = discovered
			} else if strings.Contains(derr.Error(), "未找到 CODEG_TOKEN") || strings.Contains(derr.Error(), "CODEG_TOKEN") {
				out.Detail = "codeg API 未配置: " + derr.Error()
			} else {
				out.Status = DataSourceStatusError
				out.Error = derr.Error()
				out.Detail = "codeg API 配置无效"
				return out
			}
		}
	}
	if api == nil {
		if out.Detail == "" {
			out.Detail = "codeg 连接 API 不可用"
		}
		return out
	}
	if ctx == nil {
		ctx = context.Background()
	}
	callCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	conns, err := api.ListConnections(callCtx)
	if err != nil {
		out.Status = DataSourceStatusError
		out.Error = err.Error()
		out.Detail = "codeg /api/acp_list_connections 调用失败"
		return out
	}
	ids := make(map[string]struct{}, len(conns))
	for _, c := range conns {
		key := normalizeSessionID(c.ID)
		if key == "" {
			out.Status = DataSourceStatusError
			out.Error = "codeg connection without an ID"
			return out
		}
		ids[key] = struct{}{}
	}
	out.Known = true
	out.Status = DataSourceStatusOK
	out.UpdatedAt = now
	out.AgeS = dataSourceAge(now, now)
	out.Count = ptrInt64(int64(len(ids)))
	out.RawRows = int64(len(conns))
	out.Deduped = out.RawRows - *out.Count
	out.Detail = fmt.Sprintf("connections=%d raw_rows=%d deduped=%d", *out.Count, out.RawRows, out.Deduped)
	return out
}

func ptrInt64(v int64) *int64 { return &v }

func reconcileSourceByKey(sources []ReconcileSource, key string) ReconcileSource {
	for i := range sources {
		if sources[i].Key == key {
			return sources[i]
		}
	}
	return ReconcileSource{Key: key, Status: DataSourceStatusNoData}
}

func labelForReconcileKey(key string) string {
	switch key {
	case "session_registry":
		return "会话事件 registry"
	case "relay_agents":
		return "Relay 执行端"
	case "codeg_connections":
		return "Codeg 连接"
	default:
		return key
	}
}

func statusTextForReconcile(status string) string {
	switch status {
	case DataSourceStatusOK:
		return "OK"
	case DataSourceStatusError:
		return "Error"
	case DataSourceStatusStale:
		return "Stale"
	default:
		return "No Data"
	}
}

func buildCheck(key string, left, right ReconcileSource, kind string) ReconcileCheck {
	c := ReconcileCheck{Key: key, Left: left.Key, Right: right.Key, Kind: kind}
	if left.Count != nil {
		c.LeftN = ptrInt64(*left.Count)
	}
	if right.Count != nil {
		c.RightN = ptrInt64(*right.Count)
	}
	if left.Status != DataSourceStatusOK || right.Status != DataSourceStatusOK || left.Count == nil || right.Count == nil {
		c.Status = "degraded"
		c.Message = fmt.Sprintf("%s=%s / %s=%s，无法对账（缺源不按 0）",
			left.Label, statusTextForReconcile(left.Status), right.Label, statusTextForReconcile(right.Status))
		return c
	}
	if left.Stale || right.Stale {
		c.Status = "degraded"
		c.Message = fmt.Sprintf("%s=%d / %s=%d，数据过期，对账降级", left.Label, *left.Count, right.Label, *right.Count)
		return c
	}
	l, r := *left.Count, *right.Count
	switch kind {
	case "numeric":
		delta := l - r
		c.Delta = ptrInt64(delta)
		if delta != 0 {
			c.Status = "mismatch"
			c.Message = fmt.Sprintf("%s=%d ≠ %s=%d（差 %+d）", left.Label, l, right.Label, r, delta)
		} else {
			c.Status = "ok"
			c.Message = fmt.Sprintf("%s=%d = %s=%d", left.Label, l, right.Label, r)
		}
	default: // presence：不同口径不能混加，只对账“是否存在”
		if (l > 0) != (r > 0) {
			c.Status = "mismatch"
			c.Message = fmt.Sprintf("%s=%d 与 %s=%d 存在性失配（口径不同，禁混加）", left.Label, l, right.Label, r)
		} else {
			c.Status = "ok"
			c.Message = fmt.Sprintf("%s=%d / %s=%d 存在性一致（口径不同，仅对账）", left.Label, l, right.Label, r)
		}
	}
	return c
}

// relayPoolKey maps an executor/backend name to one of the three leased-runtime
// pools. Names that do not identify a pool stay empty: they are reported as
// unattributed, never folded into a synthetic pool.
func relayPoolKey(backend string) string {
	if pool := leasePoolKind(sourceForBackend(backend)); pool != "" {
		return pool
	}
	b := strings.ToLower(strings.TrimSpace(backend))
	switch {
	case strings.HasPrefix(b, "local"), strings.HasPrefix(b, "resident"):
		return OverviewPoolLocal
	}
	return ""
}

// relayAgentsByPool attributes each relay group's live agent count only when
// the group's configured members all belong to one pool. A group spanning
// pools (or with unknown members) is unattributed: splitting its aggregate
// count would be a guess. Observed zeros are kept as map entries; a pool with
// no observed group is absent, not zero.
func relayAgentsByPool(groups []RelayGroup) (byPool map[string]int64, unattributed int64) {
	for _, g := range groups {
		pools := map[string]bool{}
		seen := map[string]bool{}
		unknown := false
		for _, names := range [][]string{g.Members, g.Backends} {
			for _, name := range names {
				name = strings.TrimSpace(name)
				if name == "" || seen[name] {
					continue
				}
				seen[name] = true
				if pool := relayPoolKey(name); pool != "" {
					pools[pool] = true
				} else {
					unknown = true
				}
			}
		}
		switch {
		case len(pools) == 1 && !unknown:
			for pool := range pools {
				if byPool == nil {
					byPool = map[string]int64{}
				}
				byPool[pool] += int64(g.Agents)
			}
		default:
			if g.Agents > 0 {
				unattributed += int64(g.Agents)
			}
		}
	}
	return byPool, unattributed
}

// buildSessionReconciliation compares independent observations. Count equality
// between the registry and Codeg is a diagnostic, not an identity match. Relay
// counts registrations, not sessions, so comparisons with Relay are presence-only.
func buildSessionReconciliation(reg *SessionRegistry, registryErr string, relay *RelayState, codeg *CodegConnections, now int64) *SessionReconciliation {
	rc := &SessionReconciliation{
		Scope:     reconcileScope,
		UpdatedAt: now,
		Sources:   make([]ReconcileSource, 0, 3),
		Checks:    make([]ReconcileCheck, 0, 3),
	}
	registry := ReconcileSource{
		Key:    "session_registry",
		Label:  labelForReconcileKey("session_registry"),
		Status: DataSourceStatusNoData,
		Unit:   "live 会话",
		Scope:  registryEventScope,
	}
	if registryErr != "" {
		registry.Status = DataSourceStatusError
		registry.Error = registryErr
	} else if reg != nil && reg.Known {
		registry.Status = DataSourceStatusOK
		registry.Count = ptrInt64(reg.Live)
		registry.ByPool = make(map[string]int64, len(reg.LiveByPool))
		for k, v := range reg.LiveByPool {
			registry.ByPool[k] = v
		}
		registry.UpdatedAt = reg.UpdatedAt
		if reg.AgeS != nil {
			v := *reg.AgeS
			registry.AgeS = &v
		}
		registry.Detail = fmt.Sprintf("event_live=%d stale_sids=%d source=%s", reg.Live, len(reg.StaleSIDs), reg.Source)
	} else {
		registry.Detail = "sessions.jsonl 未配置或不存在"
	}
	rc.Sources = append(rc.Sources, registry)

	relaySrc := ReconcileSource{
		Key:    "relay_agents",
		Label:  labelForReconcileKey("relay_agents"),
		Status: DataSourceStatusNoData,
		Unit:   "relay agents",
		Scope:  "relay-status.json groups[].agents（执行端注册口径，非会话槽；只做存在性对账，不相加）；by_pool 仅按组成员归属，跨池组不拆",
	}
	if relay != nil {
		if relay.Error != "" {
			relaySrc.Status = DataSourceStatusError
			relaySrc.Error = relay.Error
			relaySrc.Detail = "relay 状态读取失败"
		} else if !relay.Observed && !relay.Reported && relay.Updated == 0 {
			relaySrc.Detail = "relay 状态文件尚未上报"
		} else {
			var total int64
			for i := range relay.Groups {
				total += int64(relay.Groups[i].Agents)
			}
			relaySrc.Status = DataSourceStatusOK
			relaySrc.Count = ptrInt64(total)
			byPool, unattributed := relayAgentsByPool(relay.Groups)
			relaySrc.ByPool = byPool
			relaySrc.UpdatedAt = relay.Updated
			if now > 0 && relay.Updated > 0 {
				relaySrc.AgeS = dataSourceAge(now, relay.Updated)
			}
			relaySrc.Stale = relay.Stale
			if relay.Stale {
				relaySrc.Status = DataSourceStatusStale
			}
			relaySrc.Detail = fmt.Sprintf("groups=%d agents=%d stale=%t", len(relay.Groups), total, relay.Stale)
			if unattributed > 0 {
				relaySrc.Detail += fmt.Sprintf(" unattributed=%d", unattributed)
			}
		}
	} else {
		relaySrc.Detail = "未配置 relay 状态源"
	}
	rc.Sources = append(rc.Sources, relaySrc)

	codegSrc := ReconcileSource{
		Key:    "codeg_connections",
		Label:  labelForReconcileKey("codeg_connections"),
		Status: DataSourceStatusNoData,
		Unit:   "ACP 连接",
		Scope:  codegConnectionScope,
	}
	if codeg != nil {
		codegSrc.Status = codeg.Status
		if codegSrc.Status == "" {
			codegSrc.Status = DataSourceStatusNoData
		}
		if codegSrc.Status == DataSourceStatusOK && codeg.Count != nil {
			codegSrc.Count = ptrInt64(*codeg.Count)
			codegSrc.UpdatedAt = codeg.UpdatedAt
			codegSrc.AgeS = codeg.AgeS
			codegSrc.Detail = codeg.Detail
		} else {
			codegSrc.Error = codeg.Error
			codegSrc.Detail = codeg.Detail
		}
	} else {
		codegSrc.Detail = "未采集 codeg 连接源"
	}
	rc.Sources = append(rc.Sources, codegSrc)

	regSrc := reconcileSourceByKey(rc.Sources, "session_registry")
	relSrc := reconcileSourceByKey(rc.Sources, "relay_agents")
	cgSrc := reconcileSourceByKey(rc.Sources, "codeg_connections")
	rc.Checks = append(rc.Checks,
		buildCheck("registry_vs_codeg", regSrc, cgSrc, "numeric"),
		buildCheck("registry_vs_relay", regSrc, relSrc, "presence"),
		buildCheck("relay_vs_codeg", relSrc, cgSrc, "presence"),
	)

	mismatchN, degradedN := 0, 0
	for _, c := range rc.Checks {
		if c.Status == "mismatch" {
			mismatchN++
		}
		if c.Status == "degraded" {
			degradedN++
		}
	}
	rc.Mismatch = mismatchN > 0
	for _, s := range rc.Sources {
		if s.Status != DataSourceStatusOK || s.Stale {
			rc.Degraded = true
		}
	}
	if degradedN > 0 {
		rc.Degraded = true
	}
	rc.OK = !rc.Mismatch && !rc.Degraded
	missing := []string{}
	for _, s := range rc.Sources {
		if s.Status == DataSourceStatusError {
			missing = append(missing, s.Label+" Error")
		} else if s.Status == DataSourceStatusStale || s.Stale {
			missing = append(missing, s.Label+" 过期")
		} else if s.Status != DataSourceStatusOK {
			missing = append(missing, s.Label+" No Data")
		}
	}
	switch {
	case rc.Mismatch:
		rc.Summary = fmt.Sprintf("对账失配 %d 项", mismatchN)
		if len(missing) > 0 {
			rc.Summary += " · " + strings.Join(missing, "、")
		}
	case rc.Degraded:
		if len(missing) > 0 {
			rc.Summary = "对账降级 · " + strings.Join(missing, "、")
		} else {
			rc.Summary = "对账降级"
		}
	default:
		rc.Summary = "计数检查通过（不代表身份一致）"
	}
	// 聚合年龄取有数字源里最旧（最差）的一个：新鲜源不得掩盖过期源；
	// 任一有数源年龄未知则整体未知，不用 now 伪造 0 岁；没有数字则省略。
	rc.AgeS = aggregateReconcileAge(rc.Sources)
	return rc
}

// aggregateReconcileAge 汇总各源数字的新鲜度：只考虑带 count 的源，
// 返回最大年龄（最旧）；任一有数源缺 age_s 时返回 nil（未知）。
func aggregateReconcileAge(sources []ReconcileSource) *int64 {
	var oldest *int64
	haveNumber, unknown := false, false
	for i := range sources {
		if sources[i].Count == nil {
			continue
		}
		haveNumber = true
		if sources[i].AgeS == nil {
			unknown = true
			continue
		}
		if oldest == nil || *sources[i].AgeS > *oldest {
			v := *sources[i].AgeS
			oldest = &v
		}
	}
	if !haveNumber || unknown {
		return nil
	}
	return oldest
}
