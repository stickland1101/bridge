package credbroker

import (
	"strings"
	"testing"
	"time"
)

func TestPushScopeDenialNamesAllowedPrefixesAndTaskBranch(t *testing.T) {
	now := time.Now()
	cap := &Capability{
		Repo: "acme/demo", Lane: "wip-early-push-20261221",
		Status: StatusActive, ExpiresAt: now.Add(time.Hour), MaxExpiresAt: now.Add(2 * time.Hour),
		Grants: []Grant{{
			Entry: "git/test", Ops: []string{OpPush},
			RefAllow: []string{"refs/heads/fix/*", "refs/heads/feat/*"},
		}},
	}
	d := cap.Authorize(now, "git/test", "acme/demo", OpPush, "refs/heads/report/naked")
	if d == nil || d.Code != CodeScopeExceeded {
		t.Fatalf("denial = %+v, want scope-exceeded", d)
	}
	for _, want := range []string{
		"refs/heads/fix/*", "refs/heads/feat/*",
		"refs/heads/fix/wip-early-push-20261221",
		"refs/heads/fix/wip-early-push-20261221-wip",
	} {
		if !strings.Contains(d.Hint, want) {
			t.Fatalf("hint %q 缺 %q", d.Hint, want)
		}
	}
	if strings.Contains(d.Hint, "report/") {
		t.Fatalf("hint 不应把 report/ 说成可用: %q", d.Hint)
	}

	// lane 本身已是任务支：提示原样给出它；feat-only 策略则给 feat 前缀。
	cap.Lane = "fix/already-a-branch"
	if d := cap.Authorize(now, "git/test", "acme/demo", OpPush, "refs/heads/report/x"); d == nil ||
		!strings.Contains(d.Hint, "your task branch should be refs/heads/fix/already-a-branch") {
		t.Fatalf("hint = %+v", d)
	}
	cap.Lane = "lane-2"
	cap.Grants[0].RefAllow = []string{"refs/heads/feat/*"}
	if d := cap.Authorize(now, "git/test", "acme/demo", OpPush, "refs/heads/fix/x"); d == nil ||
		!strings.Contains(d.Hint, "your task branch should be refs/heads/feat/lane-2") {
		t.Fatalf("hint = %+v", d)
	}
}

func TestDefaultLaneRefAllowNeverAddsReport(t *testing.T) {
	for _, pat := range defaultLaneRefAllow {
		if strings.Contains(pat, "report") {
			t.Fatalf("defaultLaneRefAllow 不应包含 report: %v", defaultLaneRefAllow)
		}
	}
}
