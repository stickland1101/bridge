package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 真实 relay.env 的形状（脱敏）：断言必须只认整行，注释里的旧值不算数。
const goodRelayEnv = "RELAY_TOKEN=abc\nRELAY_LISTEN=127.0.0.1:18880\n"

func TestRelayEnvDrift(t *testing.T) {
	cases := []struct {
		name    string
		content string
		wantOK  bool
	}{
		{"合规", goodRelayEnv, true},
		{"CRLF 行尾", "RELAY_LISTEN=127.0.0.1:18880\r\n", true},
		{"行尾空白", "RELAY_LISTEN=127.0.0.1:18880   \n", true},
		{"绑到公网", "RELAY_LISTEN=0.0.0.0:18880\n", false},
		{"端口漂移", "RELAY_LISTEN=127.0.0.1:18881\n", false},
		{"被注释掉", "#RELAY_LISTEN=127.0.0.1:18880\n", false},
		{"只在注释里出现旧值", "RELAY_LISTEN=0.0.0.0:18880 # 曾用 127.0.0.1:18880\n", false},
		{"空文件", "", false},
		{"仅 token", "RELAY_TOKEN=x\n", false},
		{"合并模式策略目录", "RELAY_POLICY_DIR=/home/collin/.config/bridge/executors\n", true},
		{"合并模式带引号", `RELAY_POLICY_DIR="/home/collin/.config/bridge/executors"` + "\n", true},
		{"策略目录为空", "RELAY_POLICY_DIR=\n", false},
		{"策略目录被注释", "#RELAY_POLICY_DIR=/x\n", false},
	}
	for _, c := range cases {
		got := relayEnvDrift(c.content)
		if (got == "") != c.wantOK {
			t.Errorf("%s: relayEnvDrift=%q，期望 OK=%v", c.name, got, c.wantOK)
		}
	}
}

const goodNginx = `server {
    listen 443 ssl;
    server_name code.stickland.top;
    location = /v1/tunnel/register { proxy_pass http://127.0.0.1:18880; }
}`

func TestNginxDrift(t *testing.T) {
	cases := []struct {
		name    string
		content string
		wantOK  bool
	}{
		{"合规", goodNginx, true},
		{"丢了 443", "location = /v1/tunnel/register { }\n", false},
		{"丢了隧道入口（只剩 codeg 站点）", "listen 443 ssl;\nlocation / { proxy_pass http://127.0.0.1:3080; }\n", false},
		{"仅 80 监听", "listen 80;\nlocation = /v1/tunnel/register { }\n", false},
		{"空文件", "", false},
	}
	for _, c := range cases {
		got := nginxDrift(c.content)
		if (got == "") != c.wantOK {
			t.Errorf("%s: nginxDrift=%q，期望 OK=%v", c.name, got, c.wantOK)
		}
	}
}

func canonDir(p string) string  { return filepath.Dir(p) }
func canonName(p string) string { return filepath.Base(p) }

// TestResolveCanonicalFallsBackToLegacy 覆盖黄金副本命名回退：
// 目标同名副本优先，其次历史固定名 code.stickland.top。
func TestResolveCanonicalFallsBackToLegacy(t *testing.T) {
	dir := t.TempDir()
	if got := resolveCanonical(dir, "site.conf"); got != filepath.Join(dir, "site.conf") {
		t.Fatalf("都不存在时应返回首选路径: %s", got)
	}
	legacy := filepath.Join(dir, "code.stickland.top")
	if err := os.WriteFile(legacy, []byte(goodNginx), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := resolveCanonical(dir, "site.conf"); got != legacy {
		t.Fatalf("应回退到历史名: %s", got)
	}
	own := filepath.Join(dir, "site.conf")
	if err := os.WriteFile(own, []byte(goodNginx), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := resolveCanonical(dir, "site.conf"); got != own {
		t.Fatalf("同名副本应优先: %s", got)
	}
}

// TestCheckOneRestore 覆盖恢复路径：漂移 → 从黄金副本恢复 → 重新断言。
func TestCheckOneRestore(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "relay.env")
	canon := filepath.Join(dir, "canonical.env")
	if err := os.WriteFile(target, []byte("RELAY_LISTEN=0.0.0.0:18880\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(canon, []byte(goodRelayEnv), 0o600); err != nil {
		t.Fatal(err)
	}

	// 只报告：OK=false 且不落盘。
	c := checkOne("relay", "relay.env", target, canonDir(canon), canonName(canon), false, relayEnvDrift)
	if c.OK || c.Restored {
		t.Fatalf("只报告模式不应恢复: %+v", c)
	}
	if b, _ := os.ReadFile(target); !strings.Contains(string(b), "0.0.0.0") {
		t.Fatal("只报告模式却改动了目标文件")
	}

	// 恢复：内容换成黄金副本，权限位保持 0600。
	c = checkOne("relay", "relay.env", target, canonDir(canon), canonName(canon), true, relayEnvDrift)
	if !c.OK || !c.Restored {
		t.Fatalf("恢复失败: %+v", c)
	}
	if b, _ := os.ReadFile(target); string(b) != goodRelayEnv {
		t.Fatalf("恢复内容不符: %q", string(b))
	}
	if st, _ := os.Stat(target); st.Mode().Perm() != 0o600 {
		t.Fatalf("权限位被改坏: %v", st.Mode().Perm())
	}

	// 黄金副本缺失：不能假装修好。
	os.Remove(canon)
	c = checkOne("relay", "relay.env", target, canonDir(canon), canonName(canon), true, relayEnvDrift)
	if !c.OK {
		t.Fatalf("内容其实已经合规，应报告 OK: %+v", c)
	}
}

// TestCheckOneMissingFile 目标文件不存在时算漂移，且 -restore 能建出来。
func TestCheckOneMissingFile(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "nginx.conf")
	canon := filepath.Join(dir, "canonical.conf")
	if err := os.WriteFile(canon, []byte(goodNginx), 0o644); err != nil {
		t.Fatal(err)
	}
	c := checkOne("nginx", "nginx", target, canonDir(canon), canonName(canon), true, nginxDrift)
	if !c.OK || !c.Restored {
		t.Fatalf("缺失文件未恢复: %+v", c)
	}
	if b, err := os.ReadFile(target); err != nil || string(b) != goodNginx {
		t.Fatalf("恢复后内容异常: %v %q", err, string(b))
	}
}
