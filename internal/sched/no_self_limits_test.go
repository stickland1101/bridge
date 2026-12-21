package sched

import (
	"testing"
	"time"
)

func TestNoDefaultSelfImposedSchedCaps(t *testing.T) {
	p := DefaultPolicy()
	p.Mode = ModeEnforce
	if p.Local.MaxLocalCLI != 0 || p.Local.MaxLocalAdapters != 0 ||
		p.Local.MemReserveMB != 0 || p.Local.SafetyMB != 0 ||
		p.Local.PressureFullLimit != 0 || p.Remote.MemReserveMB != 0 ||
		p.Remote.MaxLoadPerCPU != 0 || p.Colab.ReserveSlots != 0 ||
		p.Colab.MaxLoadPerCPU != 0 || p.Colab.MaxMemUsedPct != 0 ||
		p.Kaggle.ReserveSlots != 0 || p.ModelScope.ReserveSlots != 0 ||
		p.Affinity.TTLHours != 0 || p.Affinity.MaxEntries != 0 || p.Affinity.WaitS != 0 {
		t.Fatalf("默认策略不应自设门槛/配额: %+v", p)
	}
	// 显式 PIN 本地、已有 2 个 CLI 时，旧默认 MaxLocalCLI=1 会排队；默认应放行。
	m, _ := newTestManager(t, p, testUsage(2000, 400, 2, 2))
	d, err := m.Decide(Request{Key: "sid:no-cap", Agent: "claude", Pin: "local"})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionLocal {
		t.Fatalf("自设 MaxLocalCLI 挡住第 N+1 路: mode=%s reason=%s", d.Mode, d.Reason)
	}
}

func TestLocalMemFitsUnknownVsExhausted(t *testing.T) {
	if !localMemFits(-1, 500) {
		t.Fatal("无遥测（未知）不应预设立场上限")
	}
	if localMemFits(0, 500) {
		t.Fatal("实测余量 0（耗尽）必须拒绝")
	}
	if !localMemFits(500, 500) || localMemFits(499, 500) {
		t.Fatal("已知余量应实测驱动比较")
	}
}

func TestAdmissionLedgerDoesNotSelfCapReservations(t *testing.T) {
	p := PlateauPolicy{}
	p.normalize()
	l := NewAdmissionLedger("", p)
	now := time.Unix(1790000000, 0)
	l.Now = func() time.Time { return now }
	for i := 0; i < 300; i++ {
		reason, msg, _, _, _, tok, id := l.reserveAndConsume(
			AdmitRequest{Kind: AdmissionKindWake}, 0, 0, 0, 100000, 1, now)
		if reason != "" || id == "" || !tok.ok {
			t.Fatalf("第 %d 条在途预留被自设条数帽拒绝/丢弃: reason=%s msg=%s id=%s", i+1, reason, msg, id)
		}
	}
	_, _, n := l.reservationStatus(now, 0)
	if n != 300 {
		t.Fatalf("应保留全部 300 条未过期在途预留，实际 %d（存在自设条数帽）", n)
	}
}

func TestDefaultPolicyStillBacksOffOnRealMemPressure(t *testing.T) {
	p := DefaultPolicy()
	p.Mode = ModeEnforce
	m, _ := newTestManager(t, p, testUsage(0, 400, 0, 0))
	d, err := m.Decide(Request{Key: "sid:oom", Agent: "claude", Pin: "local", RemoteCapable: true,
		Candidates: []Candidate{testCandidate("agent", 50, 0, 0)}})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionQueue {
		t.Fatalf("真实内存不足仍应退避: mode=%s reason=%s", d.Mode, d.Reason)
	}
}
