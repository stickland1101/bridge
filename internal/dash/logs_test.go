package dash

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeLog(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func findSource(list []LogSourceInfo, name string) (LogSourceInfo, bool) {
	for _, s := range list {
		if s.Name == name {
			return s, true
		}
	}
	return LogSourceInfo{}, false
}

func TestLogStoreDiscoversStateLogs(t *testing.T) {
	home := t.TempDir()
	state := filepath.Join(home, ".local", "state", "bridge")
	writeLog(t, filepath.Join(state, "exec-path-mirror.log"), "mirror-a\nmirror-b\n")
	writeLog(t, filepath.Join(home, ".unified-agent", "watchdog.log"), "watchdog ok\n")

	st, err := NewLogStore(filepath.Join(home, "logsources.json"), home, state)
	if err != nil {
		t.Fatal(err)
	}
	list := st.List()

	auto, ok := findSource(list, "exec-path-mirror")
	if !ok {
		t.Fatalf("应自动发现 exec-path-mirror，得到 %+v", list)
	}
	if auto.Origin != "auto" || auto.Status != "ok" || auto.AgeS < 0 {
		t.Fatalf("自动发现元数据异常: %+v", auto)
	}
	lines, err := st.Read("exec-path-mirror", 10)
	if err != nil || len(lines) != 2 || lines[1] != "mirror-b" {
		t.Fatalf("读取自动发现源失败: lines=%v err=%v", lines, err)
	}
	if wd, ok := findSource(list, "watchdog"); !ok || wd.Status != "ok" {
		t.Fatalf("应发现 watchdog.log: %+v", list)
	}
	// 配置里没有的候选（未落盘）应显示缺失，而不是被静默丢掉。
	if miss, ok := findSource(list, "deploy"); ok && miss.Status == "ok" {
		t.Fatalf("不存在的 deploy 不应是 ok: %+v", miss)
	}
}

func TestLogStoreRemapsLegacyHomePath(t *testing.T) {
	home := t.TempDir()
	rel := filepath.Join(".local", "state", "bridge", "legacy.log")
	writeLog(t, filepath.Join(home, rel), "from-new-home\n")

	cfg := filepath.Join(home, "logsources.json")
	oldPath := filepath.Join("/home/olduser", rel)
	b, _ := json.Marshal(logSourcesFile{Sources: []LogSource{{Name: "legacy", Path: oldPath}}})
	if err := os.WriteFile(cfg, b, 0o600); err != nil {
		t.Fatal(err)
	}

	st, err := NewLogStore(cfg, home)
	if err != nil {
		t.Fatal(err)
	}
	src, ok := findSource(st.List(), "legacy")
	if !ok {
		t.Fatal("配置源 legacy 丢失")
	}
	if src.Status != "ok" {
		t.Fatalf("旧 HOME 路径应回退到当前 HOME: %+v", src)
	}
	if src.ConfigPath != oldPath {
		t.Fatalf("应保留原始配置路径用于展示: %+v", src)
	}
	lines, err := st.Read("legacy", 10)
	if err != nil || len(lines) != 1 || lines[0] != "from-new-home" {
		t.Fatalf("回退路径读取失败: lines=%v err=%v", lines, err)
	}
	// 同一文件不应再以自动发现的身份重复出现。
	n := 0
	for _, s := range st.List() {
		if filepath.Clean(s.Path) == filepath.Clean(src.Path) {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("同一日志文件出现 %d 次: %+v", n, st.List())
	}
}

func TestLogStoreRemoveAutoPersistsDisabled(t *testing.T) {
	home := t.TempDir()
	state := filepath.Join(home, ".local", "state", "bridge")
	writeLog(t, filepath.Join(state, "ephemeral.log"), "x\n")
	cfg := filepath.Join(home, "logsources.json")

	st, err := NewLogStore(cfg, home)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := findSource(st.List(), "ephemeral"); !ok {
		t.Fatal("应先自动发现 ephemeral")
	}
	if err := st.Remove("ephemeral"); err != nil {
		t.Fatal(err)
	}
	if _, ok := findSource(st.List(), "ephemeral"); ok {
		t.Fatal("删除后不应再出现")
	}
	// 重新加载：disabled 应落盘，避免重启又冒出来。
	st2, err := NewLogStore(cfg, home)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := findSource(st2.List(), "ephemeral"); ok {
		t.Fatal("重启后自动发现源不应复活")
	}
}

func TestLogStoreSkipsSymlinksAndOtherFiles(t *testing.T) {
	home := t.TempDir()
	state := filepath.Join(home, ".local", "state", "bridge")
	writeLog(t, filepath.Join(state, "real.log"), "ok\n")
	writeLog(t, filepath.Join(state, "notes.txt"), "not a log\n")

	target := filepath.Join(home, "outside.txt")
	writeLog(t, target, "secret\n")
	link := filepath.Join(state, "link.log")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink 不可用: %v", err)
	}

	st, err := NewLogStore(filepath.Join(home, "logsources.json"), home)
	if err != nil {
		t.Fatal(err)
	}
	list := st.List()
	if _, ok := findSource(list, "real"); !ok {
		t.Fatal("应发现 real.log")
	}
	if _, ok := findSource(list, "notes"); ok {
		t.Fatal("非 .log 文件不应被发现")
	}
	if _, ok := findSource(list, "link"); ok {
		t.Fatal("软链不应被自动发现")
	}
}

func TestRemapHomePath(t *testing.T) {
	home := "/srv/newhome"
	cases := []struct {
		in, want string
		ok       bool
	}{
		{"/home/alice/.local/state/bridge/x.log", "/srv/newhome/.local/state/bridge/x.log", true},
		{"/Users/alice/x.log", "/srv/newhome/x.log", true},
		{"/root/x.log", "/srv/newhome/x.log", true},
		{"/etc/x.log", "", false},
		{"/home", "", false},
	}
	for _, c := range cases {
		got, ok := remapHomePath(c.in, home)
		if ok != c.ok || got != c.want {
			t.Fatalf("remapHomePath(%q)=%q,%v want %q,%v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestReadTailLongLineIsBounded(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "one-line.log")
	long := strings.Repeat("x", 2*maxLineBytes)
	if err := os.WriteFile(path, []byte(long), 0o600); err != nil {
		t.Fatal(err)
	}
	lines, err := readTailLines(path, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 1 {
		t.Fatalf("应只有一行: %d", len(lines))
	}
	if len(lines[0]) > maxLineBytes+len("…(截断)") {
		t.Fatalf("超长行未被截断: %d bytes", len(lines[0]))
	}
	if !strings.HasPrefix(lines[0], "…(截断)") {
		t.Fatalf("截断标记应在开头: %q", lines[0][:16])
	}
}
