//go:build !windows

package server

import (
	"net/http/httptest"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func capacityServer(cfg Config, probe func() capacityInputs) *Server {
	s := New(cfg)
	s.cfg.SessionCapacityRefresh = time.Nanosecond
	s.capProbe = probe
	return s
}

func TestCapacityFixedWhenDynamicDisabled(t *testing.T) {
	s := New(Config{MaxJobs: 4, MaxSessions: 6})
	sc := s.capacity()
	if sc.Dynamic || sc.Limit != 6 || sc.Cap != 6 {
		t.Fatalf("未启用动态容量时应保持固定上限: %+v", sc)
	}
}

func TestCapacityFromHostHeadroom(t *testing.T) {
	s := capacityServer(Config{
		MaxJobs: 4, MaxSessions: 12,
		SessionMemMB: 300, SessionMemSafety: 1, SessionMemReserveMB: 512,
	}, func() capacityInputs {
		return capacityInputs{HostAvailMB: 3000, CgroupHeadroomMB: -1}
	})
	atomic.StoreInt64(&s.sessions, 2)
	sc := s.capacity()
	// 3000-512=2488，2488/300=8，已有 2 个 -> 10（不自设 -1 余量）。
	if !sc.Dynamic || sc.Limit != 10 || sc.BudgetMB != 2488 || sc.PerSessionMB != 300 {
		t.Fatalf("宿主余量折算不对: %+v", sc)
	}
	if sc.MeasuredMB != -1 || sc.Reason == "" {
		t.Fatalf("没有会话时应报“实测未知”，并留下计算说明: %+v", sc)
	}
}

func TestCapacityRespectsCgroupHeadroom(t *testing.T) {
	s := capacityServer(Config{
		MaxJobs: 4, MaxSessions: 12,
		SessionMemMB: 300, SessionMemSafety: 1, SessionMemReserveMB: 512,
	}, func() capacityInputs {
		return capacityInputs{HostAvailMB: 4000, CgroupHeadroomMB: 600}
	})
	atomic.StoreInt64(&s.sessions, 2)
	sc := s.capacity()
	// 宿主预算 3488，但 cgroup 只剩 600；600/300=2，已有 2 个 -> 4。
	if sc.Limit != 4 || sc.BudgetMB != 600 || sc.HeadroomMB != 600 {
		t.Fatalf("cgroup 余量应压过宿主余量: %+v", sc)
	}
}

func TestCapacityNeverBelowRunning(t *testing.T) {
	s := capacityServer(Config{
		MaxJobs: 4, MaxSessions: 12,
		SessionMemMB: 300, SessionMemSafety: 1, SessionMemReserveMB: 512,
	}, func() capacityInputs {
		return capacityInputs{HostAvailMB: 100, CgroupHeadroomMB: -1}
	})
	atomic.StoreInt64(&s.sessions, 5)
	sc := s.capacity()
	if sc.Limit != 5 {
		t.Fatalf("内存紧张时不能把上限压到在用会话数以下: %+v", sc)
	}
}

func TestCapacityUnknownMemoryFallsBackToCap(t *testing.T) {
	s := capacityServer(Config{
		MaxJobs: 4, MaxSessions: 12,
		SessionMemMB: 300, SessionMemSafety: 1,
	}, func() capacityInputs {
		return capacityInputs{HostAvailMB: 0, CgroupHeadroomMB: -1}
	})
	sc := s.capacity()
	if sc.Limit != 12 || sc.BudgetMB != -1 {
		t.Fatalf("读不到内存时应退回配置硬顶: %+v", sc)
	}
}

func TestSessionSlotUsesDynamicLimit(t *testing.T) {
	var s *Server
	s = capacityServer(Config{
		MaxJobs: 2, MaxSessions: 10,
		SessionMemMB: 100, SessionMemSafety: 1, SessionMemReserveMB: 1,
	}, func() capacityInputs {
		used := atomic.LoadInt64(&s.sessions)
		avail := int64(450) - used*100
		if avail < 0 {
			avail = 0
		}
		return capacityInputs{HostAvailMB: avail, CgroupHeadroomMB: -1}
	})
	// 450-1=449，按 100MB/会话余 4 个。
	for i := 0; i < 4; i++ {
		if !s.tryAcquireSessionSlot() {
			t.Fatalf("动态容量应允许第 %d 个会话", i+1)
		}
	}
	if s.tryAcquireSessionSlot() {
		t.Fatal("内存余量耗尽后不应继续放会话")
	}
	s.releaseSession()
	s.releaseSession()
	s.releaseSession()
}

func TestQueuedSessionWakesWhenCapacityGrows(t *testing.T) {
	var avail int64 = 100
	var s *Server
	s = capacityServer(Config{
		MaxJobs: 2, MaxSessions: 10,
		SessionMemMB: 100, SessionMemSafety: 1, SessionMemReserveMB: 1,
	}, func() capacityInputs {
		return capacityInputs{HostAvailMB: atomic.LoadInt64(&avail), CgroupHeadroomMB: -1}
	})
	if !s.tryAcquireSessionSlot() {
		t.Fatal("第一个槽位应成功")
	}
	w := &slotWaiter{ready: make(chan struct{}), moved: make(chan struct{}, 1)}
	s.qmu.Lock()
	s.waiters = append(s.waiters, w)
	s.qmu.Unlock()
	if s.tryTakeQueuedSlot(w) {
		t.Fatal("余量没变时不应唤醒排队者")
	}
	atomic.StoreInt64(&avail, 250)
	if !s.tryTakeQueuedSlot(w) {
		t.Fatal("余量增加后队首应直接拿到槽位")
	}
	if got := atomic.LoadInt64(&s.sessions); got != 2 {
		t.Fatalf("槽位计数不对: %d", got)
	}
}

func TestHealthReportsDynamicCapacity(t *testing.T) {
	s := capacityServer(Config{
		Token: testToken, Name: "t", MaxJobs: 2, MaxSessions: 9, AllowSession: true,
		SessionMemMB: 100, SessionMemSafety: 1, SessionMemReserveMB: 512,
	}, func() capacityInputs {
		return capacityInputs{HostAvailMB: 1000, CgroupHeadroomMB: -1}
	})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	h := healthOf(t, ts)
	// 1000-512=488，488/100=4，初始 0 个 -> 4；9 是配置硬顶。
	if h.MaxSessions != 4 || h.MaxSessionsCap != 9 {
		t.Fatalf("health 应区分有效上限与硬顶: %+v", h)
	}
	if h.CapacityMode != "dynamic" || h.SessionMemMB != 100 || h.MemBudgetMB != 488 {
		t.Fatalf("health 动态容量字段不对: %+v", h)
	}
	// 新字段必须可观测：动态绝对上限、warmup 窗口、实测样本。
	if h.MaxSessionsCeiling != 0 || h.SessionMemWarmupS != 30 {
		t.Fatalf("health 缺少动态上限/warmup 字段: %+v", h)
	}
	if h.SessionMemMeasuredMB != -1 || h.SessionMemSamples != 0 {
		t.Fatalf("没有成熟会话时应报实测未知: %+v", h)
	}
	if h.SuspendedMemMB != -1 {
		t.Fatalf("没有冻结会话时应报 suspended_mem_mb=-1（未知）: %+v", h)
	}
}

func TestSessionsSnapshotReportsEffectiveMax(t *testing.T) {
	s := capacityServer(Config{
		MaxJobs: 2, MaxSessions: 9,
		SessionMemMB: 100, SessionMemSafety: 1, SessionMemReserveMB: 1,
	}, func() capacityInputs {
		return capacityInputs{HostAvailMB: 250, CgroupHeadroomMB: -1}
	})
	// 249/100=2，初始 0 个 -> 2，配置硬顶 9。
	if got := s.sessionsSnapshot().Max; got != 2 {
		t.Fatalf("sessions 列表应报有效上限: %d", got)
	}
}

// 实测比声明值更胖时，上限必须自动收紧：否则加了 MCP/编译负载就得 OOM。
func TestCapacityUsesMeasuredSessionRSSWhenBigger(t *testing.T) {
	s := capacityServer(Config{
		MaxJobs: 4, MaxSessions: 20,
		SessionMemMB: 100, SessionMemSafety: 1, SessionMemReserveMB: 512,
	}, func() capacityInputs {
		return capacityInputs{HostAvailMB: 2512, CgroupHeadroomMB: -1}
	})
	s.capRSS = func(int) int64 { return 800 } // 2 个会话共 800MB，即每个 400MB
	atomic.StoreInt64(&s.sessions, 2)
	sc := s.capacity()
	// 2000MB 预算 / 400MB = 5，已有 2 个 -> 7。
	if sc.MeasuredMB != 400 || sc.PerSessionMB != 400 || sc.Limit != 7 {
		t.Fatalf("实测占用应抬高每会话预算: %+v", sc)
	}
}

// 实测比声明值更瘦时，应按实测均值抬高上限——这正是用户要的
// “当前会话数 + 空余内存/(会话占用/会话数) - 1”。旧实现取 max(实测, 声明)
// 会把声明值当永远的地板，空闲内存再多也只能开固定几个。
func TestCapacityUsesMeasuredAverageBelowDeclared(t *testing.T) {
	s := capacityServer(Config{
		MaxJobs: 4, MaxSessions: 20,
		SessionMemMB: 100, SessionMemSafety: 1, SessionMemReserveMB: 512,
	}, func() capacityInputs {
		return capacityInputs{HostAvailMB: 2512, CgroupHeadroomMB: -1}
	})
	s.capRSS = func(int) int64 { return 60 } // 2 个会话共 60MB，即每个 30MB
	atomic.StoreInt64(&s.sessions, 2)
	sc := s.capacity()
	if sc.PerSessionMB != 30 || sc.MeasuredMB != 30 {
		t.Fatalf("每会话预算应改用实测均值: %+v", sc)
	}
	// 2000/30=66，2+66=68；旧的 -max-sessions=20 不再压住动态上限。
	if sc.Limit != 68 {
		t.Fatalf("动态上限不应被 -max-sessions 压住: %+v", sc)
	}
}

// 实测均值本身就是每会话占用，不能再乘 safety：否则 safety>1（默认 1.3）时
// 空余内存充裕的执行端仍会被压低约四分之一的上限。
func TestCapacityMeasuredAverageIgnoresSafety(t *testing.T) {
	s := capacityServer(Config{
		MaxJobs: 4, MaxSessions: 20,
		SessionMemMB: 100, SessionMemSafety: 1.3, SessionMemReserveMB: 512,
	}, func() capacityInputs {
		return capacityInputs{HostAvailMB: 2512, CgroupHeadroomMB: -1}
	})
	s.capRSS = func(int) int64 { return 60 } // 2 个会话共 60MB，即每个 30MB
	atomic.StoreInt64(&s.sessions, 2)
	sc := s.capacity()
	// 2000/30=66，2+66=68；若乘 1.3 会变成 ceil(39)=39，上限只有 50。
	if sc.PerSessionMB != 30 || sc.Limit != 68 {
		t.Fatalf("实测均值不应乘 safety: %+v", sc)
	}
}

// 公式必须有绝对安全上限，避免异常小样本把上限算到几千。
func TestCapacityHonorsDynamicCeiling(t *testing.T) {
	s := capacityServer(Config{
		MaxJobs: 4, MaxSessions: 6, SessionMaxCeiling: 9,
		SessionMemMB: 100, SessionMemSafety: 1, SessionMemReserveMB: 0,
	}, func() capacityInputs {
		return capacityInputs{HostAvailMB: 100000, CgroupHeadroomMB: -1}
	})
	s.capRSS = func(int) int64 { return 10 }
	atomic.StoreInt64(&s.sessions, 1)
	if sc := s.capacity(); sc.Limit != 9 || sc.Ceiling != 9 {
		t.Fatalf("动态上限应被 ceiling 截断: %+v", sc)
	}
}

// 实测测不到（-1，例如 /proc 不可读）要退回声明值，不能让容量归零。
func TestCapacityFallsBackWhenRSSUnknown(t *testing.T) {
	s := capacityServer(Config{
		MaxJobs: 4, MaxSessions: 20,
		SessionMemMB: 200, SessionMemSafety: 1.5, SessionMemReserveMB: 0,
	}, func() capacityInputs {
		return capacityInputs{HostAvailMB: 2000, CgroupHeadroomMB: -1}
	})
	s.capRSS = func(int) int64 { return -1 }
	atomic.StoreInt64(&s.sessions, 4)
	sc := s.capacity()
	// reserve 默认 0：预算 2000；per = ceil(200*1.5) = 300；
	// 2000/300=6，4+6=10。
	if sc.MeasuredMB != -1 || sc.PerSessionMB != 300 || sc.Limit != 10 {
		t.Fatalf("测不到会话内存时应退回声明值: %+v", sc)
	}
}

// 刚启动或已退出的会话不能进实测均值：前者 RSS 还没稳定，后者进程已不在。
func TestSessionGroupsMBSkipsWarmupAndExited(t *testing.T) {
	s := New(Config{SessionMemWarmup: time.Hour})
	pid := syscall.Getpgrp() // session.p.pid 就是进程组 id
	mature := &session{p: &proc{pid: pid}, created: time.Now().Add(-2 * time.Hour)}
	young := &session{p: &proc{pid: pid}, created: time.Now()}
	gone := &session{p: &proc{pid: pid}, created: time.Now().Add(-2 * time.Hour), exited: true}
	s.smgr.sessions["mature"] = mature
	s.smgr.sessions["young"] = young
	s.smgr.sessions["gone"] = gone

	mb, n := s.sessionGroupsMB()
	if n != 1 || mb <= 0 {
		t.Fatalf("只有成熟且存活的会话应纳入实测: mb=%d n=%d", mb, n)
	}

	// 成熟会话也退出后就没有样本了，必须返回未知让调用方退回声明值。
	mature.mu.Lock()
	mature.exited = true
	mature.mu.Unlock()
	if mb, n := s.sessionGroupsMB(); mb != -1 || n != 0 {
		t.Fatalf("没有成熟样本时应报未知: mb=%d n=%d", mb, n)
	}
}

// 冻结会话的 RSS 必须按全额计入容量：SIGSTOP 只停 CPU，内存仍常驻。
// 这里锁两件事：
//  1. 冻结会话进入实测样本（分母/均值都含它），冻结部分单独可观测；
//  2. 冻结占用吃掉宿主余量后，有效上限确实下降——不能因为“已归还槽位”
//     就把它当成不占内存，否则不断冻结就会把机器顶到 OOM。
func TestFrozenSessionsCountTowardCapacityBudget(t *testing.T) {
	const activeMB, frozenMB = int64(300), int64(300)
	rss := func(pgids []int) int64 {
		var total int64
		for _, pid := range pgids {
			switch pid {
			case 1111:
				total += activeMB
			case 2222:
				total += frozenMB
			}
		}
		if total == 0 {
			return -1
		}
		return total
	}
	hostAvail := int64(2000)
	s := capacityServer(Config{
		MaxJobs: 4, MaxSessions: 64,
		SessionMemMB: 300, SessionMemSafety: 1, SessionMemReserveMB: 512,
	}, func() capacityInputs {
		return capacityInputs{HostAvailMB: hostAvail, CgroupHeadroomMB: -1}
	})
	s.capGroupRSS = rss
	s.smgr.sessions["active"] = &session{p: &proc{pid: 1111}, created: time.Now().Add(-time.Hour)}
	atomic.StoreInt64(&s.sessions, 1)

	before := s.capacity()
	// 2000-512=1488，1488/300=4，1 个在用 -> 1+4=5。
	if before.Limit != 5 || before.MeasuredMB != activeMB || before.MeasuredCount != 1 {
		t.Fatalf("冻结前容量基线不对: %+v", before)
	}
	if before.SuspendedMB != 0 || before.SuspendedCount != 0 {
		t.Fatalf("没有冻结会话时应报 0: %+v", before)
	}

	// 同一个会话被冻结：SIGSTOP 后 RSS 不变，但槽位已归还（sessions 仍为 1），
	// MemAvailable 因这 300MB 常驻而下降。
	s.smgr.sessions["frozen"] = &session{
		p: &proc{pid: 2222}, created: time.Now().Add(-time.Hour), frozen: true,
	}
	hostAvail -= frozenMB
	time.Sleep(time.Millisecond) // 绕过 capacityInputs 的纳秒级 TTL

	after := s.capacity()
	// (1700-512)/300=3，1 个在用 -> 1+3=4：冻结内存让上限从 5 降到 4。
	if after.Limit != 4 || after.Limit >= before.Limit {
		t.Fatalf("冻结会话的 RSS 未计入预算: before=%+v after=%+v", before, after)
	}
	if after.MeasuredCount != 2 || after.MeasuredMB != activeMB {
		t.Fatalf("冻结会话必须进入实测样本(均值不应被稀释): %+v", after)
	}
	if after.SuspendedCount != 1 || after.SuspendedMB != frozenMB {
		t.Fatalf("冻结占用应单独可观测: %+v", after)
	}
}

// 动态容量关闭时，冻结会话仍要可观测：固定上限不变，但 suspended_mem_mb
// 必须反映真实常驻内存，否则运维看不到“冻结占着多少内存”。
func TestHealthReportsSuspendedMemoryWhenDynamicDisabled(t *testing.T) {
	s := capacityServer(Config{
		Token: testToken, Name: "t", MaxJobs: 2, MaxSessions: 4, AllowSession: true,
	}, func() capacityInputs {
		return capacityInputs{HostAvailMB: 1000, CgroupHeadroomMB: -1}
	})
	s.capGroupRSS = func(pgids []int) int64 {
		if len(pgids) == 0 {
			return -1
		}
		return 123
	}
	s.smgr.sessions["frozen"] = &session{
		p: &proc{pid: 2222}, created: time.Now().Add(-time.Hour), frozen: true,
	}
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	h := healthOf(t, ts)
	if h.MaxSessions != 4 {
		t.Fatalf("动态关闭时上限应保持固定值: %+v", h)
	}
	if h.SuspendedMemMB != 123 {
		t.Fatalf("动态关闭时也要报冻结内存: %+v", h)
	}
}
