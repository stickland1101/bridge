package dash

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stickland1101/bridge/internal/keepersnap"
)

func TestKeeperSnapshotEndpoint(t *testing.T) {
	col, _, _ := newTestCollector(t)
	root := t.TempDir()
	mem := filepath.Join(root, "meminfo")
	if err := os.WriteFile(mem, []byte("MemAvailable: 524288 kB\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tr := filepath.Join(root, "transcripts")
	if err := os.MkdirAll(filepath.Join(tr, "pi-remote"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tr, "pi-remote", "a.jsonl"), make([]byte, 12), 0o600); err != nil {
		t.Fatal(err)
	}
	inbox := filepath.Join(root, "lane-inbox")
	if err := os.MkdirAll(filepath.Join(inbox, "lane-x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inbox, "lane-x", "9-done-20261216T010203Z.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	col.cfg.KeeperSnapshot = &keepersnap.Config{
		DiskPath:        root,
		MeminfoPath:     mem,
		StateDir:        filepath.Join(root, "state"),
		TranscriptsPath: tr,
		InboxPath:       inbox,
	}
	h := col.Handler("admin:apw")

	// 与 /api/state 同级鉴权：未认证必须 401。
	if w := doReq(h, "GET", "/api/keeper/snapshot", "", "", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status=%d, want 401", w.Code)
	}
	// 只读视图对普通登录用户开放。
	w := doReq(h, "GET", "/api/keeper/snapshot", "view", "vpw", "")
	if w.Code != http.StatusOK {
		t.Fatalf("viewer status=%d body=%s", w.Code, w.Body.String())
	}
	var snap keepersnap.Snapshot
	if err := json.Unmarshal(w.Body.Bytes(), &snap); err != nil {
		t.Fatalf("decode: %v body=%s", err, w.Body.String())
	}
	if snap.MemAvailableMB != 512 || snap.Inbox.MaxSeq != 9 || snap.Transcripts.Bytes != 12 {
		t.Fatalf("snapshot fields: %+v", snap)
	}
	if snap.Rev == "" || snap.Locks == nil {
		t.Fatalf("missing rev/locks: %+v", snap)
	}
	// 兼容别名 /api/snapshot。
	if w2 := doReq(h, "GET", "/api/snapshot", "admin", "apw", ""); w2.Code != http.StatusOK {
		t.Fatalf("alias status=%d", w2.Code)
	}
	// 只读：POST 必须 405，不进入写路径。
	if wp := doReq(h, "POST", "/api/keeper/snapshot", "admin", "apw", `{}`); wp.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status=%d, want 405", wp.Code)
	}
}
