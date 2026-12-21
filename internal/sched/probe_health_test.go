package sched

import (
	"testing"
	"time"
)

// 探活账本：旧序号迟到丢弃，新一代次重置序号。
func TestProbeLedgerDiscardsStaleAndResetsGeneration(t *testing.T) {
	var p ProbeLedger
	now := time.Now()
	if !p.Observe(ProbeObservation{Backend: "colab-a", Source: SourceLeaseProbe, Generation: 3, Sequence: 10, OK: true, At: now}) {
		t.Fatal("首条探活应落地")
	}
	if p.Observe(ProbeObservation{Backend: "colab-a", Source: SourceLeaseProbe, Generation: 3, Sequence: 7, OK: false, At: now.Add(time.Second)}) {
		t.Fatal("同代次旧序号迟到必须丢弃")
	}
	if !p.Passed("colab-a", now.Add(2*time.Second), 90*time.Second) {
		t.Fatal("旧失败不应把后端弄失效")
	}
	if !p.Observe(ProbeObservation{Backend: "colab-a", Source: SourceLeaseProbe, Generation: 4, Sequence: 1, OK: true, At: now.Add(2 * time.Second)}) {
		t.Fatal("新一代次应重置序号并落地")
	}
	if !p.Passed("colab-a", now.Add(3*time.Second), 90*time.Second) {
		t.Fatal("新代次应可准入")
	}
}

// 失效凭据直到失效之后的成功探活落地才清除。
func TestProbeLedgerInvalidationSurvivesUntilFreshSuccess(t *testing.T) {
	var p ProbeLedger
	now := time.Now()
	b := "colab-a"
	p.Observe(ProbeObservation{Backend: b, Source: SourceLeaseProbe, Generation: 1, Sequence: 1, OK: true, At: now.Add(-2 * time.Second)})
	p.Observe(ProbeObservation{Backend: b, Source: SourceLeaseProbe, Generation: 1, Sequence: 2, OK: false, At: now, Failure: "http 503"})
	if !p.Invalidated(b) || p.Passed(b, now, 90*time.Second) {
		t.Fatalf("503 后应带失效凭据且不可准入")
	}
	// 时间戳早于失效的成功即使序号更大也不清凭据。
	p.Observe(ProbeObservation{Backend: b, Source: SourceLeaseProbe, Generation: 1, Sequence: 3, OK: true, At: now.Add(-time.Second)})
	if !p.Invalidated(b) || p.Passed(b, now, 90*time.Second) {
		t.Fatalf("失效前发起的成功不应清凭据")
	}
	p.Observe(ProbeObservation{Backend: b, Source: SourceLeaseProbe, Generation: 1, Sequence: 4, OK: true, At: now.Add(time.Second)})
	if p.Invalidated(b) || !p.Passed(b, now.Add(2*time.Second), 90*time.Second) {
		t.Fatalf("失效后的成功应清凭据并恢复准入")
	}
}

// ColabAdmissionForPoolClaim 系列入口只让探活通过的租约进候选集。
func TestPoolClaimAdmissionFiltersUnhealthyLeases(t *testing.T) {
	kept := probePassedCandidates([]Candidate{
		{Name: "colab-good", Kind: "colab", Healthy: true},
		{Name: "colab-bad", Kind: "colab", Healthy: false},
		{Name: "resident", Healthy: false},
	})
	if len(kept) != 2 || kept[0].Name != "colab-good" || kept[1].Name != "resident" {
		t.Fatalf("只有未探活的租约应被过滤: %+v", kept)
	}

	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	m.Colab.Leases["colab-good"] = poolTestLease("colab-good", "lease-g", "active", 3*time.Hour)
	m.Colab.Leases["colab-bad"] = poolTestLease("colab-bad", "lease-b", "active", 3*time.Hour)
	good := poolTestCandidate("colab-good", "lease-g", 0, 0, 0.9, 11000)
	good.Healthy = true
	bad := poolTestCandidate("colab-bad", "lease-b", 0, 0, 0.1, 11000) // 负载更低，若不过滤必被选中
	bad.Healthy = false
	adm, inflight := m.ColabAdmissionForPoolClaim([]Candidate{bad, good}, time.Now(), true)
	if !adm.Admitted {
		t.Fatalf("有健康候选时不应整池被拒: %+v", adm)
	}
	if adm.Lease.Backend != "colab-good" {
		t.Fatalf("未探活后端不应进候选集: got %s", adm.Lease.Backend)
	}
	if inflight == "" {
		t.Fatal("预留句柄不应为空")
	}
}
