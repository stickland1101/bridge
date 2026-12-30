package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/canaryresult"
)

// S4 wiring: production caller `bridge canary-result` must finalize a
// measured canary result (first_frame_ms from transcript ts, frames_out
// delta from relay counter) and print the true-row keyword line.
func TestCanaryResultCallerHappy(t *testing.T) {
	dir := t.TempDir()
	ext := "acp-12345678-1234-1234-1234-123456789abc"
	transcript := filepath.Join(dir, ext+".jsonl")
	body := "{\"role\":\"user\",\"timestamp\":1700000000}\n" +
		"{\"role\":\"assistant\",\"timestamp\":1700000002.5}\n"
	if err := os.WriteFile(transcript, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	relay := filepath.Join(dir, "relay-status.json")
	if err := os.WriteFile(relay, []byte(`{"frames_out":13}`), 0o644); err != nil {
		t.Fatal(err)
	}
	rp := func(p string) string {
		r, err := filepath.EvalSymlinks(p)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	before := canaryresult.Before{
		TranscriptBytes: 10, FramesOut: 10, RelayGroup: "",
		RelayStatusPath: rp(relay), TranscriptPath: rp(transcript),
		RecordedEpoch: 1699999999,
	}
	raw, _ := json.Marshal(before)
	beforePath := filepath.Join(dir, "before.json")
	if err := os.WriteFile(beforePath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "canary-result.json")
	var buf bytes.Buffer
	rc := runCanaryResult([]string{
		"-before", beforePath, "-transcript", transcript,
		"-relay-status", relay, "-external", ext, "-out", out,
	}, &buf)
	if rc != 0 {
		t.Fatalf("rc=%d out=%s", rc, buf.String())
	}
	line := buf.String()
	for _, kw := range []string{"canary_result ok=true", "first_frame_ms=2500", "frames_out_delta=3", "gate0_pass=true"} {
		if !strings.Contains(line, kw) {
			t.Fatalf("keyword %q missing in %q", kw, line)
		}
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var res canaryresult.Result
	if err := json.Unmarshal(data, &res); err != nil {
		t.Fatal(err)
	}
	if res.FirstFrameMs == nil || *res.FirstFrameMs != 2500 || res.FramesExecDelta != 3 {
		t.Fatalf("bad result %+v", res)
	}
}

// S3 error: backend-name external is rejected rc=2 and writes nothing
// (NO_WRITER must never be faked into a result file).
func TestCanaryResultCallerRejectsBackendExternal(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "canary-result.json")
	var buf bytes.Buffer
	rc := runCanaryResult([]string{
		"-before", filepath.Join(dir, "nope.json"),
		"-transcript", filepath.Join(dir, "t.jsonl"),
		"-relay-status", filepath.Join(dir, "r.json"),
		"-external", "colab", "-out", out,
	}, &buf)
	if rc != 2 {
		t.Fatalf("rc=%d out=%s", rc, buf.String())
	}
	if !strings.Contains(buf.String(), "canary_result ok=false") {
		t.Fatalf("missing ok=false in %q", buf.String())
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("reject must write nothing, stat err=%v", err)
	}
}

// S2 boundary: missing required flags => rc=2, no panic.
func TestCanaryResultCallerMissingFlags(t *testing.T) {
	var buf bytes.Buffer
	if rc := runCanaryResult(nil, &buf); rc != 2 {
		t.Fatalf("rc=%d out=%s", rc, buf.String())
	}
}
