package execstate

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newTestReporter(t *testing.T, opt Options) (*Reporter, string, string) {
	t.Helper()
	dir := t.TempDir()
	if opt.EventsPath == "" {
		opt.EventsPath = filepath.Join(dir, "state", "executor-events.jsonl")
	}
	if opt.MirrorPath == "" {
		opt.MirrorPath = filepath.Join(dir, "config", "executor-events.jsonl")
	}
	if opt.DeadPath == "" {
		opt.DeadPath = filepath.Join(dir, "state", "executor-dead.json")
	}
	if opt.MaxBytes == 0 {
		opt.MaxBytes = DefaultMaxBytes
	}
	if opt.KeepLines == 0 {
		opt.KeepLines = DefaultKeep
	}
	return NewReporter(opt), opt.EventsPath, opt.DeadPath
}

func readLines(t *testing.T, path string) []string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		out = append(out, sc.Text())
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func readDead(t *testing.T, path string) deadFile {
	t.Helper()
	var f deadFile
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("死亡标记不是合法 JSON: %v\n%s", err, raw)
	}
	return f
}

// 异常断开 → 一行事件 + 一条死亡标记；字段就是给 L1/colab-lab 的契约。
func TestMarkDeadWritesEventAndDeadFile(t *testing.T) {
	r, evPath, deadPath := newTestReporter(t, Options{})
	at := time.Now().Add(-90 * time.Second).Truncate(time.Second)
	if err := r.MarkDead("colab-e", at, "abnormal: 1006 abnormal closure", 42*time.Minute); err != nil {
		t.Fatal(err)
	}

	lines := readLines(t, evPath)
	if len(lines) != 1 {
		t.Fatalf("应有 1 行事件，实际 %d", len(lines))
	}
	var ev Event
	if err := json.Unmarshal([]byte(lines[0]), &ev); err != nil {
		t.Fatalf("事件行不是 JSON: %v (%s)", err, lines[0])
	}
	want := map[string]any{
		"name": "colab-e", "reason": "abnormal: 1006 abnormal closure",
		"dead_at": at.UTC().Format(time.RFC3339), "dead_at_unix": float64(at.Unix()),
		"uptime_s": float64(42 * 60),
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &got); err != nil {
		t.Fatal(err)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("事件字段 %s=%v，期望 %v（行：%s）", k, got[k], v, lines[0])
		}
	}

	df := readDead(t, deadPath)
	m, ok := df.Executors["colab-e"]
	if !ok {
		t.Fatalf("死亡标记里没有 colab-e：%+v", df)
	}
	if m.DeadAtUnix != at.Unix() || m.Reason == "" || m.UptimeS != 42*60 {
		t.Fatalf("死亡标记不对：%+v", m)
	}
	if df.Version != 1 {
		t.Fatalf("version=%d", df.Version)
	}

	// 镜像：配置目录那份内容必须一致（只挂 config 的老消费者依赖它）。
	mirror := filepath.Join(filepath.Dir(filepath.Dir(evPath)), "config", "executor-events.jsonl")
	if lines2 := readLines(t, mirror); len(lines2) != 1 || lines2[0] != lines[0] {
		t.Fatalf("镜像内容不一致：%v", lines2)
	}
}

// 重新注册 → ClearDead 删除标记，返回 true；再清一次返回 false 且不报错。
func TestClearDead(t *testing.T) {
	r, _, deadPath := newTestReporter(t, Options{})
	if err := r.MarkDead("colab-b", time.Now(), "abnormal: EOF", time.Minute); err != nil {
		t.Fatal(err)
	}
	was, err := r.ClearDead("colab-b")
	if err != nil || !was {
		t.Fatalf("ClearDead 应返回 (true,nil)，实际 (%v,%v)", was, err)
	}
	if f := readDead(t, deadPath); len(f.Executors) != 0 {
		t.Fatalf("标记未清除：%+v", f.Executors)
	}
	if was, err := r.ClearDead("colab-b"); err != nil || was {
		t.Fatalf("重复清除应返回 (false,nil)，实际 (%v,%v)", was, err)
	}
	// 多个执行端互不影响：清一个不能顺带洗白另一个。
	_ = r.MarkDead("colab-c", time.Now(), "abnormal: EOF", time.Minute)
	_ = r.MarkDead("colab-d", time.Now(), "abnormal: EOF", time.Minute)
	if _, err := r.ClearDead("colab-c"); err != nil {
		t.Fatal(err)
	}
	f := readDead(t, deadPath)
	if _, ok := f.Executors["colab-d"]; !ok || len(f.Executors) != 1 {
		t.Fatalf("应只剩 colab-d：%+v", f.Executors)
	}
}

// 事件文件超过阈值 → 保留最近 N 行，且每行仍是完整 JSON。
func TestEventRotationKeepsRecentCompleteLines(t *testing.T) {
	r, evPath, _ := newTestReporter(t, Options{MaxBytes: 1 << 10, KeepLines: 5})
	for i := 0; i < 80; i++ {
		if err := r.MarkDead("colab-b", time.Now(), "abnormal: rotation probe", 0); err != nil {
			t.Fatal(err)
		}
	}
	st, err := os.Stat(evPath)
	if err != nil {
		t.Fatal(err)
	}
	if st.Size() > 1<<10 {
		t.Fatalf("轮转后仍超过阈值：%d bytes", st.Size())
	}
	// 每次越过阈值只留最近 5 行；之后继续追加，所以最终行数在 5~
	// (阈值/单行大小) 之间，但一定远小于写入次数（证明历史被裁掉）。
	lines := readLines(t, evPath)
	if len(lines) < 5 || len(lines) >= 80 {
		t.Fatalf("轮转后应只保留最近若干行（5~79），实际 %d", len(lines))
	}
	for _, l := range lines {
		var ev Event
		if err := json.Unmarshal([]byte(l), &ev); err != nil {
			t.Fatalf("轮转把一行砍断了: %v (%q)", err, l)
		}
		if ev.Name != "colab-b" {
			t.Fatalf("意外事件：%+v", ev)
		}
	}
}

// 超过 30 分钟的标记不生效（兜底复核：不能因为一次误杀永久停绑）。
func TestStaleMarkIgnored(t *testing.T) {
	r, _, deadPath := newTestReporter(t, Options{})
	now := time.Now()
	if err := r.MarkDead("colab-b", now.Add(-31*time.Minute), "abnormal: 1006", time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := r.MarkDead("colab-c", now.Add(-29*time.Minute), "abnormal: 1006", time.Minute); err != nil {
		t.Fatal(err)
	}
	v := LoadDeadView(deadPath)
	v.Reload()
	if _, dead := v.Mark("colab-b", now); dead {
		t.Fatal("31 分钟前的标记应视为过期")
	}
	if _, dead := v.Mark("colab-c", now); !dead {
		t.Fatal("29 分钟前的标记应仍然有效")
	}
	marks := v.Marks()
	if len(marks) != 2 {
		t.Fatalf("Marks 应原样返回全部两条（过期过滤只在 Mark）：%+v", marks)
	}
}

// 标记文件缺失/损坏 → 一律按“没有死亡标记”（调度不能因为状态文件坏了停摆）。
func TestDeadViewTolerantToMissingAndBrokenFile(t *testing.T) {
	dir := t.TempDir()
	v := LoadDeadView(filepath.Join(dir, "nope.json"))
	if _, dead := v.Mark("colab-b", time.Now()); dead {
		t.Fatal("文件不存在不应报 dead")
	}
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	v2 := LoadDeadView(bad)
	if _, dead := v2.Mark("colab-b", time.Now()); dead {
		t.Fatal("损坏文件不应报 dead")
	}
}

func TestDefaultPathsFollowEnv(t *testing.T) {
	t.Setenv("BRIDGE_STATE_DIR", "/tmp/state-x")
	t.Setenv("BRIDGE_EXECUTOR_EVENTS", "/tmp/ev.jsonl")
	t.Setenv("BRIDGE_EXECUTOR_DEAD", "/tmp/dead.json")
	t.Setenv("BRIDGE_EXECUTOR_EVENTS_MIRROR", "")
	if got := DefaultEventsPath(); got != "/tmp/ev.jsonl" {
		t.Fatalf("DefaultEventsPath=%s", got)
	}
	if got := DefaultDeadPath(); got != "/tmp/dead.json" {
		t.Fatalf("DefaultDeadPath=%s", got)
	}
	if got := DefaultMirrorPath(); got != "" {
		t.Fatalf("显式空镜像应关闭，得到 %q", got)
	}
	os.Unsetenv("BRIDGE_EXECUTOR_EVENTS")
	os.Unsetenv("BRIDGE_EXECUTOR_DEAD")
	os.Unsetenv("BRIDGE_EXECUTOR_EVENTS_MIRROR")
	if got := DefaultEventsPath(); !strings.HasSuffix(got, filepath.Join("state-x", EventsName)) {
		t.Fatalf("默认事件路径应由 BRIDGE_STATE_DIR 派生，得到 %s", got)
	}
}
