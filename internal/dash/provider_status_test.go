package dash

// plug-ui discovery 单测：fixture provider（测试数据里出现的名字不在生产代码里）。
// 核心断言：从未在代码中出现过的 provider 仅靠一份 status JSON 就能被发现、
// 成卡、成池/成居民区；删文件即消失（load 返回空）。

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeProviderStatus(t *testing.T, dir, file, body string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

const fixtureAcmeResident = `{
  "provider": "acme",
  "kind": "resident",
  "updated_at": 1765000000,
  "backends": [{
    "name": "acme-a", "state": "healthy", "health_ok": true,
    "load": 0.42, "mem_pct": 37.5,
    "sessions": {"active": 3, "max": 8},
    "lease": null,
    "balance": {"amount": 12.30, "currency": "USD", "runway_h": 50},
    "region": "ap-northeast", "size": "2c4g", "instance_id": "i-acme-001",
    "priority": 5
  }],
  "events": [
    {"ts": 1764999900, "event": "onboard", "backend": "acme-a", "detail": "fixture onboard"},
    {"ts": 1764999950, "event": "register", "backend": "acme-a", "detail": "registered"}
  ]
}`

const fixtureZetaLeased = `{
  "provider": "zeta",
  "kind": "leased",
  "updated_at": 1765000000,
  "backends": [{
    "name": "zeta-a", "state": "healthy", "health_ok": true,
    "load": 1.25, "mem_pct": 61,
    "sessions": {"active": 2, "max": 4},
    "lease": {"role": "warm", "remaining_s": 1800, "expires_at": 1765001800},
    "balance": null
  }],
  "events": [{"ts": 1764999800, "event": "drain", "backend": "zeta-a", "detail": "draining for rotation"}]
}`

func TestLoadProviderStatusesDiscoversFixture(t *testing.T) {
	dir := t.TempDir()
	writeProviderStatus(t, dir, "acme.json", fixtureAcmeResident)
	writeProviderStatus(t, dir, "zeta.json", fixtureZetaLeased)
	writeProviderStatus(t, dir, "broken.json", `{not json`)

	got := loadProviderStatuses(dir)
	if len(got) != 2 {
		t.Fatalf("应发现 2 个 provider（坏文件跳过），得到 %d: %+v", len(got), got)
	}
	byProvider := map[string]ProviderStatus{}
	for _, st := range got {
		byProvider[st.Provider] = st
	}
	acme, ok := byProvider["acme"]
	if !ok || acme.Kind != "resident" || len(acme.Backends) != 1 {
		t.Fatalf("acme 发现异常: %+v", acme)
	}
	b := acme.Backends[0]
	if b.Balance == nil || b.Balance.Amount != 12.30 || b.Balance.RunwayH != 50 || b.Region != "ap-northeast" || b.Size != "2c4g" || b.InstanceID != "i-acme-001" {
		t.Fatalf("acme backend 契约字段丢失: %+v", b)
	}
	if z := byProvider["zeta"]; z.Kind != "leased" || z.Backends[0].Lease == nil || z.Backends[0].Lease.Role != "warm" {
		t.Fatalf("zeta leased 解析异常: %+v", z)
	}

	// offboard = 删除文件 → 发现结果里消失（随摘随消失）。
	if err := os.Remove(filepath.Join(dir, "acme.json")); err != nil {
		t.Fatal(err)
	}
	got = loadProviderStatuses(dir)
	if len(got) != 1 || got[0].Provider != "zeta" {
		t.Fatalf("删文件后 acme 应消失，得到 %+v", got)
	}
	if got := loadProviderStatuses(filepath.Join(dir, "missing")); got != nil {
		t.Fatalf("目录缺失应返回 nil，得到 %+v", got)
	}
	if got := loadProviderStatuses(""); got != nil {
		t.Fatalf("空目录应返回 nil，得到 %+v", got)
	}
}

func TestProviderCardsFromDiscovery(t *testing.T) {
	dir := t.TempDir()
	writeProviderStatus(t, dir, "acme.json", fixtureAcmeResident)
	writeProviderStatus(t, dir, "zeta.json", fixtureZetaLeased)
	statuses := loadProviderStatuses(dir)
	now := time.Unix(1765000000, 0)
	cards := providerCards(statuses, nil, now)
	if len(cards) != 2 {
		t.Fatalf("应生成 2 张卡，得到 %d", len(cards))
	}
	// priority 降序在前：acme priority=5 应排第一。
	if cards[0].Name != "acme-a" || cards[0].Priority != 5 {
		t.Fatalf("排序首位应为 acme-a(priority=5)，得到 %+v", cards[0])
	}
	acme := cards[0]
	if acme.Kind != "provider" || acme.Provider != "acme" || acme.ProviderKind != "resident" || !acme.OK {
		t.Fatalf("acme 卡片归属异常: %+v", acme)
	}
	if acme.Balance == nil || acme.Balance.Amount != 12.30 || acme.Balance.RunwayH != 50 {
		t.Fatalf("acme 卡片余额丢失: %+v", acme.Balance)
	}
	if acme.Sessions != 3 || acme.MaxSessions != 8 || acme.MemPct != 37.5 || acme.Load1 != 0.42 {
		t.Fatalf("acme 画像异常: %+v", acme)
	}
	zeta := cards[1]
	if zeta.ProviderKind != "leased" || zeta.RoleBadge != "warm" || zeta.RemainingS != 1800 {
		t.Fatalf("zeta 租约倒计时/role 异常: %+v", zeta)
	}
}

func TestProviderSupplySourcesSplitResidentLeased(t *testing.T) {
	dir := t.TempDir()
	writeProviderStatus(t, dir, "acme.json", fixtureAcmeResident)
	writeProviderStatus(t, dir, "zeta.json", fixtureZetaLeased)
	leased, residents := providerSupplySources(loadProviderStatuses(dir))
	if len(leased) != 1 || leased[0].Key != "zeta" || leased[0].Serviceable != 1 {
		t.Fatalf("leased 源异常: %+v", leased)
	}
	if len(residents) != 1 || residents[0].Key != "acme" || residents[0].Kind != "resident" || residents[0].Serviceable != 1 {
		t.Fatalf("resident 源异常: %+v", residents)
	}
}

func TestCollectThreePoolDiscoversProviderSources(t *testing.T) {
	dir := t.TempDir()
	writeProviderStatus(t, dir, "acme.json", fixtureAcmeResident)
	writeProviderStatus(t, dir, "zeta.json", fixtureZetaLeased)
	cfg := Config{ProviderStatusDir: dir}
	st := collectThreePool(cfg, filepath.Join(dir, "missing-policy.json"), nil)
	var hasLeased, hasResident bool
	for _, s := range st.Sources {
		if s.Key == "zeta" && s.Kind == "leased" && s.Provider == "zeta" {
			hasLeased = true
		}
	}
	for _, s := range st.Residents {
		if s.Key == "acme" && s.Kind == "resident" {
			hasResident = true
		}
	}
	if !hasLeased {
		t.Fatalf("Sources 应含 discovery leased 源 zeta，得到 %+v", st.Sources)
	}
	if !hasResident {
		t.Fatalf("Residents 应含 acme，得到 %+v", st.Residents)
	}
	if st.Gate.FloorPool == "" {
		t.Fatalf("FloorPool 应由数据给出（第一供给源），gate=%+v", st.Gate)
	}
	// zeta 的租约明细行应进入统一明细表（source=zeta）。
	found := false
	for _, l := range st.Leases {
		if l.Source == "zeta" && l.Backend == "zeta-a" && l.Role == "warm" {
			found = true
		}
	}
	if !found {
		t.Fatalf("明细应含 zeta 租约行，得到 %+v", st.Leases)
	}
}

func TestKnownProviderMapsFromDiscovery(t *testing.T) {
	dir := t.TempDir()
	writeProviderStatus(t, dir, "acme.json", fixtureAcmeResident)
	byBackend, kindBy, providers := knownProviderMaps(loadProviderStatuses(dir), nil)
	if byBackend["acme-a"] != "acme" || kindBy["acme"] != "resident" || len(providers) != 1 || providers[0] != "acme" {
		t.Fatalf("known maps 异常: byBackend=%v kind=%v providers=%v", byBackend, kindBy, providers)
	}
}
