package executor

import (
	"strings"
	"testing"
)

// 代理上线：apply 把 backends.json 的 colab.url 写到 :19000，直连地址留
// 在 fallback_url 里，代理挂了 client 改拨直连。
func TestApplyWritesProxyURL(t *testing.T) {
	p, o := fixture(t, map[string]any{"reserve_slots": -1})
	p.ProxyPort = DefaultColabProxyPort
	if _, err := Apply([]Policy{p}, o); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	got := backendByName(t, readJSON(t, o.BackendsPath), "colab")
	if got == nil {
		t.Fatal("backends.json 里没有 colab")
	}
	if got["url"] != "http://127.0.0.1:19000" {
		t.Errorf("url = %v，应指向代理 :19000", got["url"])
	}
	if got["fallback_url"] != "http://127.0.0.1:19002" {
		t.Errorf("fallback_url = %v，应保留直连 :19002", got["fallback_url"])
	}
}

// 不走代理时行为不变，且不残留旧的 fallback_url。
func TestApplyWithoutProxyHasNoFallback(t *testing.T) {
	p, o := fixture(t, nil)
	if _, err := Apply([]Policy{p}, o); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	got := backendByName(t, readJSON(t, o.BackendsPath), "colab")
	if got["url"] != "http://127.0.0.1:19002" {
		t.Errorf("url = %v", got["url"])
	}
	if _, ok := got["fallback_url"]; ok {
		t.Errorf("不走代理时不应有 fallback_url: %v", got)
	}
}

func TestProxyPortValidation(t *testing.T) {
	p, _ := fixture(t, nil)
	p.ProxyPort = 19002 // 与 listen.backend 相同
	if err := p.Validate(); err == nil {
		t.Error("proxy_port 与 backend 相同应报错")
	}
	p.ProxyPort = DefaultColabProxyPort
	if err := p.Validate(); err != nil {
		t.Errorf("proxy_port=19000 应合法：%v", err)
	}

	plain, _ := fixture(t, nil)
	plain.Kind = KindPlain
	plain.ProxyPort = DefaultColabProxyPort
	if err := plain.Validate(); err == nil {
		t.Error("proxy_port 只对 kind=colab 生效，常驻执行端配了应报错")
	}
}

// 热轮转 relay 必须同时挂 colab-a/b/c/d 四个后端（含 cozzy1149 的 colab-d）。
func TestColabRelayBackendArgs(t *testing.T) {
	joined := strings.Join(ColabRelayBackendArgs(), " ")
	for _, want := range []string{
		"-backend colab-a=127.0.0.1:19002",
		"-backend colab-b=127.0.0.1:19003",
		"-backend colab-c=127.0.0.1:19004",
		"-backend colab-d=127.0.0.1:19005",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("relay 参数缺 %q：%s", want, joined)
		}
	}
}

func TestRelayArgsForFourColabBackends(t *testing.T) {
	base, _ := fixture(t, nil)
	mk := func(name string, port int) Policy {
		p := base
		p.Name = name
		p.Listen.Backend = port
		p.SourceDir = "" // 静态 -backend 列表路径（不用 -policy-dir）
		return p
	}
	group := RelayGroup([]Policy{
		mk("colab-a", 19002), mk("colab-b", 19003),
		mk("colab-c", 19004), mk("colab-d", 19005),
	}, 18881)
	argv, err := RelayArgsFor(group)
	if err != nil {
		t.Fatalf("RelayArgsFor: %v", err)
	}
	joined := strings.Join(argv, " ")
	for _, want := range []string{
		"-backend colab-a=127.0.0.1:19002",
		"-backend colab-b=127.0.0.1:19003",
		"-backend colab-c=127.0.0.1:19004",
		"-backend colab-d=127.0.0.1:19005",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("relay 参数缺 %q：%s", want, joined)
		}
	}
}
