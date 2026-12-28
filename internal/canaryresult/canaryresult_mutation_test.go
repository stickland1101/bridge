package canaryresult

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const extID = "acp-12345678-1234-1234-1234-123456789abc"

func TestParseTSBoundaries(t *testing.T) {
	cases := []struct {
		raw string
		ok  bool
		val float64
	}{
		{``, false, 0}, {`1`, true, 1}, {`0.5`, true, 0.5},
		{`100000000000`, true, 100000000000},   // ==1e11 not divided
		{`100000000001`, true, 100000000.001},  // >1e11 ms
		{`"2026-12-28T10:00:00"`, true, 0},     // no-tz layout (val unchecked)
		{`"1960-01-01T00:00:00Z"`, false, 0},   // pre-epoch
		{`"not-a-time"`, false, 0}, {`"1700000000"`, false, 0},
		{`1e400`, false, 0},
	}
	for _, c := range cases {
		v, ok := ParseTS(json.RawMessage(c.raw))
		if ok != c.ok {
			t.Errorf("ParseTS(%s) ok=%v want %v", c.raw, ok, c.ok)
		}
		if c.ok && c.val != 0 && v != c.val {
			t.Errorf("ParseTS(%s)=%v want %v", c.raw, v, c.val)
		}
	}
	if v, ok := ParseTS(json.RawMessage(`"1970-01-01T00:00:01Z"`)); !ok || v != 1 {
		t.Errorf("epoch+1: %v %v", v, ok)
	}
}

func TestReadFramesOutVariants(t *testing.T) {
	dir := t.TempDir()
	ok := map[string]struct {
		body, group string
		want        int64
	}{
		"zero.json":   {`{"frames_out":0}`, "", 0},
		"nested.json": {`{"exec":{"frames_out":42},"x":1}`, "", 42},
		"group.json":  {`{"exec":{"frames_out":7},"health":{"frames_out":9}}`, "health", 9},
	}
	for name, c := range ok {
		v, err := ReadFramesOut(write(t, dir, name, c.body), c.group)
		if err != nil || v != c.want {
			t.Errorf("%s: %v %v want %d", name, v, err, c.want)
		}
	}
	bad := map[string]struct{ body, group string }{
		"nogroup.json": {`{"exec":{"frames_out":1}}`, "health"},
		"groupscalar.json": {`{"exec":5}`, "exec"},
		"missing.json": {`{"exec":{}}`, "exec"},
		"none.json":    {`{"a":1}`, ""},
		"str.json":     {`{"frames_out":"5"}`, ""},
		"null.json":    {`null`, ""},
		"broken.json":  {`{`, ""},
	}
	for name, c := range bad {
		if _, err := ReadFramesOut(write(t, dir, name, c.body), c.group); err == nil {
			t.Errorf("%s must reject", name)
		}
	}
	if _, err := ReadFramesOut(filepath.Join(dir, "absent.json"), ""); err == nil {
		t.Error("absent file must error")
	}
}

func finalize(t *testing.T, transcript, relayBody string, before Before) (*Result, error) {
	t.Helper()
	dir := t.TempDir()
	tr := write(t, dir, extID+".jsonl", transcript)
	relay := write(t, dir, "relay.json", relayBody)
	before.TranscriptPath = tr
	before.RelayStatusPath = relay
	return Finalize(before, tr, relay, before.RelayGroup, extID)
}

func TestFinalizeReasonBranches(t *testing.T) {
	cases := []struct {
		name, tr string
		epoch    float64
		reason   string
		ms       int64 // -1 = nil
		gate0    bool
		tail     string
	}{
		{"exact120", "{\"role\":\"user\",\"timestamp\":1000}\n{\"role\":\"assistant\",\"timestamp\":1120}\n", 999, "", 120000, true, "assistant"},
		{"over120", "{\"role\":\"user\",\"timestamp\":1000}\n{\"role\":\"tool\",\"timestamp\":1121}\n", 999, "FIRST_FRAME_OUT_OF_WINDOW", -1, true, "tool"},
		{"equal", "{\"role\":\"user\",\"timestamp\":1000}\n{\"role\":\"assistant\",\"timestamp\":1000}\n", 999, "FIRST_FRAME_OUT_OF_WINDOW", -1, true, "assistant"},
		{"promptonly", "{\"role\":\"human\",\"ts\":1000}\n", 999, "FAIL_NO_ASSISTANT_LINE", -1, false, "human"},
		{"nots", "{\"role\":\"user\"}\n{\"role\":\"assistant\"}\n", 999, "UNKNOWN_NO_TIMESTAMPS", -1, true, "assistant"},
		{"stale-boundary-ok", "{\"role\":\"user\",\"timestamp\":1000}\n{\"role\":\"assistant\",\"timestamp\":1002}\n", 1002, "", 2000, true, "assistant"},
		{"stale", "{\"role\":\"user\",\"timestamp\":1000}\n{\"role\":\"assistant\",\"timestamp\":1002}\n", 1003, "STALE_PROMPT_BEFORE_RECORD", -1, true, "assistant"},
		{"epoch0-nostale", "{\"role\":\"prompt\",\"time\":1000}\n{\"role\":\"tool_result\",\"created_at\":1001}\n", 0, "", 1000, true, "tool_result"},
		{"nested-msg", "{\"message\":{\"role\":\"user\",\"timestamp\":1000}}\n{\"message\":{\"role\":\"assistant\",\"timestamp\":1003}}\n", 999, "", 3000, true, "assistant"},
		{"type-key", "{\"type\":\"user\",\"createdAt\":1000}\n{\"type\":\"toolresult\",\"timestamp\":1004}\n", 999, "", 4000, true, "toolresult"},
		{"assistant-first-ignored", "{\"role\":\"assistant\",\"timestamp\":900}\n{\"role\":\"user\",\"timestamp\":1000}\n{\"role\":\"assistant\",\"timestamp\":1005}\n", 999, "", 5000, true, "assistant"},
		{"junk-lines", "\nnot json\n{\"role\":\"user\",\"timestamp\":1000}\n[1]\n{\"role\":\"assistant\",\"timestamp\":1006}\n", 999, "", 6000, true, "assistant"},
		{"upper-role", "{\"role\":\"USER\",\"timestamp\":1000}\n{\"role\":\"Assistant\",\"timestamp\":1007}\n", 999, "", 7000, true, "assistant"},
	}
	for _, c := range cases {
		res, err := finalize(t, c.tr, `{"frames_out":10}`, Before{FramesOut: 10, RecordedEpoch: c.epoch, TranscriptBytes: 3})
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if c.ms < 0 {
			if res.FirstFrameMs != nil || res.FirstFrameReason == nil || *res.FirstFrameReason != c.reason {
				t.Errorf("%s: ms/reason %+v", c.name, res)
			}
		} else if res.FirstFrameMs == nil || *res.FirstFrameMs != c.ms || res.FirstFrameReason != nil {
			t.Errorf("%s: ms %+v want %d", c.name, res, c.ms)
		}
		if res.Gate0Pass != c.gate0 || res.TailRole != c.tail || res.FramesExecDelta != 0 ||
			res.FramesOutBefore != 10 || res.FramesOutAfter != 10 || res.TranscriptBytes1 != 3 ||
			res.TranscriptBytes2 != int64(len(c.tr)) || res.FramesSource != "relay_frames_out_counter_diff" {
			t.Errorf("%s: fields %+v", c.name, res)
		}
	}
}

func TestFinalizeRejectBranches(t *testing.T) {
	dir := t.TempDir()
	tr := write(t, dir, extID+".jsonl", "{\"role\":\"user\",\"timestamp\":1000}\n")
	relay := write(t, dir, "relay.json", `{"frames_out":10}`)
	base := Before{FramesOut: 5, RelayStatusPath: relay, TranscriptPath: tr}
	b := base
	b.TranscriptPath = filepath.Join(dir, "other")
	if _, err := Finalize(b, tr, relay, "", extID); err == nil || !strings.Contains(err.Error(), "transcript mismatch") {
		t.Errorf("transcript mismatch: %v", err)
	}
	b = base
	b.RelayStatusPath = filepath.Join(dir, "other.json")
	if _, err := Finalize(b, tr, relay, "", extID); err == nil || !strings.Contains(err.Error(), "relay hook mismatch") {
		t.Errorf("relay mismatch: %v", err)
	}
	b = base
	b.RelayGroup = "exec"
	if _, err := Finalize(b, tr, relay, "", extID); err == nil {
		t.Error("group mismatch must reject")
	}
	// bound via head content, not path
	tr2 := write(t, dir, "plain.jsonl", "{\"external\":\""+extID+"\",\"role\":\"user\",\"timestamp\":1000}\n{\"role\":\"assistant\",\"timestamp\":1001}\n")
	b = base
	b.TranscriptPath = tr2
	res, err := Finalize(b, tr2, relay, "", extID)
	if err != nil || res.FramesExecDelta != 5 {
		t.Errorf("head-bound: %+v %v", res, err)
	}
	// relay file unreadable content
	bad := write(t, dir, "bad.json", `{"frames_out":true}`)
	b = base
	b.RelayStatusPath = bad
	if _, err := Finalize(b, tr, bad, "", extID); err == nil {
		t.Error("bad relay must reject")
	}
	_ = os.Stdout
}
