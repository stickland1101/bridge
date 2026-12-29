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
