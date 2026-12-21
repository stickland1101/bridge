package main

// 验收测试：现网僵尸会话（in_progress 停长 + 转录不增长 + 无活连接）必须能通过
// 官方 codeg HTTP API 收口为 cancelled，而不能靠改库。
//
// 测试直接构建真实 bridge 二进制并调用 `bridge sched close-zombies`，fake codeg
// 只替身 HTTP 端点（/api/list_all_conversations、/api/acp_list_connections、
// /api/update_conversation_status），因此覆盖的是 CL界面参数/鉴权/真实调用链。

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeCodegZombieServer struct {
	mu          sync.Mutex
	token       string
	convs       []map[string]any
	connections []map[string]any
	snapshots   map[string]map[string]any
	updates     []map[string]any
	updateErr   bool
}

func (f *fakeCodegZombieServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+f.token {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.URL.Path {
	case "/api/list_all_conversations":
		want, _ := body["status"].(string)
		out := make([]map[string]any, 0, len(f.convs))
		for _, c := range f.convs {
			if want == "" || c["status"] == want {
				out = append(out, c)
			}
		}
		_ = json.NewEncoder(w).Encode(out)
	case "/api/acp_list_connections":
		_ = json.NewEncoder(w).Encode(f.connections)
	case "/api/acp_get_session_snapshot":
		id, _ := body["connectionId"].(string)
		if snap, ok := f.snapshots[id]; ok {
			_ = json.NewEncoder(w).Encode(snap)
		} else {
			_, _ = w.Write([]byte("null"))
		}
	case "/api/update_conversation_status":
		f.updates = append(f.updates, body)
		if f.updateErr {
			http.Error(w, `{"code":"task_execution_failed","message":"boom"}`, http.StatusInternalServerError)
			return
		}
		cid, _ := body["conversationId"].(float64)
		status, _ := body["status"].(string)
		for _, c := range f.convs {
			if int(c["id"].(float64)) == int(cid) {
				c["status"] = status
			}
		}
		_, _ = w.Write([]byte("null"))
	default:
		http.NotFound(w, r)
	}
}

func buildBridgeBinary(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "bridge")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build bridge: %v\n%s", err, out)
	}
	return bin
}

func writeOldTranscript(t *testing.T, home, agentDir, externalID string, age time.Duration, content string) string {
	t.Helper()
	p := filepath.Join(home, ".local", "share", "codeg", "acp-transcripts", agentDir, externalID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	ts := time.Now().Add(-age)
	if err := os.Chtimes(p, ts, ts); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestZombieSessionClosedViaOfficialAPI(t *testing.T) {
	const token = "zombie-close-accept-token"
	home := t.TempDir()
	old := time.Now().Add(-36 * time.Hour).UTC().Format(time.RFC3339Nano)
	fake := &fakeCodegZombieServer{
		token: token,
		convs: []map[string]any{{
			"id": float64(5663), "folder_id": 74, "title": "zombie fixture",
			"agent_type": "custom:pi-remote", "status": "in_progress",
			"git_branch": "fix/fixture", "external_id": "fixture-ext-5663",
			"created_at": old, "updated_at": old,
		}},
		connections: []map[string]any{},
		snapshots:   map[string]map[string]any{},
	}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	writeOldTranscript(t, home, "pi-remote", "fixture-ext-5663", 36*time.Hour, `{"k":"header"}`+"\n")

	bin := buildBridgeBinary(t)
	cmd := exec.Command(bin, "sched", "close-zombies", "-apply", "-allow-short-window", "-sample-window", "100ms")
	cmd.Env = append(os.Environ(),
		"HOME="+home,
		"CODEG_TOKEN="+token,
		"CODEG_HOST=127.0.0.1",
		"CODEG_PORT="+strings.TrimPrefix(srv.URL, "http://127.0.0.1:"),
		"CODEG_ACP_TRANSCRIPTS=",
		"BRIDGE_STATE_DIR="+filepath.Join(home, ".local", "state", "bridge"),
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("bridge sched close-zombies failed: %v\n%s", err, out)
	}
	t.Logf("CLI output: %s", out)

	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.updates) != 1 {
		t.Fatalf("update calls = %d, want 1: %+v", len(fake.updates), fake.updates)
	}
	if int(fake.updates[0]["conversationId"].(float64)) != 5663 || fake.updates[0]["status"] != "cancelled" {
		t.Fatalf("update body = %+v", fake.updates[0])
	}
	if fake.convs[0]["status"] != "cancelled" {
		t.Fatalf("conversation status not cancelled: %+v", fake.convs[0])
	}
	auditPath := filepath.Join(home, ".local", "state", "bridge", "zombie-closeout.jsonl")
	raw, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatalf("audit log missing: %v", err)
	}
	line := strings.TrimSpace(string(raw))
	if !strings.Contains(line, `"event":"zombie-close"`) || !strings.Contains(line, `"conversation_id":5663`) || !strings.Contains(line, `"result":"cancelled"`) {
		t.Fatalf("audit log line incomplete: %s", line)
	}
	if !strings.Contains(string(out), "candidates=1") || !strings.Contains(string(out), "closed=1") || !strings.Contains(string(out), "verified=1") {
		t.Fatalf("summary missing counters: %s", out)
	}
	_ = io.Discard
}
