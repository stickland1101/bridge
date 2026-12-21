package main

import (
	"errors"
	"strings"
	"testing"
)

// 回落本地用的原始 argv：agentwrap 在透明模式下会改写 argv 里的 MCP，
// 所以必须在自己的 env 里带一份原文，shim 侧只负责解读。
func TestParseArgvJSON(t *testing.T) {
	got := parseArgvJSON(`["--output-format","stream-json","-p","hi"]`)
	if len(got) != 4 || got[0] != "--output-format" || got[3] != "hi" {
		t.Fatalf("解析结果不对: %#v", got)
	}
	if got := parseArgvJSON("not json"); got != nil {
		t.Fatalf("坏输入应返回 nil，得到 %#v", got)
	}
	if got := parseArgvJSON(""); got != nil {
		t.Fatalf("空串应返回 nil，得到 %#v", got)
	}
	// 空数组视为"没给"：调用方会继续用当前 argv。
	if got := parseArgvJSON("[]"); len(got) != 0 {
		t.Fatalf("空数组应返回空，得到 %#v", got)
	}
}

func TestRemoteOwnershipHint(t *testing.T) {
	cases := []struct {
		err  error
		want bool
	}{
		{nil, false},
		{errors.New("400 Bad Request: extract: lstat /work/bridge/.claude: permission denied"), true},
		{errors.New("server refused session: start_failed"), false},
		// 执行端现在会把原因带在原因串里；DIAL-FAIL 路径就是靠这条命中提示。
		{errors.New("server refused session: start_failed: fork/exec /usr/bin/env: permission denied"), true},
		{errors.New("address already in use"), false},
	}
	for _, c := range cases {
		got := remoteOwnershipHint(c.err) != ""
		if got != c.want {
			t.Fatalf("remoteOwnershipHint(%v) hint=%v, want %v", c.err, got, c.want)
		}
	}
	if h := remoteOwnershipHint(errors.New("permission denied")); !strings.Contains(h, "chown") {
		t.Fatalf("hint should mention chown: %q", h)
	}
}
