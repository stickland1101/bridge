package agentenv

// 系统 CA bundle 探测与子进程环境注入。
//
// 背景：Agent 进程（pi 等）是 Node 程序，Node 自带一份较旧的 CA bundle，
// 可能不认新根证书（如 gptload.stickland.top 的 Google Trust Services
// WE1 / GTS Root R4）。系统 CA 通常由发行版更新过，curl/系统 TLS 正常。
// bridge 在 spawn 远端/本地 agent 时显式把系统 CA 传给 Node/OpenSSL，
// 避免出现「curl 正常、agent 报 UNABLE_TO_GET_ISSUER_CERT_LOCALLY」。
//
// 只填补未设置的变量；用户/后端显式配置的 NODE_EXTRA_CA_CERTS、SSL_CERT_FILE
// 不会被覆盖。

import (
	"os"
	"strings"
)

// DefaultCABundlePaths 是常见发行版的系统 CA bundle 位置，按优先级排列。
var DefaultCABundlePaths = []string{
	"/etc/ssl/certs/ca-certificates.crt",                // Debian/Ubuntu/Alpine
	"/etc/ssl/cert.pem",                                 // 部分 Alpine/BSD
	"/etc/pki/tls/certs/ca-bundle.crt",                  // RHEL/CentOS
	"/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem", // Fedora/RHEL
	"/etc/ssl/ca-bundle.pem",                            // SUSE
}

// FindCABundle 返回第一个 exists 为真的路径；没有则返回空串。
// exists 由调用方提供，便于在远端（bridge Stat）和本地（os.Stat）复用。
func FindCABundle(paths []string, exists func(string) bool) string {
	for _, p := range paths {
		if p != "" && exists(p) {
			return p
		}
	}
	return ""
}

// LocalCABundle 返回本机第一个存在的系统 CA bundle。
func LocalCABundle() string {
	return FindCABundle(DefaultCABundlePaths, func(p string) bool {
		st, err := os.Stat(p)
		return err == nil && !st.IsDir()
	})
}

// CABundleEnv 返回给 Node/OpenSSL 用的 CA 变量。
func CABundleEnv(ca string) []string {
	if ca == "" {
		return nil
	}
	return []string{
		"NODE_EXTRA_CA_CERTS=" + ca,
		"SSL_CERT_FILE=" + ca,
	}
}

// WithCABundleEnv 把 CA 变量追加到 env；已有同名变量不覆盖。
func WithCABundleEnv(env []string, ca string) []string {
	if ca == "" {
		return env
	}
	have := make(map[string]bool, len(env))
	for _, kv := range env {
		if k, _, ok := strings.Cut(kv, "="); ok {
			have[k] = true
		}
	}
	for _, kv := range CABundleEnv(ca) {
		k, _, _ := strings.Cut(kv, "=")
		if have[k] {
			continue
		}
		env = append(env, kv)
		have[k] = true
	}
	return env
}
