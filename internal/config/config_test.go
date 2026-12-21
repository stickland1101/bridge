package config

import (
	"strings"
	"testing"
	"time"
)

func lookupOf(m map[string]string) Lookup {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

func TestLoadDefaults(t *testing.T) {
	c, err := Load(lookupOf(nil))
	if err != nil {
		t.Fatalf("空环境应通过校验: %v", err)
	}
	if c.RelayListen != DefaultRelayListen {
		t.Errorf("RelayListen=%q，应为默认 %q", c.RelayListen, DefaultRelayListen)
	}
	if c.SessionMemSafety != DefaultSessionMemSafety || c.SessionMin != 0 ||
		c.SessionMaxCeiling != 0 || c.SessionMemWarmup != 30*time.Second {
		t.Errorf("默认值漂移: %+v", c)
	}
	if c.TokenSet {
		t.Error("空环境下 TokenSet 应为 false")
	}
	if c.CodexModel != DefaultGatewayFlashModel {
		t.Errorf("CodexModel=%q，应为默认 %q", c.CodexModel, DefaultGatewayFlashModel)
	}
}

func TestLoadValidValues(t *testing.T) {
	c, err := Load(lookupOf(map[string]string{
		EnvToken:              "0123456789abcdef0123456789abcdef",
		EnvRelayListen:        "127.0.0.1:18881",
		EnvSessionMemMB:       "300",
		EnvSessionMemSafety:   "1.5",
		EnvSessionIdle:        "40m",
		EnvSessionDetachGrace: "90s",
		EnvSched:              "/home/collin/.config/bridge/sched.json",
		EnvPreflightBins:      "claude, pi",
		EnvLogLevel:           "debug",
	}))
	if err != nil {
		t.Fatalf("合法值被拒: %v", err)
	}
	if err := c.ValidateForServe(); err != nil {
		t.Fatalf("ValidateForServe 应通过: %v", err)
	}
	if c.SessionMemMB != 300 || c.SessionIdle != 40*time.Minute || len(c.PreflightBins) != 2 {
		t.Errorf("解析结果不对: %+v", c)
	}
}

func TestLoadInvalidFailClosed(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
	}{
		{"非法整数", map[string]string{EnvSessionMemMB: "abc"}},
		{"非法时长", map[string]string{EnvSessionIdle: "40x"}},
		{"非法浮点", map[string]string{EnvSessionMemSafety: "高"}},
		{"内存为负", map[string]string{EnvSessionMemMB: "-1"}},
		{"放大系数小于1", map[string]string{EnvSessionMemSafety: "0.5"}},
		{"会话下限为负", map[string]string{EnvSessionMin: "-1"}},
		{"relay绑公网", map[string]string{EnvRelayListen: "0.0.0.0:18880"}},
		{"relay端口越界", map[string]string{EnvRelayListen: "127.0.0.1:99999"}},
		{"relay不是host:port", map[string]string{EnvRelayListen: "127.0.0.1"}},
		{"相对路径", map[string]string{EnvLeases: "leases.json"}},
		{"非法日志级别", map[string]string{EnvLogLevel: "verbose"}},
		{"非法布尔", map[string]string{EnvReapDisabled: "maybe"}},
		{"admin密码过短", map[string]string{EnvAdminPass: "short"}},
		{"模型id含空白", map[string]string{EnvCodexModel: "deepseek next"}},
		{"模型id含换行", map[string]string{EnvCodexModel: "deepseek\nmodel"}},
		{"模型id含引号", map[string]string{EnvCodexModel: "deepseek\"x"}},
	}
	for _, c := range cases {
		if _, err := Load(lookupOf(c.env)); err == nil {
			t.Errorf("%s：非法值未被拒绝", c.name)
		}
	}
}

func TestCodexModelOverride(t *testing.T) {
	c, err := Load(lookupOf(map[string]string{EnvCodexModel: "  deepseek-next-flash  "}))
	if err != nil {
		t.Fatalf("合法模型覆盖被拒: %v", err)
	}
	if c.CodexModel != "deepseek-next-flash" {
		t.Errorf("CodexModel=%q，应为 trim 后的覆盖值", c.CodexModel)
	}
	got, err := ResolveCodexModel(lookupOf(map[string]string{EnvCodexModel: "deepseek-next-flash"}))
	if err != nil || got != "deepseek-next-flash" {
		t.Errorf("ResolveCodexModel=%q, err=%v", got, err)
	}
	// 未设/空串均回落默认；非法值 fail-closed。
	for _, env := range []map[string]string{nil, {EnvCodexModel: ""}, {EnvCodexModel: "   "}} {
		got, err := ResolveCodexModel(lookupOf(env))
		if err != nil || got != DefaultGatewayFlashModel {
			t.Errorf("env=%v 应回落默认 %q，得到 %q err=%v", env, DefaultGatewayFlashModel, got, err)
		}
	}
	if _, err := ResolveCodexModel(lookupOf(map[string]string{EnvCodexModel: "bad model"})); err == nil {
		t.Error("带空白的非法模型 id 应 fail-closed")
	}
}

func TestLoadSchedOffIsNotAPath(t *testing.T) {
	for _, v := range []string{"off", "0", "false"} {
		if _, err := Load(lookupOf(map[string]string{EnvSched: v})); err != nil {
			t.Errorf("BRIDGE_SCHED=%q 是关闭开关，不应按路径校验: %v", v, err)
		}
	}
}

func TestValidateForServeRequiresToken(t *testing.T) {
	c, err := Load(lookupOf(nil))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.ValidateForServe(); err == nil {
		t.Error("无 token 时 ValidateForServe 应拒绝启动")
	}
	c.Token, c.TokenSet = "short", true
	if err := c.ValidateForServe(); err == nil {
		t.Error("token 过短时应拒绝启动")
	}
	c.Token = "0123456789abcdef0123456789abcdef"
	if err := c.ValidateForServe(); err != nil {
		t.Errorf("合法 token 应通过: %v", err)
	}
}

func TestCheckRelayEnv(t *testing.T) {
	cases := []struct {
		name    string
		content string
		wantOK  bool
	}{
		{"合规", "RELAY_TOKEN=x\nRELAY_LISTEN=127.0.0.1:18880\n", true},
		{"CRLF 行尾", "RELAY_LISTEN=127.0.0.1:18880\r\n", true},
		{"绑到公网", "RELAY_LISTEN=0.0.0.0:18880\n", false},
		{"端口漂移", "RELAY_LISTEN=127.0.0.1:18881\n", false},
		{"被注释掉", "#RELAY_LISTEN=127.0.0.1:18880\n", false},
		{"只在注释里出现旧值", "RELAY_LISTEN=0.0.0.0:18880 # 曾用 127.0.0.1:18880\n", false},
		{"空文件", "", false},
		{"合并模式策略目录", "RELAY_POLICY_DIR=/home/collin/.config/bridge/executors\n", true},
		{"策略目录为空", "RELAY_POLICY_DIR=\n", false},
	}
	for _, c := range cases {
		if got := CheckRelayEnv(c.content); (got == "") != c.wantOK {
			t.Errorf("%s: CheckRelayEnv=%q，期望 OK=%v", c.name, got, c.wantOK)
		}
	}
}

func TestCheckNginx(t *testing.T) {
	good := "server {\n    listen 443 ssl;\n    location = /v1/tunnel/register { proxy_pass http://127.0.0.1:18880; }\n}"
	if got := CheckNginx(good); got != "" {
		t.Errorf("合规 nginx 被判漂移: %q", got)
	}
	for _, content := range []string{
		"location = /v1/tunnel/register { }\n",
		"listen 443 ssl;\nlocation / { proxy_pass http://127.0.0.1:3080; }\n",
		"",
	} {
		if got := CheckNginx(content); got == "" {
			t.Errorf("缺失项的 nginx 应判漂移: %q", content)
		}
	}
}

func TestEnvKeysCovered(t *testing.T) {
	keys := EnvKeys()
	if len(keys) < 30 {
		t.Fatalf("覆盖的环境变量过少: %d", len(keys))
	}
	seen := map[string]bool{}
	for _, k := range keys {
		if !strings.HasPrefix(k, "BRIDGE_") && !strings.HasPrefix(k, "RELAY_") {
			t.Errorf("意外的 env 名 %q", k)
		}
		if seen[k] {
			t.Errorf("重复的 env 名 %q", k)
		}
		seen[k] = true
	}
}
