package sessionlog

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func ev(id, kind string, ts int64) Event { return Event{ID: id, Kind: kind, TS: ts} }

// 没有 END 的会话：shim 还活着 → running；shim 没了 → lost；刚活动过 → 不去核实。
func TestBuildSessionsDetectsLostShim(t *testing.T) {
	now := time.Unix(10_000, 0)
	events := []Event{
		ev("dead", KindStart, 9000), ev("dead", KindConnect, 9001), ev("dead", KindHeartbeat, 9020),
		ev("alive", KindStart, 9000), ev("alive", KindHeartbeat, 9020), // 心跳被关掉的活会话
		ev("fresh", KindStart, 9950), ev("fresh", KindHeartbeat, 9990),
		ev("unknown", KindStart, 9000),
		ev("done", KindStart, 9000), {ID: "done", Kind: KindEnd, TS: 9010},
	}
	asked := map[string]int{}
	alive := func(id string) (bool, bool) {
		asked[id]++
		switch id {
		case "dead":
			return false, true
		case "alive":
			return true, true
		}
		return false, false
	}
	got := map[string]Session{}
	for _, s := range BuildSessionsAt(events, now, alive) {
		got[s.ID] = s
	}
	if s := got["dead"]; s.State != "lost" || !s.Fail || s.Reason != LostReason {
		t.Fatalf("shim 已消失的会话应为 lost：%+v", s)
	}
	if s := got["dead"]; s.DurationS != 20 {
		t.Fatalf("lost 会话的持续时间应截止到最后一次活动：%d", s.DurationS)
	}
	for _, id := range []string{"alive", "fresh", "unknown"} {
		if got[id].State != "running" {
			t.Fatalf("%s 应保持 running：%+v", id, got[id])
		}
	}
	if got["done"].State != "success" {
		t.Fatalf("已结束的会话不受影响：%+v", got["done"])
	}
	if asked["fresh"] != 0 || asked["done"] != 0 {
		t.Fatalf("刚活动过或已结束的会话不该去查进程：%v", asked)
	}
	// lost 不再置顶：运行中的排在它前面。
	list := BuildSessionsAt(events, now, alive)
	for i, s := range list {
		if s.State == "lost" {
			for _, later := range list[i+1:] {
				if later.State == "running" {
					t.Fatal("lost 会话不应排在运行中会话之前")
				}
			}
		}
	}
}

// 真实 /proc：当前进程以它真实的启动时刻 → 存活；同一个 pid 配上错误的时刻（pid 复用）→ 不算；
// 已退出的进程 → 不存活；格式不对的 ID → 无法判断。
func TestShimAliveAgainstRealProc(t *testing.T) {
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("没有 /proc")
	}
	// 起一个子进程当"shim"：它的启动时刻就是现在。
	cmd := exec.Command("sleep", "30")
	start := time.Now()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprintf("%d-%d", start.UnixNano(), cmd.Process.Pid)
	if alive, known := ShimAlive(id); !known || !alive {
		t.Fatalf("刚启动的进程应判定为存活：alive=%v known=%v", alive, known)
	}
	// 同一个 pid，但 ID 声称它是一小时前启动的：那是另一个进程（pid 复用）。
	old := fmt.Sprintf("%d-%d", start.Add(-time.Hour).UnixNano(), cmd.Process.Pid)
	if alive, known := ShimAlive(old); !known || alive {
		t.Fatalf("pid 复用应判定为不存活：alive=%v known=%v", alive, known)
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if alive, known := ShimAlive(id); !known || alive {
		t.Fatalf("已退出的进程应判定为不存活：alive=%v known=%v", alive, known)
	}
	for _, bad := range []string{"", "abc", "123", "x-1", "5-x", "5-0"} {
		if _, known := ShimAlive(bad); known {
			t.Fatalf("ID %q 不该被当作可判断", bad)
		}
	}
}

// comm 里带空格和括号的进程名不能把字段数错位。
func TestShimAliveParsesHostileComm(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "stat"), []byte("cpu 1 2 3\nbtime 1000\n"), 0o644)
	os.MkdirAll(filepath.Join(root, "42"), 0o755)
	// starttime（第 22 个字段）= 5000 ticks = 开机后 50s → 进程启动于 1050。
	stat := "42 (evil) name (x) S 1 42 42 0 -1 4194304 100 0 0 0 1 1 0 0 20 0 1 0 5000 1000 100 18446744073709551615"
	os.WriteFile(filepath.Join(root, "42", "stat"), []byte(stat), 0o644)

	if alive, known := shimAliveAt(root, fmt.Sprintf("%d-42", int64(1051)*int64(time.Second))); !known || !alive {
		t.Fatalf("应解析出启动时间 1050 并判定存活：alive=%v known=%v", alive, known)
	}
	if alive, known := shimAliveAt(root, fmt.Sprintf("%d-42", int64(5000)*int64(time.Second))); !known || alive {
		t.Fatalf("启动时间对不上应判定不存活：alive=%v known=%v", alive, known)
	}
	if _, known := shimAliveAt(filepath.Join(root, "nope"), "1000000000000-42"); known {
		t.Fatal("读不到 /proc/stat 时应回答无法判断")
	}
}
