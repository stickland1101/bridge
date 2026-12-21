package dash

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/relayctl"
)

func newRelayTestCollector(t *testing.T) (*Collector, string, string) {
	t.Helper()
	dir := t.TempDir()
	control := filepath.Join(dir, "relay-control.json")
	status := filepath.Join(dir, "relay-status.json")
	now := time.Now()
	ct, err := relayctl.LoadControl(control)
	if err != nil {
		t.Fatal(err)
	}
	ct.Set("18881", true, "", now)
	if err := relayctl.UpdateControl(control, func(f *relayctl.ControlFile) error {
		*f = *ct
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := relayctl.WriteStatus(status, &relayctl.StatusFile{
		PID:     123,
		Updated: now.Unix(),
		Groups: []relayctl.GroupStatus{{
			ID: "18881", Listen: "127.0.0.1:18881", Enabled: true, Agents: 1,
			Members: []string{"colab"}, Updated: now.Unix(),
		}},
	}); err != nil {
		t.Fatal(err)
	}
	return New(nil, Config{RelayControlPath: control, RelayStatusPath: status}), control, status
}

func TestRelayGroupsGetMergesControlAndStatus(t *testing.T) {
	c, _, _ := newRelayTestCollector(t)
	h := c.Handler("")

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/relay/groups", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET 返回 %d: %s", rec.Code, rec.Body.String())
	}
	var st RelayState
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if len(st.Groups) != 1 {
		t.Fatalf("期望 1 个 group，得到 %+v", st.Groups)
	}
	g := st.Groups[0]
	if g.ID != "18881" || !g.Desired || !g.Enabled || g.Pending || g.Agents != 1 {
		t.Fatalf("group 合并结果不对：%+v", g)
	}
}

func TestRelayGroupsPostRequiresCSRFAndUpdatesControl(t *testing.T) {
	c, control, _ := newRelayTestCollector(t)
	h := c.Handler("")

	body := []byte(`{"id":"18881","enabled":false,"reason":"maintenance"}`)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/relay/groups", bytes.NewReader(body))
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("缺少 CSRF 头应 403，得到 %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/relay/groups", bytes.NewReader(body))
	req.Header.Set("X-Bridge-Dash", "1")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST 返回 %d: %s", rec.Code, rec.Body.String())
	}
	ctl, err := relayctl.LoadControl(control)
	if err != nil {
		t.Fatal(err)
	}
	if ctl.Enabled("18881") {
		t.Fatal("控制文件应已写入停用")
	}
	if got := ctl.Group("18881").Reason; got != "maintenance" {
		t.Fatalf("reason 未写入：%q", got)
	}
}

func TestRelayGroupsPostRejectsUnknownID(t *testing.T) {
	c, _, _ := newRelayTestCollector(t)
	h := c.Handler("")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/relay/groups",
		bytes.NewReader([]byte(`{"id":"19999","enabled":false}`)))
	req.Header.Set("X-Bridge-Dash", "1")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("未知 group 应 400，得到 %d: %s", rec.Code, rec.Body.String())
	}
}

func TestRelayGroupsCorruptControlIsReported(t *testing.T) {
	c, control, _ := newRelayTestCollector(t)
	if err := os.WriteFile(control, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := c.Handler("")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/relay/groups", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET 应仍返回 200，得到 %d", rec.Code)
	}
	var st RelayState
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.OK || st.Error == "" {
		t.Fatalf("损坏控制文件应在视图里报错：%+v", st)
	}
}
