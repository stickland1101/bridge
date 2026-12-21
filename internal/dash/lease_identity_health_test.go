package dash

import (
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
)

// host 翻转前后同一租约仍是同一张卡：主键不含 host hex。
func TestLeaseIdentityStableAcrossHostFlip(t *testing.T) {
	a := MakeLeaseIdentity("colab", "", "cozzy1141", "colab-a", "lease-12345678-abcd", "aaaa:1111:beef")
	b := MakeLeaseIdentity("colab", "", "cozzy1141", "colab-a", "lease-12345678-abcd", "bbbb:2222:cafe")
	if a.Key() != b.Key() {
		t.Fatalf("host 翻转不应改变身份主键: %q vs %q", a.Key(), b.Key())
	}
	if a.Key() != "colab//cozzy1141/lease-12" {
		t.Fatalf("主键格式 = %q", a.Key())
	}
	if a.HostHex == b.HostHex || strings.Contains(a.Key(), a.HostHex) {
		t.Fatalf("host hex 只能做副标，不能进主键: %q", a.Key())
	}
	if a.AliasFallback {
		t.Fatalf("有账号别名时不应标回退")
	}
	// 拿不到账号别名时按约定回退到 backend 名 + 短 id，且标出回退。
	f := MakeLeaseIdentity("colab", "", "", "colab-a", "lease-12345678", "")
	if !f.AliasFallback || f.AccountAlias != "colab-a" || f.LeaseIDShort != "lease-12" {
		t.Fatalf("账号别名回退不对: %+v", f)
	}
	if f.Key() != "colab//colab-a/lease-12" {
		t.Fatalf("回退主键 = %q", f.Key())
	}
}

// 旧探活迟到必须丢弃，不把新画像回退成旧值。
func TestOldProbeSequenceDiscarded(t *testing.T) {
	c := &Collector{}
	gen := uint64(7)
	at := time.Now()
	if applied, _, _, fresh := c.rememberProfileVersioned("colab-a", client.Health{OK: true, Sessions: 5}, at, gen, 10); !applied || !fresh {
		t.Fatalf("首条探活应落地: applied=%v fresh=%v", applied, fresh)
	}
	if applied, _, _, _ := c.rememberProfileVersioned("colab-a", client.Health{OK: true, Sessions: 99}, at.Add(time.Second), gen, 6); applied {
		t.Fatalf("旧序号 6 迟到应被丢弃")
	}
	prof, _, ok := c.cachedProfile("colab-a")
	if !ok || prof.Sessions != 5 {
		t.Fatalf("旧探活不能覆盖新画像: %+v ok=%v", prof, ok)
	}
	// 同一代次更大序号正常前进；新一代次重置序号。
	if applied, _, _, _ := c.rememberProfileVersioned("colab-a", client.Health{OK: true, Sessions: 8}, at.Add(2*time.Second), gen, 11); !applied {
		t.Fatalf("新序号应落地")
	}
	prof, _, _ = c.cachedProfile("colab-a")
	if prof.Sessions != 8 {
		t.Fatalf("画像未前进: %+v", prof)
	}
	if applied, _, _, _ := c.rememberProfileVersioned("colab-a", client.Health{OK: true, Sessions: 2}, at.Add(3*time.Second), gen+1, 1); !applied {
		t.Fatalf("新代次应落地")
	}
	prof, _, _ = c.cachedProfile("colab-a")
	if prof.Sessions != 2 {
		t.Fatalf("新代次画像不对: %+v", prof)
	}
}

// 一次 503/超时留失效凭据，直到失效之后发起的成功探活落地才清除；
// 期间 dash 显示待确认，旧绿值不能冒充在线。
func TestInvalidationCredentialSurvivesUntilFreshSuccess(t *testing.T) {
	var h HealthLedger
	now := time.Now()
	key := "colab//cozzy1141/l-1"
	if !h.Observe(key, HealthExecutorDialin, 1, 1, true, now.Add(-3*time.Second), "") {
		t.Fatal("拨入成功应落地")
	}
	d := h.Derive(key, now, 90*time.Second)
	if !d.Online || d.Source != HealthExecutorDialin {
		t.Fatalf("拨入优先级最高: %+v", d)
	}
	// 拨入源自己超时：三源都不可信 → Unknown，不显示故障。
	h.Observe(key, HealthExecutorDialin, 1, 2, false, now, "timeout")
	d = h.Derive(key, now, 90*time.Second)
	if d.Online || !d.Unknown || !d.Pending {
		t.Fatalf("失效后应待确认而非故障/绿: %+v", d)
	}
	// 失效之前发起的成功探活（时间戳更早）即使序号更大，也不能清凭据。
	h.Observe(key, HealthExecutorDialin, 1, 3, true, now.Add(-2*time.Second), "")
	d = h.Derive(key, now, 90*time.Second)
	if d.Online || !d.Pending {
		t.Fatalf("旧成功不能清失效凭据: %+v", d)
	}
	// 严格晚于失效时间的成功才清除。
	h.Observe(key, HealthExecutorDialin, 1, 4, true, now.Add(time.Second), "")
	d = h.Derive(key, now.Add(2*time.Second), 90*time.Second)
	if !d.Online || d.Pending || d.Source != HealthExecutorDialin {
		t.Fatalf("新成功应清凭据并恢复在线: %+v", d)
	}
}

// 一次 relay 503 不把全部后端标红：失效凭据按后端 key 隔离。
func TestSingleRelay503DoesNotMarkAllBackends(t *testing.T) {
	var h HealthLedger
	now := time.Now()
	for _, name := range []string{"colab-a", "colab-b", "colab-c"} {
		h.Observe(name, HealthLeaseProbe, 1, 1, true, now.Add(-time.Second), "")
	}
	h.Invalidate("colab-a", now, "http 503")
	for _, name := range []string{"colab-b", "colab-c"} {
		d := h.Derive(name, now, 90*time.Second)
		if !d.Online || d.Pending || d.Unknown {
			t.Fatalf("%s 不应被别的后端 503 影响: %+v", name, d)
		}
	}
	d := h.Derive("colab-a", now, 90*time.Second)
	if !d.Pending {
		t.Fatalf("colab-a 应标待确认: %+v", d)
	}
	if d.Source == HealthRelayView {
		t.Fatalf("失效的 relay_view 不应被派生为在线来源: %+v", d)
	}
}

// 503 空态不是故障：卡片保留上次画像，StateText 说"未挂载"，标待确认。
func Test503EmptyStateKeepsProfileAndMarksPending(t *testing.T) {
	c := &Collector{}
	card := &Backend{Name: "colab-a", IdentityKey: "colab//primary/l-a", Kind: "colab", State: "online"}
	now := time.Now()
	c.rememberProfileVersioned(card.Name, client.Health{OK: true, Sessions: 7, Load1: 1.25}, now.Add(-time.Second), 1, 1)
	card.Sessions, card.Load1 = 7, 1.25
	c.applyHealthVersioned(card, client.Health{
		OK: false, StatusCode: 503, Failure: client.FailHTTP, ErrText: "relay 503",
	}, 1, 2)
	if card.State != "unmounted" || !strings.Contains(card.StateText, "未挂载") {
		t.Fatalf("503 空态应是未挂载而不是故障: state=%q text=%q", card.State, card.StateText)
	}
	if !card.HealthPending {
		t.Fatal("503 后应标待确认")
	}
	if card.Sessions != 7 || card.Load1 != 1.25 {
		t.Fatalf("503 后应保留上次画像: %+v", card)
	}
	if _, code := c.probeInvalidated(card.Name); code != "http 503" {
		t.Fatalf("应留下失效凭据: %q", code)
	}
	// 失效之后的成功探活清凭据，卡片恢复在线。
	c.applyHealthVersioned(card, client.Health{OK: true, Sessions: 9}, 1, 3)
	if _, code := c.probeInvalidated(card.Name); code != "" {
		t.Fatalf("成功探活应清凭据: %q", code)
	}
	if card.State != "online" || card.Sessions != 9 || card.HealthPending {
		t.Fatalf("恢复后的卡片不对: %+v", card)
	}
}

// 无历史画像时一次 503 不应制造假的"保鲜"数值。
func Test503WithoutHistoryDoesNotFakeProfileAge(t *testing.T) {
	c := &Collector{}
	card := &Backend{Name: "colab-a", IdentityKey: "colab//primary/l-a", Kind: "colab"}
	c.applyHealthVersioned(card, client.Health{OK: false, StatusCode: 503, Failure: client.FailHTTP}, 1, 1)
	if card.ProfileStale || card.ProfileAgeS != 0 {
		t.Fatalf("无历史画像不应标保鲜: %+v", card)
	}
}
