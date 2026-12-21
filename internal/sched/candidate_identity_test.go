package sched

import (
	"testing"
	"time"
)

// 别名重复台：colab 与 colab-e 是同一台机器（同一 instance_id + boot_id），
// backend 名只是别名。候选集必须按身份去重，否则内存会被算两遍。
func aliasCandidate(name string) Candidate {
	c := colabCandidate(name, 2*time.Hour)
	c.InstanceID = "inst-1"
	c.BootID = "boot-1"
	c.MemTotalMB = 8000
	c.MemAvailMB = 2000 // used 6000
	c.MemWorkingMB = 6000
	c.MemMaxMB = 8000
	c.CgroupKnown = true
	return c
}

func otherMachineCandidate(name string) Candidate {
	c := colabCandidate(name, 2*time.Hour)
	c.InstanceID = "inst-2"
	c.BootID = "boot-2"
	c.MemTotalMB = 8000
	c.MemAvailMB = 4000
	return c
}

func TestDedupeCandidatesByInstanceAndBoot(t *testing.T) {
	got := DedupeCandidates([]Candidate{
		aliasCandidate("colab"),
		aliasCandidate("colab-e"),
		otherMachineCandidate("kaggle"),
	})
	if len(got) != 2 {
		t.Fatalf("同一 instance+boot 的别名应合成一台，得到 %d 台: %+v", len(got), got)
	}
	var kept Candidate
	for _, c := range got {
		if c.InstanceID == "inst-1" {
			kept = c
		}
	}
	if kept.Name == "" {
		t.Fatal("丢失 inst-1 的候选")
	}
	if len(kept.Aliases) != 1 || kept.Aliases[0] == kept.Name {
		t.Fatalf("backend 名只能是别名：kept=%q aliases=%v", kept.Name, kept.Aliases)
	}
}

// 池准入对同一台机器只评估一次：两个别名候选只产生一条 admitted。
func TestPoolAdmissionEvaluatesAliasOnce(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	m.Colab.Leases["colab"] = activeLease("colab", "lease-1", 2*time.Hour)
	m.Colab.Leases["colab-e"] = activeLease("colab-e", "lease-1", 2*time.Hour)
	cands := []Candidate{aliasCandidate("colab"), aliasCandidate("colab-e")}

	// used 6000 + est 700 = 6700 <= 6800，单台应放行。
	res := m.poolDecidePinMem(cands, nil, nil, 700, time.Now(), true, nil, "", 0)
	if len(res.admitted) != 1 {
		t.Fatalf("别名重复台应只评估一次，admitted=%d rejects=%v", len(res.admitted), res.rejects)
	}
}

// 没有身份信息时不得按名字猜重复：两台都保留（宁可不合并，也不能误合并）。
func TestDedupeWithoutIdentityKeepsBoth(t *testing.T) {
	a := colabCandidate("colab-a", 2*time.Hour)
	b := colabCandidate("colab-b", 2*time.Hour)
	a.InstanceID, a.BootID, b.InstanceID, b.BootID = "", "", "", ""
	got := DedupeCandidates([]Candidate{a, b})
	if len(got) != 2 {
		t.Fatalf("无身份信息时不应合并，得到 %d 台", len(got))
	}
}
