package sessiontmp

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/client"
)

func TestRootAndDir(t *testing.T) {
	t.Setenv("BRIDGE_REMOTE_AGENT_DIR", "")

	t.Setenv("BRIDGE_REMOTE_SESSION_DIR", "")
	h := client.Health{ChildHome: "/home/c"}
	if got := Root(h); got != "/home/c/.pi/agent/sessions" {
		t.Fatalf("Root = %q", got)
	}
	if got := Dir(Root(h)); got != "/home/c/.pi/agent/sessions/tmp" {
		t.Fatalf("Dir = %q", got)
	}

	t.Setenv("BRIDGE_REMOTE_SESSION_DIR", "/custom/sessions")
	if got := Root(h); got != "/custom/sessions" {
		t.Fatalf("env override Root = %q", got)
	}
	if got := Dir(Root(h)); got != "/custom/sessions/tmp" {
		t.Fatalf("env override Dir = %q", got)
	}

	if got := Dir(""); got != "" {
		t.Fatalf("空根不该注入 TMPDIR: %q", got)
	}
}

func TestMergeEnv(t *testing.T) {
	in := []string{"A=1", "TMPDIR=/tmp", "B=2"}
	got := MergeEnv(in, "/x/sessions/tmp")
	want := []string{"A=1", "B=2", "TMPDIR=/x/sessions/tmp", "BRIDGE_SESSION_TMP=/x/sessions/tmp"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("MergeEnv = %#v, want %#v", got, want)
	}
	// 不改原切片：换后端时不能把上一条租约的 TMPDIR 带过去。
	if in[1] != "TMPDIR=/tmp" || len(in) != 3 {
		t.Fatalf("MergeEnv 修改了入参: %#v", in)
	}
	if got := MergeEnv(in, ""); !reflect.DeepEqual(got, in) {
		t.Fatalf("空目录不该改环境: %#v", got)
	}
}

func TestEnsureFailureOnlyLogs(t *testing.T) {
	var logs []string
	ok := Ensure(context.Background(), nil, "/x/sessions/tmp", func(format string, args ...any) {
		logs = append(logs, format)
	})
	if ok {
		t.Fatal("nil client 不该成功")
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "SESSION-TMP-MKDIR-FAIL") {
		t.Fatalf("失败应有日志且不阻塞: logs=%v", logs)
	}
	if Ensure(context.Background(), nil, "", nil) {
		t.Fatal("空目录不该成功")
	}
}

func TestDirForSessionIsolation(t *testing.T) {
	unixRoot := "/home/c/.pi/agent/sessions"
	if got := DirFor(unixRoot, "01a28c8d-ed8e"); got != unixRoot+"/tmp/01a28c8d-ed8e" {
		t.Fatalf("DirFor unix = %q", got)
	}
	winRoot := `C:\work\.home\.pi\agent\sessions`
	if got := DirFor(winRoot, "01a28c8d-ed8e"); got != winRoot+`\tmp\01a28c8d-ed8e` {
		t.Fatalf("DirFor windows = %q", got)
	}
	// 会话 id 不能逃出 sessions 根。
	for _, id := range []string{"..", "../../x", `a\b`, "a/b", "", "."} {
		got := DirFor(unixRoot, id)
		if got != unixRoot+"/tmp" && !strings.HasPrefix(got, unixRoot+"/tmp/") {
			t.Fatalf("DirFor(%q) escaped: %q", id, got)
		}
		if strings.Contains(got, "..") {
			t.Fatalf("DirFor(%q) kept dotdot: %q", id, got)
		}
	}
}

func TestEnv(t *testing.T) {
	if got := Env(""); got != nil {
		t.Fatalf("Env(\"\") = %#v", got)
	}
	unix := Env("/x/sessions/tmp/s1")
	if unix["TMPDIR"] != "/x/sessions/tmp/s1" || unix["BRIDGE_SESSION_TMP"] != "/x/sessions/tmp/s1" {
		t.Fatalf("unix Env = %#v", unix)
	}
	if _, ok := unix["TEMP"]; ok {
		t.Fatalf("unix Env must not set TEMP: %#v", unix)
	}
	win := Env(`C:\work\sessions\tmp\s1`)
	for _, k := range []string{"TMPDIR", "TMP", "TEMP", "BRIDGE_SESSION_TMP"} {
		if win[k] != `C:\work\sessions\tmp\s1` {
			t.Fatalf("windows Env[%s] = %q", k, win[k])
		}
	}
}

func TestMergeEnvWindowsSetsTmpAndTemp(t *testing.T) {
	in := []string{"PATH=C:\\Windows", "TEMP=C:\\Windows\\Temp", "TMP=old"}
	got := MergeEnv(in, `C:\work\.home\.pi\agent\sessions\tmp`)
	want := map[string]bool{
		"PATH=C:\\Windows": true,
		"TMPDIR=C:\\work\\.home\\.pi\\agent\\sessions\\tmp":             true,
		"TMP=C:\\work\\.home\\.pi\\agent\\sessions\\tmp":                true,
		"TEMP=C:\\work\\.home\\.pi\\agent\\sessions\\tmp":               true,
		"BRIDGE_SESSION_TMP=C:\\work\\.home\\.pi\\agent\\sessions\\tmp": true,
	}
	if len(got) != len(want) {
		t.Fatalf("MergeEnv len=%d got=%#v", len(got), got)
	}
	for _, kv := range got {
		if !want[kv] {
			t.Fatalf("unexpected env %q", kv)
		}
		delete(want, kv)
	}
}
