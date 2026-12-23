package sched

import (
	"strings"
	"testing"
)

func TestRankDynamicResidentBeatsNearExpiryLease(t *testing.T) {
	inputs := []DynamicInput{
		{
			Index: 0, Name: "colab", Source: "colab", CPUCores: 4,
			MemTotalMB: 12288, MemAvailMB: 9216, Load1: 0.4,
			Sessions: 1, MaxSessions: 4, UptimeS: 1800,
			LeaseRemainingS: 300, SpawnSuccess: -1,
		},
		{
			Index: 1, Name: "unicom", Source: DynamicSourceResident, CPUCores: 4,
			MemTotalMB: 8192, MemAvailMB: 4713, Load1: 0.35,
			Sessions: 1, MaxSessions: 8, UptimeS: 39 * 3600, SpawnSuccess: -1,
		},
	}
	got := RankDynamic(inputs, 1000)
	if got[0].Input.Name != "unicom" {
		t.Fatalf("常驻稳定执行端应排在临期租约前，实际 %v", DynamicNames(got))
	}
	var colab *DynamicDecision
	for i := range got {
		if got[i].Input.Name == "colab" {
			colab = &got[i]
		}
	}
	if colab == nil {
		t.Fatal("临期租约被排除了；动态只应降权不排除")
	}
	if !strings.Contains(strings.Join(colab.Downweight, ","), "lease_near_expiry") {
		t.Fatalf("临期租约应带 lease_near_expiry 降权原因，实际 %v", colab.Downweight)
	}
}

func TestRankDynamicUnknownDownweightsNotExcludes(t *testing.T) {
	got := RankDynamic([]DynamicInput{{Index: 0, Name: "mystery", SpawnSuccess: -1}}, 1000)
	if len(got) != 1 || got[0].Input.Name != "mystery" {
		t.Fatalf("缺字段的候选不能被排除：%v", DynamicNames(got))
	}
	unknown := strings.Join(got[0].Unknown, ",")
	for _, want := range []string{"mem_avail", "cpu", "slots", "uptime", "spawn_success"} {
		if !strings.Contains(unknown, want) {
			t.Fatalf("unknown 缺 %s：%s", want, unknown)
		}
	}
	if got[0].UnknownPen >= 0 {
		t.Fatalf("UNKNOWN 应降权（负分），实际 %.3f", got[0].UnknownPen)
	}
}

func TestRankDynamicZeroSlotsMeansUnlimited(t *testing.T) {
	// max_sessions=0 且 free_sessions=0：0=不限，不能因为没上限就判满/设帽。
	got := RankDynamic([]DynamicInput{{
		Index: 0, Name: "uncapped", Source: DynamicSourceResident, CPUCores: 2,
		MemAvailMB: 2048, Load1: 0.1, MaxSessions: 0, FreeSessions: 0, SpawnSuccess: -1,
	}}, 1000)
	if len(got) != 1 {
		t.Fatalf("0=不限的候选应保留，实际 %v", DynamicNames(got))
	}
	if !strings.Contains(strings.Join(got[0].Unknown, ","), "slots") {
		t.Fatalf("没报槽位上限应标 UNKNOWN(slots)，实际 %v", got[0].Unknown)
	}
}

func TestDynamicEnabledEnvEscape(t *testing.T) {
	on := true
	rp := RoutingPolicy{Dynamic: &on}
	t.Setenv("BRIDGE_ROUTING_DYNAMIC", "0")
	if rp.DynamicEnabled() {
		t.Fatal("env=0 必须覆盖配置为关闭（逃生开关）")
	}
	t.Setenv("BRIDGE_ROUTING_DYNAMIC", "1")
	off := false
	rp.Dynamic = &off
	if !rp.DynamicEnabled() {
		t.Fatal("env=1 必须覆盖配置为开启")
	}
	t.Setenv("BRIDGE_ROUTING_DYNAMIC", "")
	if rp.DynamicEnabled() {
		t.Fatal("env 空串不覆盖配置，配置 false 应为 false")
	}
}

// InstaBox must enter the dynamic candidate set as a TTL lease: near-expiry
// downweight applies, and it is never excluded from the ranking.
func TestInstaBoxDynamicSourceIsLeasedCandidate(t *testing.T) {
	if got := DynamicSource("leased", "instabox"); got != DynamicSourceInstaBox {
		t.Fatalf("DynamicSource(leased, instabox) = %q, want %q", got, DynamicSourceInstaBox)
	}
	if !IsLeasedDynamicSource(DynamicSourceInstaBox) {
		t.Fatal("instabox must be a leased dynamic source")
	}
	got := RankDynamic([]DynamicInput{{
		Index: 0, Name: "instabox-free", Source: DynamicSourceInstaBox,
		CPUCores: 4, MemTotalMB: 8192, MemAvailMB: 6144, Load1: 0.2,
		Sessions: 0, MaxSessions: 2, UptimeS: 600, LeaseRemainingS: 120, SpawnSuccess: -1,
	}}, 1000)
	if len(got) != 1 || got[0].Input.Name != "instabox-free" {
		t.Fatalf("instabox candidate was excluded: %v", DynamicNames(got))
	}
	if !strings.Contains(strings.Join(got[0].Downweight, ","), "lease_near_expiry") {
		t.Fatalf("near-expiry instabox lease must be downweighted, got %v", got[0].Downweight)
	}
}
