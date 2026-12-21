package dash

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/sched"
)

// LeaseReconcile compares the per-pool legacy lease observations with the
// rows the dash read path sees in the unified DB. It is a diagnostic only:
// the legacy files remain authoritative for the three-pool view, and a
// mismatch is reported instead of silently picking one side.
type LeaseReconcile struct {
	Status string               `json:"status"`
	Pools  []LeasePoolReconcile `json:"pools"`
	// Unmapped counts DB lease rows whose kind is not one of the three
	// leased-runtime pools (for example legacy shim "leased" rows). It is
	// reported for visibility and never folded into a pool count.
	Unmapped int `json:"unmapped,omitempty"`
	// ObservedAt/AgeS/Stale describe the bridge.db lease watermark, so a row
	// match cannot be mistaken for fresh data. AgeS is nil when the watermark
	// carries no timestamp (unknown freshness, not zero).
	ObservedAt int64  `json:"observed_at,omitempty"`
	AgeS       *int64 `json:"age_s,omitempty"`
	Stale      bool   `json:"stale,omitempty"`
	Detail     string `json:"detail,omitempty"`
}

// LeasePoolReconcile is one pool's legacy-vs-DB row count.
type LeasePoolReconcile struct {
	Pool        string   `json:"pool"`
	LegacyPools []string `json:"legacy_pools,omitempty"`
	LegacyRows  int      `json:"legacy_rows"`
	// DBRows is every lifecycle row the DB holds for the pool, including
	// stopped/lost history. It is not live supply.
	DBRows int `json:"db_rows"`
	// LiveRows is the subset accepted by the scheduler's live-registry rule
	// (active/starting, unexpired, not draining/degraded). Nil means the rows
	// carried no liveness state: unknown, never zero.
	LiveRows *int   `json:"live_rows,omitempty"`
	Status   string `json:"status"`
	Detail   string `json:"detail,omitempty"`
}

const (
	leaseReconcileMismatch = "mismatch"
	// leaseReconcileStaleAfter 与 provider-status 的新鲜窗口一致：超过它的
	// 租约快照只展示为 stale，不再当作当前供给。
	leaseReconcileStaleAfter = 5 * time.Minute
)

// leaseReconcilePools is deliberately ordered: the API contract should not
// depend on map iteration.
var leaseReconcilePools = []string{
	sched.LeaseKindColab,
	sched.LeaseKindKaggle,
	sched.LeaseKindModelScope,
}

func leasePoolKind(key string) string {
	switch strings.TrimSpace(key) {
	case "colab":
		return sched.LeaseKindColab
	case "kaggle":
		return sched.LeaseKindKaggle
	case "modelscope-cn", "modelscope-ai":
		return sched.LeaseKindModelScope
	default:
		return ""
	}
}

// reconcileLeasePools returns nil unless the unified DB lease read is enabled:
// without a DB read there is nothing to reconcile, and an absent diagnostic is
// more honest than a synthetic ok.
func reconcileLeasePools(tp *ThreePoolState, db *unifiedDashSources, nowArg ...int64) *LeaseReconcile {
	if tp == nil || db == nil || !db.active || !db.leases.enabled {
		return nil
	}
	now := time.Now().Unix()
	if len(nowArg) > 0 && nowArg[0] > 0 {
		now = nowArg[0]
	}
	out := &LeaseReconcile{Pools: make([]LeasePoolReconcile, 0, len(leaseReconcilePools))}
	if db.leases.updatedAt > 0 {
		out.ObservedAt = db.leases.updatedAt
		out.AgeS = dataSourceAge(now, db.leases.updatedAt)
		out.Stale = out.AgeS != nil && *out.AgeS > int64(leaseReconcileStaleAfter.Seconds())
	}

	legacy := map[string]int{}
	names := map[string][]string{}
	for _, src := range tp.Sources {
		kind := leasePoolKind(src.Key)
		if kind == "" {
			continue
		}
		legacy[kind] += src.Total
		names[kind] = append(names[kind], src.Key)
	}
	dbRows := map[string]int{}
	dbLive := map[string]int{}
	dbLiveKnown := map[string]bool{}
	unmapped := 0
	for _, l := range db.colabLeases {
		kind := l.LeaseKind()
		if kind == "" {
			kind = sched.LeaseKindColab
		}
		switch kind {
		case sched.LeaseKindColab, sched.LeaseKindKaggle, sched.LeaseKindModelScope:
			dbRows[kind]++
			if sched.LeaseLivenessKnown(l) {
				dbLiveKnown[kind] = true
			}
			if sched.LeaseLive(l, now) {
				dbLive[kind]++
			}
		default:
			unmapped++
		}
	}
	out.Unmapped = unmapped

	worst := DataSourceStatusOK
	for _, pool := range leaseReconcilePools {
		e := LeasePoolReconcile{
			Pool: pool, LegacyPools: append([]string(nil), names[pool]...),
			LegacyRows: legacy[pool], DBRows: dbRows[pool],
		}
		if dbLiveKnown[pool] {
			n := dbLive[pool]
			e.LiveRows = &n
		}
		sort.Strings(e.LegacyPools)
		// Legacy lease files describe current supply; the DB keeps lifecycle
		// history. Compare against live rows when liveness is known, and keep
		// db_rows visible so stopped history cannot masquerade as live supply.
		compare := e.DBRows
		if e.LiveRows != nil {
			compare = *e.LiveRows
		}
		switch {
		case db.leases.err != nil:
			e.Status = DataSourceStatusError
			e.Detail = db.leases.err.Error()
		case !db.leases.observed:
			e.Status = DataSourceStatusNoData
			e.Detail = "bridge.db leases 未观测"
		case e.LegacyRows == compare:
			e.Status = DataSourceStatusOK
			if e.LiveRows != nil && e.DBRows != *e.LiveRows {
				e.Detail = fmt.Sprintf("legacy=%d db_live=%d db_lifecycle=%d（live 一致；生命周期行含历史状态）", e.LegacyRows, *e.LiveRows, e.DBRows)
			} else {
				e.Detail = fmt.Sprintf("legacy=%d db=%d", e.LegacyRows, e.DBRows)
			}
		default:
			e.Status = leaseReconcileMismatch
			if e.LiveRows != nil {
				e.Detail = fmt.Sprintf("legacy=%d db_live=%d db_lifecycle=%d delta_live=%+d", e.LegacyRows, *e.LiveRows, e.DBRows, *e.LiveRows-e.LegacyRows)
			} else {
				e.Detail = fmt.Sprintf("legacy=%d db=%d delta=%+d", e.LegacyRows, e.DBRows, e.DBRows-e.LegacyRows)
			}
		}
		out.Pools = append(out.Pools, e)
		worst = worseLeaseReconcileStatus(worst, e.Status)
	}
	out.Status = worst
	switch worst {
	case DataSourceStatusError:
		out.Detail = "bridge.db 租约读取失败"
	case DataSourceStatusNoData:
		out.Detail = "bridge.db 租约未观测，不能按 0 对账"
	case leaseReconcileMismatch:
		out.Detail = "逐池不一致：legacy 文件仍是三池视图权威；先看 live_rows（可服务）与 db_rows（生命周期快照），别把历史 stopped 行当 live"
	}
	if out.Stale {
		if out.Detail != "" {
			out.Detail += "；"
		}
		out.Detail += fmt.Sprintf("bridge.db 租约观测已过期 %ds（新鲜窗口 %ds），行数仅供参考", *out.AgeS, int64(leaseReconcileStaleAfter.Seconds()))
	}
	return out
}

func worseLeaseReconcileStatus(a, b string) string {
	rank := func(s string) int {
		switch s {
		case DataSourceStatusError:
			return 3
		case DataSourceStatusNoData:
			return 2
		case leaseReconcileMismatch:
			return 1
		default:
			return 0
		}
	}
	if rank(b) > rank(a) {
		return b
	}
	return a
}
