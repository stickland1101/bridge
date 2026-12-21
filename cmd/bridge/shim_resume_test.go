package main

import (
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
)

// 客户端重连预算必须覆盖执行端“宽限期 + 冻结保活期”，否则执行端还留着
// 会话，shim 已经放弃并回落本地，用户看到的就是会话丢失。
func TestResumeWaitBudgetUsesFullExecutorWindow(t *testing.T) {
	t.Setenv("BRIDGE_RESUME_MAX_WAIT_S", "")
	h := &client.Health{SessionResume: true, SessionGraceS: 90, SessionSuspendTTLS: 7200}
	if got, want := resumeWaitBudget(h), 7290*time.Second; got != want {
		t.Fatalf("resumeWaitBudget=%s，期望执行端完整窗口 %s", got, want)
	}

	// 显式配置只能把等待调小；超过执行端窗口的部分没有意义。
	t.Setenv("BRIDGE_RESUME_MAX_WAIT_S", "60")
	if got := resumeWaitBudget(h); got != time.Minute {
		t.Fatalf("显式 60s 未生效: %s", got)
	}
	t.Setenv("BRIDGE_RESUME_MAX_WAIT_S", "99999")
	if got, want := resumeWaitBudget(h), 7290*time.Second; got != want {
		t.Fatalf("超过执行端窗口未被截断: %s，期望 %s", got, want)
	}
}

// 旧执行端不报窗口时保留 10 分钟兜底，不能因为字段为零就疯狂重试。
func TestResumeWaitBudgetFallsBackForLegacyExecutor(t *testing.T) {
	t.Setenv("BRIDGE_RESUME_MAX_WAIT_S", "")
	if got := resumeWaitBudget(nil); got != 10*time.Minute {
		t.Fatalf("旧执行端兜底=%s，期望 10m", got)
	}
	// 只报宽限期（未启用冻结）时，预算就是宽限期。
	h := &client.Health{SessionResume: true, SessionGraceS: 90}
	if got := resumeWaitBudget(h); got != 90*time.Second {
		t.Fatalf("仅宽限期预算=%s，期望 90s", got)
	}
}
