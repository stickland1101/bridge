package artifact

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDefaultManifest(t *testing.T) {
	m, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	// adapter/CLI 已烘进 executor 镜像（/opt/bridge），内置清单不再预下载
	// 宿主二进制；pre-warm 应为空操作，只保留 repo 链接。
	if len(m.Artifacts) != 0 {
		t.Fatalf("artifacts=%d，内置清单应为空", len(m.Artifacts))
	}
	if len(m.Links) != 1 || m.Links[0].Path != "/home/collin/bridge" {
		t.Fatalf("links=%+v", m.Links)
	}
	if len(m.SpecsFor([]string{"/work/acp-bun/claude", "/work/pi-acpinator"})) != 0 {
		t.Fatal("空清单的 SpecsFor 应为空")
	}
}

func TestEnsureFileIdempotentAndShaChecked(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "adapter")
	if err := os.WriteFile(src, []byte("#!/bin/sh\necho ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sha := fileSHA(t, src)
	dest := filepath.Join(dir, "bin", "adapter")
	m := &Manifest{
		Version:  1,
		CacheDir: filepath.Join(dir, "cache"),
		Artifacts: []Spec{{
			Name: "adapter", URL: "file://" + src, SHA256: sha,
			Dest: dest, Kind: "file", Mode: "0755",
		}},
	}
	script, err := EnsureScript(m, nil)
	if err != nil {
		t.Fatal(err)
	}
	out := runSH(t, script)
	if !strings.Contains(out, "installed adapter") {
		t.Fatalf("首次应安装：%s", out)
	}
	if st, err := os.Stat(dest); err != nil || st.Mode().Perm() != 0o755 {
		t.Fatalf("mode/stat: %v %v", st, err)
	}
	out = runSH(t, script)
	if !strings.Contains(out, "ok adapter") || strings.Contains(out, "installed adapter") {
		t.Fatalf("第二次应幂等：%s", out)
	}
	if _, err := os.Stat(filepath.Join(m.CacheDir, "sha256", sha)); err != nil {
		t.Fatalf("缓存应存在: %v", err)
	}

	// 内容被篡改后不能被当成已安装。
	if err := os.WriteFile(dest, []byte("tampered"), 0o755); err != nil {
		t.Fatal(err)
	}
	out = runSH(t, script)
	if !strings.Contains(out, "installed adapter") {
		t.Fatalf("篡改后应重装：%s", out)
	}
}

func TestEnsureFileRepairsMissingExecBit(t *testing.T) {
	// 回归：dest 内容 sha 已匹配但权限是 0644（旧版安装/带外 staging），
	// ensure 不能只报 ok 就走，必须按清单 mode 补回可执行位。
	dir := t.TempDir()
	src := filepath.Join(dir, "adapter")
	body := []byte("#!/bin/sh\necho ok\n")
	if err := os.WriteFile(src, body, 0o644); err != nil {
		t.Fatal(err)
	}
	sha := fileSHA(t, src)
	dest := filepath.Join(dir, "bin", "adapter")
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dest, body, 0o644); err != nil {
		t.Fatal(err)
	}
	m := &Manifest{
		Version:  1,
		CacheDir: filepath.Join(dir, "cache"),
		Artifacts: []Spec{{
			Name: "adapter", URL: "file://" + src, SHA256: sha,
			Dest: dest, Kind: "file", Mode: "0755",
		}},
	}
	script, err := EnsureScript(m, nil)
	if err != nil {
		t.Fatal(err)
	}
	out := runSH(t, script)
	if !strings.Contains(out, "ok adapter") {
		t.Fatalf("内容已匹配时应复用并报 ok：%s", out)
	}
	st, err := os.Stat(dest)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm()&0o111 == 0 {
		t.Fatalf("file 工件落盘后应可执行，mode=%v", st.Mode())
	}
	if st.Mode().Perm() != 0o755 {
		t.Fatalf("应按清单 mode 校正为 0755，实际 %v", st.Mode())
	}
}

func TestAgentsManifestFileArtifactsAreExecutable(t *testing.T) {
	// file 类工件是 adapter/CLI 本体，清单必须声明可执行位；否则新
	// kernel 首次 ensure 就会落成 0644，lane 启动直接 code=126。
	m, err := DefaultAgents()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range m.Artifacts {
		if s.Kind != "file" {
			continue
		}
		mode, err := parseMode(s.Mode)
		if err != nil {
			t.Fatalf("%s: %v", s.Name, err)
		}
		if mode&0o111 == 0 {
			t.Errorf("file 工件 %s 的 mode=%s 没有可执行位", s.Name, s.Mode)
		}
	}
}

func TestEnsureTarAndLinks(t *testing.T) {
	dir := t.TempDir()
	tgz := filepath.Join(dir, "bun.tar.gz")
	makeTarGz(t, tgz, map[string]string{"claude-agent-acp": "adapter", "claude": "cli"})
	sha := fileSHA(t, tgz)
	dest := filepath.Join(dir, "acp-bun")
	link := filepath.Join(dir, "home", "bridge")
	m := &Manifest{
		Version:  1,
		CacheDir: filepath.Join(dir, "cache"),
		Artifacts: []Spec{{
			Name: "claude", URL: "file://" + tgz, SHA256: sha, Dest: dest, Kind: "tar",
			Chmod:    []string{"claude-agent-acp", "claude"},
			Provides: []string{filepath.Join(dest, "claude-agent-acp"), filepath.Join(dest, "claude")},
		}},
		Links: []Link{{Path: link, Target: dest}},
	}
	script, err := EnsureScript(m, nil)
	if err != nil {
		t.Fatal(err)
	}
	out := runSH(t, script)
	if !strings.Contains(out, "installed claude") || !strings.Contains(out, "link "+link) {
		t.Fatalf("tar/link 结果异常：%s", out)
	}
	for _, name := range []string{"claude-agent-acp", "claude"} {
		st, err := os.Stat(filepath.Join(dest, name))
		if err != nil || st.Mode().Perm() != 0o755 {
			t.Fatalf("%s: %v %v", name, st, err)
		}
	}
	if target, err := os.Readlink(link); err != nil || target != dest {
		t.Fatalf("link=%q err=%v", target, err)
	}
	out = runSH(t, script)
	if strings.Contains(out, "installed claude") {
		t.Fatalf("第二次不应重装：%s", out)
	}
	// marker 命中后仍要按 chmod 清单校正执行位（旧解包可能被带外改成 0644）。
	for _, name := range []string{"claude-agent-acp", "claude"} {
		if err := os.Chmod(filepath.Join(dest, name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out = runSH(t, script)
	if strings.Contains(out, "installed claude") {
		t.Fatalf("权限修复不应重装：%s", out)
	}
	for _, name := range []string{"claude-agent-acp", "claude"} {
		st, err := os.Stat(filepath.Join(dest, name))
		if err != nil || st.Mode().Perm()&0o111 == 0 {
			t.Fatalf("%s 执行位应修复: %v %v", name, st, err)
		}
	}
}

func TestEnsureRejectsBadSHA(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "a")
	if err := os.WriteFile(src, []byte("good"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := &Manifest{
		Version:  1,
		CacheDir: filepath.Join(dir, "cache"),
		Artifacts: []Spec{{
			Name: "a", URL: "file://" + src,
			SHA256: strings.Repeat("0", 64),
			Dest:   filepath.Join(dir, "dest"), Kind: "file",
		}},
	}
	script, err := EnsureScript(m, nil)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", script)
	raw, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("sha 不匹配应失败：%s", raw)
	}
	if !strings.Contains(string(raw), "sha256 mismatch") {
		t.Fatalf("错误信息应指出 sha：%s", raw)
	}
	if _, err := os.Stat(filepath.Join(dir, "dest")); !os.IsNotExist(err) {
		t.Fatalf("失败后不应留下 dest: %v", err)
	}
}

func TestGCScriptKeepsReferencedAndOld(t *testing.T) {
	dir := t.TempDir()
	cache := filepath.Join(dir, "cache")
	if err := os.MkdirAll(filepath.Join(cache, "sha256"), 0o755); err != nil {
		t.Fatal(err)
	}
	keep := strings.Repeat("a", 64)
	old := strings.Repeat("b", 64)
	for _, sha := range []string{keep, old} {
		if err := os.WriteFile(filepath.Join(cache, "sha256", sha), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(filepath.Join(cache, "sha256", old), past, past); err != nil {
		t.Fatal(err)
	}
	m := &Manifest{Version: 1, CacheDir: cache, Artifacts: []Spec{{
		Name: "a", URL: "file:///x", SHA256: keep, Dest: "/x", Kind: "file",
	}}}
	out := runSH(t, GCScript(m, time.Hour))
	if !strings.Contains(out, "removed cache "+old) || !strings.Contains(out, "kept cache "+keep) {
		t.Fatalf("gc 结果异常：%s", out)
	}
	if _, err := os.Stat(filepath.Join(cache, "sha256", old)); !os.IsNotExist(err) {
		t.Fatalf("旧缓存应删除: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cache, "sha256", keep)); err != nil {
		t.Fatalf("引用中的缓存不应删除: %v", err)
	}
}

func TestValidateRejectsUnsafeManifest(t *testing.T) {
	cases := []Manifest{
		{Artifacts: []Spec{{Name: "a", URL: "https://x", SHA256: "abc", Dest: "/tmp/a"}}},
		{Artifacts: []Spec{{Name: "a", URL: "ftp://x", SHA256: strings.Repeat("a", 64), Dest: "/tmp/a"}}},
		{Artifacts: []Spec{{Name: "a", URL: "https://x", SHA256: strings.Repeat("a", 64), Dest: "relative"}}},
		{CacheDir: "relative"},
		{Links: []Link{{Path: "relative", Target: "/tmp"}}},
	}
	for i := range cases {
		if err := cases[i].validate(); err == nil {
			t.Fatalf("case %d 应被拒绝: %+v", i, cases[i])
		}
	}
}

func TestSubsetKeepsLinksAndRequire(t *testing.T) {
	// 内置清单已为空（adapter 烘进镜像），Subset 语义改用合成清单验证，
	// 不再依赖 Default() 里的 adapter。
	m := &Manifest{
		Version:  1,
		CacheDir: "/work/.cache/bridge/artifacts",
		Artifacts: []Spec{
			{Name: "a", Dest: "/work/a", Provides: []string{"/work/a"}},
			{Name: "b", Dest: "/work/b", Provides: []string{"/work/b"}},
		},
		Links:   []Link{{Path: "/home/collin/bridge", Target: "/work/bridge"}},
		Require: []string{"a"},
	}
	sub := m.Subset(m.SpecsFor([]string{"/work/b"}))
	if len(sub.Artifacts) != 1 || sub.Artifacts[0].Name != "b" || len(sub.Links) != 1 || sub.CacheDir != m.CacheDir {
		t.Fatalf("subset=%+v", sub)
	}
	if len(sub.Require) != 1 || sub.Require[0] != "a" {
		t.Fatalf("subset 应保留 require: %+v", sub)
	}
}

func TestParseSteps(t *testing.T) {
	steps := parseSteps("ok a /tmp/a\ninstalled b /tmp/b\nlink /x -> /y\nremoved cache abc\nwarning /x exists\n")
	if len(steps) != 5 {
		t.Fatalf("steps=%+v", steps)
	}
	if steps[0].State != "ok" || steps[1].Name != "b" || steps[2].Path != "/x" ||
		steps[3].State != "removed" || steps[4].State != "warning" {
		t.Fatalf("steps=%+v", steps)
	}
}

func fileSHA(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func runSH(t *testing.T, script string) string {
	t.Helper()
	cmd := exec.Command("sh", "-c", script)
	raw, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("script 失败: %v\n%s", err, raw)
	}
	return string(raw)
}

func makeTarGz(t *testing.T, path string, files map[string]string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{
			Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestEnsureLinkRemovesSelfReferentialLink(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bridge")
	if err := os.Symlink(path, path); err != nil {
		t.Fatal(err)
	}
	m := &Manifest{Version: 1, CacheDir: filepath.Join(dir, "cache"), Links: []Link{{Path: path, Target: path}}}
	script, err := EnsureScript(m, nil)
	if err != nil {
		t.Fatal(err)
	}
	out := runSH(t, script)
	if !strings.Contains(out, "removed self-referential link") {
		t.Fatalf("应删除自指链接：%s", out)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("自指链接应已删除: %v", err)
	}
}
