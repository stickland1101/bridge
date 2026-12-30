package main

import (
	"errors"
	"testing"
)

// plan-adaa14a9 红测冻结: exit3 是后端本地下载失败(ensure 脚本 return 3),
// 文本含 manifest/未声明等词也不得判 global fatal——必须走换候选+短熔断+退避。
// exit2(invalid manifest)与 exit0 本地 config 文本仍是 named fatal。
// exit0 传输错误仅因文本含 manifest 不得判 global:本地 config 错误一律带
// "artifact config invalid" 前缀(ensureArtifacts 包裹),裸 manifest 词不是配置证据。
func TestClassifyArtifactExit3NeverGlobalFatal(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantGlobal bool
		wantCode   string
	}{
		{"exit3-manifest-403", errors.New("artifact ensure 失败 (exit=3): manifest download failed, curl returned error: 403"), false, "artifact_failed"},
		{"exit3-manifest-sha", errors.New("artifact ensure 失败 (exit=3): sha256 mismatch for manifest artifact pi"), false, "artifact_failed"},
		{"exit3-undeclared", errors.New("artifact ensure 失败 (exit=3): 远端未声明可用镜像, download failed"), false, "artifact_failed"},
		{"exit4-manifest-missing", errors.New("artifact ensure 失败 (exit=4): missing after unpack: manifest entry /work/bin/pi 不存在"), false, "artifact_failed"},
		{"exit2-invalid-manifest", errors.New("artifact ensure 失败 (exit=2): invalid manifest: bad json"), true, "artifact_config_invalid"},
		{"exit0-local-config", errors.New("artifact config invalid: 清单 /tmp/artifacts.json 不存在"), true, "artifact_config_invalid"},
		{"exit0-manifest-transport", errors.New("exec artifact manifest fetch: connection refused"), false, "artifact_failed"},
		{"exit0-manifest-url-timeout", errors.New("GET manifest.json: i/o timeout"), false, "artifact_failed"},
	}
	for _, tc := range cases {
		got := classifyArtifactFailure(tc.err)
		if got.Global != tc.wantGlobal || got.Code != tc.wantCode {
			t.Fatalf("%s: got global=%v code=%s class=%s, want global=%v code=%s",
				tc.name, got.Global, got.Code, got.Class, tc.wantGlobal, tc.wantCode)
		}
	}
}
