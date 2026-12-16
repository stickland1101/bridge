package dash

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stickland1101/bridge/internal/laneinbox"
)

func TestKeeperInboxWakeEndpoint(t *testing.T) {
	col, _, _ := newTestCollector(t)
	root := t.TempDir()
	inbox := filepath.Join(root, "lane-inbox")
	laneDir := filepath.Join(inbox, "lane-x")
	if err := os.MkdirAll(laneDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(laneDir, "3-done-20261216T010203Z.json"),
		[]byte(`{"summary":"finished","branch":"fix/x","commit":"abc"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	col.cfg.InboxWake = &laneinbox.Config{Root: inbox}
	h := col.Handler("admin:apw")

	if w := doReq(h, "GET", "/api/keeper/inbox-wake", "", "", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status=%d, want 401", w.Code)
	}
	w := doReq(h, "GET", "/api/keeper/inbox-wake", "view", "vpw", "")
	if w.Code != http.StatusOK {
		t.Fatalf("viewer status=%d body=%s", w.Code, w.Body.String())
	}
	var st laneinbox.Status
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode: %v body=%s", err, w.Body.String())
	}
	if !st.Available || st.Root != inbox {
		t.Fatalf("status root/available: %+v", st)
	}
	if len(st.Lanes) != 1 || st.Lanes[0].LaneID != "lane-x" || st.Lanes[0].MaxSeq != 3 {
		t.Fatalf("lanes = %+v", st.Lanes)
	}
	if len(st.Recent) != 1 || st.Recent[0].Kind != "done" || st.Recent[0].Summary != "finished" {
		t.Fatalf("recent = %+v", st.Recent)
	}
	if _, err := os.Stat(filepath.Join(root, "lane-inbox-wake.json")); !os.IsNotExist(err) {
		t.Fatalf("peek created watermark file (err=%v)", err)
	}
	if wp := doReq(h, "POST", "/api/keeper/inbox-wake", "admin", "apw", `{}`); wp.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status=%d, want 405", wp.Code)
	}

	col.cfg.InboxWake = &laneinbox.Config{Root: filepath.Join(root, "nope")}
	w = doReq(h, "GET", "/api/keeper/inbox-wake", "view", "vpw", "")
	if w.Code != http.StatusOK {
		t.Fatalf("missing-dir status=%d body=%s", w.Code, w.Body.String())
	}
	st = laneinbox.Status{}
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.Available || len(st.Errors) == 0 {
		t.Fatalf("missing-dir peek = %+v, want unavailable+errors", st)
	}
}
