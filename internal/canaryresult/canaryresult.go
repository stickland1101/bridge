// Package canaryresult is the Go candidate port of the hardened Python
// canary result writer (canary_result_writer.py 91f08f11). Measured fields
// only: first_frame from transcript timestamps (null+reason when
// unmeasurable, never 0), frames delta only from relay frames_out counter
// diff (bytes-derived frames unrepresentable: no such parameter exists),
// external must be a true acp id bound to the transcript.
package canaryresult

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var externalRe = regexp.MustCompile(`^acp-(?:[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}|[0-9a-fA-F]{8,})$`)

// ValidExternal reports whether s is a true acp id (uuid or >=8 hex).
// Backend names and trailing-newline smuggling are rejected (\z via $
// with no (?m) and explicit newline check for safety).
func ValidExternal(s string) bool {
	return !strings.ContainsAny(s, "\n\r") && externalRe.MatchString(s)
}

// ParseTS parses a JSON timestamp value to epoch seconds. Bool, null,
// objects, non-finite and <=0 are rejected: a fabricated ts must never
// manufacture a first_frame measurement (fuzz property S2).
func ParseTS(raw json.RawMessage) (float64, bool) {
	if len(raw) == 0 {
		return 0, false
	}
	var num float64
	if err := json.Unmarshal(raw, &num); err == nil {
		return epochSeconds(num)
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05"} {
			if tm, err := time.Parse(layout, s); err == nil {
				t := float64(tm.UnixNano()) / 1e9
				if t > 0 {
					return t, true
				}
				return 0, false
			}
		}
	}
	return 0, false
}

// epochSeconds normalizes a numeric epoch (ms when >1e11) and rejects
// non-finite/non-positive values: the single validity gate for ParseTS.
func epochSeconds(t float64) (float64, bool) {
	if t > 1e11 {
		t /= 1000
	}
	if math.IsNaN(t) || math.IsInf(t, 0) || t <= 0 {
		return 0, false
	}
	return t, true
}

// ReadFramesOut reads relay frames_out; group pins the nested key.
// Bool/float/negative/non-object/ambiguous-nested are rejected.
func ReadFramesOut(path, group string) (int64, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(data, &root); err != nil || root == nil {
		return 0, fmt.Errorf("relay-status not a JSON object")
	}
	node := root
	if group != "" {
		raw, ok := root[group]
		if !ok || json.Unmarshal(raw, &node) != nil || node == nil {
			return 0, fmt.Errorf("relay group absent: %q", group)
		}
	} else if _, ok := root["frames_out"]; !ok {
		var nested []map[string]json.RawMessage
		for _, raw := range root {
			var m map[string]json.RawMessage
			if json.Unmarshal(raw, &m) == nil {
				if _, has := m["frames_out"]; has {
					nested = append(nested, m)
				}
			}
		}
		if len(nested) != 1 {
			return 0, fmt.Errorf("relay frames_out ambiguous/absent: %d nested groups; pin group", len(nested))
		}
		node = nested[0]
	}
	raw, ok := node["frames_out"]
	if !ok {
		return 0, fmt.Errorf("relay-status frames_out missing")
	}
	var v int64
	if err := json.Unmarshal(raw, &v); err != nil || v < 0 {
		return 0, fmt.Errorf("relay-status frames_out not non-negative int: %s", raw)
	}
	return v, nil
}

// Before is the record-before snapshot (pre-dispatch).
type Before struct {
	TranscriptBytes int64   `json:"transcript_bytes"`
	FramesOut       int64   `json:"frames_out"`
	RelayGroup      string  `json:"relay_group"`
	RelayStatusPath string  `json:"relay_status_path"`
	TranscriptPath  string  `json:"transcript_path"`
	RecordedEpoch   float64 `json:"recorded_epoch"`
}

// Result mirrors canary-result.json keys consumed by collector v5.
type Result struct {
	ExternalID       string   `json:"external_id"`
	TranscriptBytes1 int64    `json:"transcript_bytes_1"`
	TranscriptBytes2 int64    `json:"transcript_bytes_2"`
	FirstFrameMs     *int64   `json:"first_frame_ms"`
	FirstFrameReason *string  `json:"first_frame_reason"`
	FramesExecDelta  int64    `json:"frames_exec_delta"`
	FramesSource     string   `json:"frames_source"`
	RelayGroup       string   `json:"relay_group"`
	RelayStatusPath  string   `json:"relay_status_path"`
	Gate0Pass        bool     `json:"gate0_pass"`
	TailRole         string   `json:"tail_role"`
	TranscriptPath   string   `json:"transcript_path"`
	FramesOutBefore  int64    `json:"frames_out_before"`
	FramesOutAfter   int64    `json:"frames_out_after"`
	PromptTS         *float64 `json:"prompt_ts"`
	FirstTS          *float64 `json:"first_ts"`
}

func scanTranscript(path string) (prompt, first *float64, tail string, err error) {
	fh, err := os.Open(path)
	if err != nil {
		return nil, nil, "", err
	}
	defer fh.Close()
	sc := bufio.NewScanner(fh)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var obj map[string]json.RawMessage
		if json.Unmarshal([]byte(line), &obj) != nil || obj == nil {
			continue
		}
		var ts *float64
		for _, k := range []string{"timestamp", "ts", "time", "created_at", "createdAt"} {
			if raw, ok := obj[k]; ok {
				if v, ok := ParseTS(raw); ok {
					ts = &v
					break
				}
			}
		}
		role := ""
		for _, k := range []string{"role", "type"} {
			var s string
			if raw, ok := obj[k]; ok && json.Unmarshal(raw, &s) == nil && s != "" {
				role = strings.ToLower(s)
				break
			}
		}
		if raw, ok := obj["message"]; ok {
			var msg map[string]json.RawMessage
			if json.Unmarshal(raw, &msg) == nil {
				var s string
				if r, ok := msg["role"]; ok && json.Unmarshal(r, &s) == nil && s != "" {
					role = strings.ToLower(s)
				}
				if ts == nil {
					if r, ok := msg["timestamp"]; ok {
						if v, ok := ParseTS(r); ok {
							ts = &v
						}
					}
				}
			}
		}
		if role != "" {
			tail = role
		}
		if ts == nil {
			continue
		}
		switch {
		case prompt == nil && (role == "user" || role == "prompt" || role == "human"):
			prompt = ts
		case prompt != nil && first == nil && isAssistantRole(role):
			first = ts
		}
	}
	return prompt, first, tail, sc.Err()
}

func boundToTranscript(external, path string) bool {
	if strings.Contains(path, external) {
		return true
	}
	fh, err := os.Open(path)
	if err != nil {
		return false
	}
	defer fh.Close()
	sc := bufio.NewScanner(fh)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for i := 0; sc.Scan() && i <= 200; i++ {
		if strings.Contains(sc.Text(), external) {
			return true
		}
	}
	return false
}

func isAssistantRole(role string) bool {
	switch role {
	case "assistant", "tool", "tool_result", "toolresult":
		return true
	}
	return false
}

func realpath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	abs, _ := filepath.Abs(p)
	return abs
}

// Finalize computes the canary result; any rejection returns error and
// the caller must write nothing (mirrors writer rc=2 semantics).
func Finalize(before Before, transcript, relayStatus, group, external string) (*Result, error) {
	if !ValidExternal(external) {
		return nil, fmt.Errorf("REJECT external_id not a true acp id: %q", external)
	}
	tpath := realpath(transcript)
	if before.TranscriptPath != tpath {
		return nil, fmt.Errorf("REJECT transcript mismatch vs record-before")
	}
	if !boundToTranscript(external, tpath) {
		return nil, fmt.Errorf("REJECT external %q not bound to transcript path/head", external)
	}
	if before.RelayGroup != group || before.RelayStatusPath != realpath(relayStatus) {
		return nil, fmt.Errorf("REJECT relay hook mismatch vs record-before")
	}
	after, err := ReadFramesOut(relayStatus, group)
	if err != nil {
		return nil, err
	}
	delta := after - before.FramesOut
	if delta < 0 {
		return nil, fmt.Errorf("REJECT frames_out counter reset: delta %d", delta)
	}
	st, err := os.Stat(transcript)
	if err != nil {
		return nil, err
	}
	prompt, first, tail, err := scanTranscript(transcript)
	if err != nil {
		return nil, err
	}
	res := &Result{
		ExternalID: external, TranscriptBytes1: before.TranscriptBytes,
		TranscriptBytes2: st.Size(), FramesExecDelta: delta,
		FramesSource: "relay_frames_out_counter_diff", RelayGroup: group,
		RelayStatusPath: realpath(relayStatus), TailRole: tail,
		TranscriptPath: tpath, FramesOutBefore: before.FramesOut,
		FramesOutAfter: after, PromptTS: prompt, FirstTS: first,
		Gate0Pass: isAssistantRole(tail),
	}
	reason := func(s string) { res.FirstFrameReason = &s }
	switch {
	case prompt != nil && before.RecordedEpoch != 0 && *prompt < before.RecordedEpoch-2:
		reason("STALE_PROMPT_BEFORE_RECORD")
	case prompt != nil && first != nil && *first-*prompt > 0 && *first-*prompt <= 120:
		ms := int64(math.Round((*first - *prompt) * 1000))
		res.FirstFrameMs = &ms
	case prompt != nil && first != nil:
		reason("FIRST_FRAME_OUT_OF_WINDOW")
	case prompt != nil:
		reason("FAIL_NO_ASSISTANT_LINE")
	default:
		reason("UNKNOWN_NO_TIMESTAMPS")
	}
	return res, nil
}
