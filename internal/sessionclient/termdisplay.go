package sessionclient

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

// 终端工具调用显示归一化（acp-remote sessionclient pump）。
//
// 背景：pi-remote / qoder-cn-remote 按 Zed 约定发 bash 工具调用，
// tool_call 的 content 是 {type:"terminal",terminalId:<id>}，输出只走
// _meta.terminal_output 分片 + _meta.terminal_exit，从不发 content 文本。
// codeg 服务端把 terminal content 拍平成 "[Terminal: <id>]"，时间线不
// 渲染 _meta.terminal_output，于是只剩占位符、看不到命令与输出。
//
// 本变换在 pump.readLoop 写出下游之前做显示归一化，一次覆盖所有 remote
// 适配器（厂商适配器 qoder 改不了、pi-acp 本刀不动）：
//   - tool_call：删 terminal content 项；kind=execute 且 rawInput
//     缺失/为空对象且 title 非空时，合成 rawInput={"command":title}。
//   - tool_call_update：累积 _meta.terminal_output.data；最终状态或增长
//     ≥2048 字节时注入 content=[{type:"content",content:{type:"text",
//     text:<累积全文>}}]；最终状态且 rawOutput 缺失时置 rawOutput=<累积全文>；
//     _meta 原样保留。已有文本 content 的更新不覆盖其 content。
//
// 安全约束：按行缓冲跨 WS 帧拼行（只对以 '{' 起头的行缓冲，普通文本/
// TUI 输出无换行也直通，避免拖慢 shim 的交互流）；非 JSON 行、非
// session/update 行、解析失败一律原样透传，绝不丢行、绝不改顺序。

const (
	// termDisplayMaxAccum 单 toolCallId 累积输出上限（256KB），超出截断。
	termDisplayMaxAccum = 256 << 10
	// termDisplayInjectGrowth 中间更新注入阈值：累积较上次已发 content
	// 增长达到该字节数才再次注入，最终状态必注入。
	termDisplayInjectGrowth = 2048
	// termDisplayMaxLine 单行缓冲上限：超过则原样冲刷，防止无换行
	// 的异常流把内存吃光（正常 NDJSON 行远小于此）。
	termDisplayMaxLine = 16 << 20
	// termDisplayTruncMarker 输出被截断时的末尾标注。
	termDisplayTruncMarker = "\n...[truncated: output exceeds 256KB 截断]\n"
)

// termCallState 是一个 toolCallId 的归一化状态。
type termCallState struct {
	out       []byte // 累积的 terminal_output 文本（封顶 termDisplayMaxAccum）
	truncated bool   // 是否发生过截断
	sentLen   int    // 上次注入 content 时的累积长度（节流用）
}

// add 把一段 terminal_output 数据累积进状态，超限截断并置 truncated。
func (s *termCallState) add(data string) {
	if data == "" {
		return
	}
	if len(s.out) >= termDisplayMaxAccum {
		s.truncated = true
		return
	}
	room := termDisplayMaxAccum - len(s.out)
	if len(data) > room {
		data = data[:room]
		// 不在多字节字符中间切断，避免注入出非法 UTF-8。
		for len(data) > 0 && !utf8.ValidString(data) {
			data = data[:len(data)-1]
		}
		s.truncated = true
	}
	s.out = append(s.out, data...)
}

// displayText 生成最终/中间注入用的展示文本：累积全文（为空时回退
// rawOutput 字符串），按规则追加退出码行、截断标注。
func (s *termCallState) displayText(rawFallback string, exitCode *int, status string) string {
	text := string(s.out)
	if text == "" {
		text = rawFallback
	}
	if exitCode != nil && (status == "completed" || status == "failed") &&
		!strings.Contains(text, "Command exited with code") &&
		!(*exitCode == 0 && status == "completed") {
		if text == "" {
			text = fmt.Sprintf("Command exited with code %d", *exitCode)
		} else {
			text += fmt.Sprintf("\n\nCommand exited with code %d", *exitCode)
		}
	}
	if s != nil && s.truncated {
		text += termDisplayTruncMarker
	}
	return text
}

// termDisplay 是随 pump 生命周期存活的显示归一化器。
// 重连重放已被 pump 的 seq 去重挡在变换之外，故累积不会重复。
// 仅 readLoop 单 goroutine 调用（flush 在 Run 收尾时同 goroutine 调用）。
type termDisplay struct {
	pending      []byte // 未拼完的一行（无 '\n'）
	pendingUsage []byte // 被降频的最近一条 usage_update，等下一条非 usage 行/flush 补发
	calls        map[string]*termCallState
	finished     map[string]bool // 已最终注入过的 id：防重复注入（小标记）
	cap          *resultCapper   // 工具结果回传瘦身（见 resultcap.go）
	usage        *usageThrottle  // usage_update 降频
}

func newTermDisplay() *termDisplay {
	return newTermDisplayWith(resultCapConfigFromEnv())
}

func newTermDisplayWith(cfg resultCapConfig) *termDisplay {
	return &termDisplay{
		calls:    make(map[string]*termCallState),
		finished: make(map[string]bool),
		cap:      newResultCapper(cfg),
		usage:    newUsageThrottle(cfg.withDefaults()),
	}
}

// feed 接收一个 WS 帧的 stdout 数据，返回可写出的字节：完整行经变换后
// 输出；以 '{' 起头的半行缓冲等待后续帧；普通文本半行直通（保持交互流
// 的即时性，字节拼接后与原流一致）。
func (t *termDisplay) feed(data []byte) []byte {
	if len(data) == 0 {
		return nil
	}
	t.pending = append(t.pending, data...)
	var out bytes.Buffer
	for {
		i := bytes.IndexByte(t.pending, '\n')
		if i < 0 {
			break
		}
		rawLine := t.pending[:i] // 不含 '\n'，可能以 '\r' 结尾
		line := rawLine
		cr := ""
		if len(line) > 0 && line[len(line)-1] == '\r' {
			line = line[:len(line)-1]
			cr = "\r"
		}
		b, drop := t.transformLine(line)
		t.pending = t.pending[i+1:]
		if drop {
			continue
		}
		if t.pendingUsage != nil {
			out.Write(t.pendingUsage)
			out.WriteByte('\n')
			t.pendingUsage = nil
		}
		out.Write(b)
		out.WriteString(cr)
		out.WriteByte('\n')
	}
	if len(t.pending) > 0 && !isJSONLineStart(t.pending) {
		// 普通文本尾巴（日志/TUI）：不等换行，立即直通。
		out.Write(t.pending)
		t.pending = t.pending[:0]
	} else if len(t.pending) > termDisplayMaxLine {
		out.Write(t.pending)
		t.pending = t.pending[:0]
	}
	return out.Bytes()
}

// flush 冲刷未拼完的半行与被降频的最后一条 usage（原样），供会话收尾时绝不丢行。
func (t *termDisplay) flush() []byte {
	var b []byte
	if t.pendingUsage != nil {
		b = append(b, t.pendingUsage...)
		b = append(b, '\n')
		t.pendingUsage = nil
	}
	if len(t.pending) > 0 {
		b = append(b, t.pending...)
		t.pending = t.pending[:0]
	}
	return b
}

// toolCapMetricsLine 是接入现有指标的日志行；未启用时返回空（消费方
// 显示 UNKNOWN 而不是 0）。pump 收尾时写一行，dash 从任务日志采集。
func (t *termDisplay) toolCapMetricsLine() string {
	if t == nil || t.cap == nil {
		return ""
	}
	return t.cap.metrics.line()
}

func isJSONLineStart(b []byte) bool {
	for _, c := range b {
		switch c {
		case ' ', '\t', '\r':
			continue
		case '{':
			return true
		default:
			return false
		}
	}
	return false
}

// transformLine 变换一整行（不含换行）；无需变换或解析失败时返回原行。
// drop=true 表示这一行按策略不回传（目前只有被降频的 usage_update）。
func (t *termDisplay) transformLine(line []byte) (out []byte, drop bool) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return line, false
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(trimmed, &top) != nil {
		return line, false
	}
	method, ok := rawString(top, "method")
	if !ok || method != "session/update" {
		return line, false
	}
	paramsRaw, ok := top["params"]
	if !ok {
		return line, false
	}
	var params map[string]json.RawMessage
	if json.Unmarshal(paramsRaw, &params) != nil {
		return line, false
	}
	updRaw, ok := params["update"]
	if !ok {
		return line, false
	}
	var upd map[string]json.RawMessage
	if json.Unmarshal(updRaw, &upd) != nil {
		return line, false
	}
	kind, ok := rawString(upd, "sessionUpdate")
	if !ok {
		return line, false
	}
	var changed bool
	switch kind {
	case "tool_call", "tool_call_update":
		if kind == "tool_call" {
			changed = t.transformToolCall(upd)
		} else {
			changed = t.transformToolCallUpdate(upd)
		}
		// 工具结果回传瘦身：超阈值结构化截断 + 全文 artifact（resultcap.go）。
		sessionID, _ := rawString(params, "sessionId")
		if t.cap != nil && t.cap.capUpdate(sessionID, upd) {
			changed = true
		}
	case "usage_update":
		if t.usage != nil {
			used, size := usageValues(upd)
			key, _ := rawString(params, "sessionId")
			if !t.usage.keep(key, used, size) {
				// 降频：只留最近一条，等下一条非 usage 行/flush 补发，
				// 下游（含 TurnRetrier）仍能看到突发结束时的最后值。
				t.pendingUsage = append(t.pendingUsage[:0], line...)
				return nil, true
			}
			if t.pendingUsage != nil {
				b := append(append([]byte(nil), t.pendingUsage...), '\n')
				b = append(b, line...)
				t.pendingUsage = nil
				return b, false
			}
		}
		return line, false
	default:
		return line, false
	}
	if !changed {
		return line, false
	}
	updJSON, err := json.Marshal(upd)
	if err != nil {
		return line, false
	}
	params["update"] = updJSON
	paramsJSON, err := json.Marshal(params)
	if err != nil {
		return line, false
	}
	top["params"] = paramsJSON
	out, err = json.Marshal(top)
	if err != nil {
		return line, false
	}
	return out, false
}

func rawString(m map[string]json.RawMessage, key string) (string, bool) {
	raw, ok := m[key]
	if !ok {
		return "", false
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

// decodeContent 把 update.content 解析成条目数组；不是数组时 ok=false。
func decodeContent(upd map[string]json.RawMessage) ([]json.RawMessage, bool) {
	raw, ok := upd["content"]
	if !ok {
		return nil, false
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return nil, false
	}
	return items, true
}

// contentItemType 取 content 条目的 type 字段。
func contentItemType(item json.RawMessage) string {
	var v struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(item, &v)
	return v.Type
}

// contentItemText 取 content 条目携带的文本（若有）：
// {type:"text",text:…} 或 {type:"content",content:{type:"text",text:…}}。
func contentItemText(item json.RawMessage) (string, bool) {
	var v struct {
		Type    string  `json:"type"`
		Text    *string `json:"text"`
		Content *struct {
			Type string  `json:"type"`
			Text *string `json:"text"`
		} `json:"content"`
	}
	if json.Unmarshal(item, &v) != nil {
		return "", false
	}
	switch v.Type {
	case "text":
		if v.Text != nil {
			return *v.Text, true
		}
	case "content":
		if v.Content != nil && v.Content.Type == "text" && v.Content.Text != nil {
			return *v.Content.Text, true
		}
	}
	return "", false
}

// --- tool_call ---

func (t *termDisplay) transformToolCall(upd map[string]json.RawMessage) bool {
	changed := false
	// 以 tool_call 为新调用起点：同 id 复用视为新调用，状态重置。
	// 不在这里预建状态（无后续 update 的 id 不留条目），update 时懒建。
	if id, ok := rawString(upd, "toolCallId"); ok && id != "" {
		delete(t.calls, id)
		delete(t.finished, id)
	}
	// 删除 terminal content 项，其余保留；全删光则去掉 content 字段。
	if items, ok := decodeContent(upd); ok {
		kept := make([]json.RawMessage, 0, len(items))
		removed := false
		for _, it := range items {
			if contentItemType(it) == "terminal" {
				removed = true
				continue
			}
			kept = append(kept, it)
		}
		if removed {
			changed = true
			if len(kept) == 0 {
				delete(upd, "content")
			} else if b, err := json.Marshal(kept); err == nil {
				upd["content"] = b
			} else {
				changed = false
			}
		}
	}
	// kind=execute 且 rawInput 缺失/为空对象且 title 非空：合成 rawInput。
	if kind, _ := rawString(upd, "kind"); kind == "execute" && rawInputEmpty(upd) {
		if title, ok := rawString(upd, "title"); ok && title != "" {
			if b, err := json.Marshal(map[string]string{"command": title}); err == nil {
				upd["rawInput"] = b
				changed = true
			}
		}
	}
	return changed
}

// rawInputEmpty 判断 rawInput 是否缺失/null/空对象/空字符串。
func rawInputEmpty(upd map[string]json.RawMessage) bool {
	raw, ok := upd["rawInput"]
	if !ok {
		return true
	}
	s := strings.TrimSpace(string(raw))
	if s == "null" || s == `""` || s == "{}" {
		return true
	}
	// 空对象（可能带空白写成 { }）也算空。
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) == nil && len(m) == 0 {
		return true
	}
	return false
}

// --- tool_call_update ---

func (t *termDisplay) transformToolCallUpdate(upd map[string]json.RawMessage) bool {
	id, _ := rawString(upd, "toolCallId")
	status, _ := rawString(upd, "status")
	final := status == "completed" || status == "failed"

	// _meta.terminal_output.data / _meta.terminal_exit.exit_code。
	termOut, hasTermOut := terminalOutputData(upd)
	exitCode, hasExit := terminalExitCode(upd)

	// 已最终注入过的 id：重复的最终更新不重复注入；带新数据
	// 的更新按新调用处理（同条规则：清理后同 id 再来按新调用）。
	suppressInject := false
	var st *termCallState
	switch {
	case id == "":
		st = &termCallState{} // 无 id：按行无状态处理
	case t.finished[id]:
		if hasTermOut && termOut != "" {
			delete(t.finished, id)
			st = &termCallState{}
			t.calls[id] = st
		} else {
			suppressInject = true
			st = &termCallState{}
		}
	default:
		st = t.calls[id]
		if st == nil {
			st = &termCallState{}
			t.calls[id] = st
		}
	}
	if hasTermOut {
		st.add(termOut)
	}

	changed := false

	// 已有文本 content 以已有为准，不覆盖、不注入。
	items, hasItems := decodeContent(upd)
	hasText := false
	if hasItems {
		for _, it := range items {
			if _, ok := contentItemText(it); ok {
				hasText = true
				break
			}
		}
	}

	// rawOutput（字符串形态）作为累积为空时的回退文本源。
	rawOutStr, rawOutIsStr := rawString(upd, "rawOutput")
	_, rawOutPresent := upd["rawOutput"]

	var exitPtr *int
	if hasExit {
		exitPtr = &exitCode
	}
	display := st.displayText(rawOutStrOrEmpty(rawOutIsStr, rawOutStr), exitPtr, status)

	// 决定是否注入文本 content。
	inject := false
	if !hasText && !suppressInject {
		switch {
		case final:
			inject = display != ""
		case len(st.out)-st.sentLen >= termDisplayInjectGrowth:
			inject = true
		}
	}
	if hasText {
		// 已有文本视为已发送，下次增长从这里重新计。
		st.sentLen = len(st.out)
	}

	// content 处理：先删 terminal 项；注入时替换为文本项
	// （其余非 terminal 条目保留，与 tool_call 的保留规则一致）。
	if hasItems || inject {
		kept := make([]json.RawMessage, 0, len(items))
		removedTerminal := false
		for _, it := range items {
			if contentItemType(it) == "terminal" {
				removedTerminal = true
				continue
			}
			kept = append(kept, it)
		}
		if inject {
			textItem, err := json.Marshal(map[string]any{
				"type": "content",
				"content": map[string]any{
					"type": "text",
					"text": display,
				},
			})
			if err == nil {
				newItems := append([]json.RawMessage{textItem}, kept...)
				if b, err := json.Marshal(newItems); err == nil {
					upd["content"] = b
					changed = true
					st.sentLen = len(st.out)
				}
			}
		} else if removedTerminal {
			changed = true
			if len(kept) == 0 {
				delete(upd, "content")
			} else if b, err := json.Marshal(kept); err == nil {
				upd["content"] = b
			} else {
				changed = false
			}
		}
	}

	// 最终状态且 rawOutput 缺失：置为累积全文。
	// 已有文本 content 时只在有 _meta 累积时补（claude 序列无
	// _meta 累积，保持整行不变）；重复最终更新不补。
	if final && !rawOutPresent && !suppressInject && display != "" {
		if !hasText || len(st.out) > 0 {
			if b, err := json.Marshal(display); err == nil {
				upd["rawOutput"] = b
				changed = true
			}
		}
	}

	// 最终状态后清理累积状态，保留已发标记防重复注入。
	if final && id != "" {
		delete(t.calls, id)
		t.finished[id] = true
	}
	return changed
}

func rawOutStrOrEmpty(isStr bool, s string) string {
	if !isStr {
		return ""
	}
	return s
}

// terminalOutputData 取 _meta.terminal_output.data（字符串）。
func terminalOutputData(upd map[string]json.RawMessage) (string, bool) {
	meta, ok := metaMap(upd)
	if !ok {
		return "", false
	}
	raw, ok := meta["terminal_output"]
	if !ok {
		return "", false
	}
	var v struct {
		Data *string `json:"data"`
	}
	if json.Unmarshal(raw, &v) != nil || v.Data == nil {
		return "", false
	}
	return *v.Data, true
}

// terminalExitCode 取 _meta.terminal_exit.exit_code。
func terminalExitCode(upd map[string]json.RawMessage) (int, bool) {
	meta, ok := metaMap(upd)
	if !ok {
		return 0, false
	}
	raw, ok := meta["terminal_exit"]
	if !ok {
		return 0, false
	}
	var v struct {
		ExitCode *float64 `json:"exit_code"`
	}
	if json.Unmarshal(raw, &v) != nil || v.ExitCode == nil {
		return 0, false
	}
	return int(*v.ExitCode), true
}

func metaMap(upd map[string]json.RawMessage) (map[string]json.RawMessage, bool) {
	raw, ok := upd["_meta"]
	if !ok {
		return nil, false
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return nil, false
	}
	return m, true
}
