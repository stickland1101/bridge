package sessionguard

import (
	"strings"
	"testing"
)

func TestRedact(t *testing.T) {
	out := Redact("api_key=abc123 Authorization: Bearer xyz789 password=hunter2 ok")
	for _, leak := range []string{"abc123", "xyz789", "hunter2"} {
		if strings.Contains(out, leak) {
			t.Fatalf("leak %s in %s", leak, out)
		}
	}
}
func TestWIP(t *testing.T) {
	if !ShouldWIPPush(5, 5, 0, 30) || !ShouldWIPPush(1, 5, 30, 30) || ShouldWIPPush(0, 5, 99, 30) {
		t.Fatal("wip")
	}
}
func TestWatchdog(t *testing.T) {
	if !WatchdogTimeout(61, 60) || WatchdogTimeout(60, 60) {
		t.Fatal("watchdog")
	}
}
func TestBoundaries(t *testing.T) {
	if ShouldWIPPush(4, 5, 29, 30) || ShouldWIPPush(1, 0, 30, 0) || !ShouldWIPPush(5, 5, 0, 0) || !ShouldWIPPush(1, 0, 30, 30) {
		t.Fatal("wip boundary")
	}
	if WatchdogTimeout(10, 0) || WatchdogTimeout(59, 60) || !WatchdogTimeout(61, 60) {
		t.Fatal("watchdog boundary")
	}
	if Redact("token: abc secret=def cookie=ghi") == "token: abc secret=def cookie=ghi" {
		t.Fatal("redact variants")
	}
}
