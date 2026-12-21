package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestClaudeShortCircuit 锁住"预检不占名额"这条规则：
// 只有版本/认证探针短路，真实会话（含 --resume、-p、无参数）一律进调度器。
func TestClaudeShortCircuit(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want bool
	}{
		{"版本长参数", []string{"--version"}, true},
		{"版本文本", []string{"version"}, true},
		{"版本短参数", []string{"-v"}, true},
		{"认证探针", []string{"auth", "status"}, true},
		{"认证其它子命令不算探针", []string{"auth", "login"}, false},
		{"单 -p", []string{"-p", "hi"}, false},
		{"resume", []string{"--resume", "abc", "-p", "hi"}, false},
		{"resume 等号形式", []string{"--resume=abc"}, false},
		{"continue", []string{"-c"}, false},
		{"无参数", nil, false},
	}
	for _, c := range cases {
		if got := claudeShortCircuit(c.args); got != c.want {
			t.Errorf("%s: claudeShortCircuit(%v)=%v，期望 %v", c.name, c.args, got, c.want)
		}
	}
}

// TestSetDefaultEnv 显式配置必须优先于内置默认。
func TestSetDefaultEnv(t *testing.T) {
	t.Setenv("BRIDGE_TEST_DEFAULT", "")
	setDefaultEnv("BRIDGE_TEST_DEFAULT", "fallback")
	if got := os.Getenv("BRIDGE_TEST_DEFAULT"); got != "fallback" {
		t.Fatalf("空值时未写入默认: %q", got)
	}
	setDefaultEnv("BRIDGE_TEST_DEFAULT", "ignored")
	if got := os.Getenv("BRIDGE_TEST_DEFAULT"); got != "fallback" {
		t.Fatalf("覆盖了已显式设置的值: %q", got)
	}
}

func TestClaudeStateDir(t *testing.T) {
	t.Setenv("BRIDGE_STATE_DIR", "/custom/state")
	if got := claudeStateDir(); got != "/custom/state" {
		t.Fatalf("BRIDGE_STATE_DIR 未生效: %q", got)
	}
	t.Setenv("BRIDGE_STATE_DIR", "")
	if got := claudeStateDir(); filepath.Base(got) != "bridge" {
		t.Fatalf("默认状态目录异常: %q", got)
	}
}

func TestWatchdogExceeded(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name  string
		since time.Time
		limit time.Duration
		want  bool
	}{
		{"在线（零值）", time.Time{}, time.Minute, false},
		{"关闭看门狗", now.Add(-time.Hour), 0, false},
		{"刚断", now.Add(-10 * time.Second), time.Minute, false},
		{"超阈值", now.Add(-2 * time.Minute), time.Minute, true},
		{"恰好等于阈值不触发", now.Add(-time.Minute), time.Minute, false},
	}
	for _, c := range cases {
		if got := watchdogExceeded(c.since, now, c.limit); got != c.want {
			t.Errorf("%s: %v，期望 %v", c.name, got, c.want)
		}
	}
}
