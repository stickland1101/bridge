package config

import "strings"

// 文件漂移断言（从 cmd/bridge/configcheck.go 搬入，供 `bridge config check`
// 与单测复用；逻辑一字未改，只换了包）。
//
// 两条断言守的是同一件事：“错一次就全网失联”的配置：
//  1. relay 的注册地址必须绑回环；
//  2. nginx 站点必须同时有 443 监听与 /v1/tunnel/register 入口。

// WantRelayBind 是 relay 唯一合法的静态监听地址。
const WantRelayBind = "127.0.0.1:18880"

// WantNginxTLS 与 WantNginxMount 是 nginx 站点必须同时含有的两个标记。
const (
	WantNginxTLS   = "listen 443 ssl"
	WantNginxMount = "/v1/tunnel/register"
)

// CheckRelayEnv 返回空串表示 relay.env 合规，否则返回人读的漂移原因。
//
// 两种合法形态：
//   - 旧的静态模式：RELAY_LISTEN=127.0.0.1:18880；
//   - 合并模式：RELAY_POLICY_DIR 非空，注册端口来自策略；策略里的
//     RelayListen 固定 127.0.0.1，因此同样不会把 relay 暴露到公网。
func CheckRelayEnv(content string) string {
	if hasEnvLine(content, EnvRelayListen, WantRelayBind) {
		return ""
	}
	if v, ok := envValue(content, EnvRelayPolicyDir); ok && v != "" {
		return ""
	}
	return "缺少 RELAY_LISTEN=" + WantRelayBind + " 或非空 RELAY_POLICY_DIR=（合并模式由策略保证回环）"
}

// CheckNginx 要求 443 监听与隧道注册入口两个标记同时存在。
func CheckNginx(content string) string {
	var missing []string
	if !strings.Contains(content, WantNginxTLS) {
		missing = append(missing, WantNginxTLS)
	}
	if !strings.Contains(content, WantNginxMount) {
		missing = append(missing, WantNginxMount)
	}
	if len(missing) > 0 {
		return "缺少 " + strings.Join(missing, " 与 ") + "（缺一个执行端就注册不上）"
	}
	return ""
}

// hasEnvLine 判断 KEY=VALUE 是否整行存在。刻意不用子串匹配：
// `RELAY_LISTEN=0.0.0.0:18880 # 127.0.0.1:18880` 这种注释里出现的旧值
// 会被 grep -q 误判为合规。
func hasEnvLine(content, key, val string) bool {
	want := key + "=" + val
	for _, line := range strings.Split(content, "\n") {
		if strings.TrimRight(strings.TrimSpace(line), "\r") == want {
			return true
		}
	}
	return false
}

// envValue 读取 KEY=VALUE 的值（整行匹配，去掉行尾空白与成对引号）。
func envValue(content, key string) (string, bool) {
	prefix := key + "="
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimRight(strings.TrimSpace(line), "\r")
		if strings.HasPrefix(line, prefix) {
			v := strings.TrimSpace(strings.TrimPrefix(line, prefix))
			v = strings.Trim(v, `"'`)
			return v, true
		}
	}
	return "", false
}
