package main

import (
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/sched"
)

func TestReapClampThresholds(t *testing.T) {
	p := sched.Policy{}
	p.Reap.ZombieMinAgeS = 90
	p.Reap.QueuedTimeoutS = 600
	p.Reap.RemoteQueuedTimeoutS = 1800

	// 低于安全下限的阈值应被提升；scope 非 tree 时回落 wrapper。
	o := reapOptions{
		minAge: 10 * time.Second, zombieMinAge: 10 * time.Second,
		queuedMinAge: 10 * time.Second, remoteQueuedMinAge: 10 * time.Second,
		scope: "bogus",
	}
	o.clampThresholds(p)
	if o.minAge != 300*time.Second {
		t.Fatalf("min-age 应提升到 300s，实际 %s", o.minAge)
	}
	if o.zombieMinAge != 60*time.Second {
		t.Fatalf("zombie-min-age 应提升到 60s，实际 %s", o.zombieMinAge)
	}
	if o.queuedMinAge != 120*time.Second {
		t.Fatalf("queued-min-age 应提升到 120s，实际 %s", o.queuedMinAge)
	}
	if o.remoteQueuedMinAge != 300*time.Second {
		t.Fatalf("remote-queued-min-age 应提升到 300s，实际 %s", o.remoteQueuedMinAge)
	}
	if o.scope != sched.ReapScopeWrapper {
		t.Fatalf("scope 非 tree 应回落 wrapper，实际 %q", o.scope)
	}

	// <=0 的阈值回填策略值；-allow-short-min-age 时不提升。
	o = reapOptions{
		minAge: 10 * time.Second, zombieMinAge: 0,
		queuedMinAge: 0, remoteQueuedMinAge: 0, allowShort: true,
	}
	o.clampThresholds(p)
	if o.minAge != 10*time.Second {
		t.Fatalf("allow-short 时 min-age 不应提升，实际 %s", o.minAge)
	}
	if o.zombieMinAge != 90*time.Second {
		t.Fatalf("zombie-min-age 为 0 应回填策略值 90s，实际 %s", o.zombieMinAge)
	}
	if o.queuedMinAge != 600*time.Second {
		t.Fatalf("queued-min-age 为 0 应回填策略值 600s，实际 %s", o.queuedMinAge)
	}
	if o.remoteQueuedMinAge != 1800*time.Second {
		t.Fatalf("remote-queued-min-age 为 0 应回填策略值 1800s，实际 %s", o.remoteQueuedMinAge)
	}
}
