package canaryresult

import (
	"strings"
	"testing"
)

func TestScanMoreBranches(t *testing.T) {
	long := strings.Repeat("x", 100000)
	cases := []struct {
		name, tr string
		ms       int64
		tail     string
	}{
		{"long-line", "{\"role\":\"user\",\"timestamp\":1000,\"pad\":\"" + long + "\"}\n{\"role\":\"assistant\",\"timestamp\":1001}\n", 1000, "assistant"},
		{"msg-nonobject", "{\"role\":\"user\",\"message\":\"hi\",\"timestamp\":1000}\n{\"role\":\"assistant\",\"timestamp\":1002}\n", 2000, "assistant"},
		{"msg-ts-only", "{\"role\":\"user\",\"message\":{\"role\":\"user\",\"timestamp\":1000}}\n{\"role\":\"assistant\",\"timestamp\":1003}\n", 3000, "assistant"},
		{"msg-empty-role", "{\"role\":\"user\",\"message\":{\"role\":\"\"},\"timestamp\":1000}\n{\"role\":\"assistant\",\"timestamp\":1004}\n", 4000, "assistant"},
		{"msg-bad-ts", "{\"role\":\"user\",\"message\":{\"role\":\"user\",\"timestamp\":\"bad\"},\"timestamp\":1000}\n{\"role\":\"assistant\",\"timestamp\":1005}\n", 5000, "assistant"},
		{"null-line", "null\n{\"role\":\"user\",\"timestamp\":1000}\n{\"role\":\"assistant\",\"timestamp\":1006}\n", 6000, "assistant"},
		{"crlf", "{\"role\":\"user\",\"timestamp\":1000}\r\n{\"role\":\"assistant\",\"timestamp\":1007}\r\n", 7000, "assistant"},
	}
	for _, c := range cases {
		res, err := finalize(t, c.tr, `{"frames_out":2}`, Before{FramesOut: 1, RecordedEpoch: 999})
		if err != nil || res.FirstFrameMs == nil || *res.FirstFrameMs != c.ms || res.TailRole != c.tail || res.FramesExecDelta != 1 {
			t.Errorf("%s: %+v %v", c.name, res, err)
		}
	}
	// empty transcript: no prompt, tail empty, gate0 false
	res, err := finalize(t, "", `{"frames_out":0}`, Before{})
	if err != nil || res.TailRole != "" || res.Gate0Pass || res.FirstFrameReason == nil ||
		*res.FirstFrameReason != "UNKNOWN_NO_TIMESTAMPS" || res.TranscriptBytes2 != 0 {
		t.Errorf("empty: %+v %v", res, err)
	}
}
