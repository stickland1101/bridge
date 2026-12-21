package sessionfile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEncodeCwd(t *testing.T) {
	got := EncodeCwd("/work/one-agent")
	if got != "--work-one-agent--" {
		t.Fatalf("got %q", got)
	}
	got = EncodeCwd("/Users/me/a.b_c:d")
	if got != "--Users-me-a.b_c-d--" {
		t.Fatalf("got %q", got)
	}
}

func TestResolvePathAndRewrite(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PI_CODING_AGENT_DIR", "")
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", "")

	cwd := "/work/one-agent"
	local := filepath.Join(DefaultDir(cwd), "2026-01-01T00-00-00-000Z_abc.jsonl")
	data := []byte(`{"type":"session","id":"abc","cwd":"/remote/one-agent","version":3}` + "\n" +
		`{"type":"message","id":"m1","content":"hello"}` + "\n")
	if err := WriteLocal(local, data); err != nil {
		t.Fatal(err)
	}

	args := []string{"--model", "x", "--session", local}
	p, ok := Resolve(args, cwd)
	if !ok || p.Kind != KindPath || !p.HasLocal || p.ExpectedID != "abc" {
		t.Fatalf("unexpected plan: %+v ok=%v", p, ok)
	}

	remote := p.RemotePath("/work/one-agent")
	want := "/tmp/.pi/agent/sessions/--work-one-agent--/2026-01-01T00-00-00-000Z_abc.jsonl"
	if remote != want {
		t.Fatalf("remote=%q want %q", remote, want)
	}

	argv := p.RemoteArgv(args, remote)
	joined := strings.Join(argv, "\x00")
	if !strings.Contains(joined, "--model\x00x") || !strings.Contains(joined, "--session\x00"+remote) {
		t.Fatalf("argv=%q", argv)
	}

	rewritten, ok := RewriteHeaderCwd(data, cwd)
	if !ok {
		t.Fatal("rewrite failed")
	}
	h, ok := ReadHeader(rewritten)
	if !ok || h.Cwd != cwd || h.ID != "abc" {
		t.Fatalf("header=%+v ok=%v", h, ok)
	}
	if !strings.Contains(string(rewritten), `"content":"hello"`) {
		t.Fatal("内容行被破坏")
	}
}

func TestFindByIDAndBasename(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PI_CODING_AGENT_DIR", "")
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", "")
	cwd := "/work/x"
	dir := DefaultDir(cwd)
	name := "2026-01-01T00-00-00-000Z_sess-1.jsonl"
	data := []byte(`{"type":"session","id":"sess-1","cwd":"/work/x"}` + "\n")
	if err := WriteLocal(filepath.Join(dir, name), data); err != nil {
		t.Fatal(err)
	}
	if got := FindByID("sess-1", cwd, "", false); got != filepath.Join(dir, name) {
		t.Fatalf("FindByID=%q", got)
	}
	if got := FindByID("sess", cwd, "", true); got != filepath.Join(dir, name) {
		t.Fatalf("FindByID prefix=%q", got)
	}
	if got := FindByBasename(name, ""); got != filepath.Join(dir, name) {
		t.Fatalf("FindByBasename=%q", got)
	}
}

func TestRemoteArgvRemovesContinue(t *testing.T) {
	p := Plan{Kind: KindContinue}
	out := p.RemoteArgv([]string{"--continue", "--model", "m"}, "/tmp/x.jsonl")
	joined := strings.Join(out, "\x00")
	if strings.Contains(joined, "--continue") || !strings.Contains(joined, "--session\x00/tmp/x.jsonl") {
		t.Fatalf("out=%q", out)
	}
}

func TestWriteLocalIsAtomicAndPrivate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.jsonl")
	if err := WriteLocal(path, []byte("x")); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode=%o", st.Mode().Perm())
	}
}

func TestResolveRemotePathUsesLocalSessionsDir(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PI_CODING_AGENT_DIR", "")
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", "")
	t.Setenv("BRIDGE_REMOTE_SESSION_DIR", "")
	cwd := "/work/proj"
	remote := "/tmp/.pi/agent/sessions/--work-proj--/2026-01-01T00-00-00-000Z_remote.jsonl"
	p, ok := Resolve([]string{"--session", remote}, cwd)
	if !ok || p.HasLocal {
		t.Fatalf("plan=%+v ok=%v", p, ok)
	}
	want := filepath.Join(DefaultDir(cwd), filepath.Base(remote))
	if p.LocalPath != want {
		t.Fatalf("local=%q want %q", p.LocalPath, want)
	}
	if p.RemotePath("/work/proj") != remote {
		t.Fatalf("remote path lost: %q", p.RemotePath("/work/proj"))
	}
}

// 执行端显式 PI_CODING_AGENT_SESSION_DIR（等价 --session-dir）时，pi 直接写
// 该目录、不再按 cwd 分组；session-map 里的远端路径不能被再拼一层 cwd 编码，
// 否则 pull/写回会指向一个 pi 不用的子目录（Colab 上会话拉不回来）。
func TestRemotePathKeepsExplicitRemotePath(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PI_CODING_AGENT_DIR", "")
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", "")
	t.Setenv("BRIDGE_REMOTE_SESSION_DIR", "")
	cwd := "/work/bridge"
	root := "/tmp/.pi/agent/sessions"
	flat := root + "/2026-01-01T00-00-00-000Z_flat.jsonl"
	p, ok := Resolve([]string{"--session", flat}, cwd)
	if !ok || p.HasLocal {
		t.Fatalf("plan=%+v ok=%v", p, ok)
	}
	if got := p.RemotePathFrom(root, cwd); got != flat {
		t.Fatalf("flat remote=%q want %q", got, flat)
	}
	// 同一个 plan 换到另一个远端根（执行端换了 child-home）时仍按 cwd 编码，
	// 不能把控制面看到的 /tmp 路径原样当成新根下的路径。
	want := filepath.Join("/work/.home/.pi/agent/sessions", "--work-bridge--", filepath.Base(flat))
	if got := p.RemotePathFrom("/work/.home/.pi/agent/sessions", cwd); got != want {
		t.Fatalf("other root=%q want %q", got, want)
	}
}

// 本地已有副本时保持原行为（远端按 cwd 编码）。这条守住控制面
// /tmp/.pi -> ~/.pi 的符号链接场景：不能让本地路径被误当成远端路径。
func TestRemotePathLocalFileUsesCwdEncoding(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PI_CODING_AGENT_DIR", "")
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", "")
	t.Setenv("BRIDGE_REMOTE_SESSION_DIR", "")
	cwd := "/work/bridge"
	name := "2026-01-01T00-00-00-000Z_local.jsonl"
	local := filepath.Join(DefaultDir(cwd), name)
	if err := WriteLocal(local, []byte(`{"type":"session","id":"local","cwd":"/work/bridge"}`+"\n")); err != nil {
		t.Fatal(err)
	}
	p, ok := Resolve([]string{"--session", local}, cwd)
	if !ok || !p.HasLocal {
		t.Fatalf("plan=%+v ok=%v", p, ok)
	}
	want := filepath.Join("/tmp/.pi/agent/sessions", "--work-bridge--", name)
	if got := p.RemotePathFrom("/tmp/.pi/agent/sessions", cwd); got != want {
		t.Fatalf("remote=%q want %q", got, want)
	}
}

func TestSanitize(t *testing.T) {
	hdr := `{"type":"session","id":"s1","cwd":"/work/x"}`
	ok1 := `{"type":"message","id":"m1"}`
	cases := []struct {
		name     string
		in       string
		wantOK   bool
		wantRep  bool
		wantBody string
	}{
		{"empty", "", false, false, ""},
		{"no header", "hello\n", false, false, ""},
		{"header only", hdr + "\n", true, false, hdr + "\n"},
		{"clean", hdr + "\n" + ok1 + "\n", true, false, hdr + "\n" + ok1 + "\n"},
		{"truncated tail", hdr + "\n" + ok1 + "\n" + `{"type":"message","id":"m2","con`, true, true, hdr + "\n" + ok1 + "\n"},
		{"missing trailing newline", hdr + "\n" + ok1, true, true, hdr + "\n" + ok1 + "\n"},
		{"bad line in middle", hdr + "\n" + ok1 + "\nnot-json\n" + ok1 + "\n", true, true, hdr + "\n" + ok1 + "\n"},
	}
	for _, c := range cases {
		out, rep, ok := Sanitize([]byte(c.in))
		if ok != c.wantOK || rep != c.wantRep || string(out) != c.wantBody {
			t.Errorf("%s: got ok=%v rep=%v out=%q want ok=%v rep=%v out=%q",
				c.name, ok, rep, out, c.wantOK, c.wantRep, c.wantBody)
		}
	}
}

func TestStripSessionArgs(t *testing.T) {
	args := []string{"--mode", "rpc", "--session", "/tmp/a.jsonl", "--model", "m", "--continue"}
	got := strings.Join(StripSessionArgs(args), " ")
	want := "--mode rpc --model m"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	got = strings.Join(StripSessionArgs([]string{"--session-id=abc", "--fork", "x", "--resume", "--x"}), " ")
	if got != "--x" {
		t.Fatalf("got %q", got)
	}
}

func TestLatestSessionSkipsBroken(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", root)
	dir := filepath.Join(root, "--work-x--")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	good := filepath.Join(dir, "2026-01-01T00-00-00-000Z_good.jsonl")
	if err := os.WriteFile(good, []byte(`{"type":"session","id":"good"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// 更晚写入的残骸：0 字节 与 无 header，都不该被 --continue 选中。
	if err := os.WriteFile(filepath.Join(dir, "2026-01-02T00-00-00-000Z_empty.jsonl"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "2026-01-03T00-00-00-000Z_bad.jsonl"), []byte("oops\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := LatestSession("/work/x", dir); got != good {
		t.Fatalf("LatestSession=%q want %q", got, good)
	}
}

// 显式 --session-dir 时，执行端路径也要映射到该目录，而不是原样丢到 /tmp。
func TestResolveRemotePathWithSessionDir(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PI_CODING_AGENT_DIR", "")
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", "")
	t.Setenv("BRIDGE_REMOTE_SESSION_DIR", "")
	cwd := "/work/proj"
	dir := filepath.Join(t.TempDir(), "sessions")
	remote := "/tmp/.pi/agent/sessions/--work-proj--/2026-01-01T00-00-00-000Z_remote.jsonl"
	p, ok := Resolve([]string{"--session-dir", dir, "--session", remote}, cwd)
	if !ok || p.HasLocal {
		t.Fatalf("plan=%+v ok=%v", p, ok)
	}
	want := filepath.Join(dir, filepath.Base(remote))
	if p.LocalPath != want {
		t.Fatalf("local=%q want %q", p.LocalPath, want)
	}
}
