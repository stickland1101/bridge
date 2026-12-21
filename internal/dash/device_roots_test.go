package dash

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/executor"
)

// 灵活挂载：enroll 生成可带 roots，入网后管理员可再编辑并同步 backends；
// 非法/危险 roots 拒绝且不改策略，viewer 与无 CSRF 头都进不来。
func TestDeviceRootsEditAfterEnroll(t *testing.T) {
	c, _, auditPath := newDeviceTestCollector(t)
	admin := &Principal{User: "root", Role: RoleAdmin}
	viewer := &Principal{User: "v", Role: RoleViewer}

	// 生成时带自定义 roots，响应回显。
	w := httptest.NewRecorder()
	c.handleEnrollGenerate(w, reqWithPrincipal(http.MethodPost, "/api/devices/enroll",
		`{"name":"edge-01","provider":"edge","roots":["/work"]}`, admin))
	if w.Code != 200 {
		t.Fatalf("generate status=%d body=%s", w.Code, w.Body.String())
	}
	var gen struct {
		Code  string   `json:"code"`
		Roots []string `json:"roots"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &gen); err != nil {
		t.Fatal(err)
	}
	if strings.Join(gen.Roots, ",") != "/work" {
		t.Fatalf("生成响应应回显 roots: %+v", gen)
	}

	w = httptest.NewRecorder()
	c.handleDeviceRedeem(w, reqWithPrincipal(http.MethodPost, "/api/device/enroll", `{"code":"`+gen.Code+`"}`, nil))
	if w.Code != 200 {
		t.Fatalf("redeem status=%d body=%s", w.Code, w.Body.String())
	}
	polPath := filepath.Join(c.policyDir(), "edge-01.json")

	// 管理员编辑：清洗去重后落盘并同步 backends.json，旧策略有备份。
	w = httptest.NewRecorder()
	c.handleDeviceRoots(w, reqWithPrincipal(http.MethodPost, "/api/devices/roots",
		`{"name":"edge-01","roots":["/data/","/data","/mnt/big"]}`, admin))
	if w.Code != 200 {
		t.Fatalf("编辑应 200: %d %s", w.Code, w.Body.String())
	}
	var edited struct {
		OK            bool     `json:"ok"`
		Name          string   `json:"name"`
		Roots         []string `json:"roots"`
		PreviousRoots []string `json:"previous_roots"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &edited); err != nil {
		t.Fatal(err)
	}
	if !edited.OK || edited.Name != "edge-01" ||
		strings.Join(edited.Roots, ",") != "/data,/mnt/big" ||
		strings.Join(edited.PreviousRoots, ",") != "/work" {
		t.Fatalf("编辑响应不对: %+v", edited)
	}
	pol, err := executor.Load(polPath)
	if err != nil {
		t.Fatalf("策略回读: %v", err)
	}
	if strings.Join(pol.Roots, ",") != "/data,/mnt/big" {
		t.Fatalf("策略 roots 未落盘: %v", pol.Roots)
	}
	// Apply 把 roots 同步进 executors 状态文件（backends 条目不带 roots 字段）。
	if !strings.Contains(deviceRead(t, c.cfg.ExecutorsPath), "/data") {
		t.Fatal("executors 状态文件应同步新 roots")
	}
	baks, _ := filepath.Glob(polPath + ".bak.*")
	if len(baks) != 1 {
		t.Fatalf("应留 1 份策略备份，得到 %v", baks)
	}
	if !strings.Contains(deviceRead(t, baks[0]), "/work") {
		t.Fatal("备份应为编辑前的策略")
	}

	// 拒绝用例：相对路径、危险根、.. 穿越、空列表；策略保持不变。
	for _, body := range []string{
		`{"name":"edge-01","roots":["relative"]}`,
		`{"name":"edge-01","roots":["/etc"]}`,
		`{"name":"edge-01","roots":["/"]}`,
		`{"name":"edge-01","roots":["/work/../etc"]}`,
		`{"name":"edge-01","roots":[]}`,
		`{"name":"edge-01","roots":["C:\\work"]}`, // POSIX 设备不收盘符路径
	} {
		w = httptest.NewRecorder()
		c.handleDeviceRoots(w, reqWithPrincipal(http.MethodPost, "/api/devices/roots", body, admin))
		if w.Code != 400 {
			t.Fatalf("非法 roots 应 400: %s -> %d %s", body, w.Code, w.Body.String())
		}
	}
	pol, _ = executor.Load(polPath)
	if strings.Join(pol.Roots, ",") != "/data,/mnt/big" {
		t.Fatalf("被拒绝后策略不应变化: %v", pol.Roots)
	}

	// 未知设备 404；viewer 403；无 X-Bridge-Dash 头（CSRF 口径）403。
	w = httptest.NewRecorder()
	c.handleDeviceRoots(w, reqWithPrincipal(http.MethodPost, "/api/devices/roots",
		`{"name":"ghost-01","roots":["/data"]}`, admin))
	if w.Code != 404 {
		t.Fatalf("未知设备应 404: %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	c.handleDeviceRoots(w, reqWithPrincipal(http.MethodPost, "/api/devices/roots",
		`{"name":"edge-01","roots":["/data"]}`, viewer))
	if w.Code != 403 {
		t.Fatalf("viewer 应 403: %d", w.Code)
	}
	req := reqWithPrincipal(http.MethodPost, "/api/devices/roots",
		`{"name":"edge-01","roots":["/data"]}`, admin)
	req.Header.Del("X-Bridge-Dash")
	w = httptest.NewRecorder()
	c.handleDeviceRoots(w, req)
	if w.Code != 403 {
		t.Fatalf("缺 CSRF 头应 403: %d", w.Code)
	}
	// 非 POST 405、非法设备名 400。
	w = httptest.NewRecorder()
	c.handleDeviceRoots(w, reqWithPrincipal(http.MethodGet, "/api/devices/roots", ``, admin))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET 应 405: %d", w.Code)
	}
	w = httptest.NewRecorder()
	c.handleDeviceRoots(w, reqWithPrincipal(http.MethodPost, "/api/devices/roots",
		`{"name":"../x","roots":["/data"]}`, admin))
	if w.Code != 400 {
		t.Fatalf("非法设备名应 400: %d", w.Code)
	}

	// 审计只记 roots 路径，不含 token。
	audit := deviceRead(t, auditPath)
	if !strings.Contains(audit, "device.roots.update") {
		t.Fatal("应记审计 device.roots.update")
	}
	if _, err := os.Stat(polPath); err != nil {
		t.Fatal(err)
	}
}

// windows 设备编辑挂载只收盘符/UNC：POSIX 路径进 Windows 策略必为死值。
func TestDeviceRootsWindowsProfileForm(t *testing.T) {
	c, _, _ := newDeviceTestCollector(t)
	admin := &Principal{User: "root", Role: RoleAdmin}

	w := httptest.NewRecorder()
	c.handleEnrollGenerate(w, reqWithPrincipal(http.MethodPost, "/api/devices/enroll",
		`{"name":"win-01","profile":"windows"}`, admin))
	if w.Code != 200 {
		t.Fatalf("generate status=%d body=%s", w.Code, w.Body.String())
	}
	var gen struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &gen)
	w = httptest.NewRecorder()
	c.handleDeviceRedeem(w, reqWithPrincipal(http.MethodPost, "/api/device/enroll", `{"code":"`+gen.Code+`"}`, nil))
	if w.Code != 200 {
		t.Fatalf("redeem status=%d body=%s", w.Code, w.Body.String())
	}

	w = httptest.NewRecorder()
	c.handleDeviceRoots(w, reqWithPrincipal(http.MethodPost, "/api/devices/roots",
		`{"name":"win-01","roots":["/data"]}`, admin))
	if w.Code != 400 {
		t.Fatalf("windows 设备收 POSIX 路径应 400: %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	c.handleDeviceRoots(w, reqWithPrincipal(http.MethodPost, "/api/devices/roots",
		`{"name":"win-01","roots":["D:\\data\\"]}`, admin))
	if w.Code != 200 {
		t.Fatalf("盘符路径应 200: %d %s", w.Code, w.Body.String())
	}
	pol, err := executor.Load(filepath.Join(c.policyDir(), "win-01.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(pol.Roots, ",") != `D:\data` {
		t.Fatalf("windows roots 落盘不对: %v", pol.Roots)
	}
}
