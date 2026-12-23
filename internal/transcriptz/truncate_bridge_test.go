package transcriptz

import (
	"strings"
	"testing"
)

// acp-remote 的 tool-result cap 已经给出结构化信封（含自己的 artifact）。
// 转录持久化必须按 marker 跳过它，不能对同一条结果再做一次 8KiB 截断。
func TestTruncateSkipsBridgeToolResultEnvelope(t *testing.T) {
	p, err := NewProcessor(TruncateConfig{
		MaxBytes: 300, HeadBytes: 100, TailBytes: 50,
		MarkerTokens: []string{"-DONE", "MARKER", "SMOKE", "bridge truncated"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	envelope := `{"truncated":true,"total_bytes":16384,"retained_bytes":16000,` +
		`"hash":"` + strings.Repeat("a", 64) + `","artifact_id":"` + strings.Repeat("a", 64) + `",` +
		`"cap_bytes":16384,"head":[0,8000],"tail":[8368,16384],` +
		`"notice":"[bridge truncated: spool=/tmp/x/artifacts/` + strings.Repeat("a", 64) + `.bin]"}` +
		strings.Repeat(" tail", 200)
	line := `{"k":"update","p":{"sessionUpdate":"tool_call_update","toolCallId":"tc1",` +
		`"content":[{"type":"content","content":{"type":"text","text":` + mustJSON(envelope) + `}}]}}` + "\n"
	got, err := p.Process([]byte(line))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != line {
		t.Fatalf("已 cap 的信封又被转录层改写：in=%d out=%d", len(line), len(got))
	}

	// 没有 marker 的同样长度文本必须仍会被转录层截断（证明上面的跳过来自 marker）。
	plain := strings.Replace(line, "bridge truncated", "plain text", 1)
	out, err := p.Process([]byte(plain))
	if err != nil {
		t.Fatal(err)
	}
	if len(out) >= len(plain) {
		t.Fatalf("无 marker 的文本未被截断：in=%d out=%d", len(plain), len(out))
	}
}

func mustJSON(s string) string {
	b := make([]byte, 0, len(s)+2)
	b = append(b, '"')
	for _, r := range s {
		switch r {
		case '"', '\\':
			b = append(b, '\\', byte(r))
		case '\n':
			b = append(b, '\\', 'n')
		default:
			b = append(b, []byte(string(r))...)
		}
	}
	return string(append(b, '"'))
}
