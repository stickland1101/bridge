package dashcollect

// Supply-watermark inputs that only the legacy local files can provide:
// per-pool cooldown/successor state, telemetry byte count, and disk free. Relay
// and provider-active counts are read by bridgedb from the owner's DB.

import (
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/fsinfo"
	"github.com/stickland1101/bridge/internal/laneinbox"
	"github.com/stickland1101/bridge/internal/sched"
)

// SupplyPolicyFromEnv reads alert thresholds. Every value has the documented
// default from bridgedb.DefaultSupplyPolicy; these are alert thresholds, not
// capacity limits.
func SupplyPolicyFromEnv() bridgedb.SupplyPolicy {
	p := bridgedb.DefaultSupplyPolicy()
	intEnv := func(name string, dst *int) {
		if v := os.Getenv(name); v != "" {
			if n, err := strconv.Atoi(v); err == nil {
				*dst = n
			}
		}
	}
	i64Env := func(name string, dst *int64) {
		if v := os.Getenv(name); v != "" {
			if n, err := strconv.ParseInt(v, 10, 64); err == nil {
				*dst = n
			}
		}
	}
	intEnv("BRIDGE_SUPPLY_TOTAL_AGENTS_LOW", &p.TotalAgentsLow)
	i64Env("BRIDGE_SUPPLY_TOTAL_FOR_MS", &p.TotalAgentsForMS)
	intEnv("BRIDGE_SUPPLY_POOL_AGENTS_IMMEDIATE", &p.PoolAgentsImmediate)
	intEnv("BRIDGE_SUPPLY_POOL_AGENTS_LOW", &p.PoolAgentsLow)
	i64Env("BRIDGE_SUPPLY_POOL_FOR_MS", &p.PoolAgentsForMS)
	intEnv("BRIDGE_SUPPLY_ACTIVE_GAP", &p.ActiveGap)
	i64Env("BRIDGE_SUPPLY_ACTIVE_FOR_MS", &p.ActiveGapForMS)
	i64Env("BRIDGE_SUPPLY_TELEMETRY_BYTES_PER_DAY", &p.TelemetryBytesPerDay)
	i64Env("BRIDGE_SUPPLY_DF_MIN_BYTES", &p.DFFreeMinBytes)
	i64Env("BRIDGE_SUPPLY_TELEMETRY_MIN_SPAN_MS", &p.TelemetryMinSpanMS)
	i64Env("BRIDGE_SUPPLY_SAMPLE_MAX_GAP_MS", &p.SampleMaxGapMS)
	i64Env("BRIDGE_SUPPLY_RELAY_MAX_AGE_MS", &p.RelayMaxAgeMS)
	return p
}

func buildSupplyInput(opts Options, leases []bridgedb.DashLease,
	leaseSources []sched.LeaseSource, leasesPresent bool, now time.Time) bridgedb.SupplyWatermarkInput {
	policy := opts.SupplyPolicy
	if policy == (bridgedb.SupplyPolicy{}) {
		policy = SupplyPolicyFromEnv()
	}
	in := bridgedb.SupplyWatermarkInput{
		ObservedAtMS: now.UnixMilli(),
		PoolSignals:  buildPoolSignals(leaseSources, leases, leasesPresent, now),
		Policy:       policy,
	}
	if fi, err := os.Stat(opts.SessionsPath); err == nil && !fi.IsDir() {
		in.TelemetryBytes = fi.Size()
		in.TelemetryObserved = true
	}
	if total, used, ok := fsinfo.DiskUsage(filepath.Dir(opts.DBPath)); ok {
		free := total - used
		if free < 0 {
			free = 0
		}
		in.DFFreeBytes = free
		in.DFObserved = true
	}
	return in
}

func buildPoolSignals(sources []sched.LeaseSource, leases []bridgedb.DashLease,
	leasesPresent bool, now time.Time) map[string]bridgedb.PoolSignal {
	present := map[string]bool{}
	for _, src := range sources {
		if src.Path == "" {
			continue
		}
		if _, err := os.Stat(src.Path); err == nil {
			kind := src.Kind
			if kind == "" {
				kind = bridgedb.SupplyPoolColab // empty source kind means colab
			}
			present[kind] = true
		}
	}
	if leasesPresent {
		present[bridgedb.SupplyPoolResident] = true
	}
	st := sched.LoadColabRuntimeStateFromSources(sources, sched.DefaultColabControlPath(), sched.DefaultColabHealthPath())
	out := map[string]bridgedb.PoolSignal{}
	for backend, h := range st.Health {
		kind := ""
		if l, ok := st.Leases[backend]; ok {
			kind = l.LeaseKind()
		}
		pool := bridgedb.SupplyPoolFor(kind, "", backend)
		sig := out[pool]
		if h.CooldownUntil > sig.CooldownUntilMax {
			sig.CooldownUntilMax = h.CooldownUntil
		}
		out[pool] = sig
	}
	setSuccessor := func(pool, state string) {
		sig := out[pool]
		sig.SuccessorState = state
		sig.SuccessorKnown = true
		out[pool] = sig
	}
	for _, pool := range []string{bridgedb.SupplyPoolColab, bridgedb.SupplyPoolKaggle, bridgedb.SupplyPoolModelScope} {
		if !present[pool] {
			continue
		}
		if pool == bridgedb.SupplyPoolColab {
			rot := st.RotationView(now, 0)
			switch {
			case rot.Warm != nil:
				setSuccessor(pool, "warm")
			case rot.WarmExpected:
				setSuccessor(pool, "warm_expected")
			case rot.Active != nil:
				setSuccessor(pool, "active")
			case len(st.PoolLeasesKind(pool)) > 0:
				setSuccessor(pool, "pool")
			case countLeaseKind(st, pool) > 0:
				setSuccessor(pool, "lease")
			default:
				setSuccessor(pool, "none")
			}
			continue
		}
		switch {
		case len(st.PoolLeasesKind(pool)) > 0:
			setSuccessor(pool, "pool")
		case countLeaseKind(st, pool) > 0:
			setSuccessor(pool, "lease")
		default:
			setSuccessor(pool, "none")
		}
	}
	if present[bridgedb.SupplyPoolResident] {
		n := 0
		for _, l := range leases {
			if l.Kind == bridgedb.SupplyPoolResident || l.Kind == "local" {
				n++
			}
		}
		if n > 0 {
			setSuccessor(bridgedb.SupplyPoolResident, "lease")
		} else {
			setSuccessor(bridgedb.SupplyPoolResident, "none")
		}
	}
	return out
}

func countLeaseKind(st *sched.ColabRuntimeState, kind string) int {
	n := 0
	for _, l := range st.Leases {
		if l.LeaseKind() == kind {
			n++
		}
	}
	return n
}

// writeSupplyInbox mirrors alert edges into the existing lane-inbox shape. The
// inbox is a hint; the supply_alerts table remains authoritative.
func writeSupplyInbox(root string, transitions []bridgedb.SupplyAlertTransition) error {
	for _, tr := range transitions {
		if _, err := laneinbox.NotifyLifecycle(root, "supply-watermark-alerts", "supply-watermark",
			"milestone", tr.Marker, tr.Summary, "", "", ""); err != nil {
			return err
		}
	}
	return nil
}
