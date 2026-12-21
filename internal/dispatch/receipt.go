package dispatch

import (
	"bufio"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Receipt 是完成收据：一份不可变记录，证明某 dispatch 的某一次 turn
// 以 end_turn 正常结束。收据只索引 transcript，不复制 transcript；
// transcript 若已被删/轮转，收据即失效（复用时校验）。
//
// 语义（SoduWork receipts.py 原语义）：带 requester 的完成只存一份收据，
// 重试复用该收据；重开任务再完成则产生另一份收据——重开任务必须换新
// dispatch_id，否则复用旧收据。
type Receipt struct {
	ReceiptID        string `json:"receipt_id"`
	DispatchID       string `json:"dispatch_id"`
	ExecutionRef     string `json:"execution_ref"`
	Turn             int    `json:"turn"`
	Trace            string `json:"trace,omitempty"`
	Agent            string `json:"agent,omitempty"`
	Backend          string `json:"backend,omitempty"`
	ExternalID       string `json:"external_id,omitempty"`
	StopReason       string `json:"stop_reason"`
	TranscriptPath   string `json:"transcript_path"`
	TranscriptLines  int    `json:"transcript_lines"`
	TranscriptSHA256 string `json:"transcript_sha256"`
	WorkingDir       string `json:"working_dir,omitempty"`
	GitHead          string `json:"git_head,omitempty"`
	CompletedAtMS    int64  `json:"completed_at_ms"`
}

// ReceiptIDFor 生成收据 id：rcpt-<execution_ref 前 12>-<turn 序号>。
func ReceiptIDFor(executionRef string, turn int) string {
	ref := executionRef
	if len(ref) > 12 {
		ref = ref[:12]
	}
	return fmt.Sprintf("rcpt-%s-%d", ref, turn)
}

// TranscriptInfo 是 transcript 的一次只读检查结果。
// OpenTool is one unclosed tool call in the last (open) turn.
type OpenTool struct {
	ID     string `json:"id"`
	Title  string `json:"title,omitempty"`
	Opened int64  `json:"opened,omitempty"`
}

type TranscriptInfo struct {
	Path       string
	Exists     bool
	Lines      int
	Turns      int    // turn_end 行的累计次数（即 turn 序号）
	LastKind   string // 最后一条非空记录的 k/kind
	LastStop   string // 最后一条 turn_end 的 stopReason（无则为空）
	TailSHA256 string // 尾部 64 行原始字节的 SHA-256 hex
	// UnclosedToolCalls 是最后一条 turn_end 之后未闭合 turn 里的 tool_call
	// 清单（每条 "tool_call <id> (<title>)"，最多 20 条）：unknown 通知用。
	UnclosedToolCalls []string
	// OpenTools / WaitingTokens 是同一扫描的结构化结果（看门狗与断流显式
	// 失败回包复用，不新增第二套解析器）。
	OpenTools     []OpenTool
	WaitingTokens []string
	// Compressed 为 true 表示本次经 `<path>.jsonl.gz` 透明读取
	// （转录保留治理 deploy/transcript-retention.py 压缩后）：
	// Lines/Turns/TailSHA256 与未压缩时逐字节一致，收据校验不受影响。
	Compressed bool
}

// tailLinesForHash 是收据里 transcript_sha256 取的尾部行数。
const tailLinesForHash = 64

// maxUnknownItems 是 unknown 清单的上限。
const maxUnknownItems = 20

// openTranscript 打开 transcript 内容流：普通文件直读；以 .gz 结尾或
// 明文不存在但 `<path>.gz` 存在时透明解压读（保留治理的压缩兼容）。
// 明文与归档都不存在时返回 os.ErrNotExist 包装的错误。
func openTranscript(path string) (io.ReadCloser, bool, error) {
	candidates := []string{path}
	if !strings.HasSuffix(path, ".gz") {
		candidates = append(candidates, path+".gz")
	}
	for _, candidate := range candidates {
		f, err := os.Open(candidate)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, false, err
		}
		if strings.HasSuffix(candidate, ".gz") {
			zr, err := gzip.NewReader(f)
			if err != nil {
				f.Close()
				return nil, false, err
			}
			return &gzipReadCloser{Reader: zr, closer: f}, true, nil
		}
		return f, false, nil
	}
	return nil, false, os.ErrNotExist
}

type gzipReadCloser struct {
	io.Reader
	closer io.Closer
}

func (g *gzipReadCloser) Close() error { return g.closer.Close() }

// InspectTranscript 检查 transcript 文件：行数、turn_end 累计次数、
// 最后一条的 kind/stopReason、尾部 64 行 hash、未闭合 turn 的 tool_call。
// 文件不存在时返回 Exists=false，不报错（调用方据此判“未知”而非“完成”）。
// 明文缺失但 `<path>.jsonl.gz` 归档存在（或 path 本身以 .gz 结尾）时
// 透明解压读取，Exists=true 且 Compressed=true，结果与明文逐字节一致。
func InspectTranscript(path string) (TranscriptInfo, error) {
	info := TranscriptInfo{Path: path}
	f, compressed, err := openTranscript(path)
	if err != nil {
		if os.IsNotExist(err) {
			return info, nil
		}
		return info, err
	}
	defer f.Close()
	info.Compressed = compressed
	var lines []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	if err := sc.Err(); err != nil {
		return info, err
	}
	info.Exists = true
	info.Lines = len(lines)
	// 尾部 64 行 hash。
	tail := lines
	if len(tail) > tailLinesForHash {
		tail = tail[len(tail)-tailLinesForHash:]
	}
	sum := sha256.Sum256([]byte(strings.Join(tail, "\n")))
	info.TailSHA256 = hex.EncodeToString(sum[:])
	// 逐行解析：turn_end 计数 + 最后 kind/stopReason + 未闭合 tool_call。
	lastTurnEndIdx := -1
	for i, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var rec struct {
			K    string `json:"k"`
			Kind string `json:"kind"`
			P    *struct {
				StopReason    string `json:"stopReason"`
				SessionUpdate string `json:"sessionUpdate"`
				ToolCallID    string `json:"toolCallId"`
				ToolCallID2   string `json:"tool_call_id"`
				Title         string `json:"title"`
			} `json:"p"`
		}
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			continue
		}
		kind := rec.Kind
		if kind == "" {
			kind = rec.K
		}
		if kind != "" {
			info.LastKind = kind
		}
		if kind == "turn_end" {
			info.Turns++
			lastTurnEndIdx = i
			if rec.P != nil {
				info.LastStop = rec.P.StopReason
			}
		}
	}
	// 未闭合 turn 的 tool_call：最后一条 turn_end 之后按 open/close 配对。
	// open: tool_call；close: tool_call_update 的 completed/failed/cancelled/
	// canceled/error、tool_result、turn_end。waiting_token 一并抽取（去重）。
	type openRec struct {
		OpenTool
		ord int
	}
	open := map[string]*openRec{}
	var order []string
	waitSeen := map[string]bool{}
	addWaiting := func(line string) {
		tok := extractTokenFromRaw(line)
		if tok == "" || waitSeen[tok] {
			return
		}
		waitSeen[tok] = true
		if len(info.WaitingTokens) < maxUnknownItems {
			info.WaitingTokens = append(info.WaitingTokens, tok)
		}
	}
	for i := lastTurnEndIdx + 1; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		var rec struct {
			K    string `json:"k"`
			Kind string `json:"kind"`
			TS   int64  `json:"ts"`
			P    *struct {
				SessionUpdate string `json:"sessionUpdate"`
				ToolCallID    string `json:"toolCallId"`
				ToolCallID2   string `json:"tool_call_id"`
				Title         string `json:"title"`
				Status        string `json:"status"`
			} `json:"p"`
		}
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			continue
		}
		addWaiting(line)
		kind := rec.Kind
		if kind == "" {
			kind = rec.K
		}
		su := ""
		if rec.P != nil {
			su = rec.P.SessionUpdate
		}
		closeID := func() {
			if rec.P == nil {
				return
			}
			id := rec.P.ToolCallID
			if id == "" {
				id = rec.P.ToolCallID2
			}
			if id == "" && len(order) > 0 {
				id = order[len(order)-1]
			}
			delete(open, id)
		}
		switch {
		case kind == "turn_end":
			open = map[string]*openRec{}
			order = nil
		case su == "tool_result" || kind == "tool_result":
			closeID()
		case kind == "tool_call" || su == "tool_call":
			if rec.P == nil {
				continue
			}
			id := rec.P.ToolCallID
			if id == "" {
				id = rec.P.ToolCallID2
			}
			if id == "" {
				id = "?"
			}
			if _, exists := open[id]; !exists {
				open[id] = &openRec{OpenTool: OpenTool{ID: id, Title: rec.P.Title, Opened: rec.TS}, ord: len(order)}
				order = append(order, id)
			} else if rec.P.Title != "" {
				open[id].Title = rec.P.Title
			}
		case su == "tool_call_update":
			if rec.P == nil {
				continue
			}
			id := rec.P.ToolCallID
			if id == "" {
				id = rec.P.ToolCallID2
			}
			or, ok := open[id]
			if !ok && id == "" && len(order) > 0 {
				or, ok = open[order[len(order)-1]]
			}
			if !ok {
				continue
			}
			if or.Title == "" && rec.P.Title != "" {
				or.Title = rec.P.Title
			}
			switch strings.ToLower(strings.TrimSpace(rec.P.Status)) {
			case "completed", "failed", "cancelled", "canceled", "error":
				delete(open, or.ID)
			}
		}
	}
	sort.SliceStable(order, func(i, j int) bool {
		a, b := open[order[i]], open[order[j]]
		if a == nil || b == nil {
			return a != nil
		}
		return a.ord < b.ord
	})
	for _, id := range order {
		or := open[id]
		if or == nil {
			continue
		}
		info.OpenTools = append(info.OpenTools, or.OpenTool)
		if len(info.UnclosedToolCalls) < maxUnknownItems {
			item := "tool_call " + or.ID
			if or.Title != "" {
				item += " (" + or.Title + ")"
			}
			info.UnclosedToolCalls = append(info.UnclosedToolCalls, item)
		}
	}
	return info, nil
}

// ReceiptRequest 是写收据的请求。
type ReceiptRequest struct {
	DispatchID     string
	ExecutionRef   string
	Trace          string
	Agent          string
	Backend        string
	ExternalID     string
	TranscriptPath string
	WorkingDir     string
	GitHead        string
}

// TryWriteReceipt 尝试写完成收据。返回值 status：
//   - "written"：新收据已写入（收据文件先写、ledger receipt 行后写；
//     两阶段中间崩溃时恢复流程以收据文件为准）；
//   - "exists"：该 dispatch 已有收据且校验通过，直接返回已有收据，
//     不写第二份；
//   - "not-complete"：写入条件不满足（transcript 最后一行不是 turn_end，
//     或 stopReason 不是 end_turn），不产生收据；
//   - "unverifiable"：已有收据但 transcript 校验失败（文件被删或行数
//     少于收据行数），视为无收据、不写第二份，调用方走正常派发并
//     在 ledger 记 receipt-unverifiable；
//   - "stale-turn"：已有收据且 transcript 校验通过，但 turn 序号与当前
//     累计 turn 数不一致，不复用、也不写第二份（一个 dispatch_id 最多
//     一份收据，先写者胜；重开任务须换新 dispatch_id）。
//
// 写入条件（缺一不可，A §3.5）：transcript 最后一行是 turn_end 且
// stopReason 为 end_turn；turn 序号为该 dispatch 的累计 turn 数。
func TryWriteReceipt(ledgerPath, receiptsPath string, req ReceiptRequest) (*Receipt, string, error) {
	if ledgerPath == "" {
		ledgerPath = DefaultLedgerPath()
	}
	if receiptsPath == "" {
		receiptsPath = DefaultReceiptsPath()
	}
	info, err := InspectTranscript(req.TranscriptPath)
	if err != nil {
		return nil, "unverifiable", err
	}
	if !info.Exists || info.LastKind != "turn_end" || info.LastStop != "end_turn" {
		return nil, "not-complete", nil
	}
	// 已有收据 → 复用或判未知，不写第二份。
	if old, err := LookupReceipt(receiptsPath, req.DispatchID); err == nil && old != nil {
		if !VerifyReceipt(old, info) {
			return nil, "unverifiable", nil
		}
		if old.Turn != info.Turns {
			// turn 序号错不复用：收据是第 2 个 turn 的，第 3 个 turn 不能拿它当完成。
			return nil, "stale-turn", nil
		}
		return old, "exists", nil
	}
	ref := req.ExecutionRef
	if ref == "" && req.DispatchID != "" {
		ref = ExecutionRef(req.DispatchID)
	}
	rcpt := &Receipt{
		ReceiptID:        ReceiptIDFor(ref, info.Turns),
		DispatchID:       req.DispatchID,
		ExecutionRef:     ref,
		Turn:             info.Turns,
		Trace:            req.Trace,
		Agent:            req.Agent,
		Backend:          req.Backend,
		ExternalID:       req.ExternalID,
		StopReason:       "end_turn",
		TranscriptPath:   req.TranscriptPath,
		TranscriptLines:  info.Lines,
		TranscriptSHA256: info.TailSHA256,
		WorkingDir:       req.WorkingDir,
		GitHead:          req.GitHead,
		CompletedAtMS:    time.Now().UnixMilli(),
	}
	if err := appendReceipt(receiptsPath, *rcpt); err != nil {
		return nil, "unverifiable", err
	}
	// 两阶段第二步：ledger receipt 行（失败只记日志，不回滚收据文件——
	// 恢复流程以收据文件为准）。
	_, _ = AppendEvent(ledgerPath, Event{
		DispatchID: req.DispatchID, ExecutionRef: ref, Kind: KindReceipt,
		Trace: req.Trace, Agent: req.Agent, WorkingDir: req.WorkingDir,
		Backend: req.Backend, ExternalID: req.ExternalID,
		Detail: "receipt_id=" + rcpt.ReceiptID,
	})
	return rcpt, "written", nil
}

// LookupReceipt 按 dispatch_id 查收据（扫 active 文件 + 月归档）；
// 没有时返回 (nil, nil)。一个 dispatch_id 最多一份收据（先写者胜）。
func LookupReceipt(receiptsPath, dispatchID string) (*Receipt, error) {
	if dispatchID == "" {
		return nil, nil
	}
	if receiptsPath == "" {
		receiptsPath = DefaultReceiptsPath()
	}
	for _, p := range receiptsFiles(receiptsPath) {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(strings.NewReader(string(raw)))
		sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var r Receipt
			if err := json.Unmarshal([]byte(line), &r); err != nil {
				continue
			}
			if r.DispatchID == dispatchID {
				rcpt := r
				return &rcpt, nil
			}
		}
	}
	return nil, nil
}

// VerifyReceipt 校验收据是否仍可复用：transcript 存在且行数 ≥ 收据行数。
// 失败时调用方视为无收据、正常派发（记 receipt-unverifiable），
// 而不是判“完成”——收据校验失败不判“无收据”，判“未知”。
func VerifyReceipt(r *Receipt, info TranscriptInfo) bool {
	if r == nil {
		return false
	}
	return info.Exists && info.Lines >= r.TranscriptLines
}

// FindReusableReceipt 是 acp-remote 启动/首个 prompt 时的复用判定：
//   - "ok"：收据存在且校验通过（transcript 存在、行数足够、turn 序号一致）；
//   - "none"：该 dispatch 没有收据；
//   - "unverifiable"：有收据但 transcript 被删/行数不足，判“未知”；
//   - "stale-turn"：有收据但 turn 序号与当前累计 turn 数不一致，不复用。
//
// "unverifiable"/"stale-turn" 时调用方走正常派发，并在 ledger 记一笔。
func FindReusableReceipt(receiptsPath, dispatchID string, info TranscriptInfo) (*Receipt, string) {
	old, err := LookupReceipt(receiptsPath, dispatchID)
	if err != nil || old == nil {
		return nil, "none"
	}
	if !VerifyReceipt(old, info) {
		return nil, "unverifiable"
	}
	if old.Turn != info.Turns {
		return nil, "stale-turn"
	}
	return old, "ok"
}

// receiptsFiles 返回要扫描的收据文件：active 文件在前，月归档按月倒序。
func receiptsFiles(activePath string) []string {
	out := []string{activePath}
	dir := filepath.Dir(activePath)
	base := strings.TrimSuffix(filepath.Base(activePath), ".jsonl")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out
	}
	var archives []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, base+"-") || !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		archives = append(archives, filepath.Join(dir, name))
	}
	sort.Sort(sort.Reverse(sort.StringSlice(archives)))
	return append(out, archives...)
}

// appendReceipt 在同一把锁内做月归档检查 + 追加写。
func appendReceipt(receiptsPath string, r Receipt) error {
	var err error
	_ = withLedgerLock(receiptsPath, func() error {
		err = rotateReceiptsLocked(receiptsPath)
		if err != nil {
			return err
		}
		return appendReceiptLocked(receiptsPath, r)
	})
	return err
}

func appendReceiptLocked(receiptsPath string, r Receipt) error {
	dir := filepath.Dir(receiptsPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(receiptsPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = f.Write(append(raw, '\n'))
	return err
}

// rotateReceiptsLocked 在持锁状态下做月归档与 90 天保留：
// active 文件的 mtime 月份不是本月 → 改名 receipts-YYYY-MM.jsonl；
// 单文件超 8MB 也切月文件；删除 90 天前的月归档。
// 收据是幂等依据，只归档、不轮转删除（A §3.5）。
func rotateReceiptsLocked(receiptsPath string) error {
	st, err := os.Stat(receiptsPath)
	if err != nil {
		return nil // 文件不存在，无需归档
	}
	dir := filepath.Dir(receiptsPath)
	base := strings.TrimSuffix(filepath.Base(receiptsPath), ".jsonl")
	now := time.Now()
	archiveFor := func(t time.Time) string {
		return filepath.Join(dir, fmt.Sprintf("%s-%s.jsonl", base, t.Format("2006-01")))
	}
	needRotate := st.ModTime().Format("2006-01") != now.Format("2006-01")
	if !needRotate && st.Size() >= MaxBytes {
		needRotate = true
	}
	if needRotate {
		target := archiveFor(st.ModTime())
		if _, err := os.Stat(target); err == nil {
			// 同月已有一份归档（8MB 切分）：加序号后缀，不覆盖。
			for i := 2; ; i++ {
				alt := filepath.Join(dir, fmt.Sprintf("%s-%s-%d.jsonl", base, st.ModTime().Format("2006-01"), i))
				if _, err := os.Stat(alt); os.IsNotExist(err) {
					target = alt
					break
				}
			}
		}
		if err := os.Rename(receiptsPath, target); err != nil {
			return err
		}
	}
	// 保留 90 天：删月份早于 90 天前的归档。
	cutoff := now.AddDate(0, 0, -90)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, base+"-") || !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		month := strings.TrimSuffix(strings.TrimPrefix(name, base+"-"), ".jsonl")
		if len(month) < 7 {
			continue
		}
		if t, err := time.Parse("2006-01", month[:7]); err == nil && t.Before(cutoff) {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
	return nil
}

// unknownDetailJSON 是 unknown 事件 detail 的结构。
type unknownDetailJSON struct {
	Items  []string `json:"items"`
	Reason string   `json:"reason,omitempty"`
}

// UnknownDetail 把 unknown 清单编进 ledger unknown 事件的 detail。
func UnknownDetail(items []string, reason string) string {
	raw, err := json.Marshal(unknownDetailJSON{Items: items, Reason: reason})
	if err != nil {
		return strings.Join(items, "; ")
	}
	return string(raw)
}

// ParseUnknownDetail 从 unknown 事件 detail 里解出清单；
// 非 JSON 的旧 detail 按分号切分，容错返回。
func ParseUnknownDetail(detail string) []string {
	detail = strings.TrimSpace(detail)
	if detail == "" {
		return nil
	}
	var d unknownDetailJSON
	if err := json.Unmarshal([]byte(detail), &d); err == nil && len(d.Items) > 0 {
		return d.Items
	}
	parts := strings.Split(detail, ";")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// extractTokenFromRaw 从一条 transcript JSON 行里递归查找 waiting_token /
// waitingToken（深度 <=5）。找不到或行不是 JSON 返回空。
func extractTokenFromRaw(line string) string {
	var v any
	if json.Unmarshal([]byte(line), &v) != nil {
		return ""
	}
	return findToken(v, 0)
}

func findToken(v any, depth int) string {
	if depth > 5 {
		return ""
	}
	switch x := v.(type) {
	case map[string]any:
		for _, k := range []string{"waiting_token", "waitingToken"} {
			if raw, ok := x[k]; ok {
				if s, ok := raw.(string); ok && strings.TrimSpace(s) != "" {
					return strings.TrimSpace(s)
				}
			}
		}
		for _, raw := range x {
			if s := findToken(raw, depth+1); s != "" {
				return s
			}
		}
	case []any:
		for _, raw := range x {
			if s := findToken(raw, depth+1); s != "" {
				return s
			}
		}
	}
	return ""
}

// ToolFailureUpdateLines 为 STREAM-DROP 生成显式失败回包：每个未闭合工具
// 一条 session/update(tool_call_update, status=failed)，文案明确 UNKNOWN，
// 并带 _meta.bridgeUnknown/bridgeReason；不伪造成功结果。
func ToolFailureUpdateLines(sessionID, reason string, tools []OpenTool) []byte {
	if reason == "" {
		reason = "stream_drop"
	}
	var out []byte
	for _, t := range tools {
		id := t.ID
		if id == "" {
			id = "?"
		}
		text := fmt.Sprintf("bridge: stream dropped before tool completed (%s); result UNKNOWN, not completed", reason)
		msg := map[string]any{
			"jsonrpc": "2.0", "method": "session/update",
			"params": map[string]any{
				"sessionId": sessionID,
				"update": map[string]any{
					"sessionUpdate": "tool_call_update",
					"toolCallId":    id,
					"status":        "failed",
					"_meta":         map[string]any{"bridgeUnknown": true, "bridgeReason": reason},
				},
				"content": map[string]any{
					"type": "content",
					"content": map[string]any{
						"type": "text",
						"text": text,
					},
				},
			},
		}
		b, err := json.Marshal(msg)
		if err != nil {
			continue
		}
		out = append(out, b...)
		out = append(out, '\n')
	}
	return out
}
