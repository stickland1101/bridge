package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeArchiveFixture(t *testing.T, path, content string, mtime time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func runArchiveFixture(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	rc := runTranscriptArchive(args, &out, &errOut)
	return rc, out.String(), errOut.String()
}

func readGzipFixture(t *testing.T, path string) string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	raw, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestTranscriptTailKindSettled(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name    string
		content string
		kind    string
		settled bool
	}{
		{"turn-end", "{\"k\":\"turn_start\"}\n{\"k\":\"turn_end\"}\n", "turn_end", true},
		{"kind-field", "{\"kind\":\"turn_end\"}\n", "turn_end", true},
		{"tool-mid-flight", "{\"k\":\"turn_start\"}\n{\"k\":\"tool_call\"}\n", "tool_call", false},
		{"partial-tail", "{\"k\":\"turn_end\"}\n{\"k\":\"tool", "", false},
		{"empty", "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(dir, tc.name+".jsonl")
			writeArchiveFixture(t, p, tc.content, time.Now())
			kind, settled, err := transcriptTailKind(p)
			if err != nil {
				t.Fatal(err)
			}
			if kind != tc.kind || settled != tc.settled {
				t.Fatalf("kind=%q settled=%v, want %q %v", kind, settled, tc.kind, tc.settled)
			}
		})
	}
}

func TestTranscriptArchiveDryRunThenApply(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "acp-transcripts")
	index := filepath.Join(dir, "state", "index.jsonl")
	status := filepath.Join(dir, "state", "status.json")
	old := time.Now().Add(-4 * 24 * time.Hour)
	settledContent := strings.Repeat("{\"k\":\"message\",\"text\":\"hello world\"}\n", 200) + "{\"k\":\"turn_end\"}\n"
	inflightContent := strings.Repeat("{\"k\":\"message\",\"text\":\"hello world\"}\n", 200) + "{\"k\":\"tool_call\"}\n"
	settledPath := filepath.Join(root, "pi", "settled.jsonl")
	inflightPath := filepath.Join(root, "pi", "inflight.jsonl")
	freshPath := filepath.Join(root, "pi", "fresh.jsonl")
	writeArchiveFixture(t, settledPath, settledContent, old)
	writeArchiveFixture(t, inflightPath, inflightContent, old)
	writeArchiveFixture(t, freshPath, settledContent, time.Now().Add(-time.Hour))

	rc, out, errOut := runArchiveFixture(t, "-root", root, "-index", index, "-status", status, "-archive-after", "72h", "-settle", "0")
	if rc != 0 {
		t.Fatalf("dry-run rc=%d stderr=%s", rc, errOut)
	}
	if !strings.Contains(out, "would-archive") || !strings.Contains(out, "settled.jsonl") {
		t.Fatalf("dry-run output missing would-archive: %s", out)
	}
	if _, err := os.Stat(settledPath + ".gz"); !os.IsNotExist(err) {
		t.Fatalf("dry-run must not create archive: %v", err)
	}
	if _, err := os.Stat(index); !os.IsNotExist(err) {
		t.Fatalf("dry-run must not create index: %v", err)
	}
	rawStatus, err := os.ReadFile(status)
	if err != nil {
		t.Fatalf("dry-run should write status: %v", err)
	}
	var stDry transcriptArchiveStatus
	if err := json.Unmarshal(rawStatus, &stDry); err != nil {
		t.Fatal(err)
	}
	if stDry.Mode != "dry-run" || stDry.Candidates != 1 {
		t.Fatalf("dry-run status = %+v", stDry)
	}

	rc, out, errOut = runArchiveFixture(t, "-root", root, "-index", index, "-status", status, "-archive-after", "72h", "-settle", "0", "-apply")
	if rc != 0 {
		t.Fatalf("apply rc=%d stderr=%s out=%s", rc, errOut, out)
	}
	if !strings.Contains(out, "archived") || !strings.Contains(out, "ratio=") {
		t.Fatalf("apply output missing archived/ratio: %s", out)
	}
	if _, err := os.Stat(settledPath); !os.IsNotExist(err) {
		t.Fatalf("plain settled transcript should be removed after verified archive: %v", err)
	}
	if got := readGzipFixture(t, settledPath+".gz"); got != settledContent {
		t.Fatalf("archive content = %q, want %q", got, settledContent)
	}
	if got, err := os.ReadFile(inflightPath); err != nil || string(got) != inflightContent {
		t.Fatalf("in-flight transcript must be untouched: got=%q err=%v", got, err)
	}
	if _, err := os.Stat(freshPath); err != nil {
		t.Fatalf("fresh transcript must be untouched: %v", err)
	}
	rawIndex, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	var entry transcriptArchiveIndexEntry
	if err := json.Unmarshal(bytes.TrimSpace(rawIndex), &entry); err != nil {
		t.Fatal(err)
	}
	wantSum := sha256.Sum256([]byte(settledContent))
	if entry.SHA256 != hex.EncodeToString(wantSum[:]) {
		t.Fatalf("index sha=%s", entry.SHA256)
	}
	if entry.BytesIn != int64(len(settledContent)) || entry.BytesOut <= 0 || entry.BytesOut >= entry.BytesIn {
		t.Fatalf("index sizes = %+v", entry)
	}
	rawStatus, err = os.ReadFile(status)
	if err != nil {
		t.Fatal(err)
	}
	var stApply transcriptArchiveStatus
	if err := json.Unmarshal(rawStatus, &stApply); err != nil {
		t.Fatal(err)
	}
	if stApply.Mode != "apply" || stApply.Archived != 1 || stApply.BytesIn == 0 {
		t.Fatalf("apply status = %+v", stApply)
	}
}

func TestTranscriptArchiveSkipsExistingSibling(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "acp-transcripts")
	index := filepath.Join(dir, "index.jsonl")
	status := filepath.Join(dir, "status.json")
	old := time.Now().Add(-5 * 24 * time.Hour)
	p := filepath.Join(root, "pi", "resumed.jsonl")
	writeArchiveFixture(t, p, "{\"k\":\"turn_end\"}\n", old)
	writeArchiveFixture(t, p+".gz", "existing", old)

	rc, _, errOut := runArchiveFixture(t, "-root", root, "-index", index, "-status", status, "-settle", "0", "-apply")
	if rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, errOut)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("plain with existing sibling must stay: %v", err)
	}
	if got, _ := os.ReadFile(p + ".gz"); string(got) != "existing" {
		t.Fatalf("existing sibling changed: %q", got)
	}
	if _, err := os.Stat(index); !os.IsNotExist(err) {
		t.Fatalf("no index entry expected: %v", err)
	}
}

func TestTranscriptArchiveLimit(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "acp-transcripts")
	index := filepath.Join(dir, "index.jsonl")
	status := filepath.Join(dir, "status.json")
	old := time.Now().Add(-5 * 24 * time.Hour)
	for _, id := range []string{"a", "b", "c"} {
		writeArchiveFixture(t, filepath.Join(root, "pi", id+".jsonl"), "{\"k\":\"turn_end\"}\n", old)
	}
	rc, out, errOut := runArchiveFixture(t, "-root", root, "-index", index, "-status", status, "-settle", "0", "-apply", "-limit", "2")
	if rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, errOut)
	}
	if strings.Count(out, "archived ") != 2 {
		t.Fatalf("want 2 archived, out=%s", out)
	}
	raw, err := os.ReadFile(status)
	if err != nil {
		t.Fatal(err)
	}
	var st transcriptArchiveStatus
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	if st.Archived != 2 || st.Skipped["limit"] != 1 {
		t.Fatalf("status = %+v", st)
	}
}

func TestTranscriptArchiveRedactsUserinfoAndCapability(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "acp-transcripts")
	index := filepath.Join(dir, "index.jsonl")
	status := filepath.Join(dir, "status.json")
	old := time.Now().Add(-4 * 24 * time.Hour)
	content := strings.Join([]string{
		`{"k":"turn_start"}`,
		`{"k":"update","p":{"sessionUpdate":"agent_message_chunk","content":{"text":"clone https://user:supersecret@code.stickland.top/v1/cred/v1/git/git/github/o/r.git"}}}`,
		`{"k":"update","p":{"sessionUpdate":"tool_call","toolName":"bash","rawInput":{"command":"git push https://x-access-token:cbt_abcdefgh12345678@code.stickland.top/v1/git/o/r.git"}}}`,
		`{"k":"turn_end","p":{"stopReason":"end_turn"}}`,
	}, "\n") + "\n"
	path := filepath.Join(root, "pi", "redact-me.jsonl")
	writeArchiveFixture(t, path, content, old)

	rc, out, errOut := runArchiveFixture(t, "-root", root, "-index", index, "-status", status, "-archive-after", "72h", "-settle", "0", "-apply")
	if rc != 0 {
		t.Fatalf("apply rc=%d stderr=%s out=%s", rc, errOut, out)
	}
	got := readGzipFixture(t, path+".gz")
	for _, leak := range []string{"supersecret", "cbt_abcdefgh12345678", "/v1/git/o/r.git"} {
		if strings.Contains(got, leak) {
			t.Fatalf("archive leaked %q:\n%s", leak, got)
		}
	}
	if !strings.Contains(got, "https://[redacted]@code.stickland.top/v1/cred/[redacted]") {
		t.Fatalf("userinfo/capability path not redacted:\n%s", got)
	}
	lines := strings.Split(strings.TrimSuffix(got, "\n"), "\n")
	if len(lines) != 4 {
		t.Fatalf("line count = %d, want 4 (structure must be preserved)", len(lines))
	}
	for i, line := range lines {
		var v map[string]any
		if err := json.Unmarshal([]byte(line), &v); err != nil {
			t.Fatalf("line %d is not JSON after redaction: %v\n%s", i, err, line)
		}
	}
	rawStatus, err := os.ReadFile(status)
	if err != nil {
		t.Fatal(err)
	}
	var st transcriptArchiveStatus
	if err := json.Unmarshal(rawStatus, &st); err != nil {
		t.Fatal(err)
	}
	if st.Redacted == 0 || st.Redactions["url-userinfo"] == 0 || st.Redactions["broker-capability-path"] == 0 {
		t.Fatalf("status redaction accounting = %+v", st.Redactions)
	}
}
