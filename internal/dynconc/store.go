package dynconc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

// LoadPolicy reads the hot-reloadable policy. A never-written policy uses the
// built-in defaults with Revision 0 so the first save becomes revision 1.
func LoadPolicy(ctx context.Context, db *bridgedb.Store) (Policy, error) {
	if db == nil {
		return DefaultPolicy(), nil
	}
	rec, err := db.LoadDynconcPolicy(ctx)
	if errors.Is(err, bridgedb.ErrNotFound) {
		p := DefaultPolicy()
		p.Revision = 0
		return p, nil
	}
	if err != nil {
		return Policy{}, err
	}
	p, err := ParsePolicyJSON([]byte(rec.PolicyJSON))
	if err != nil {
		return Policy{}, err
	}
	p.Revision = rec.Revision
	// One-time legacy default cleanup: revision 1 with the old 18/18 pair was
	// the shipped default, not a measured limit. Any explicit later write
	// bumps the revision, so a real operator-set 18 is preserved.
	if p.Revision == 1 && p.HardMax == 18 && p.UserMax == 18 {
		p.HardMax = 0
		p.UserMax = 0
	}
	return p, nil
}

// SavePolicy increments the revision and persists the normalized policy.
func SavePolicy(ctx context.Context, db *bridgedb.Store, p Policy) (Policy, error) {
	if db == nil {
		return Policy{}, fmt.Errorf("dynconc: nil db")
	}
	old, err := db.LoadDynconcPolicy(ctx)
	if err != nil && !errors.Is(err, bridgedb.ErrNotFound) {
		return Policy{}, err
	}
	p = p.Normalize()
	p.Revision = old.Revision + 1
	raw, err := json.Marshal(p)
	if err != nil {
		return Policy{}, fmt.Errorf("dynconc: encode policy: %w", err)
	}
	if err := db.SaveDynconcPolicy(ctx, bridgedb.DynconcPolicyRecord{
		Revision: p.Revision, UpdatedAtMS: time.Now().UnixMilli(), PolicyJSON: string(raw),
	}); err != nil {
		return Policy{}, err
	}
	return p, nil
}

func LoadState(ctx context.Context, db *bridgedb.Store) (State, error) {
	if db == nil {
		return State{}, nil
	}
	rec, err := db.LoadDynconcState(ctx)
	if err != nil {
		return State{}, err
	}
	st := State{
		Target:       rec.Target,
		Breaker:      BreakerState{Level: rec.BreakerLevel, UntilMS: rec.BreakerUntilMS},
		LastSpawnOK:  rec.LastSpawnOK,
		LastLongStop: rec.LastLongStop,
		Last429:      rec.Last429,
		UpdatedAtMS:  rec.UpdatedAtMS,
	}
	if st.Breaker.UntilMS > 0 {
		st.Breaker.State = "open"
	} else {
		st.Breaker.State = "closed"
	}
	return st, nil
}

func SaveState(ctx context.Context, db *bridgedb.Store, st State) error {
	if db == nil {
		return nil
	}
	return db.SaveDynconcState(ctx, bridgedb.DynconcStateRecord{
		Target: st.Target, BreakerUntilMS: st.Breaker.UntilMS, BreakerLevel: st.Breaker.Level,
		LastSpawnOK: st.LastSpawnOK, LastLongStop: st.LastLongStop, Last429: st.Last429,
		UpdatedAtMS: st.UpdatedAtMS,
	})
}

// RunTick is the full shadow tick: load policy/state, observe, decide, persist
// the decision and the next state. It never dispatches or kills anything.
func RunTick(ctx context.Context, db *bridgedb.Store, col *Collector) (Decision, Observation, Policy, error) {
	pol, err := LoadPolicy(ctx, db)
	if err != nil {
		return Decision{}, Observation{}, Policy{}, err
	}
	if col == nil {
		col = &Collector{DB: db}
	}
	col.Pol = pol
	obs := col.Collect(ctx)
	st, err := LoadState(ctx, db)
	if err != nil {
		return Decision{}, Observation{}, pol, err
	}
	dec, next := Decide(obs, pol, st, obs.AtMS)
	if db != nil {
		// Log the decision before advancing state: an audit row is never lost
		// because a later state write failed.
		if err := recordDecision(ctx, db, obs, dec, pol.Revision); err != nil {
			return dec, obs, pol, err
		}
		if err := SaveState(ctx, db, next); err != nil {
			return dec, obs, pol, err
		}
	}
	return dec, obs, pol, nil
}

func recordDecision(ctx context.Context, db *bridgedb.Store, obs Observation, dec Decision, rev int) error {
	full, err := json.Marshal(obs)
	if err != nil {
		return fmt.Errorf("dynconc: encode observation: %w", err)
	}
	tick := bridgedb.DynconcTickRecord{
		TickID: dec.TickID, AtMS: dec.AtMS, Mode: dec.Mode,
		OldTarget: dec.OldTarget, Desired: dec.Desired, Clamped: dec.Clamped,
		ReasonCodes: joinReasons(dec.ReasonCodes), BreakerState: dec.Breaker.State,
		BreakerUntilMS: dec.Breaker.UntilMS, InputSummary: dec.InputSummary,
		PolicyRevision: rev, MetricsJSON: string(full), CreatedAtMS: dec.AtMS,
	}
	groups := []struct {
		name  string
		v     any
		known bool
		src   string
		at    int64
	}{
		{"supply", obs.Supply, obs.Supply.Known, obs.Supply.Status, obs.Supply.ObservedAtMS},
		{"demand", obs.Demand, obs.Demand.Known, obs.Demand.Source, obs.Demand.ObservedAtMS},
		{"inflight", obs.Inflight, obs.Inflight.Known, obs.Inflight.Source, obs.Inflight.ObservedAtMS},
		{"control", obs.Control, obs.Control.Status == StatusOK || obs.Control.Status == StatusPartial, obs.Control.Source, obs.Control.ObservedAtMS},
	}
	var metrics []bridgedb.DynconcMetricRecord
	for _, g := range groups {
		raw, err := json.Marshal(g.v)
		if err != nil {
			return fmt.Errorf("dynconc: encode %s metrics: %w", g.name, err)
		}
		metrics = append(metrics, bridgedb.DynconcMetricRecord{
			TickID: dec.TickID, Group: g.name, Known: g.known, Source: g.src,
			ObservedAtMS: g.at, PayloadJSON: string(raw),
		})
	}
	return db.AppendDynconcTick(ctx, tick, metrics, 0)
}

func joinReasons(reasons []string) string {
	out := ""
	for i, r := range reasons {
		if i > 0 {
			out += ","
		}
		out += r
	}
	return out
}
