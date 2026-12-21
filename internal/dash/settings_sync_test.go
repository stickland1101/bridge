package dash

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/router"
	"github.com/stickland1101/bridge/internal/sched"
)

// settingsPair 模拟线上两个 dash（8765 主面板 / 8767 任务页）共用一份配置。
func settingsPair(t *testing.T) (*httptest.Server, *httptest.Server, *Collector, *Collector, *router.Router, *router.Router, string, string) {
	t.Helper()
	dir := t.TempDir()
	backendsPath := filepath.Join(dir, "backends.json")
	schedPath := filepath.Join(dir, "sched.json")
	// 与线上现值同量级的三道门：顶层 20、colab 5、remote 1.5。
	if err := os.WriteFile(backendsPath, []byte(`{
  "max_load_per_cpu": 20,
  "backends": [{"name":"local","local":true,"session":true,"exec":true,"max_concurrent":2}]
}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(schedPath, []byte(`{
  "mode":"enforce",
  "routing":{"mode":"balance","balance_metric":"load"},
  "remote":{"max_load_per_cpu":1.5},
  "colab":{"max_load_per_cpu":5}
}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rt1, err := router.Load(backendsPath)
	if err != nil {
		t.Fatal(err)
	}
	rt2, err := router.Load(backendsPath)
	if err != nil {
		t.Fatal(err)
	}
	a := New(rt1, Config{History: 5, BackendsPath: backendsPath, SchedPolicyPath: schedPath})
	b := New(rt2, Config{History: 5, BackendsPath: backendsPath, SchedPolicyPath: schedPath})
	s1 := httptest.NewServer(a.Handler("admin:pass"))
	s2 := httptest.NewServer(b.Handler("admin:pass"))
	t.Cleanup(func() { s1.Close(); s2.Close() })
	return s1, s2, a, b, rt1, rt2, backendsPath, schedPath
}

func schedBody(op string, raw string, expected map[string]string) string {
	b, _ := json.Marshal(map[string]any{
		"op":       op,
		"sched":    json.RawMessage(raw),
		"expected": expected,
	})
	return string(b)
}

func backendsBody(maxLoad float64, expected map[string]string) string {
	b, _ := json.Marshal(map[string]any{
		"op":               "save_backends",
		"backends":         []map[string]any{{"name": "local", "local": true, "session": true, "exec": true, "max_concurrent": 2}},
		"max_load_per_cpu": maxLoad,
		"expected":         expected,
	})
	return string(b)
}

// A/B/C：一侧保存，另一侧无需重启即可读到新值；backends 的 Router 内存
// 通过 mtime 轮询同步，sched 的 remote/colab 通过磁盘回显。
func TestSettingsCrossInstanceSync(t *testing.T) {
	s1, s2, _, c2, rt1, rt2, backendsPath, _ := settingsPair(t)
	_, _, v1 := getSettings(t, s1.URL+"/api/settings")
	_, _, v2 := getSettings(t, s2.URL+"/api/settings")
	if v1.Versions["backends"] == "" || v2.Versions["backends"] == "" {
		t.Fatalf("GET 未返回版本：%v / %v", v1.Versions, v2.Versions)
	}
	code, body := postSettings(t, s1.URL+"/api/settings", backendsBody(24, v1.Versions), true, true)
	if code != http.StatusOK || body["ok"] != true {
		t.Fatalf("一侧保存应 200：%d %v", code, body)
	}
	if rt1.Config().MaxLoadPerCPU != 24 {
		t.Fatalf("保存侧 Router 应立即生效：%v", rt1.Config().MaxLoadPerCPU)
	}
	if rt2.Config().MaxLoadPerCPU != 20 {
		t.Fatalf("另一侧保存前仍是旧值：%v", rt2.Config().MaxLoadPerCPU)
	}
	// 另一侧调用轮询入口（Run 里每 2s 自动跑一次）后内存跟上。
	if err := c2.SyncConfigsFromDisk(); err != nil {
		t.Fatal(err)
	}
	if rt2.Config().MaxLoadPerCPU != 24 {
		t.Fatalf("另一侧 Router 未同步到磁盘值：%v", rt2.Config().MaxLoadPerCPU)
	}
	_, raw2, v2 := getSettings(t, s2.URL+"/api/settings")
	if v2.MaxLoadPerCPU != 24 {
		t.Fatalf("另一侧 GET 未回显磁盘值：%s", raw2)
	}
	if v2.Versions["backends"] != v1.Versions["backends"] && v2.Versions["backends"] == "" {
		t.Fatalf("版本缺失：%v", v2.Versions)
	}

	// sched 侧：一侧改 remote/colab，另一侧 GET 立刻显示磁盘上的新值。
	_, _, v1 = getSettings(t, s1.URL+"/api/settings")
	payload := schedBody("save_sched", `{"remote":{"max_load_per_cpu":2.25},"colab":{"max_load_per_cpu":7.5}}`, v1.Versions)
	code, body = postSettings(t, s1.URL+"/api/settings", payload, true, true)
	if code != http.StatusOK || body["ok"] != true {
		t.Fatalf("sched 保存应 200：%d %v", code, body)
	}
	_, _, v2 = getSettings(t, s2.URL+"/api/settings")
	if v2.Sched.Remote.MaxLoadPerCPU != 2.25 || v2.Sched.Colab.MaxLoadPerCPU != 7.5 {
		t.Fatalf("另一侧 sched 回显错误：remote=%v colab=%v", v2.Sched.Remote.MaxLoadPerCPU, v2.Sched.Colab.MaxLoadPerCPU)
	}
	for _, g := range v2.Gates {
		switch g.Key {
		case "remote":
			if g.Value != 2.25 || !strings.Contains(g.Effect, "sched manager") {
				t.Fatalf("remote 门说明不对：%+v", g)
			}
		case "colab":
			if g.Value != 7.5 || !strings.Contains(g.Effect, "Colab") {
				t.Fatalf("colab 门说明不对：%+v", g)
			}
		case "backends":
			if g.Value != 24 || !strings.Contains(g.Effect, "preflight") {
				t.Fatalf("backends 门说明不对：%+v", g)
			}
		}
	}

	// 手改文件（不经任何 dash）：另一侧 GET 与轮询都要看到新值。
	manual := strings.Replace(string(mustRead(t, backendsPath)), `"max_load_per_cpu": 24`, `"max_load_per_cpu": 31`, 1)
	mustWriteLater(t, backendsPath, manual)
	_, raw2, v2 = getSettings(t, s2.URL+"/api/settings")
	if v2.MaxLoadPerCPU != 31 {
		t.Fatalf("手改文件后 GET 应以磁盘为准：%s", raw2)
	}
	if err := c2.SyncConfigsFromDisk(); err != nil {
		t.Fatal(err)
	}
	if rt2.Config().MaxLoadPerCPU != 31 {
		t.Fatalf("手改文件后轮询未同步 Router：%v", rt2.Config().MaxLoadPerCPU)
	}
	_ = backendsPath
}

func TestSettingsConcurrentSaveConflict(t *testing.T) {
	s1, _, _, _, _, _, _, schedPath := settingsPair(t)
	_, _, view := getSettings(t, s1.URL+"/api/settings")
	stale := view.Versions

	// 先正常保存一次，让 stale 版本过期。
	code, body := postSettings(t, s1.URL+"/api/settings",
		`{"op":"save_routing","routing":{"mode":"priority"},"expected":`+mustJSON(stale)+`}`, true, true)
	if code != http.StatusOK {
		t.Fatalf("首次保存应 200：%d %v", code, body)
	}
	first := mustRead(t, schedPath)
	code, body = postSettings(t, s1.URL+"/api/settings",
		`{"op":"save_routing","routing":{"mode":"balance"},"expected":`+mustJSON(stale)+`}`, true, true)
	if code != http.StatusConflict || body["conflict"] != true {
		t.Fatalf("旧版本保存应 409：%d %v", code, body)
	}
	if !strings.Contains(fmt.Sprint(body["error"]), "刷新后重试") {
		t.Fatalf("409 错误应提示刷新后重试：%v", body)
	}
	if string(mustRead(t, schedPath)) != string(first) {
		t.Fatal("冲突请求不应覆盖磁盘文件")
	}

	// 真并发：两个请求拿同一版本，只能一个赢，另一个 409。
	_, _, view = getSettings(t, s1.URL+"/api/settings")
	fresh := view.Versions
	var wg sync.WaitGroup
	codes := make([]int, 2)
	bodies := make([]map[string]any, 2)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			mode := "priority"
			if i == 1 {
				mode = "balance"
			}
			var err error
			codes[i], bodies[i], err = postSettingsSafe(s1.URL+"/api/settings",
				`{"op":"save_routing","routing":{"mode":"`+mode+`"},"expected":`+mustJSON(fresh)+`}`)
			if err != nil {
				t.Errorf("并发请求失败：%v", err)
			}
		}(i)
	}
	wg.Wait()
	if !((codes[0] == 200 && codes[1] == 409) || (codes[0] == 409 && codes[1] == 200)) {
		t.Fatalf("并发保存应一成一冲突：%v %v", codes, bodies)
	}
}

// B/E：GET 的生效值取自磁盘，且与手改后的 Router 内存一致。
func TestSettingsGetReflectsDiskTruth(t *testing.T) {
	s1, _, _, _, rt, _, backendsPath, schedPath := settingsPair(t)
	mustWriteLater(t, backendsPath, `{"max_load_per_cpu":20,"backends":[{"name":"local","local":true,"session":true,"exec":true}]}`)
	mustWriteLater(t, schedPath, `{"mode":"enforce","remote":{"max_load_per_cpu":1.5},"colab":{"max_load_per_cpu":5}}`)
	if rt.Config().MaxLoadPerCPU != 20 {
		t.Fatalf("构造时 Router 应从磁盘加载：%v", rt.Config().MaxLoadPerCPU)
	}
	_, _, view := getSettings(t, s1.URL+"/api/settings")
	if view.MaxLoadPerCPU != 20 || view.Sched.Remote.MaxLoadPerCPU != 1.5 || view.Sched.Colab.MaxLoadPerCPU != 5 {
		t.Fatalf("GET 与磁盘不一致：%+v", view)
	}
	// save 时未传 max_load_per_cpu：磁盘上的 20 必须原样保留。
	code, body := postSettings(t, s1.URL+"/api/settings",
		`{"op":"save_backends","backends":[{"name":"local","local":true,"session":true,"exec":true}]}`, true, true)
	if code != http.StatusOK {
		t.Fatalf("保存应 200：%d %v", code, body)
	}
	var disk router.Config
	if err := json.Unmarshal(mustRead(t, backendsPath), &disk); err != nil {
		t.Fatal(err)
	}
	if disk.MaxLoadPerCPU != 20 {
		t.Fatalf("未传字段不应丢值：%v", disk.MaxLoadPerCPU)
	}
	_, _, view = getSettings(t, s1.URL+"/api/settings")
	if view.MaxLoadPerCPU != 20 {
		t.Fatalf("回显仍应是磁盘值：%v", view.MaxLoadPerCPU)
	}
}

// A/E：sched 的 remote/colab max_load_per_cpu 往返不丢，未传字段保留磁盘值。
func TestSettingsSchedMaxLoadRoundTrip(t *testing.T) {
	s1, _, _, _, _, _, _, schedPath := settingsPair(t)
	_, _, view := getSettings(t, s1.URL+"/api/settings")
	code, body := postSettings(t, s1.URL+"/api/settings",
		schedBody("save_sched", `{"remote":{"max_load_per_cpu":2.25}}`, view.Versions), true, true)
	if code != http.StatusOK || body["ok"] != true {
		t.Fatalf("sched 局部保存应 200：%d %v", code, body)
	}
	pol, err := sched.LoadPolicy(schedPath)
	if err != nil {
		t.Fatal(err)
	}
	if pol.Remote.MaxLoadPerCPU != 2.25 || pol.Colab.MaxLoadPerCPU != 5 {
		t.Fatalf("remote 改了、colab 应保留：%+v", pol)
	}
	if pol.Routing.Mode != sched.RoutingModeBalance || pol.Routing.BalanceMetric != sched.BalanceMetricLoad {
		t.Fatalf("未传的 routing 段被覆盖：%+v", pol.Routing)
	}
	_, _, view = getSettings(t, s1.URL+"/api/settings")
	if view.Sched.Remote.MaxLoadPerCPU != 2.25 || view.Sched.Colab.MaxLoadPerCPU != 5 {
		t.Fatalf("GET 回显不对：%+v", view.Sched)
	}
	// 再只改 colab，remote 必须保留刚写入的 2.25。
	code, body = postSettings(t, s1.URL+"/api/settings",
		schedBody("save_sched", `{"colab":{"max_load_per_cpu":7.5}}`, view.Versions), true, true)
	if code != http.StatusOK {
		t.Fatalf("colab 保存应 200：%d %v", code, body)
	}
	pol, _ = sched.LoadPolicy(schedPath)
	if pol.Remote.MaxLoadPerCPU != 2.25 || pol.Colab.MaxLoadPerCPU != 7.5 {
		t.Fatalf("往返丢值：%+v", pol)
	}
	// 0 合法（=不设上限），负值显式拒绝且文件不变。
	_, _, view = getSettings(t, s1.URL+"/api/settings")
	code, body = postSettings(t, s1.URL+"/api/settings",
		schedBody("save_sched", `{"colab":{"max_load_per_cpu":0}}`, view.Versions), true, true)
	if code != http.StatusOK {
		t.Fatalf("0（不设上限）应允许保存：%d %v", code, body)
	}
	before := mustRead(t, schedPath)
	_, _, view = getSettings(t, s1.URL+"/api/settings")
	code, body = postSettings(t, s1.URL+"/api/settings",
		schedBody("save_sched", `{"colab":{"max_load_per_cpu":-1}}`, view.Versions), true, true)
	if code != http.StatusBadRequest || string(mustRead(t, schedPath)) != string(before) {
		t.Fatalf("负 max_load 应 400 且文件不变：%d %v", code, body)
	}
}

// D：备份只保留最近 10 个，且绝不删配置文件本身。
func TestSettingsBackupsPruned(t *testing.T) {
	srv, _, _, schedPath := settingsServer(t)
	for i := 0; i < 13; i++ {
		mode := "priority"
		if i%2 == 0 {
			mode = "balance"
		}
		code, body := postSettings(t, srv.URL+"/api/settings",
			`{"op":"save_routing","routing":{"mode":"`+mode+`"}}`, true, true)
		if code != http.StatusOK {
			t.Fatalf("第 %d 次保存失败：%d %v", i, code, body)
		}
	}
	baks, err := filepath.Glob(schedPath + ".bak-*")
	if err != nil {
		t.Fatal(err)
	}
	if len(baks) > maxBackups {
		t.Fatalf("备份超过 %d 个：%d", maxBackups, len(baks))
	}
	if _, err := os.Stat(schedPath); err != nil {
		t.Fatalf("配置文件被误删：%v", err)
	}
	if _, err := os.Stat(schedPath + ".lock"); err != nil {
		t.Fatalf("锁文件应保留：%v", err)
	}
}

func TestPageHasEditableSchedUI(t *testing.T) {
	for _, want := range []string{
		"stGates", "schedSave", "scRemoteMaxLoad", "scLeasedMaxLoad",
		"scLocalMaxCLI", "scAffTTL", "scReapQueuedTimeout", "scAgents",
		"expected:SETTINGS_VERSIONS", "preflight 硬门", "sched manager",
		"保存冲突：配置已被其他实例或页面修改，请刷新后重试",
	} {
		if !strings.Contains(Page, want) {
			t.Fatalf("页面缺少设置同步 UI 片段 %q", want)
		}
	}
}

// postSettingsSafe 不在子 goroutine 里调用 t.Fatal（Go 不允许），供并发用例使用。
func postSettingsSafe(url, body string) (int, map[string]any, error) {
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Bridge-Dash", "1")
	req.SetBasicAuth("admin", "pass")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out, nil
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func mustWriteLater(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(path, future, future); err != nil {
		t.Fatal(err)
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
