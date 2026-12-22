package dash

import (
	"testing"

	"github.com/stickland1101/bridge/internal/client"
)

// 失败夹具（先失败）：relay/backends 仍用 legacy 名 agent，执行端 health
// 自报 unicom-win；同一台机器的两个合法拼写不能被判成端口复用。
func TestIdentityVerdictAcceptsBackendAliases(t *testing.T) {
	for _, tc := range []struct{ card, health string }{
		{"agent", "unicom-win"},
		{"unicom", "unicom-win"},
		{"unicom-win", "agent"},
	} {
		name, mismatch := identityVerdict(tc.card, client.Health{Name: tc.health}, true)
		if mismatch {
			t.Fatalf("card=%q health=%q 被判成 identity_mismatch（%q）", tc.card, tc.health, name)
		}
	}
	if _, mismatch := identityVerdict("unicom", client.Health{Name: "colab-a"}, true); !mismatch {
		t.Fatal("不同后端仍必须判 mismatch")
	}
}

// 混用 agent / unicom-win / unicom：同一 URL 或无 URL 时只算一张卡；
// 不同 URL 是两台真实执行端，必须都保留，不能为了“去重”丢一台。
func TestServerGroupKeyCountsAliasesOnce(t *testing.T) {
	sameURL := map[string]bool{}
	for _, n := range []string{"agent", "unicom-win", "unicom"} {
		sameURL[serverGroupKey(n, "http://127.0.0.1:19024")] = true
	}
	if len(sameURL) != 1 {
		t.Fatalf("同一 URL 应只有一组，got %d %v", len(sameURL), sameURL)
	}
	noURL := map[string]bool{}
	for _, n := range []string{"agent", "unicom-win", "unicom"} {
		noURL[serverGroupKey(n, "")] = true
	}
	if len(noURL) != 1 {
		t.Fatalf("无 URL 时按 canonical 身份应只有一组，got %d %v", len(noURL), noURL)
	}
	distinct := map[string]bool{}
	distinct[serverGroupKey("unicom", "http://127.0.0.1:19024")] = true
	distinct[serverGroupKey("unicom", "http://127.0.0.1:19025")] = true
	if len(distinct) != 2 {
		t.Fatalf("不同 URL 是两台执行端，不能被合并，got %d", len(distinct))
	}
}
