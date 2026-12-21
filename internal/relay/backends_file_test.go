package relay

// backends.json 热加载验收（RELAY-HOTRELOAD-20261215）：
//   - 新增后端免重启：文件里加一条 → SyncBackends 开端口 → 真实 REGISTER 被接受；
//   - 非法配置回退：坏 JSON / 坏 URL 时保留旧表 + 只记一次拒绝日志；
//   - 删除后端：条目消失（或空表）→ 端口关闭、白名单撤销、REGISTER 被拒；
//   - 防抖与并发安全：防抖窗内不采纳、窗外采纳；并发读写无 race、返回值恒为已知表之一。

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/stickland1101/bridge/internal/auth"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func writeBackendsFile(t *testing.T, path string, rows []map[string]any) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"backends": rows})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func specNames(specs []BackendSpec) []string {
	names := make([]string, 0, len(specs))
	for _, s := range specs {
		names = append(names, s.Name)
	}
	sort.Strings(names)
	return names
}

func TestBackendsFileSourceDebounceAndLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "backends.json")
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	src := NewBackendsFileSource(path, BackendsFileOptions{
		Debounce: 200 * time.Millisecond, Now: clk.now,
		Logf: func(string, ...any) {},
	})

	// 文件还不存在：从未成功加载 → nil（SyncBackends 保持现状）。
	if got := src.Specs(); got != nil {
		t.Fatalf("缺文件应返回 nil，实际 %v", got)
	}

	writeBackendsFile(t, path, []map[string]any{
		{"name": "agent", "url": "http://127.0.0.1:19001", "session": true},
	})
	// 防抖窗内第一次看到新内容：不采纳（返回旧状态 nil）。
	if got := src.Specs(); got != nil {
		t.Fatalf("防抖窗内不应采纳新表，实际 %v", got)
	}
	clk.advance(201 * time.Millisecond)
	if got := specNames(src.Specs()); len(got) != 1 || got[0] != "agent" {
		t.Fatalf("窗外应采纳新表，实际 %v", got)
	}

	// 再加一个后端：窗内仍是旧表，窗外换新表。
	writeBackendsFile(t, path, []map[string]any{
		{"name": "agent", "url": "http://127.0.0.1:19001"},
		{"name": "windows-dev", "url": "http://127.0.0.1:19099"},
	})
	if got := specNames(src.Specs()); len(got) != 1 {
		t.Fatalf("防抖窗内应保持旧表，实际 %v", got)
	}
	clk.advance(201 * time.Millisecond)
	got := src.Specs()
	if len(got) != 2 || got[1].Name != "windows-dev" || got[1].Addr != "127.0.0.1:19099" {
		t.Fatalf("窗外应采纳含新后端的表，实际 %v", got)
	}

	// Prime 跳过防抖：刚写入的内容立刻生效。
	writeBackendsFile(t, path, []map[string]any{
		{"name": "agent", "url": "http://127.0.0.1:19001"},
	})
	if got := specNames(src.Prime()); len(got) != 1 {
		t.Fatalf("Prime 应立即采纳，实际 %v", got)
	}
}

// 源级计数：读失败、采纳、拒绝坏内容、恢复都要能看见。回测脚本用
// /v1/stats.backends_file 判断“文件变更是否被源看见”，而不是只看日志。
func TestBackendsFileSourceStats(t *testing.T) {
	path := filepath.Join(t.TempDir(), "backends.json")
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	src := NewBackendsFileSource(path, BackendsFileOptions{
		Debounce: -1, Now: clk.now, Logf: func(string, ...any) {},
	})

	// 文件不存在：从未成功加载，读失败计数增长。
	_ = src.Specs()
	st := src.Stats()
	if st.Cached || st.Backends != 0 || st.ReadErrors != 1 || st.LastError == "" || st.LastErrorAt == 0 {
		t.Fatalf("缺失文件统计异常：%+v", st)
	}

	writeBackendsFile(t, path, []map[string]any{
		{"name": "agent", "url": "http://127.0.0.1:19001"},
	})
	_ = src.Specs()
	st = src.Stats()
	if !st.Cached || st.Backends != 1 || st.Updates != 1 || st.LastUpdateAt != clk.t.Unix() || st.LastError != "" {
		t.Fatalf("首次采纳统计异常：%+v", st)
	}

	// 同一内容不重复计“更新”。
	_ = src.Specs()
	if again := src.Stats(); again.Updates != 1 {
		t.Fatalf("同一内容不应重复计更新：%+v", again)
	}

	// 坏内容：拒绝计数增长，旧表仍在。
	if err := os.WriteFile(path, []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = src.Specs()
	st = src.Stats()
	if st.Rejected != 1 || st.Backends != 1 || st.LastError == "" || st.LastErrorAt != clk.t.Unix() {
		t.Fatalf("坏内容统计异常：%+v", st)
	}

	// 同一份坏内容不重复计拒绝。
	_ = src.Specs()
	if again := src.Stats(); again.Rejected != 1 {
		t.Fatalf("同一坏内容不应重复计拒绝：%+v", again)
	}

	clk.advance(time.Second)
	writeBackendsFile(t, path, []map[string]any{
		{"name": "agent", "url": "http://127.0.0.1:19001"},
		{"name": "fixed", "url": "http://127.0.0.1:19002"},
	})
	_ = src.Specs()
	st = src.Stats()
	if st.Backends != 2 || st.Updates != 2 || st.LastError != "" || st.LastUpdateAt != clk.t.Unix() {
		t.Fatalf("恢复后统计异常：%+v", st)
	}
}

func TestBackendsFileSourceInvalidKeepsOldTable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "backends.json")
	logs := &logBuf{}
	src := NewBackendsFileSource(path, BackendsFileOptions{
		Debounce: -1, // 不防抖，直达解析路径
		Logf:     logs.logf,
	})
	writeBackendsFile(t, path, []map[string]any{
		{"name": "agent", "url": "http://127.0.0.1:19001"},
	})
	if got := specNames(src.Specs()); len(got) != 1 {
		t.Fatalf("初始表应加载，实际 %v", got)
	}

	// 非法 JSON：保留旧表，且同一份坏内容只记一次拒绝日志。
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := specNames(src.Specs()); len(got) != 1 || got[0] != "agent" {
		t.Fatalf("坏 JSON 应保留旧表，实际 %v", got)
	}
	if src.LastError() == nil {
		t.Fatal("坏 JSON 后 LastError 应非 nil")
	}
	_ = src.Specs()
	_ = src.Specs()
	if n := logs.count("保留旧表"); n != 1 {
		t.Fatalf("同一份坏内容应只记一次拒绝日志，实际 %d 行：%v", n, logs.b)
	}

	// 结构合法但 URL 坏（缺端口）：整份拒绝，仍保旧表。
	writeBackendsFile(t, path, []map[string]any{
		{"name": "agent", "url": "http://127.0.0.1:19001"},
		{"name": "broken", "url": "http://127.0.0.1"},
	})
	if got := specNames(src.Specs()); len(got) != 1 {
		t.Fatalf("坏 URL 应整份拒绝并保旧表，实际 %v", got)
	}
	if n := logs.count("保留旧表"); n != 2 {
		t.Fatalf("第二份不同的坏内容应再记一次，实际 %d：%v", n, logs.b)
	}

	// 写回合法内容：立即恢复采纳，LastError 清空。
	writeBackendsFile(t, path, []map[string]any{
		{"name": "agent", "url": "http://127.0.0.1:19001"},
		{"name": "fixed", "url": "http://127.0.0.1:19002"},
	})
	if got := specNames(src.Specs()); len(got) != 2 {
		t.Fatalf("修复后应采纳新表，实际 %v", got)
	}
	if src.LastError() != nil {
		t.Fatalf("修复后 LastError 应清空，实际 %v", src.LastError())
	}
}

func TestBackendsFileSourceDeleteAndSkipLocal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "backends.json")
	src := NewBackendsFileSource(path, BackendsFileOptions{Debounce: -1, Logf: func(string, ...any) {}})
	writeBackendsFile(t, path, []map[string]any{
		{"name": "local", "local": true},
		{"name": "nourl"},
		{"name": "agent", "url": "http://127.0.0.1:19001"},
		{"name": "agent", "url": "http://127.0.0.1:19999"}, // 重名保留首条
	})
	got := src.Specs()
	if len(got) != 1 || got[0].Name != "agent" || got[0].Addr != "127.0.0.1:19001" {
		t.Fatalf("local/无url 应跳过、重名应保留首条，实际 %v", got)
	}

	// 删除全部条目（合法空表）→ 非 nil 空表，表示删光动态后端。
	writeBackendsFile(t, path, []map[string]any{})
	if got := src.Specs(); got == nil || len(got) != 0 {
		t.Fatalf("合法空表应返回非 nil 空切片，实际 %#v", got)
	}

	// 文件被删（enroll 撤销写到一半）：保留最后的表，不误判为“删光”。
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if got := src.Specs(); got == nil || len(got) != 0 {
		t.Fatalf("文件缺失应保留旧表（空表），实际 %#v", got)
	}
	if src.LastError() == nil {
		t.Fatal("文件缺失后 LastError 应非 nil")
	}
}

// 端到端：backends.json 新增 backend → 同一 relay 进程内 REGISTER 直接成功；
// 写坏文件不丢旧表；删条目后 REGISTER 被拒。全程不重启 Server。
func TestBackendsFileHotloadRegisterPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "backends.json")
	port := freePort(t)
	src := NewBackendsFileSource(path, BackendsFileOptions{Debounce: -1, Logf: func(string, ...any) {}})
	rs := New(Config{Token: testToken, BackendsSource: src.Specs, Logf: func(string, ...any) {}})
	defer rs.CloseBackends()
	reg := httptest.NewServer(rs.Handler())
	defer reg.Close()
	regURL := "ws" + strings.TrimPrefix(reg.URL, "http") + RegisterPath

	tryRegister := func(name string) bool {
		t.Helper()
		ws, _, err := websocket.DefaultDialer.Dial(regURL, nil)
		if err != nil {
			return false
		}
		defer ws.Close()
		nonce, err := auth.NewNonce()
		if err != nil {
			t.Fatal(err)
		}
		ts := fmt.Sprintf("%d", time.Now().Unix())
		msg, _ := json.Marshal(registerMsg{
			Name: name, TS: ts, Nonce: nonce,
			Sig: auth.Sign(testToken, ts, nonce, "REGISTER", name, "", ""),
		})
		_ = ws.SetWriteDeadline(time.Now().Add(2 * time.Second))
		if err := ws.WriteMessage(websocket.TextMessage, msg); err != nil {
			return false
		}
		_ = ws.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, data, err := ws.ReadMessage()
		_ = ws.SetReadDeadline(time.Time{})
		return err == nil && strings.HasPrefix(string(data), "OK "+name)
	}

	// enroll 前：注册被拒。
	if tryRegister("windows-dev") {
		t.Fatal("enroll 前 REGISTER 应被拒")
	}

	// enroll 写好 backends.json（同一进程，下一轮同步即认）。
	writeBackendsFile(t, path, []map[string]any{
		{"name": "windows-dev", "url": fmt.Sprintf("http://127.0.0.1:%d", port)},
	})
	added, _ := rs.SyncBackends()
	if len(added) != 1 || added[0] != "windows-dev" {
		t.Fatalf("新增 backend 应热加载，added=%v", added)
	}
	if !dialOK(fmt.Sprintf("127.0.0.1:%d", port)) {
		t.Fatal("新后端端口应已监听")
	}
	if !tryRegister("windows-dev") {
		t.Fatal("新增 backend 免重启应可注册")
	}
	hr := rs.HotReloadStats()
	if hr.Syncs == 0 || hr.Added != 1 || hr.LastChangeAt == 0 || len(hr.LastAdded) != 1 || hr.LastAdded[0] != "windows-dev" {
		t.Fatalf("热加载新增未透出：%+v", hr)
	}

	// 写坏文件：旧表保留，注册仍可（老执行端重连不被误踢）。
	if err := os.WriteFile(path, []byte("{\"backends\": ["), 0o600); err != nil {
		t.Fatal(err)
	}
	if added, removed := rs.SyncBackends(); len(added) != 0 || len(removed) != 0 {
		t.Fatalf("坏文件不应产生变更: +%v -%v", added, removed)
	}
	if !tryRegister("windows-dev") {
		t.Fatal("坏 backends.json 时旧表应继续生效")
	}

	// 删条目：同步后白名单撤销、端口关闭、REGISTER 被拒。
	writeBackendsFile(t, path, []map[string]any{
		{"name": "local", "local": true},
	})
	_, removed := rs.SyncBackends()
	found := false
	for _, n := range removed {
		if n == "windows-dev" {
			found = true
		}
	}
	if !found {
		t.Fatalf("删条目应移除 windows-dev，removed=%v", removed)
	}
	hr = rs.HotReloadStats()
	if hr.Removed != 1 || len(hr.LastRemoved) != 1 || hr.LastRemoved[0] != "windows-dev" || len(hr.LastAdded) != 0 {
		t.Fatalf("热加载移除未透出：%+v", hr)
	}
	if rs.allowedName("windows-dev") {
		t.Fatal("删掉的后端名不应继续放行")
	}
	if dialOK(fmt.Sprintf("127.0.0.1:%d", port)) {
		t.Fatal("删掉后端口应关闭")
	}
	if tryRegister("windows-dev") {
		t.Fatal("删除后 REGISTER 应被拒")
	}
}

func TestBackendsFileSourceConcurrent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "backends.json")
	src := NewBackendsFileSource(path, BackendsFileOptions{Debounce: -1, Logf: func(string, ...any) {}})
	tables := [][]map[string]any{
		{{"name": "a", "url": "http://127.0.0.1:19101"}},
		{{"name": "a", "url": "http://127.0.0.1:19101"}, {"name": "b", "url": "http://127.0.0.1:19102"}},
	}
	writeBackendsFile(t, path, tables[0])

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				got := src.Specs()
				for _, sp := range got {
					if sp.Name != "a" && sp.Name != "b" {
						t.Errorf("并发读到未知后端 %q", sp.Name)
					}
				}
				_ = src.LastError()
			}
		}()
	}
	for i := 0; i < 20; i++ {
		writeBackendsFile(t, path, tables[i%len(tables)])
	}
	wg.Wait()

	// 返回值必须是副本：调用方改动不污染缓存。
	got := src.Specs()
	if len(got) > 0 {
		got[0].Name = "mutated"
	}
	if again := specNames(src.Specs()); strings.Contains(strings.Join(again, ","), "mutated") {
		t.Fatalf("Specs 返回值被外部修改污染了缓存：%v", again)
	}
}
