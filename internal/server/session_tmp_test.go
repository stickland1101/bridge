package server

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSessionTmpEnvIsSessionScoped(t *testing.T) {
	home := t.TempDir()
	s := &Server{cfg: Config{ChildHome: home}}
	env := s.sessionTmpEnv("01a28c8d-ed8e")
	want := filepath.Join(home, ".pi", "agent", "sessions", "tmp", "01a28c8d-ed8e")
	if env["TMPDIR"] != want || env["BRIDGE_SESSION_TMP"] != want {
		t.Fatalf("env = %#v, want TMPDIR/BRIDGE_SESSION_TMP = %s", env, want)
	}
	if st, err := os.Stat(want); err != nil || !st.IsDir() {
		t.Fatalf("会话临时目录未创建: %v", err)
	}
	// 不同会话不能共用目录。
	other := s.sessionTmpEnv("other-session")
	if other["TMPDIR"] == env["TMPDIR"] {
		t.Fatalf("两个会话共用了 TMPDIR: %s", env["TMPDIR"])
	}
}
