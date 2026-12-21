package main

// FI-FIX-20261206 单测（一）：预算账本、冷却租约等待、耗尽后拆除。
//
// 对应修复目标：
//   1. 预算记账区分「尝试次数」与「墙钟」，冷却等待不计入尝试失败；
//   2. migration_exhausted 后连接必须被拆除（不得静默 no-op 在僵尸连接上）。
//
// 证据锚点：2026-12-06 04:31–04:52 conv 3577 故障注入——三条租约都在
// sched 健康冷却（relay i/o timeout，failures 12-15），旧实现 251s 就报
// 「预算耗尽（10m0s）」，之后 resume 在僵尸连接上冻结 711s。

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/sched"
)

// 账本语义：瞬时重试与冷却等待都不占「最多 N 条租约」的名额，墙钟独立记账。
func TestFILedgerSeparatesAttemptsFromWall(t *testing.T) {
	cfg := migrationConfig{total: time.Minute, maxLeases: 3, leaseRetries: 2}
	l := newMigrationLedger(time.Now().Add(-time.Second), cfg)
	if !l.slotsLeft() || !l.canRetry() {
		t.Fatal("新账本应有名额与重试余额")
	}
	// 两次瞬时重试 + 一次冷却等待：一条名额都不该被吃掉。
	l.bumpRetry()
	l.bumpRetry()
	l.bumpCooldown(3 * time.Second)
	if l.attempts != 0 || l.roundUsed != 0 {
		t.Fatalf("瞬时重试/冷却等待不得占用租约名额: %+v", l)
	}
	if l.canRetry() {
		t.Fatalf("重试上限=%d，用满后应拒绝再重试", cfg.leaseRetries)
	}
	l.bumpLease()
	if l.attempts != 1 || l.roundUsed != 1 || !l.slotsLeft() {
		t.Fatalf("占用名额后 attempts/roundUsed 应为 1 且仍有余量: %+v", l)
	}
	txt := l.text()
	for _, want := range []string{"attempts=1(round=1/3)", "retries=2", "cooldown_waits=1", "wall="} {
		if !strings.Contains(txt, want) {
			t.Fatalf("账本文案缺少 %q: %s", want, txt)
		}
	}
	// 重驱只重置本轮名额，全程 attempts 不归零（账不造假）。
	l.resetRound()
	if l.roundUsed != 0 || l.attempts != 1 || l.cooldownWaits != 1 {
		t.Fatalf("resetRound 只该重置本轮名额: %+v", l)
	}
	if l.wallExhausted(time.Now().Add(2*time.Minute)) != true {
		t.Fatal("过了 deadline 应判墙钟耗尽")
	}
}

// coolingRunner 造一个只在健康账本里带冷却的 runner（不碰真实租约/调度）。
func coolingRunner(t *testing.T, cooldown map[string]time.Duration) (*acpRunner, *logRecorder) {
	t.Helper()
	r, _ := testRunner(t, nil)
	r.ctx = context.Background()
	health := map[string]sched.ColabHealth{}
	for name, d := range cooldown {
		health[name] = sched.ColabHealth{CooldownUntil: time.Now().Add(d).Unix(), ConsecutiveFailures: 12}
	}
	r.mgr = &sched.Manager{Colab: &sched.ColabRuntimeState{Health: health}}
	lg := &logRecorder{}
	r.logf = lg.logf
	return r, lg
}

// 冷却中的租约必须「等」，不能当失败烧名额；解冻后要能正常选中。
func TestFICooldownCandidateWaitedNotBurned(t *testing.T) {
	r, lg := coolingRunner(t, map[string]time.Duration{"colab-c": 2 * time.Second})
	target := migrateTargetFixture("colab-c", sched.ColabLease{Status: "active"}, "http://127.0.0.1:1")
	r.admitFn = func(preflight.Options) []preflight.Target { return []preflight.Target{target} }
	ledger := newMigrationLedger(time.Now(), migrationConfig{total: 10 * time.Second, maxLeases: 3, leaseRetries: 3})
	start := time.Now()
	got, ok, why := r.migrationTargetLedger(time.Now().Add(9*time.Second), &migrationTried{}, 50*time.Millisecond, ledger)
	elapsed := time.Since(start)
	if !ok || got.Backend.Name != "colab-c" {
		t.Fatalf("冷却解冻后应选中 colab-c，得到 %+v ok=%v why=%s", got, ok, why)
	}
	if elapsed < 500*time.Millisecond {
		t.Fatalf("应等冷却而不是立刻选中，耗时 %s", elapsed)
	}
	if ledger.cooldownWaits == 0 || ledger.attempts != 0 {
		t.Fatalf("冷却等待应计入 cooldownWaits 且不占名额: %+v", ledger)
	}
	if !lg.has("MIGRATE-COOLDOWN-WAIT") {
		t.Fatalf("应记录 MIGRATE-COOLDOWN-WAIT: %v", lg.lines)
	}
}

// 有健康候选时不许为了冷却中的候选空等：直接选健康的。
func TestFICooldownSkipsToHealthyCandidate(t *testing.T) {
	r, _ := coolingRunner(t, map[string]time.Duration{"colab-cool": 30 * time.Second})
	cool := migrateTargetFixture("colab-cool", sched.ColabLease{Status: "active"}, "http://127.0.0.1:1")
	healthy := migrateTargetFixture("colab-ok", sched.ColabLease{Status: "active"}, "http://127.0.0.1:2")
	r.admitFn = func(preflight.Options) []preflight.Target {
		return []preflight.Target{cool, healthy}
	}
	ledger := newMigrationLedger(time.Now(), migrationConfig{total: 30 * time.Second, maxLeases: 3, leaseRetries: 3})
	start := time.Now()
	got, ok, why := r.migrationTargetLedger(time.Now().Add(20*time.Second), &migrationTried{}, 50*time.Millisecond, ledger)
	if !ok || got.Backend.Name != "colab-ok" {
		t.Fatalf("应跳过冷却候选选健康的 colab-ok，得到 %+v ok=%v why=%s", got, ok, why)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("有健康候选时不该等冷却，耗时 %s", elapsed)
	}
	if ledger.cooldownWaits != 0 {
		t.Fatalf("没等过冷却就不该记 cooldownWaits: %+v", ledger)
	}
}

// 耗尽后必须拆掉目标租约上的同 sid 会话（否则 resume 会落在僵尸连接上）。
func TestFIExhaustionTeardownKillsSession(t *testing.T) {
	var mu sync.Mutex
	var killed []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/v1/sessions/kill" {
			body, _ := io.ReadAll(req.Body)
			mu.Lock()
			killed = append(killed, string(body))
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
			return
		}
		http.Error(w, "no lease here", http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	r, _ := testRunner(t, nil)
	r.logf = (&logRecorder{}).logf
	r.dispatchExternalID = "sid-zombie"
	c := client.New(client.Backend{Name: "colab-z", URL: srv.URL})

	r.teardownExhausted(c, true)
	mu.Lock()
	got := append([]string(nil), killed...)
	mu.Unlock()
	if len(got) != 1 || !strings.Contains(got[0], "sid-zombie") {
		t.Fatalf("应对目标租约 kill 同 sid 会话，实得 %v", got)
	}
	// 未真正尝试过目标（一条租约都没选到）时不许去动源租约的会话。
	r.teardownExhausted(c, false)
	mu.Lock()
	after := len(killed)
	mu.Unlock()
	if after != 1 {
		t.Fatalf("attempted=false 时不该再 kill，实得 %d 次", after)
	}
}
