package server

import "testing"

// /v1/health 的版本握手接点：同时上报 bridge_version 与 bridge_sha256，
// 旧执行端缺字段时 client.Health 为空串（不静默当作新构建）。
func TestHealthReportsBridgeVersionAndSHA256(t *testing.T) {
	srv := newTestServer(t, Config{
		MaxJobs:       2,
		AllowSession:  true,
		BridgeVersion: "4c29f40",
		BridgeSHA256:  "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	})
	h := healthOf(t, srv)
	if h.BridgeVersion != "4c29f40" {
		t.Fatalf("bridge_version=%q", h.BridgeVersion)
	}
	if h.BridgeSHA256 != "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" {
		t.Fatalf("bridge_sha256=%q", h.BridgeSHA256)
	}
}
