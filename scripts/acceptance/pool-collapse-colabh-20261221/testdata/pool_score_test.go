package sched

// POOL-COLLAPSE-COLABH-20261221 F2P-2:
//
// Hypothesis for Q1 (all sessions bound to colab-h): poolScoreAt multiplies by
// leasePreference(). An established lease with sessions gets x1.05 (busy) and
// x1.15 (age >= 900s), while a fresh idle lease gets x0.8. With equal capacity,
// the established lease wins by 1.21/0.8 = 1.51x. Sequential dispatches that
// release their inflight reservation after bind then keep selecting colab-h,
// because successful sessions make its busy bonus stick, while colab5 stays
// fresh/idle and down-weighted. That is the pool-collapse feedback loop.
//
// Desired invariant: a fresh, idle lease with strictly more free slots must be
// able to outrank an older busy lease (stability preference must not overpower
// free capacity enough to starve/overpack).

import (
	"testing"
	"time"
)

func TestAcceptanceFreshIdleLeaseNotStarvedByStableBusyPreference(t *testing.T) {
	const now = int64(1_800_000_000)
	base := Candidate{
		Name: "colab", Kind: LeaseKindColab, Healthy: true, CanSession: true,
		MemTotalMB: 12000, MemAvailMB: 11000, MemWorkingMB: 1000,
		Load1: 0.2, CPU: 2, MaxSessions: 10, FreeSessions: 10,
		RuntimeKind: LeaseKindColab,
	}

	// colab-h: already carries 1 migrated session, established 20m ago.
	old := base
	old.Name = "colab-h"
	old.LeaseStarted = now - 1200
	old.Sessions = 1
	old.FreeSessions = 9

	// colab5: just READY, idle, has 10 free slots.
	fresh := base
	fresh.Name = "colab5"
	fresh.LeaseStarted = now - 60
	fresh.Sessions = 0
	fresh.FreeSessions = 10

	oldScore := poolScoreAt(old, 0, now)
	freshScore := poolScoreAt(fresh, 0, now)
	if freshScore <= oldScore {
		t.Fatalf("fresh idle colab5 (free=10) score %.4f <= older busy colab-h (free=9) score %.4f; stability/busy bonus starves fresh lease and collapses the pool onto colab-h",
			freshScore, oldScore)
	}
}
