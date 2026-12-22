package router

import "testing"

// -backend / Only 是命名消费面：legacy agent 必须能过滤到 unicom-win，
// 且不同后端不能被别名放行。
func TestOnlyMatchesBackendAliases(t *testing.T) {
	for _, want := range []string{"agent", "unicom", "unicom-win", "UNICOM-WIN"} {
		if !onlyMatches([]string{want}, "unicom-win") {
			t.Fatalf("onlyMatches(%q, unicom-win) = false", want)
		}
	}
	if onlyMatches([]string{"agent"}, "colab-a") {
		t.Fatal("agent 别名不能匹配 colab-a")
	}
	if !onlyMatches(nil, "anything") {
		t.Fatal("空 Only 必须全放行")
	}
}
