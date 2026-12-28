package canaryresult

import (
	"fmt"
	"strings"
	"testing"
)

func TestAssistantRolesAndTSKeys(t *testing.T) {
	for _, role := range []string{"assistant", "tool", "tool_result", "toolresult"} {
		tr := "{\"role\":\"user\",\"timestamp\":1000}\n{\"role\":\"" + role + "\",\"timestamp\":1001}\n"
		res, err := finalize(t, tr, `{"frames_out":1}`, Before{RecordedEpoch: 999})
		if err != nil || !res.Gate0Pass || res.TailRole != role {
			t.Errorf("role %s: %+v %v", role, res, err)
		}
	}
	for _, role := range []string{"user", "system", "human", "prompt", ""} {
		tr := "{\"role\":\"user\",\"timestamp\":1000}\n{\"role\":\"assistant\",\"timestamp\":1001}\n{\"role\":\"" + role + "\"}\n"
		res, err := finalize(t, tr, `{"frames_out":1}`, Before{RecordedEpoch: 999})
		if err != nil {
			t.Fatal(err)
		}
		wantTail := role
		if role == "" {
			wantTail = "assistant"
		}
		if res.TailRole != wantTail || res.Gate0Pass != (wantTail == "assistant") {
			t.Errorf("tail role %q: %+v", role, res)
		}
	}
	for _, k := range []string{"timestamp", "ts", "time", "created_at", "createdAt"} {
		tr := "{\"role\":\"user\",\"" + k + "\":1000}\n{\"role\":\"assistant\",\"" + k + "\":1002}\n"
		res, err := finalize(t, tr, `{"frames_out":1}`, Before{RecordedEpoch: 999})
		if err != nil || res.FirstFrameMs == nil || *res.FirstFrameMs != 2000 {
			t.Errorf("ts key %s: %+v %v", k, res, err)
		}
	}
	for _, role := range []string{"user", "prompt", "human"} {
		tr := "{\"role\":\"" + role + "\",\"timestamp\":1000}\n{\"role\":\"assistant\",\"timestamp\":1003}\n"
		res, err := finalize(t, tr, `{"frames_out":1}`, Before{RecordedEpoch: 999})
		if err != nil || res.FirstFrameMs == nil || *res.FirstFrameMs != 3000 {
			t.Errorf("prompt role %s: %+v %v", role, res, err)
		}
	}
}

func TestFirstFrameRounding(t *testing.T) {
	cases := []struct {
		first float64
		ms    int64
	}{{1000.0004, 0}, {1000.0006, 1}, {1000.0016, 2}, {1000.1234, 123}, {1000.1236, 124}}
	for _, c := range cases {
		tr := fmt.Sprintf("{\"role\":\"user\",\"timestamp\":1000}\n{\"role\":\"assistant\",\"timestamp\":%v}\n", c.first)
		res, err := finalize(t, tr, `{"frames_out":1}`, Before{RecordedEpoch: 999})
		if err != nil || res.FirstFrameMs == nil || *res.FirstFrameMs != c.ms {
			t.Errorf("first %v: %+v %v want %d", c.first, res, err, c.ms)
		}
		if res.FirstTS == nil || *res.FirstTS != c.first {
			t.Errorf("first_ts %v", res.FirstTS)
		}
	}
}

func TestBoundExactBoundary(t *testing.T) {
	dir := t.TempDir()
	relay := write(t, dir, "relay.json", `{"frames_out":1}`)
	mk := func(name string, pad int) string {
		var b strings.Builder
		for i := 0; i < pad; i++ {
			b.WriteString("{}\n")
		}
		b.WriteString("{\"external\":\"" + extID + "\",\"role\":\"user\",\"timestamp\":1000}\n{\"role\":\"assistant\",\"timestamp\":1001}\n")
		return write(t, dir, name, b.String())
	}
	// external on line pad+1 (1-indexed); loop reads i=0..200 => 201 lines
	for _, pad := range []int{199, 200} {
		tr := mk(fmt.Sprintf("in%d.jsonl", pad), pad)
		if _, err := Finalize(Before{RelayStatusPath: relay, TranscriptPath: tr, RecordedEpoch: 999}, tr, relay, "", extID); err != nil {
			t.Errorf("pad %d should bind: %v", pad, err)
		}
	}
	tr := mk("out201.jsonl", 201)
	if _, err := Finalize(Before{RelayStatusPath: relay, TranscriptPath: tr, RecordedEpoch: 999}, tr, relay, "", extID); err == nil {
		t.Error("pad 201 must reject")
	}
}

func TestErrorMessages(t *testing.T) {
	dir := t.TempDir()
	relay := write(t, dir, "relay.json", `{"frames_out":1}`)
	tr := write(t, dir, extID+".jsonl", "{\"role\":\"user\",\"timestamp\":1000}\n")
	_, err := Finalize(Before{RelayStatusPath: relay, TranscriptPath: tr}, tr, relay, "", "temp-mirror")
	if err == nil || !strings.Contains(err.Error(), "temp-mirror") {
		t.Errorf("external err: %v", err)
	}
	bad := write(t, dir, "bad.json", `{"frames_out":-2}`)
	if _, err := ReadFramesOut(bad, ""); err == nil || !strings.Contains(err.Error(), "-2") {
		t.Errorf("frames err: %v", err)
	}
	amb := write(t, dir, "amb.json", `{"a":{"frames_out":1},"b":{"frames_out":2}}`)
	if _, err := ReadFramesOut(amb, ""); err == nil || !strings.Contains(err.Error(), "2 nested") {
		t.Errorf("amb err: %v", err)
	}
	ng := write(t, dir, "ng.json", `{"exec":{"frames_out":1}}`)
	if _, err := ReadFramesOut(ng, "health"); err == nil || !strings.Contains(err.Error(), "health") {
		t.Errorf("group err: %v", err)
	}
	// counter reset message carries delta
	_, err = Finalize(Before{FramesOut: 10, RelayStatusPath: relay, TranscriptPath: tr}, tr, relay, "", extID)
	if err == nil || !strings.Contains(err.Error(), "-9") {
		t.Errorf("reset err: %v", err)
	}
}
