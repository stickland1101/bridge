package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// buildVersionHandshakeBinary builds a fixture binary with an explicit
// main.Version so the accepted version format is exercised end-to-end.
func buildVersionHandshakeBinary(t *testing.T, root, pkg, version string) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), filepath.Base(pkg))
	args := []string{"build", "-trimpath"}
	if version != "" {
		args = append(args, "-ldflags", "-X main.Version="+version)
	}
	args = append(args, "-o", out, pkg)
	cmd := exec.Command("go", args...)
	cmd.Dir = root
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build %s failed: %v\n%s", pkg, err, b)
	}
	return out
}

func writeVersionFixtureScript(t *testing.T, path, body string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir fixture: %v", err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatalf("write fixture %s: %v", path, err)
	}
	return path
}

func fileSHA256Hex(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

type versionInfoFixture struct {
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
}

func runBridgeVersionFixture(t *testing.T, bin string, args ...string) (string, string, int) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	var out, errb strings.Builder
	cmd.Stdout = &out
	cmd.Stderr = &errb
	err := cmd.Run()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			t.Fatalf("run %s %v: %v", bin, args, err)
		}
	}
	return out.String(), errb.String(), code
}

func TestVersionHandshakeAcceptance(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	const release = "4c29f40"
	bin := buildVersionHandshakeBinary(t, root, "./cmd/bridge", release)

	t.Run("bridge_version_json_reports_version_and_sha256", func(t *testing.T) {
		out, errOut, code := runBridgeVersionFixture(t, bin, "version", "--json")
		if code != 0 {
			t.Fatalf("bridge version --json exit=%d stderr=%s stdout=%s", code, errOut, out)
		}
		var got versionInfoFixture
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatalf("version --json 不是可解析 JSON: %v\n原文=%q", err, out)
		}
		if got.Version != release {
			t.Fatalf("version=%q want %q", got.Version, release)
		}
		if want := fileSHA256Hex(t, bin); got.SHA256 != want {
			t.Fatalf("sha256=%q want %q", got.SHA256, want)
		}
	})

	t.Run("fixed_version_output_stable", func(t *testing.T) {
		out, errOut, code := runBridgeVersionFixture(t, bin, "--version")
		if code != 0 {
			t.Fatalf("bridge --version exit=%d stderr=%s stdout=%s", code, errOut, out)
		}
		fields := strings.Fields(strings.TrimSpace(out))
		if len(fields) < 3 {
			t.Fatalf("--version 固定格式应含 label/version/sha256，got %q", out)
		}
		if fields[1] != release {
			t.Fatalf("--version version 字段=%q want %q, out=%q", fields[1], release, out)
		}
		if want := fileSHA256Hex(t, bin); !strings.Contains(strings.ToLower(out), want) {
			t.Fatalf("--version 输出缺少真实 sha256=%s: %q", want, out)
		}
	})

	t.Run("drift_fixture_four_binaries", func(t *testing.T) {
		fixtureDir := t.TempDir()
		goodImage := filepath.Join(fixtureDir, "bridge-image-good")
		goodACP := filepath.Join(fixtureDir, "acp-remote-good")
		for _, dst := range []string{goodImage, goodACP} {
			raw, err := os.ReadFile(bin)
			if err != nil {
				t.Fatalf("read fixture source: %v", err)
			}
			if err := os.WriteFile(dst, raw, 0o755); err != nil {
				t.Fatalf("write fixture %s: %v", dst, err)
			}
		}
		noVersion := writeVersionFixtureScript(t, filepath.Join(fixtureDir, "lease-bin-unversioned"), "echo 'bridge dev'")
		oldLocal := writeVersionFixtureScript(t, filepath.Join(fixtureDir, "home", ".local", "bin", "bridge"), "echo 'bridge 2026-12-09'")

		out, errOut, code := runBridgeVersionFixture(t, bin, "version", "drift", "--json",
			"--reference", goodImage,
			"--bridge-image", goodImage,
			"--acp-remote", goodACP,
			"--lease-bin", noVersion,
			"--local-bin", oldLocal,
		)
		if code == 0 {
			t.Fatalf("存在旧版/无版本组件时 drift 必须非零退出；stdout=%s stderr=%s", out, errOut)
		}
		var report struct {
			Version    int  `json:"version"`
			OK         bool `json:"ok"`
			Components map[string]struct {
				Status   string `json:"status"`
				Version  string `json:"version"`
				SHA256   string `json:"sha256"`
				Path     string `json:"path"`
				Expected string `json:"expected_version"`
				Behind   string `json:"behind"`
				Impact   string `json:"impact"`
				Message  string `json:"message"`
			} `json:"components"`
		}
		if err := json.Unmarshal([]byte(out), &report); err != nil {
			t.Fatalf("drift --json 不是可解析 JSON: %v\n原文=%q", err, out)
		}
		if report.Version != 1 || report.OK {
			t.Fatalf("drift report version=%d ok=%v; 有漂移时 ok 必须为 false", report.Version, report.OK)
		}
		for _, name := range []string{"bridge_image", "acp_remote", "lease_bin", "local_bin"} {
			if _, ok := report.Components[name]; !ok {
				t.Fatalf("drift 报告缺少组件 %s: %s", name, out)
			}
		}
		if c := report.Components["bridge_image"]; c.Status != "ok" || c.Version != release || c.SHA256 == "" {
			t.Fatalf("bridge_image 应 PASS: %+v", c)
		}
		if c := report.Components["acp_remote"]; c.Status != "ok" || c.Version != release || c.SHA256 == "" {
			t.Fatalf("acp_remote 应 PASS: %+v", c)
		}
		if c := report.Components["lease_bin"]; c.Status != "unknown" {
			t.Fatalf("无 version 的 lease_bin 必须是 UNKNOWN 而非 PASS: %+v", c)
		}
		if c := report.Components["local_bin"]; c.Status != "old" {
			t.Fatalf("旧 local_bin 必须被发现并标 old: %+v", c)
		} else {
			if !strings.Contains(c.Path, ".local/bin/bridge") {
				t.Fatalf("local_bin 必须点名第四份路径 ~/.local/bin/bridge: %+v", c)
			}
			if c.Behind == "" {
				t.Fatalf("old local_bin 必须说明旧多少(behind): %+v", c)
			}
			if c.Impact == "" && c.Message == "" {
				t.Fatalf("old local_bin 必须说明影响: %+v", c)
			}
		}

		textOut, textErr, textCode := runBridgeVersionFixture(t, bin, "version", "drift",
			"--reference", goodImage,
			"--bridge-image", goodImage,
			"--acp-remote", goodACP,
			"--lease-bin", noVersion,
			"--local-bin", oldLocal,
		)
		if textCode == 0 {
			t.Fatalf("文本 drift 有漂移也必须非零退出; stdout=%s stderr=%s", textOut, textErr)
		}
		for _, want := range []string{"bridge_image", "acp_remote", "lease_bin", "local_bin", "UNKNOWN", ".local/bin/bridge", "2026-12-09"} {
			if !strings.Contains(textOut+textErr, want) {
				t.Fatalf("文本 drift 报告缺少 %q:\n%s\n%s", want, textOut, textErr)
			}
		}
	})
}

func TestACPRemoteVersionHandshakeAcceptance(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	const release = "4c29f40"
	bin := buildVersionHandshakeBinary(t, root, "./cmd/acp-remote", release)
	out, errOut, code := runBridgeVersionFixture(t, bin, "--version", "--json")
	if code != 0 {
		t.Fatalf("acp-remote --version --json exit=%d stderr=%s stdout=%s", code, errOut, out)
	}
	var got versionInfoFixture
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("acp-remote --version --json 不是 JSON: %v\n原文=%q", err, out)
	}
	if got.Version != release {
		t.Fatalf("acp-remote version=%q want %q", got.Version, release)
	}
	if want := fileSHA256Hex(t, bin); got.SHA256 != want {
		t.Fatalf("acp-remote sha256=%q want %q", got.SHA256, want)
	}
}
