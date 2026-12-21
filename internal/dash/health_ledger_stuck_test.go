package dash

// 2026-12-11 台账卡离线复现/回归测试。
//
// 诊断分三层：
//  1. 画像缓存按 (generation, sequence) 拒绝同序号迟到结果；
//  2. 台账 Observe 的失效凭据只能被"严格晚于失效时间 + 序号前进"的成功清掉；
//  3. 两者组合：租约 Updated（秒级）不变时，一次 503 后的成功探活能否恢复在线。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/sched"
)

// 第 1 层：同代同 seq 的成功必须被画像缓存丢弃（版本门本身是对的，
// 错的是调用方把秒级 Updated 当 seq）。
func TestDiagProfileGateDropsSameUpdatedSequence(t *testing.T) {
	c := &Collector{}
	const updated = int64(1765463580) // 租约文件未变化，秒级 Updated 恒定
	gen := uint64(3)
	seq := uint64(updated)
	at := time.Now()
	if applied, _, _, _ := c.rememberProfileVersioned("colab-i", client.Health{
		OK: false, StatusCode: http.StatusServiceUnavailable, Failure: client.FailHTTP,
	}, at, gen, seq); !applied {
		t.Fatal("503 应落下失效凭据")
	}
	applied, prof, _, fresh := c.rememberProfileVersioned("colab-i", client.Health{
		OK: true, Sessions: 12,
	}, at.Add(time.Millisecond), gen, seq)
	if applied || fresh || prof.Sessions != 0 {
		t.Fatalf("同代同 seq 的成功应被丢弃: applied=%v fresh=%v prof=%+v", applied, fresh, prof)
	}
	if _, code := c.probeInvalidated("colab-i"); code == "" {
		t.Fatal("成功被丢后失效凭据仍在")
	}
}

// 第 2 层：台账自身的序号门与清凭据规则。
func TestDiagLedgerSequenceAndStrictlyLaterSuccess(t *testing.T) {
	var h HealthLedger
	key := "colab-i"
	at := time.Now().Add(-5 * time.Second)
	if !h.Observe(key, HealthLeaseProbe, 0, 1, true, at, "") {
		t.Fatal("首条成功应落地")
	}
	if h.Observe(key, HealthLeaseProbe, 0, 1, false, at.Add(time.Second), "http 503") {
		t.Fatal("同序号失败应被台账丢掉（失败也要推进序号）")
	}
	if !h.Observe(key, HealthLeaseProbe, 0, 2, false, at.Add(time.Second), "http 503") {
		t.Fatal("序号前进的失败应落地")
	}
	if !h.Observe(key, HealthLeaseProbe, 0, 3, true, at.Add(2*time.Second), "") {
		t.Fatal("序号前进的成功应落地")
	}
	d := h.Derive(key, at.Add(3*time.Second), 90*time.Second)
	if !d.Online || d.Source != HealthLeaseProbe || d.Pending {
		t.Fatalf("严格晚于失效时间的成功应清凭据并恢复在线: %+v", d)
	}
}

// 第 3 层（核心复现）：真实 collectColabCards 路径，租约 Updated 保持不变。
// 修复前第二次成功探活被画像缓存丢弃，Derive 仍 Pending/离线；修复后应在
// 新鲜窗口内恢复 Online。
func TestDiag503ThenSuccessWithUnchangedUpdatedRecovers(t *testing.T) {
	srv, up := newSwitchableHealthServer(t, 1.5, 5, 12)
	updated := time.Now().Add(-30 * time.Second).Unix()
	const gen = int64(7)
	st := &SchedState{Colab: &ColabState{
		Leases: []sched.ColabLease{{
			Backend: "colab-i", Account: "cozzy1180", ID: "lease-i",
			Status: "active", Role: "active", Updated: updated, Generation: gen,
			ExpiresAt: time.Now().Add(time.Hour).Unix(),
		}},
	}}
	c := &Collector{cfg: Config{LeaseURL: func(sched.ColabLease) string { return srv.URL }}}
	collect := func() Backend {
		cards, _ := c.collectColabCards(context.Background(), st, nil, nil)
		if len(cards) != 1 {
			t.Fatalf("应有 1 张卡，得到 %d", len(cards))
		}
		d := c.deriveCardHealth(&cards[0], time.Now())
		cards[0].Online, cards[0].OnlineSource = d.Online, string(d.Source)
		cards[0].HealthPending = d.Pending || cards[0].HealthPending
		return cards[0]
	}
	first := collect()
	if !first.OK || !first.Online {
		t.Fatalf("首轮应健康在线: %+v", first)
	}
	// 租约文件在翻转窗口推进过一次 Updated，让 503 真正落到画像缓存；
	// 之后 Updated 保持不变（真实故障里租约文件不会随每次探活刷新）。
	st.Colab.Leases[0].Updated = updated + 1
	up.Store(false)
	down := collect()
	if down.Online || !down.HealthPending {
		t.Fatalf("503 后应待确认: %+v", down)
	}
	up.Store(true)
	recovered := collect()
	if !recovered.OK || !recovered.Online {
		t.Fatalf("503→成功（Updated 不变）应恢复在线: %+v", recovered)
	}
	if recovered.HealthPending || recovered.OnlineSource != string(HealthLeaseProbe) {
		t.Fatalf("恢复后来源/待确认标记不对: %+v", recovered)
	}
}

// 隧道翻转演练：REGISTER-REPLACED / STREAM-DROP 式抖动（交替 503 与 200）。
// 每轮失败后都要在新鲜窗口内恢复 Online，且 relay_view 的失效凭据不能
// 靠旧的 FailedAt 序号把监听态永久压住。
func TestTunnelFlipRecoversWithinFreshWindow(t *testing.T) {
	srv, up := newSwitchableHealthServer(t, 1.0, 4, 10)
	const key = "colab//cozzy1180/lease-i"
	st := &SchedState{Colab: &ColabState{
		Leases: []sched.ColabLease{{
			Backend: "colab-i", Account: "cozzy1180", ID: "lease-i",
			Status: "active", Role: "active",
			Updated: time.Now().Add(-time.Minute).Unix(), Generation: 7,
			ExpiresAt: time.Now().Add(time.Hour).Unix(),
		}},
	}}
	failedAt := time.Now().Unix() - 120 // 上次绑端口事故时间，抖动手数轮不变
	relayFor := func(listen bool) *RelayState {
		return &RelayState{Reported: true, Groups: []RelayGroup{{
			ID: "18881", BackendStates: []RelayBackendState{{
				Name: "colab-i", Addr: "127.0.0.1:19017", Listen: listen,
				FailedAt: failedAt,
			}},
		}}}
	}
	c := &Collector{cfg: Config{LeaseURL: func(sched.ColabLease) string { return srv.URL }}}
	round := func(healthy bool, invalidate bool) HealthDerivation {
		up.Store(healthy)
		relay := relayFor(healthy)
		cards, _ := c.collectColabCards(context.Background(), st, nil, relay)
		if len(cards) != 1 {
			t.Fatalf("应有 1 张卡，得到 %d", len(cards))
		}
		if invalidate {
			// REGISTER-REPLACED 事件：外部直接打一条 relay_view 失效凭据。
			c.health.Invalidate(cards[0].IdentityKeyOrName(), time.Now(), "register-replaced")
		}
		return c.deriveCardHealth(&cards[0], time.Now())
	}

	for i := 0; i < 3; i++ {
		if d := round(true, false); !d.Online || d.Pending {
			t.Fatalf("第 %d 轮健康态应在线: %+v", i, d)
		}
		if d := round(false, false); d.Online {
			t.Fatalf("第 %d 轮 STREAM-DROP 不应在线: %+v", i, d)
		}
		d := round(true, false)
		if i == 1 {
			// 中间一轮叠加 REGISTER-REPLACED 事件，下一轮 relay 轮询
			// 仍看到 Listen=true，新鲜成功观察须把这条凭据清掉。
			c.health.Invalidate(key, time.Now(), "register-replaced")
			d = round(true, false)
		}
		if !d.Online || d.Pending {
			t.Fatalf("第 %d 轮翻转后应在新鲜窗口内恢复在线: %+v", i, d)
		}
	}
}

// 三源派生优先级：executor_dialin > lease_probe > relay_view；
// 高优先级源失效时低优先级源仍可给出 Online。
func TestHealthSourcePriorityAndInvalidatedHighSource(t *testing.T) {
	var h HealthLedger
	key := "colab-i"
	now := time.Now()
	h.Observe(key, HealthRelayView, 0, 1, true, now.Add(-3*time.Second), "")
	h.Observe(key, HealthLeaseProbe, 0, 1, true, now.Add(-2*time.Second), "")
	h.Observe(key, HealthExecutorDialin, 1, 1, true, now.Add(-time.Second), "")
	if d := h.Derive(key, now, healthFreshWindow); !d.Online || d.Source != HealthExecutorDialin {
		t.Fatalf("最高优先级应为 executor_dialin: %+v", d)
	}
	h.Observe(key, HealthExecutorDialin, 1, 2, false, now, "timeout")
	if d := h.Derive(key, now, healthFreshWindow); !d.Online || d.Source != HealthLeaseProbe || !d.Pending {
		t.Fatalf("拨入失效后应回落到 lease_probe: %+v", d)
	}
	h.Observe(key, HealthLeaseProbe, 0, 2, false, now, "http 503")
	if d := h.Derive(key, now, healthFreshWindow); !d.Online || d.Source != HealthRelayView || !d.Pending {
		t.Fatalf("探活失效后应回落到 relay_view: %+v", d)
	}
}

// 失效凭据超过新鲜窗口即过期：不永久压住派生，旧绿值也不会冒充新值；
// 下一轮成功探活（即使时间戳不严格晚于失效时间）也能清掉它。
func TestInvalidationCredentialExpiresAfterFreshWindow(t *testing.T) {
	var h HealthLedger
	key := "colab-i"
	now := time.Now()
	h.Observe(key, HealthRelayView, 0, 1, true, now.Add(-3*time.Minute), "")
	h.Invalidate(key, now.Add(-2*time.Minute), "http 503")
	d := h.Derive(key, now, healthFreshWindow)
	if d.Pending || d.Online {
		t.Fatalf("过期凭据不应 Pending，旧绿值也不能冒充在线: %+v", d)
	}
	// relay 每 15s 上报一次，秒级时间可能落在失效同一秒；凭据已过期，
	// 成功观察仍须把它清掉并重新给出新鲜在线态。
	if !h.Observe(key, HealthRelayView, 0, 2, true, now.Add(-time.Minute), "") {
		t.Fatal("成功观察应落地")
	}
	d = h.Derive(key, now, healthFreshWindow)
	if !d.Online || d.Source != HealthRelayView || d.Pending {
		t.Fatalf("过期凭据被清后应恢复在线: %+v", d)
	}
}

// 台账可见性：/api/dash/health-ledger 必须暴露三源证据，并在失效后反映 Pending。
func TestHealthLedgerDebugEndpointShowsPending(t *testing.T) {
	c := &Collector{}
	key := "colab//cozzy1180/lease-i"
	now := time.Now()
	c.health.Observe(key, HealthLeaseProbe, 0, 1, true, now.Add(-time.Second), "")
	c.health.Invalidate(key, now, "http 503")

	rec := httptest.NewRecorder()
	c.Handler("").ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/dash/health-ledger", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		OK       bool `json:"ok"`
		Backends map[string]struct {
			Pending bool `json:"pending"`
			Sources []struct {
				Source        string `json:"source"`
				OK            bool   `json:"ok"`
				Sequence      uint64 `json:"sequence"`
				InvalidatedAt int64  `json:"invalidated_at"`
				Code          string `json:"invalidation_code"`
				LastSeenAt    int64  `json:"last_seen_at"`
			} `json:"sources"`
		} `json:"backends"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("接口返回不是合法 JSON: %v; body=%s", err, rec.Body.String())
	}
	if !body.OK {
		t.Fatalf("接口 ok=false: %s", rec.Body.String())
	}
	b, ok := body.Backends[key]
	if !ok {
		t.Fatalf("接口缺少后端 %q: %s", key, rec.Body.String())
	}
	if !b.Pending {
		t.Fatalf("失效凭据出现后接口应反映 Pending: %s", rec.Body.String())
	}
	if len(b.Sources) != len(healthSourcePriority) {
		t.Fatalf("接口应给出三源证据: %s", rec.Body.String())
	}
	found := false
	for _, s := range b.Sources {
		if s.Source == string(HealthRelayView) && s.InvalidatedAt > 0 && s.Code == "http 503" {
			found = true
		}
	}
	if !found {
		t.Fatalf("接口未反映 relay_view 失效凭据/失效码: %s", rec.Body.String())
	}
}
