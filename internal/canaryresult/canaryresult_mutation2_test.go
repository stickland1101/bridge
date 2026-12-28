package canaryresult

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidExternalShapes(t *testing.T) {
	ok := []string{"acp-12345678", "acp-ABCDEF12", "acp-123456789abcdef0",
		"acp-12345678-1234-1234-1234-123456789ABC"}
	bad := []string{"acp-1234567", "acp-1234567g", "acp_12345678", "ACP-12345678",
		"acp-12345678\r", " acp-12345678", "acp-12345678 ", "acp--12345678",
		"acp-1234567-1234-1234-1234-123456789abc", "acp-12345678-1234-1234-1234-123456789ab"}
	for _, s := range ok {
		if !ValidExternal(s) {
			t.Errorf("accept %q", s)
		}
	}
	for _, s := range bad {
		if ValidExternal(s) {
			t.Errorf("reject %q", s)
		}
	}
}

func TestParseTSMore(t *testing.T) {
	if v, ok := ParseTS(json.RawMessage(`"2026-12-28T10:00:00.5Z"`)); !ok || v <= 0 {
		t.Errorf("nano: %v %v", v, ok)
	}
	if _, ok := ParseTS(json.RawMessage(`"2026-13-01T00:00:00Z"`)); ok {
		t.Error("bad month")
	}
	if v, ok := ParseTS(json.RawMessage(`1700000000.25`)); !ok || v != 1700000000.25 {
		t.Errorf("frac: %v %v", v, ok)
	}
}

func TestReadFramesOutMore(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name, body, group string
		want              int64
		err               bool
	}{
		{"rootwins.json", `{"frames_out":3,"exec":{"frames_out":9}}`, "", 3, false},
		{"scalarsib.json", `{"a":1,"b":"x","exec":{"frames_out":4}}`, "", 4, false},
		{"arrsib.json", `{"a":[1],"exec":{"frames_out":5}}`, "", 5, false},
		{"nullgroup.json", `{"exec":null}`, "exec", 0, true},
		{"big.json", `{"frames_out":9223372036854775807}`, "", 9223372036854775807, false},
	}
	for _, c := range cases {
		v, err := ReadFramesOut(write(t, dir, c.name, c.body), c.group)
		if c.err && err == nil {
			t.Errorf("%s want err", c.name)
		}
		if !c.err && (err != nil || v != c.want) {
			t.Errorf("%s: %v %v want %d", c.name, v, err, c.want)
		}
	}
}

func TestScanPriorities(t *testing.T) {
	cases := []struct {
		name, tr string
		ms       int64
		tail     string
	}{
		// invalid first ts key falls through to next key
		{"ts-fallthrough", "{\"role\":\"user\",\"timestamp\":\"bad\",\"ts\":1000}\n{\"role\":\"assistant\",\"timestamp\":1002}\n", 2000, "assistant"},
		// role beats type
		{"role-beats-type", "{\"role\":\"user\",\"type\":\"assistant\",\"timestamp\":1000}\n{\"role\":\"assistant\",\"timestamp\":1003}\n", 3000, "assistant"},
		// empty role falls to type
		{"empty-role-type", "{\"role\":\"\",\"type\":\"user\",\"timestamp\":1000}\n{\"type\":\"assistant\",\"timestamp\":1004}\n", 4000, "assistant"},
		// message role overrides outer
		{"msg-role-override", "{\"role\":\"assistant\",\"message\":{\"role\":\"user\"},\"timestamp\":1000}\n{\"role\":\"assistant\",\"timestamp\":1005}\n", 5000, "assistant"},
		// outer ts wins over message ts
		{"outer-ts-wins", "{\"role\":\"user\",\"timestamp\":1000,\"message\":{\"role\":\"user\",\"timestamp\":500}}\n{\"role\":\"assistant\",\"timestamp\":1006}\n", 6000, "assistant"},
		// second user/assistant ignored
		{"first-wins", "{\"role\":\"user\",\"timestamp\":1000}\n{\"role\":\"user\",\"timestamp\":1010}\n{\"role\":\"assistant\",\"timestamp\":1007}\n{\"role\":\"assistant\",\"timestamp\":1099}\n", 7000, "assistant"},
		// tail: last roled line even without ts; unroled line doesn't clear
		{"tail-last", "{\"role\":\"user\",\"timestamp\":1000}\n{\"role\":\"assistant\",\"timestamp\":1008}\n{\"foo\":1}\n{\"role\":\"system\"}\n", 8000, "system"},
		// non-string role ignored
		{"role-nonstring", "{\"role\":5,\"type\":\"user\",\"timestamp\":1000}\n{\"role\":\"assistant\",\"timestamp\":1009}\n", 9000, "assistant"},
	}
	for _, c := range cases {
		res, err := finalize(t, c.tr, `{"frames_out":1}`, Before{FramesOut: 0, RecordedEpoch: 999})
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if res.FirstFrameMs == nil || *res.FirstFrameMs != c.ms || res.TailRole != c.tail {
			t.Errorf("%s: ms=%v tail=%q want %d/%q", c.name, res.FirstFrameMs, res.TailRole, c.ms, c.tail)
		}
		if res.PromptTS == nil || *res.PromptTS != 1000 {
			t.Errorf("%s: prompt %v", c.name, res.PromptTS)
		}
	}
}

func TestBoundHeadLimit(t *testing.T) {
	dir := t.TempDir()
	relay := write(t, dir, "relay.json", `{"frames_out":1}`)
	mk := func(name string, pad int) string {
		var b strings.Builder
		for i := 0; i < pad; i++ {
			fmt.Fprintf(&b, "{\"pad\":%d}\n", i)
		}
		b.WriteString("{\"external\":\"" + extID + "\",\"role\":\"user\",\"timestamp\":1000}\n{\"role\":\"assistant\",\"timestamp\":1001}\n")
		return write(t, dir, name, b.String())
	}
	trIn := mk("in.jsonl", 100)
	res, err := Finalize(Before{RelayStatusPath: relay, TranscriptPath: trIn, RecordedEpoch: 999}, trIn, relay, "", extID)
	if err != nil || res == nil {
		t.Errorf("within head: %v", err)
	}
	trOut := mk("out.jsonl", 250)
	if _, err := Finalize(Before{RelayStatusPath: relay, TranscriptPath: trOut, RecordedEpoch: 999}, trOut, relay, "", extID); err == nil {
		t.Error("beyond 200-line head must reject")
	}
}

func TestRealpathSymlink(t *testing.T) {
	dir := t.TempDir()
	real := write(t, dir, extID+".jsonl", "{\"role\":\"user\",\"timestamp\":1000}\n{\"role\":\"assistant\",\"timestamp\":1001}\n")
	link := filepath.Join(dir, "link.jsonl")
	if err := os.Symlink(real, link); err != nil {
		t.Skip(err)
	}
	relay := write(t, dir, "relay.json", `{"frames_out":1}`)
	res, err := Finalize(Before{RelayStatusPath: relay, TranscriptPath: real, RecordedEpoch: 999}, link, relay, "", extID)
	if err != nil {
		t.Fatalf("symlink finalize: %v", err)
	}
	if res.TranscriptPath != real {
		t.Errorf("transcript_path %q want %q", res.TranscriptPath, real)
	}
}
