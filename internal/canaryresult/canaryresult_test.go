package canaryresult

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// Frozen scenario table (then): mirrors hardened Python writer 91f08f11.
// S1 external: acp-uuid/acp-hex accepted; backend name, trailing newline,
//    stale 8585-shape short id rejected shapes handled by caller binding.
// S2 parse_ts: bool/inf/nan/<=0/non-dict rejected; ms epoch + ISO accepted.
// S3 frames: only relay counter diff; bool/float/negative/ambiguous rejected;
//    group switch / counter reset rejected at finalize.
// S4 first_frame: measured prompt->assistant in (0,120s]; stale prompt,
//    out-of-window, prompt-only => nil + reason, never 0.
// S5 binding: external must appear in transcript path/head; path mismatch reject.
// S6 gate0 derived from tail role only.

func TestValidExternal(t *testing.T) {
	ok := []string{"acp-12345678-1234-1234-1234-123456789abc", "acp-6d2bfc2e12345678"}
	bad := []string{"temp-mirror", "acp-12345678\n", "acp-xyz", "", "acp-1234"}
	for _, s := range ok {
		if !ValidExternal(s) {
			t.Errorf("want accept %q", s)
		}
	}
	for _, s := range bad {
		if ValidExternal(s) {
			t.Errorf("want reject %q", s)
		}
	}
}

func TestParseTSRejectsFabricated(t *testing.T) {
	for _, raw := range []string{`true`, `false`, `0`, `-5`, `"inf"`, `null`, `{}`, `[]`} {
		if _, ok := ParseTS(json.RawMessage(raw)); ok {
			t.Errorf("want reject %s", raw)
		}
	}
	if v, ok := ParseTS(json.RawMessage(`1700000000000`)); !ok || v != 1700000000 {
		t.Errorf("ms epoch: %v %v", v, ok)
	}
	if _, ok := ParseTS(json.RawMessage(`"2026-12-28T10:00:00Z"`)); !ok {
		t.Error("ISO should parse")
	}
}

func write(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestFinalizeMeasured(t *testing.T) {
	dir := t.TempDir()
	ext := "acp-12345678-1234-1234-1234-123456789abc"
	tr := write(t, dir, ext+".jsonl",
		`{"role":"user","timestamp":1700000000}`+"\n"+
			`{"role":"assistant","timestamp":1700000007}`+"\n")
	relay := write(t, dir, "relay.json", `{"exec":{"frames_out":105}}`)
	before := Before{TranscriptBytes: 10, FramesOut: 100, RelayGroup: "exec",
		RelayStatusPath: relay, TranscriptPath: tr, RecordedEpoch: 1699999999}
	res, err := Finalize(before, tr, relay, "exec", ext)
	if err != nil {
		t.Fatal(err)
	}
	if res.FirstFrameMs == nil || *res.FirstFrameMs != 7000 || res.FirstFrameReason != nil {
		t.Errorf("first_frame: %+v", res)
	}
	if res.FramesExecDelta != 5 || !res.Gate0Pass || res.ExternalID != ext {
		t.Errorf("result: %+v", res)
	}
}

func TestFinalizeRejects(t *testing.T) {
	dir := t.TempDir()
	ext := "acp-12345678-1234-1234-1234-123456789abc"
	tr := write(t, dir, "t.jsonl", `{"role":"user","timestamp":1700000000}`+"\n")
	relay := write(t, dir, "relay.json", `{"exec":{"frames_out":90},"health":{"frames_out":999}}`)
	base := Before{FramesOut: 100, RelayGroup: "exec", RelayStatusPath: relay,
		TranscriptPath: tr, RecordedEpoch: 1699999999}
	if _, err := Finalize(base, tr, relay, "exec", "temp-mirror"); err == nil {
		t.Error("backend name must reject")
	}
	if _, err := Finalize(base, tr, relay, "exec", ext); err == nil {
		t.Error("unbound external must reject")
	}
	b2 := base
	b2.TranscriptPath = filepath.Join(dir, ext)
	tr2 := write(t, dir, ext, `{"role":"user","timestamp":1700000000}`+"\n")
	b2.TranscriptPath = tr2
	if _, err := Finalize(b2, tr2, relay, "health", ext); err == nil {
		t.Error("group switch must reject")
	}
	if _, err := Finalize(b2, tr2, relay, "exec", ext); err == nil {
		t.Error("counter reset (negative delta) must reject")
	}
}

func TestFirstFrameHonestNull(t *testing.T) {
	dir := t.TempDir()
	ext := "acp-12345678-1234-1234-1234-123456789abc"
	tr := write(t, dir, ext, `{"role":"user","timestamp":1700000000}`+"\n")
	relay := write(t, dir, "relay.json", `{"frames_out":3}`)
	before := Before{FramesOut: 1, RelayStatusPath: relay, TranscriptPath: tr,
		RecordedEpoch: 1700000100} // prompt before record => stale
	res, err := Finalize(before, tr, relay, "", ext)
	if err != nil {
		t.Fatal(err)
	}
	if res.FirstFrameMs != nil || res.FirstFrameReason == nil ||
		*res.FirstFrameReason != "STALE_PROMPT_BEFORE_RECORD" || res.Gate0Pass {
		t.Errorf("honest null: %+v", res)
	}
}

func TestReadFramesOutRejects(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"bool.json": `{"frames_out":true}`, "float.json": `{"frames_out":1.5}`,
		"neg.json": `{"frames_out":-1}`, "arr.json": `[1]`,
		"amb.json": `{"a":{"frames_out":1},"b":{"frames_out":2}}`,
	} {
		if _, err := ReadFramesOut(write(t, dir, name, body), ""); err == nil {
			t.Errorf("%s must reject", name)
		}
	}
}

func FuzzParseTSNeverFabricates(f *testing.F) {
	for _, s := range []string{`true`, `0`, `-1`, `1700000000`, `"2026-12-28T10:00:00Z"`, `{}`, `"x"`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if v, ok := ParseTS(json.RawMessage(s)); ok && !(v > 0) {
			t.Fatalf("fabricated ts %v from %q", v, s)
		}
	})
}

func FuzzValidExternalShape(f *testing.F) {
	for _, s := range []string{"temp-mirror", "acp-12345678", "acp-x\n"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if ValidExternal(s) && len(s) < 12 {
			t.Fatalf("short external accepted %q", s)
		}
	})
}
