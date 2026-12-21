package transcriptredact

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// FAIL_TO_PASS: a broker URL with userinfo and a capability path must lose
// both secret segments while keeping the JSON structure and the host.
func TestRedactLineUserinfoAndCapabilityPath(t *testing.T) {
	in := []byte(`{"k":"update","p":{"sessionUpdate":"agent_message_chunk","content":{"text":"git clone https://user:s3cr3t@code.stickland.top/v1/cred/v1/git/git/github/o/r.git"}}}` + "\n")
	out, reasons := RedactLine(in)
	s := string(out)
	for _, leak := range []string{"user:s3cr3t", "s3cr3t", "/v1/git/git/github/o/r.git"} {
		if strings.Contains(s, leak) {
			t.Fatalf("leaked %q in %s", leak, s)
		}
	}
	if !strings.Contains(s, "https://[redacted]@code.stickland.top/v1/cred/[redacted]") {
		t.Fatalf("unexpected redaction shape: %s", s)
	}
	if !strings.HasSuffix(s, "\n") {
		t.Fatal("trailing newline was dropped")
	}
	var rec map[string]any
	if err := json.Unmarshal(out, &rec); err != nil {
		t.Fatalf("redacted line is no longer JSON: %v\n%s", err, s)
	}
	if rec["k"] != "update" {
		t.Fatalf("structure changed: %#v", rec)
	}
	joined := strings.Join(reasons, ",")
	if !strings.Contains(joined, "url-userinfo") || !strings.Contains(joined, "broker-capability-path") {
		t.Fatalf("reasons = %v", reasons)
	}
}

func TestRedactLineCapabilityTokenAndAuth(t *testing.T) {
	in := []byte(`{"argv":["git","-c","http.extraHeader=Authorization: Bearer abcdef0123456789","push","https://x-access-token:cbt_abcdefgh12345678@host/r.git"],"note":"token cbt_abcdefgh12345678"}` + "\n")
	out, reasons := RedactLine(in)
	s := string(out)
	for _, leak := range []string{"abcdef0123456789", "cbt_abcdefgh12345678"} {
		if strings.Contains(s, leak) {
			t.Fatalf("leaked %q in %s", leak, s)
		}
	}
	if !strings.Contains(s, "cbt_[redacted]") {
		t.Fatalf("capability prefix lost: %s", s)
	}
	var rec map[string]any
	if err := json.Unmarshal(out, &rec); err != nil {
		t.Fatalf("not JSON after redaction: %v", err)
	}
	if len(reasons) < 3 {
		t.Fatalf("reasons = %v, want authorization+bearer+capability+userinfo", reasons)
	}
}

// PASS_TO_PASS: ordinary transcript text is byte-identical.
func TestRedactLineKeepsOrdinaryText(t *testing.T) {
	in := []byte(`{"k":"turn_end","p":{"stopReason":"end_turn"}}` + "\n")
	out, reasons := RedactLine(in)
	if len(reasons) != 0 || !bytes.Equal(in, out) {
		t.Fatalf("ordinary line changed: %q reasons=%v", out, reasons)
	}
}

func TestRedactReaderPreservesLineCountAndStructure(t *testing.T) {
	var in strings.Builder
	in.WriteString(`{"k":"turn_start"}` + "\n")
	in.WriteString(`{"k":"update","p":{"content":{"text":"see https://u:p@h/v1/cred/abc"}}}` + "\n")
	in.WriteString(`plain malformed cbt_zzzzzzzzzzzz line` + "\n")
	in.WriteString(`{"k":"turn_end","p":{"stopReason":"end_turn"}}` + "\n")
	var out bytes.Buffer
	st, err := RedactReader(strings.NewReader(in.String()), &out)
	if err != nil {
		t.Fatal(err)
	}
	if st.Lines != 4 || st.Redacted != 2 {
		t.Fatalf("stats = %+v", st)
	}
	if st.BytesIn != int64(in.Len()) {
		t.Fatalf("bytes in = %d, want %d", st.BytesIn, in.Len())
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 4 {
		t.Fatalf("line count = %d, want 4", len(lines))
	}
	for i, line := range lines {
		if strings.Contains(line, "u:p@") || strings.Contains(line, "cbt_zzzz") {
			t.Fatalf("line %d leaked: %s", i, line)
		}
	}
	for _, i := range []int{0, 1, 3} {
		var v map[string]any
		if err := json.Unmarshal([]byte(lines[i]), &v); err != nil {
			t.Fatalf("line %d broke JSON: %v", i, err)
		}
	}
	if st.Reasons["url-userinfo"] == 0 || st.Reasons["capability-token"] == 0 {
		t.Fatalf("reason accounting = %v", st.Reasons)
	}
}
