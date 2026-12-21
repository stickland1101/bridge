package client

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/auth"
)

// 长驻进程（dash）会在租约轮换 token 后继续用旧密钥签名，被执行端 401 顶回。
// token() 必须在文件变化后立刻跟上，否则面板长期显示「在线 + 401」。
func TestTokenFollowsFileRotation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "colab.token")
	if err := os.WriteFile(path, []byte("first-token-aaaaaaaa\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := New(Backend{Name: "colab", Token: "stale-from-config", TokenFile: path})

	verify := func(want string) {
		t.Helper()
		hdr, err := c.signHeader("GET", "/v1/sysinfo", "", "")
		if err != nil {
			t.Fatal(err)
		}
		err = auth.Verify(want, hdr.Get(auth.HeaderTs), hdr.Get(auth.HeaderNonce),
			"GET", "/v1/sysinfo", "", "", hdr.Get(auth.HeaderSig), time.Now())
		if err != nil {
			t.Fatalf("签名没能用 %q 验证通过: %v", want, err)
		}
		if c.token() != want {
			t.Fatalf("token()=%q, 期望 %q", c.token(), want)
		}
	}

	verify("first-token-aaaaaaaa")

	// 轮换：内容变了，且强制一个不同的 mtime（同秒内重写也要能识别）。
	if err := os.WriteFile(path, []byte("second-token-bbbbbbbbbbbb\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(path, future, future); err != nil {
		t.Fatal(err)
	}
	verify("second-token-bbbbbbbbbbbb")

	// 文件读不到时回落到配置里的 token，而不是崩掉或空签名。
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if got := c.token(); got != "stale-from-config" {
		t.Fatalf("文件消失后应回落到配置 token，得到 %q", got)
	}
}

// 没配 token_file 时行为不变：直接用配置里的 token。
func TestTokenWithoutFile(t *testing.T) {
	c := New(Backend{Name: "agent", Token: "inline-token"})
	if got := c.token(); got != "inline-token" {
		t.Fatalf("token()=%q", got)
	}
}
