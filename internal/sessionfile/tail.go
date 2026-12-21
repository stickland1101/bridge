package sessionfile

// 本文件识别「会话文件尾部是否停在一个未完成的 turn」。
//
// 迁移时 session/load 只负责把历史读回来；如果 pi 在旧租约上是
// 「turn 进行到一半被传输层死亡打断」，load 之后 turn 不会自己继续。
// 控制面必须显式补一条 continue prompt，否则 codeg 那条 prompt 永远
// 等不到响应（线上 conv 1819：tail 是 aborted 的空 assistant，迁移后
// transcript 冻结、DB 一直 in_progress）。
//
// 判断只依赖 pi JSONL 的 message 记录，不猜业务语义：
//   - 最后一条 assistant 的 stopReason=aborted / length、空 content、
//     或只有 thinking/reasoning 块 -> 未完成；
//   - 最后一条是 user/toolResult -> 模型还没给出收尾 -> 未完成；
//   - 最后一条 assistant 有实质内容且正常 stop -> 完成，绝不重放。

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"time"
)

// HeaderLine 生成一个只有 header 的合法 pi 会话文件内容。
//
// 首回合内死亡时执行端可能还没来得及把会话文件写出来；控制面在会话建立
// 时先落一份 header 副本，push-session 就永远不会因为「没有文件」把迁移
// 直接判成预算耗尽（conv 1816）。header id 必须等于 ACP sessionId。
func HeaderLine(id, cwd string, now time.Time) []byte {
	if now.IsZero() {
		now = time.Now()
	}
	h := map[string]any{
		"type":      "session",
		"id":        id,
		"cwd":       cwd,
		"timestamp": now.UTC().Format("2006-01-02T15:04:05.000Z"),
		"version":   3,
	}
	b, _ := json.Marshal(h)
	return append(b, '\n')
}

// TailInterrupted 判断 JSONL 尾部是否停在一个未完成的 turn。
// reason 仅用于日志/测试；文件为空或最后一条不是 message 时返回 false。
func TailInterrupted(data []byte) (bool, string) {
	lines := splitAllLines(data)
	if len(lines) == 0 {
		return false, ""
	}
	// 尾部可能混有 compact/状态行；从后往前找最后一条 message。
	for i := len(lines) - 1; i >= 0; i-- {
		var rec struct {
			Type    string `json:"type"`
			Message struct {
				Role         string          `json:"role"`
				StopReason   string          `json:"stopReason"`
				ErrorMessage string          `json:"errorMessage"`
				Content      json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if err := json.Unmarshal(lines[i], &rec); err != nil {
			continue
		}
		if rec.Type != "message" {
			continue
		}
		role := strings.ToLower(rec.Message.Role)
		switch role {
		case "assistant":
			stop := strings.ToLower(strings.TrimSpace(rec.Message.StopReason))
			switch stop {
			case "aborted", "abort", "interrupted":
				return true, "assistant_aborted"
			case "length", "max_tokens":
				// pi 的 length 是输出上限截断（输出可能全是 reasoning，
				// 没有任何实质文本）；不能被当成正常收尾。
				return true, "assistant_length"
			case "tooluse", "tool_use", "tool_call":
				// 最后一条就是带 toolCall 的 assistant：toolResult 还没回来。
				return true, "tool_call_without_result"
			}
			if emptyContent(rec.Message.Content) {
				return true, "empty_assistant"
			}
			if thinkingOnlyContent(rec.Message.Content) {
				return true, "assistant_thinking_only"
			}
			if strings.Contains(strings.ToLower(rec.Message.ErrorMessage), "abort") {
				return true, "assistant_aborted"
			}
			return false, ""
		case "user", "toolresult", "tool_result":
			return true, "in_flight_" + role
		default:
			// system/developer 等收尾行不构成 turn 状态，继续往前找。
			continue
		}
	}
	return false, ""
}

// HasMessages 判断会话文件是否已经有任何 message（header-only 视为空）。
func HasMessages(data []byte) bool {
	for _, ln := range splitAllLines(data) {
		var rec struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(ln, &rec) == nil && rec.Type == "message" {
			return true
		}
	}
	return false
}

func emptyContent(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" || s == "[]" || s == `""` {
		return true
	}
	var arr []json.RawMessage
	if json.Unmarshal(raw, &arr) == nil && len(arr) == 0 {
		return true
	}
	return false
}

// TailAssistantInfo is the last assistant message shape recovered from a pi
// session file. It is intentionally narrow: callers only need to confirm
// whether a silent end_turn was actually produced by a stopReason=length
// model call and, for diagnostics, how many output tokens were counted.
type TailAssistantInfo struct {
	Found        bool
	StopReason   string
	OutputTokens int64
	HasText      bool
	HasToolCall  bool
	HasThinking  bool
	ErrorMessage string
}

// TailAssistant scans JSONL bytes and returns the last assistant message.
// Only complete tail data is expected; malformed lines are skipped.
func TailAssistant(data []byte) TailAssistantInfo {
	lines := splitAllLines(data)
	for i := len(lines) - 1; i >= 0; i-- {
		var rec struct {
			Type    string `json:"type"`
			Message struct {
				Role         string          `json:"role"`
				StopReason   string          `json:"stopReason"`
				ErrorMessage string          `json:"errorMessage"`
				Content      json.RawMessage `json:"content"`
				Usage        json.RawMessage `json:"usage"`
			} `json:"message"`
		}
		if err := json.Unmarshal(lines[i], &rec); err != nil {
			continue
		}
		if rec.Type != "message" || !strings.EqualFold(rec.Message.Role, "assistant") {
			continue
		}
		hasText, hasTool, hasThinking := contentKinds(rec.Message.Content)
		return TailAssistantInfo{
			Found:        true,
			StopReason:   strings.TrimSpace(rec.Message.StopReason),
			OutputTokens: parseOutputTokens(rec.Message.Usage),
			HasText:      hasText,
			HasToolCall:  hasTool,
			HasThinking:  hasThinking,
			ErrorMessage: rec.Message.ErrorMessage,
		}
	}
	return TailAssistantInfo{}
}

// TailReadLimit bounds how many trailing bytes ReadTailAssistantFile reads;
// session files can contain very large tool outputs, but the last assistant
// message (including a 16k-token reasoning-only payload) fits comfortably.
const TailReadLimit = 1 << 20

// ReadTailAssistantFile reads only the tail of path and returns the last
// assistant message. Callers treat errors / !Found as UNKNOWN (never as a
// confirmed length stop).
func ReadTailAssistantFile(path string) (TailAssistantInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return TailAssistantInfo{}, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return TailAssistantInfo{}, err
	}
	size := st.Size()
	if size <= 0 {
		return TailAssistantInfo{}, nil
	}
	start := int64(0)
	if size > TailReadLimit {
		start = size - TailReadLimit
	}
	buf := make([]byte, size-start)
	if _, err := f.ReadAt(buf, start); err != nil {
		return TailAssistantInfo{}, err
	}
	if start > 0 {
		// The first chunk likely starts in the middle of a JSON line.
		if nl := bytes.IndexByte(buf, '\n'); nl >= 0 {
			buf = buf[nl+1:]
		} else {
			return TailAssistantInfo{}, nil
		}
	}
	return TailAssistant(buf), nil
}

// contentKinds reports whether an assistant content payload carries text,
// tool calls, or reasoning blocks. Pi uses OpenAI-style content block types
// ("text", "toolCall"/"tool_call", "thinking"/"reasoning").
func contentKinds(raw json.RawMessage) (hasText, hasToolCall, hasThinking bool) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return false, false, false
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s) != "", false, false
	}
	var blocks []json.RawMessage
	if json.Unmarshal(raw, &blocks) != nil {
		return false, false, false
	}
	for _, b := range blocks {
		var block struct {
			Type      string `json:"type"`
			Text      string `json:"text"`
			Thinking  string `json:"thinking"`
			Reasoning string `json:"reasoning"`
		}
		if json.Unmarshal(b, &block) != nil {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(block.Type)) {
		case "text", "output_text":
			if strings.TrimSpace(block.Text) != "" {
				hasText = true
			}
		case "toolcall", "tool_call", "tool_use", "tooluse":
			hasToolCall = true
		case "thinking", "reasoning", "thought", "redacted_thinking":
			hasThinking = true
		}
	}
	return
}

func thinkingOnlyContent(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return false
	}
	var blocks []json.RawMessage
	if json.Unmarshal(raw, &blocks) != nil || len(blocks) == 0 {
		return false
	}
	seenThinking := false
	for _, b := range blocks {
		var block struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(b, &block) != nil {
			return false
		}
		switch strings.ToLower(strings.TrimSpace(block.Type)) {
		case "thinking", "reasoning", "thought", "redacted_thinking":
			seenThinking = true
		default:
			return false
		}
	}
	return seenThinking
}

func parseOutputTokens(raw json.RawMessage) int64 {
	if len(bytes.TrimSpace(raw)) == 0 {
		return 0
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return 0
	}
	for _, k := range []string{"output", "outputTokens", "output_tokens", "completionTokens", "completion_tokens"} {
		if v, ok := m[k]; ok {
			var n int64
			if json.Unmarshal(v, &n) == nil && n > 0 {
				return n
			}
		}
	}
	return 0
}
