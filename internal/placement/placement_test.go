package placement

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestLookupSessionBeforeCwd(t *testing.T) {
	st, err := Load(filepath.Join(t.TempDir(), "p.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, ok := st.Lookup("s1", "/work/a"); ok {
		t.Fatal("空表不应命中")
	}
	if err := st.Set(KeyCwd("/work/a"), "agent", ""); err != nil {
		t.Fatal(err)
	}
	key, pin, ok := st.Lookup("s1", "/work/a")
	if !ok || key != "cwd:/work/a" || pin.Backend != "agent" {
		t.Fatalf("目录规则应命中：%s %+v %v", key, pin, ok)
	}
	if err := st.Set(KeySession("s1"), BackendLocal, ""); err != nil {
		t.Fatal(err)
	}
	key, pin, ok = st.Lookup("s1", "/work/a")
	if !ok || key != "sid:s1" || pin.Backend != BackendLocal {
		t.Fatalf("会话规则应优先于目录：%s %+v %v", key, pin, ok)
	}
	// 另一个会话仍走目录规则。
	if _, pin, ok = st.Lookup("s2", "/work/a"); !ok || pin.Backend != "agent" {
		t.Fatalf("第二个会话应命中目录规则：%+v %v", pin, ok)
	}
	if _, _, ok = st.Lookup("s3", "/work/b"); ok {
		t.Fatal("无关目录不应命中")
	}
}

func TestPersistAtomicAndPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "placement.json")
	st, _ := Load(path)
	if err := st.Set(KeySession("abc"), "agent", "拖拽设置"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("规则文件权限应为 0600，得到 %v", info.Mode().Perm())
	}
	raw, _ := os.ReadFile(path)
	if !strings.Contains(string(raw), "sid:abc") || strings.Contains(string(raw), ".placement-") {
		t.Fatalf("内容/临时文件残留：%s", raw)
	}
	// 重新加载（模拟 dash 与 shim 各自读盘）。
	st2, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, p, ok := st2.Lookup("abc", ""); !ok || p.Backend != "agent" || p.Note != "拖拽设置" {
		t.Fatalf("重新加载后规则丢失：%+v %v", p, ok)
	}
	if err := st2.Delete(KeySession("abc")); err != nil {
		t.Fatal(err)
	}
	st3, _ := Load(path)
	if _, _, ok := st3.Lookup("abc", ""); ok {
		t.Fatal("删除后仍命中")
	}
}

func TestValidationAndCorruptFile(t *testing.T) {
	st, _ := Load(filepath.Join(t.TempDir(), "p.json"))
	for _, c := range [][2]string{{"", "agent"}, {"sid:x", ""}, {"bad:x", "agent"}} {
		if err := st.Set(c[0], c[1], ""); err == nil {
			t.Fatalf("应拒绝 %q -> %q", c[0], c[1])
		}
	}
	corrupt := filepath.Join(t.TempDir(), "bad.json")
	os.WriteFile(corrupt, []byte("{nope"), 0o600)
	if _, err := Load(corrupt); err == nil {
		t.Fatal("损坏文件应报错，而不是静默当作空表")
	}
	if _, err := Load(filepath.Join(t.TempDir(), "missing.json")); err != nil {
		t.Fatalf("文件不存在不应报错：%v", err)
	}
}

// 面板与 shim 会并发读写同一个文件：写操作串行且每次都是完整文件。
func TestConcurrentWrites(t *testing.T) {
	st, _ := Load(filepath.Join(t.TempDir(), "p.json"))
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_ = st.Set(KeySession(string(rune('a'+i%26))), "agent", "")
			_ = st.All()
		}(i)
	}
	wg.Wait()
	st2, err := Load(st.path)
	if err != nil {
		t.Fatalf("并发写后文件不可解析：%v", err)
	}
	if len(st2.All()) == 0 {
		t.Fatal("并发写后规则为空")
	}
}
