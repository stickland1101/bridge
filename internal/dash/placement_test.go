package dash

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/placement"
)

func postPlacement(t *testing.T, base, body string, withCSRF bool) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, base+"/api/placement", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if withCSRF {
		req.Header.Set("X-Bridge-Dash", "1")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

func TestPlacementAPI(t *testing.T) {
	f := newFakeBackend(t)
	rt := loadRouter(t, `{"name":"fake","url":"`+f.srv.URL+`","token":"`+testToken+`","priority":10},
		{"name":"local","local":true,"priority":0}`)
	path := filepath.Join(t.TempDir(), "placement.json")
	st, err := placement.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(New(rt, Config{History: 5, Placement: st}).Handler(""))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/placement")
	if err != nil {
		t.Fatal(err)
	}
	var got placementView
	json.NewDecoder(resp.Body).Decode(&got)
	resp.Body.Close()
	if !got.Enabled || len(got.Backends) != 2 || len(got.Pins) != 0 {
		t.Fatalf("初始视图不对：%+v", got)
	}

	if code, _ := postPlacement(t, srv.URL, `{"op":"set","key":"cwd:/work/x","backend":"fake"}`, false); code != http.StatusForbidden {
		t.Fatalf("缺 CSRF 头应 403，得到 %d", code)
	}
	if code, body := postPlacement(t, srv.URL, `{"op":"set","key":"cwd:/work/x","backend":"ghost"}`, true); code != http.StatusBadRequest {
		t.Fatalf("未知后端应 400，得到 %d %v", code, body)
	}
	if code, body := postPlacement(t, srv.URL, `{"op":"set","key":"bad:x","backend":"fake"}`, true); code != http.StatusBadRequest {
		t.Fatalf("非法键应 400，得到 %d %v", code, body)
	}

	code, body := postPlacement(t, srv.URL, `{"op":"set","key":"cwd:/work/x","backend":"fake"}`, true)
	if code != http.StatusOK || body["ok"] != true {
		t.Fatalf("放置失败：%d %v", code, body)
	}
	// 规则落盘，shim（另一个进程）才读得到。
	raw, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(raw), "cwd:/work/x") || !strings.Contains(string(raw), `"backend": "fake"`) {
		t.Fatalf("规则未落盘：%v %s", err, raw)
	}

	// /api/state 也要带上规则与开关，页面靠它渲染。
	resp, _ = http.Get(srv.URL + "/api/state")
	var snap Snapshot
	json.NewDecoder(resp.Body).Decode(&snap)
	resp.Body.Close()
	if snap.Pins["cwd:/work/x"].Backend != "fake" || !snap.Me.PlacementOn {
		t.Fatalf("快照未带放置规则：%+v me=%+v", snap.Pins, snap.Me)
	}

	code, body = postPlacement(t, srv.URL, `{"op":"del","key":"cwd:/work/x"}`, true)
	if code != http.StatusOK || body["ok"] != true {
		t.Fatalf("删除失败：%d %v", code, body)
	}
	resp, _ = http.Get(srv.URL + "/api/placement")
	json.NewDecoder(resp.Body).Decode(&got)
	resp.Body.Close()
	if len(got.Pins) != 0 {
		t.Fatalf("删除后仍有规则：%+v", got.Pins)
	}
}

// 外部（CLI 或手工编辑）改了规则文件，面板下一次读就能看到。
func TestPlacementReloadsFromDisk(t *testing.T) {
	rt := loadRouter(t, `{"name":"local","local":true,"priority":0}`)
	path := filepath.Join(t.TempDir(), "placement.json")
	st, _ := placement.Load(path)
	c := New(rt, Config{History: 5, Placement: st})
	if err := os.WriteFile(path, []byte(`{"pins":{"sid:abc":{"backend":"local"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if p := c.Snapshot().Pins; p["sid:abc"].Backend != "local" {
		t.Fatalf("未重新加载：%+v", p)
	}
}

func TestPageHasPlacementUI(t *testing.T) {
	for _, want := range []string{"placeTargets", "place-bar", "data-key=", "api/placement", "draggable"} {
		if !strings.Contains(Page, want) {
			t.Fatalf("页面缺少放置 UI 片段 %q", want)
		}
	}
}

// 未配置放置存储时：GET 明确 enabled=false，POST 503（而不是假装成功）。
func TestPlacementDisabled(t *testing.T) {
	rt := loadRouter(t, `{"name":"local","local":true,"priority":0}`)
	srv := httptest.NewServer(New(rt, Config{History: 5}).Handler(""))
	defer srv.Close()
	resp, _ := http.Get(srv.URL + "/api/placement")
	var got placementView
	json.NewDecoder(resp.Body).Decode(&got)
	resp.Body.Close()
	if got.Enabled {
		t.Fatal("未配置时 enabled 应为 false")
	}
	if code, _ := postPlacement(t, srv.URL, `{"op":"set","key":"cwd:/x","backend":"local"}`, true); code != http.StatusServiceUnavailable {
		t.Fatalf("未配置时写应 503，得到 %d", code)
	}
}
