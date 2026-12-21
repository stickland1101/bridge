package lanelledger

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"unicode/utf8"
)

// TranscriptAnalysis is a streaming, read-only inspection of one transcript.
type TranscriptAnalysis struct {
	Path           string   `json:"path"`
	ResolvedPath   string   `json:"resolved_path,omitempty"`
	Exists         bool     `json:"exists"`
	Compressed     bool     `json:"compressed,omitempty"`
	Bytes          int64    `json:"bytes"`
	MtimeMS        int64    `json:"mtime_ms"`
	Lines          int      `json:"lines"`
	Turns          int      `json:"turns"`
	LastKind       string   `json:"last_kind,omitempty"`
	LastStop       string   `json:"last_stop,omitempty"`
	TailIsTurnEnd  bool     `json:"tail_is_turn_end"`
	CompletedTurn  bool     `json:"completed_turn"`
	UsageOnly      bool     `json:"usage_only"`
	MarkerFound    bool     `json:"marker_found"`
	ContextPeak    int      `json:"context_peak"`
	CheckpointHits int      `json:"checkpoint_hits"`
	TestEvidence   []string `json:"test_evidence,omitempty"`
	BacktestOK     bool     `json:"backtest_ok"`
	Regression     bool     `json:"regression"`
	Superseded     bool     `json:"superseded"`
	FailureHints   []string `json:"failure_hints,omitempty"`

	// Turn-shape evidence for the outcome gate. These are model-agnostic:
	// an empty end_turn or a tool tail that never produced text is the same
	// failure regardless of which model wrote it.
	LastToolKind     string `json:"last_tool_kind,omitempty"`
	ToolCalls        int    `json:"tool_calls"`
	HasTool          bool   `json:"has_tool"`
	TextAfterTool    int    `json:"text_after_tool"`
	TotalText        int    `json:"total_text"`
	RepeatedToolLoop bool   `json:"repeated_tool_loop,omitempty"`
}

var hexHeadRe = regexp.MustCompile(`\b[0-9a-f]{40}\b`)

func resolveTranscript(path string) (string, bool) {
	if strings.TrimSpace(path) == "" {
		return "", false
	}
	if _, err := os.Stat(path); err == nil {
		return path, strings.HasSuffix(path, ".gz")
	}
	if !strings.HasSuffix(path, ".gz") {
		if _, err := os.Stat(path + ".gz"); err == nil {
			return path + ".gz", true
		}
	}
	return "", false
}

// AnalyzeTranscript streams a transcript (plain or .gz) and extracts the
// heartbeat/settlement/evaluation signals. A missing file returns Exists=false
// with a nil error.
func AnalyzeTranscript(path, marker string) (TranscriptAnalysis, error) {
	out := TranscriptAnalysis{Path: path}
	resolved, compressed := resolveTranscript(path)
	if resolved == "" {
		return out, nil
	}
	st, err := os.Stat(resolved)
	if err != nil {
		return out, nil
	}
	out.ResolvedPath = resolved
	out.Compressed = compressed
	out.Exists = true
	out.Bytes = st.Size()
	out.MtimeMS = st.ModTime().UnixMilli()
	f, err := os.Open(resolved)
	if err != nil {
		return out, fmt.Errorf("lanelledger: open transcript: %w", err)
	}
	defer f.Close()
	var r io.Reader = f
	if strings.HasSuffix(resolved, ".gz") {
		zr, err := gzip.NewReader(f)
		if err != nil {
			return out, fmt.Errorf("lanelledger: open transcript gzip: %w", err)
		}
		defer zr.Close()
		r = zr
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
	var (
		lastMeaningfulKind string
		lastMeaningfulStop string
		lastNonEmpty       string
		testSeen           = map[string]bool{}
		hintSeen           = map[string]bool{}
		hasTool            bool
		textAfterTool      int
		totalText          int
		lastToolKind       string
		lastToolName       string
		toolRepeat         int
	)
	addTest := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" || len(testSeen) >= 8 {
			return
		}
		if len(s) > 200 {
			s = s[:200]
		}
		if !testSeen[s] {
			testSeen[s] = true
			out.TestEvidence = append(out.TestEvidence, s)
		}
	}
	addHint := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" || len(hintSeen) >= 4 {
			return
		}
		if len(s) > 240 {
			s = s[:240]
		}
		if !hintSeen[s] {
			hintSeen[s] = true
			out.FailureHints = append(out.FailureHints, s)
		}
	}
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		out.Lines++
		lastNonEmpty = line
		if marker != "" && strings.Contains(line, marker) {
			out.MarkerFound = true
		}
		lower := strings.ToLower(line)
		if strings.Contains(lower, "checkpoint") {
			out.CheckpointHits++
		}
		if isTestEvidence(lower) {
			addTest(line)
		}
		if strings.Contains(lower, "backtest") && (strings.Contains(lower, "pass") || strings.Contains(lower, "ok") || strings.Contains(lower, "通過") || strings.Contains(lower, "通过")) {
			out.BacktestOK = true
		}
		if strings.Contains(lower, "回测通过") || strings.Contains(lower, "回测 ok") {
			out.BacktestOK = true
		}
		if (strings.Contains(lower, "regression") && (strings.Contains(lower, "fail") || strings.Contains(lower, "detected") || strings.Contains(lower, "found"))) ||
			strings.Contains(lower, "回归失败") {
			out.Regression = true
		}
		if strings.Contains(lower, "superseded") || strings.Contains(lower, "replaced by") || strings.Contains(lower, "被取代") || strings.Contains(lower, "已被替换") {
			out.Superseded = true
		}
		// Parse JSON only once per line; cheap enough for tail-level analysis
		// and tolerant of non-JSON text lines.
		var obj map[string]any
		if strings.HasPrefix(line, "{") {
			_ = json.Unmarshal([]byte(line), &obj)
		}
		if obj != nil {
			kind := stringField(obj, "k")
			if kind == "" {
				kind = stringField(obj, "kind")
			}
			pMap, _ := obj["p"].(map[string]any)
			pUpdate := ""
			if pMap != nil {
				pUpdate = stringField(pMap, "sessionUpdate")
			}
			if (kind == "update" || kind == "session/update") && pUpdate != "" {
				kind = pUpdate
			}
			if kind == "" {
				kind = pUpdate
			}
			switch {
			case kind == "turn_start":
				// Each turn starts a fresh tail window: text before the last
				// tool of this turn must not leak into the next turn.
				hasTool, textAfterTool, lastToolKind, lastToolName, toolRepeat = false, 0, "", "", 0
			case isToolKind(kind):
				out.ToolCalls++
				hasTool = true
				lastToolKind = kind
				name := ""
				if pMap != nil {
					name = stringField(pMap, "toolName")
					if name == "" {
						name = stringField(pMap, "title")
					}
				}
				if name != "" && name == lastToolName {
					toolRepeat++
				} else {
					toolRepeat = 1
					lastToolName = name
				}
				if toolRepeat >= 5 {
					out.RepeatedToolLoop = true
				}
				textAfterTool = 0
			case isAgentTextKind(kind):
				n := utf8.RuneCountInString(recordText(obj))
				totalText += n
				if hasTool {
					textAfterTool += n
				}
			}
			stop := ""
			if p, ok := obj["p"].(map[string]any); ok {
				stop = stringField(p, "stopReason")
				if stop == "" {
					stop = stringField(p, "stop_reason")
				}
			}
			if stop == "" {
				stop = stringField(obj, "stopReason")
			}
			if kind != "" {
				lastMeaningfulKind = kind
				if kind == "turn_end" {
					out.Turns++
					lastMeaningfulStop = stop
					if stop != "" && stop != "end_turn" {
						addHint("turn_end stopReason=" + stop)
					}
				}
			}
			if c := maxNumericField(obj, contextKeys); c > out.ContextPeak {
				out.ContextPeak = c
			}
			// Capture explicit error fields as classification hints.
			for _, k := range []string{"error", "last_error", "reason", "message"} {
				if s := stringField(obj, k); s != "" && looksFailureText(strings.ToLower(s)) {
					addHint(s)
				}
			}
		}
	}
	if err := sc.Err(); err != nil {
		return out, fmt.Errorf("lanelledger: scan transcript: %w", err)
	}
	out.LastKind = lastMeaningfulKind
	out.LastStop = lastMeaningfulStop
	out.LastToolKind = lastToolKind
	out.HasTool = hasTool
	out.TextAfterTool = textAfterTool
	out.TotalText = totalText
	out.CompletedTurn = lastMeaningfulKind == "turn_end" && (lastMeaningfulStop == "" || lastMeaningfulStop == "end_turn")
	out.UsageOnly = lastNonEmpty != "" && looksUsageOnly(lastNonEmpty)
	out.TailIsTurnEnd = strings.EqualFold(lastMeaningfulKind, "turn_end") && !out.UsageOnly && (lastMeaningfulStop == "" || lastMeaningfulStop == "end_turn")
	return out, nil
}

// CompletedTurnForTail keeps CompletedTurn separate from TailIsTurnEnd: a
// trailing usage-only record after turn_end is not a new agent turn, but the
// transcript still ends with a completed turn.
func (a TranscriptAnalysis) CompletedTurnForTail(lastNonEmpty string) bool {
	if lastNonEmpty == "" {
		return a.CompletedTurn
	}
	if looksUsageOnly(lastNonEmpty) {
		return a.CompletedTurn
	}
	return strings.EqualFold(a.LastKind, "turn_end") && (a.LastStop == "" || a.LastStop == "end_turn")
}

func isToolKind(kind string) bool {
	switch kind {
	case "tool_call", "tool_call_update", "tool_result":
		return true
	}
	return false
}

func isAgentTextKind(kind string) bool {
	return kind == "agent_message_chunk" || kind == "text" || kind == "message"
}

// recordText extracts the visible text from a pi/claude style transcript
// record without assuming one nesting shape.
func recordText(obj map[string]any) string {
	if s := stringField(obj, "text"); s != "" {
		return s
	}
	if s, ok := obj["content"].(string); ok {
		return s
	}
	if m, ok := obj["content"].(map[string]any); ok {
		if s := stringField(m, "text"); s != "" {
			return s
		}
	}
	if p, ok := obj["p"].(map[string]any); ok {
		if s := stringField(p, "text"); s != "" {
			return s
		}
		if m, ok := p["content"].(map[string]any); ok {
			if s := stringField(m, "text"); s != "" {
				return s
			}
		}
		if s, ok := p["content"].(string); ok {
			return s
		}
	}
	return ""
}

var contextKeys = map[string]bool{
	"context": true, "context_tokens": true, "contexttokens": true,
	"context_peak": true, "context_peak_tokens": true, "contextpeak": true,
	"total_tokens": true, "totaltokens": true, "token_count": true, "tokencount": true,
	"input_tokens": true, "inputtokens": true, "prompt_tokens": true, "prompttokens": true,
	"tokens": true, "token_usage": true, "tokenusage": true,
}

func maxNumericField(v any, keys map[string]bool) int {
	best := 0
	var walk func(any)
	walk = func(x any) {
		switch t := x.(type) {
		case map[string]any:
			for k, val := range t {
				lk := strings.ToLower(k)
				if keys[lk] {
					if n := toInt(val); n > best {
						best = n
					}
				}
				walk(val)
			}
		case []any:
			for _, val := range t {
				walk(val)
			}
		}
	}
	walk(v)
	return best
}

func toInt(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	}
	return 0
}

func stringField(m map[string]any, k string) string {
	if v, ok := m[k]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

func looksUsageOnly(line string) bool {
	line = strings.TrimSpace(line)
	if line == "" {
		return false
	}
	if !strings.HasPrefix(line, "{") {
		return strings.Contains(strings.ToLower(line), "usage") && !strings.Contains(strings.ToLower(line), "turn")
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(line), &obj); err != nil {
		return false
	}
	k := strings.ToLower(stringField(obj, "k") + " " + stringField(obj, "kind"))
	if k != "" && k != "usage" && k != "usage-only" && k != "usage_only" {
		return false
	}
	if k == "usage" || k == "usage-only" || k == "usage_only" {
		return true
	}
	meaningful := false
	for key := range obj {
		lk := strings.ToLower(key)
		switch lk {
		case "usage", "ts", "time", "timestamp", "t", "k", "kind", "p", "meta", "metadata", "type", "model", "session", "session_id":
			continue
		default:
			meaningful = true
		}
	}
	// A record with no kind and only usage/timestamp fields.
	return !meaningful && strings.Contains(line, `"usage"`)
}

func isTestEvidence(lower string) bool {
	checks := []string{
		"go test", "go build", "pytest", "npm test", "cargo test", "gradle test",
		"test result", "tests passed", "all tests pass", "pass:", "ok  \t", "ok\t",
		"pass  github.com/", "--- pass", "0 failures", "passed in", "回测通过",
	}
	for _, c := range checks {
		if strings.Contains(lower, c) {
			return true
		}
	}
	return false
}

func looksFailureText(lower string) bool {
	for _, k := range []string{"error", "failed", "timeout", "expired", "refused", "panic", "fatal", "blocked"} {
		if strings.Contains(lower, k) {
			return true
		}
	}
	return false
}
