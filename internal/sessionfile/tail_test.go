package sessionfile

import (
	"os"
	"strings"
	"testing"
	"time"
)

func tailJSONL(lines ...string) []byte {
	return []byte(strings.Join(lines, "\n") + "\n")
}

func TestTailInterruptedAbortedAssistant(t *testing.T) {
	// 线上 conv 1819 的真实尾部：toolResult aborted + 空 assistant aborted。
	data := tailJSONL(
		`{"type":"session","id":"sid","cwd":"/tmp"}`,
		`{"type":"message","message":{"role":"user","content":[{"type":"text","text":"go"}]}}`,
		`{"type":"message","message":{"role":"assistant","stopReason":"toolUse","content":[{"type":"toolCall","id":"c1"}]}}`,
		`{"type":"message","message":{"role":"toolResult","content":[{"type":"text","text":"Command aborted"}]}}`,
		`{"type":"message","message":{"role":"assistant","stopReason":"aborted","content":[],"errorMessage":"This operation was aborted"}}`,
	)
	ok, why := TailInterrupted(data)
	if !ok || why != "assistant_aborted" {
		t.Fatalf("TailInterrupted = %v, %q; want aborted", ok, why)
	}
}

func TestTailInterruptedEmptyAssistant(t *testing.T) {
	data := tailJSONL(
		`{"type":"session","id":"sid"}`,
		`{"type":"message","message":{"role":"assistant","content":[]}}`,
	)
	if ok, why := TailInterrupted(data); !ok || why != "empty_assistant" {
		t.Fatalf("TailInterrupted = %v, %q", ok, why)
	}
}

func TestTailInterruptedInFlightToolResult(t *testing.T) {
	data := tailJSONL(
		`{"type":"session","id":"sid"}`,
		`{"type":"message","message":{"role":"toolResult","content":[{"type":"text","text":"ok"}]}}`,
	)
	if ok, why := TailInterrupted(data); !ok || why != "in_flight_toolresult" {
		t.Fatalf("TailInterrupted = %v, %q", ok, why)
	}
}

func TestTailCompletedNormalTurn(t *testing.T) {
	data := tailJSONL(
		`{"type":"session","id":"sid"}`,
		`{"type":"message","message":{"role":"user","content":[{"type":"text","text":"go"}]}}`,
		`{"type":"message","message":{"role":"assistant","stopReason":"end_turn","content":[{"type":"text","text":"done"}]}}`,
	)
	if ok, why := TailInterrupted(data); ok {
		t.Fatalf("正常完成的 turn 不应判定为中断: %q", why)
	}
}

func TestTailHeaderOnlyIsNotInterrupted(t *testing.T) {
	data := HeaderLine("sid", "/tmp", time.Unix(0, 0))
	if HasMessages(data) {
		t.Fatal("header-only 不应有 message")
	}
	if ok, _ := TailInterrupted(data); ok {
		t.Fatal("header-only 不是 aborted tail，由迁移层的 empty_transcript 判定")
	}
}

func TestHeaderLineIsValidSessionHeader(t *testing.T) {
	data := HeaderLine("sid-1", "/work", time.Date(2026, 12, 2, 1, 2, 3, 0, time.UTC))
	h, ok := ReadHeader(data)
	if !ok || h.ID != "sid-1" || h.Cwd != "/work" || h.Type != "session" {
		t.Fatalf("header = %+v ok=%v", h, ok)
	}
	if !strings.Contains(string(data), `"version":3`) {
		t.Fatalf("header 缺 version: %s", data)
	}
}

func TestTailSilentLengthFixtures(t *testing.T) {
	for _, tc := range []struct {
		file   string
		tokens int64
	}{
		{"testdata/silent-length-a.jsonl", 1},
		{"testdata/silent-length-b.jsonl", 16384},
	} {
		data, err := os.ReadFile(tc.file)
		if err != nil {
			t.Fatal(err)
		}
		ok, why := TailInterrupted(data)
		if !ok || why != "assistant_length" {
			t.Fatalf("%s: TailInterrupted = %v,%q; want incomplete assistant_length", tc.file, ok, why)
		}
		info, err := ReadTailAssistantFile(tc.file)
		if err != nil {
			t.Fatal(err)
		}
		if !info.Found || info.StopReason != "length" || info.OutputTokens != tc.tokens || info.HasText || !info.HasThinking {
			t.Fatalf("%s: info=%+v; want length output=%d no text thinking", tc.file, info, tc.tokens)
		}
	}
}
