package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// 执行端 preflight：声明的 agent 运行时缺一个就整体拒绝挂载。
// 背景：Docker 化执行端只挂 /work，镜像里没有 claude/pi，serve 照样挂上隧道、
// 健康检查也 ok，直到客户端 fork 才 ENOENT → start_failed，整条 ACP 会话退出。
func TestMissingBins(t *testing.T) {
	look := func(p string) (string, error) {
		switch p {
		case "pi", "/opt/bridge/bin/claude":
			return p, nil
		}
		return "", errors.New("exec: not found")
	}
	if got := missingBins([]string{"pi", "/opt/bridge/bin/claude"}, look); len(got) != 0 {
		t.Fatalf("全部存在时应返回空，得到 %v", got)
	}
	got := missingBins([]string{"pi", "/opt/bridge/bin/claude", "node"}, look)
	if len(got) != 1 || got[0] != "node" {
		t.Fatalf("应只报缺失的 node，得到 %v", got)
	}
	if got := missingBins(nil, look); len(got) != 0 {
		t.Fatalf("空列表应返回空，得到 %v", got)
	}
}

func TestSplitComma(t *testing.T) {
	got := splitComma(" pi , /opt/bridge/bin/claude ,, ")
	if len(got) != 2 || got[0] != "pi" || got[1] != "/opt/bridge/bin/claude" {
		t.Fatalf("解析结果不对: %#v", got)
	}
	if got := splitComma("   "); len(got) != 0 {
		t.Fatalf("空白应返回空，得到 %#v", got)
	}
}

func TestWarnWindowsAgentPrereqs(t *testing.T) {
	look := func(p string) (string, error) {
		if p == "node" {
			return `C:\Program Files\nodejs\node.exe`, nil
		}
		return "", errors.New("exec: not found")
	}
	var logs []string
	warnWindowsAgentPrereqs(look, func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) })
	if len(logs) != 1 || !strings.Contains(logs[0], "WINDOWS-AGENT-PREREQ missing pi") {
		t.Fatalf("应只报 pi 缺失: %v", logs)
	}
}
