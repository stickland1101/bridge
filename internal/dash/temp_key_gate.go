package dash

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/channelhealth"
	"github.com/stickland1101/bridge/internal/credbroker"
	"github.com/stickland1101/bridge/internal/tempkeygate"
)

// temp-key S3 auto-removal gate wiring. The policy is environment-driven so a
// deployment can change TTLs without a new flag surface; every reader is
// registered in docs/lifecycle-registry.md.

type tempKeyGateRequest struct {
	Apply  bool  `json:"apply"`
	Shadow *bool `json:"shadow"`
}

func tempKeyGateBoolEnv(name string, def bool) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(name))) {
	case "":
		return def
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off", "disabled":
		return false
	default:
		return def
	}
}

func tempKeyGateDurationEnv(name string, def time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return def
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < 0 {
		return def
	}
	return d
}

func tempKeyGateIntEnv(name string, def int) int {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return def
	}
	return n
}

func tempKeyGatePolicyFromEnv() tempkeygate.Policy {
	p := tempkeygate.DefaultPolicy()
	p.TTL = tempKeyGateDurationEnv("BRIDGE_TEMP_KEY_TTL", p.TTL)
	p.IsolationGrace = tempKeyGateDurationEnv("BRIDGE_TEMP_KEY_ISOLATION_GRACE", p.IsolationGrace)
	p.ProbeFailureLimit = tempKeyGateIntEnv("BRIDGE_TEMP_KEY_PROBE_FAILURE_LIMIT", p.ProbeFailureLimit)
	p.AuthFailureLimit = tempKeyGateIntEnv("BRIDGE_TEMP_KEY_AUTH_FAILURE_LIMIT", p.AuthFailureLimit)
	p.QuotaFailureLimit = tempKeyGateIntEnv("BRIDGE_TEMP_KEY_QUOTA_FAILURE_LIMIT", p.QuotaFailureLimit)
	p.QualityFailureLimit = tempKeyGateIntEnv("BRIDGE_TEMP_KEY_QUALITY_FAILURE_LIMIT", p.QualityFailureLimit)
	p.Shadow = tempKeyGateBoolEnv("BRIDGE_TEMP_KEY_GATE_SHADOW", p.Shadow)
	p.MaxShadow = tempKeyGateDurationEnv("BRIDGE_TEMP_KEY_SHADOW_MAX", p.MaxShadow)
	return p.Normalized()
}

// tempKeyGateSweepInterval returns how often the background apply sweep runs.
// Shadow mode never sweeps on its own: it stays observational and is driven by
// the explicit POST endpoint. Apply mode (shadow=false) sweeps by default; an
// interval of 0 disables the ticker without changing the explicit endpoint.
func tempKeyGateSweepInterval() time.Duration {
	if tempKeyGateDisabled() || tempKeyGatePolicyFromEnv().Shadow {
		return 0
	}
	raw := strings.TrimSpace(os.Getenv("BRIDGE_TEMP_KEY_GATE_INTERVAL"))
	if raw == "" {
		return time.Minute
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < 0 {
		return time.Minute
	}
	if d == 0 {
		return 0
	}
	if d < 100*time.Millisecond {
		return 100 * time.Millisecond
	}
	return d
}

func tempKeyGateDisabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("BRIDGE_TEMP_KEY_GATE_DISABLED"))) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off", "disabled":
		return false
	}
	return false
}

func (c *Collector) tempKeyGate() *tempkeygate.Gate {
	c.tempKeyGateMu.Lock()
	defer c.tempKeyGateMu.Unlock()
	if c.tempKeyGateState == nil {
		c.tempKeyGateState = tempkeygate.NewGate(tempKeyGatePolicyFromEnv())
	}
	return c.tempKeyGateState
}

func (c *Collector) tempKeyShadowLogPath() string {
	if p := strings.TrimSpace(os.Getenv("BRIDGE_TEMP_KEY_SHADOW_LOG")); p != "" {
		return expandTempKeyPath(p)
	}
	models := c.tempKeysModelsPath()
	if models == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(models), "temp-key-gate-shadow.jsonl")
}

func tempKeyGateClassification(row bridgedb.TempKeyPoolEntry) channelhealth.Classification {
	switch strings.ToLower(strings.TrimSpace(row.ProbeStatus)) {
	case "ok":
		return channelhealth.ClassOK
	case "auth_disabled":
		return channelhealth.ClassAuthDisabled
	case "rate_limited", "quota_exhausted":
		return channelhealth.ClassRateLimited
	case "malformed":
		return channelhealth.ClassMalformed
	case "forbidden":
		return channelhealth.ClassForbidden
	case "timeout":
		return channelhealth.ClassTimeout
	case "upstream_down":
		return channelhealth.ClassUpstreamDown
	default:
		return channelhealth.ClassNoData
	}
}

func tempKeyGateEntry(row bridgedb.TempKeyPoolEntry) tempkeygate.Entry {
	return tempkeygate.Entry{
		Name: row.Name, EntryRef: row.Entry, Provider: row.Provider,
		CreatedAtMS: row.CreatedAtMS, UpdatedAtMS: row.UpdatedAtMS,
		ExpiresAtMS: row.ExpiresAtMS, State: row.State,
		Classification:      tempKeyGateClassification(row),
		ConsecutiveFailures: row.ConsecutiveFailures,
		QualityFailures:     row.QualityFailures,
		IsolatedAtMS:        row.IsolatedAtMS,
		IsolateReason:       row.IsolateReason,
		LastFailureAtMS:     row.LastFailureAtMS,
		RetireAtMS:          row.RetireAtMS,
	}
}

func (c *Collector) tempKeyGateSnapshot(ctx context.Context) ([]tempkeygate.Entry, []bridgedb.TempKeyPoolEntry, error) {
	rows, _, err := c.listTempKeyPool(ctx)
	if err != nil {
		return nil, nil, err
	}
	entries := make([]tempkeygate.Entry, 0, len(rows))
	for _, row := range rows {
		entries = append(entries, tempKeyGateEntry(row))
	}
	return entries, rows, nil
}

func (c *Collector) handleTempKeyGate(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		if !c.requireAdminRole(w, r, "temp-keys.gate", "") {
			return
		}
		if tempKeyGateDisabled() {
			writeJSON(w, map[string]any{"ok": true, "enabled": false, "reason": "gate_disabled"})
			return
		}
		entries, _, err := c.tempKeyGateSnapshot(r.Context())
		if err != nil {
			writeJSONStatus(w, http.StatusServiceUnavailable, map[string]any{
				"ok": false, "error": "读取临时 key 池失败：" + err.Error()})
			return
		}
		g := c.tempKeyGate()
		now := time.Now().UTC()
		logPath := c.tempKeyShadowLogPath()
		if g.FirstShadowAtMS() == 0 {
			g.NoteShadowStart(tempkeygate.ReadShadowStartMS(logPath))
		}
		decisions := g.PlanAt(entries, now)
		rec := g.ShadowRecord(decisions, now)
		writeJSON(w, map[string]any{
			"ok": true, "enabled": true, "shadow": g.Policy().Shadow,
			"cutover_exit_at_ms": rec.CutoverExitAtMS,
			"cutover_max_ms":     rec.CutoverMaxMS,
			"cutover_overdue":    rec.CutoverOverdue,
			"decisions":          decisions,
		})
	case http.MethodPost:
		if !c.requireAdmin(w, r, "temp-keys.gate", "") {
			return
		}
		if tempKeyGateDisabled() {
			writeJSONStatus(w, http.StatusServiceUnavailable, map[string]any{
				"ok": false, "code": "gate_disabled", "error": "临时 key 自动移除门已关闭"})
			return
		}
		var req tempKeyGateRequest
		if r.Body != nil {
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil &&
				!errors.Is(err, os.ErrClosed) && err.Error() != "EOF" {
				writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json"})
				return
			}
		}
		entries, rows, err := c.tempKeyGateSnapshot(r.Context())
		if err != nil {
			writeJSONStatus(w, http.StatusServiceUnavailable, map[string]any{
				"ok": false, "error": "读取临时 key 池失败：" + err.Error()})
			return
		}
		g := c.tempKeyGate()
		p := g.Policy()
		shadow := p.Shadow
		if req.Shadow != nil {
			shadow = *req.Shadow
		}
		apply := req.Apply && !shadow
		now := time.Now().UTC()
		logPath := c.tempKeyShadowLogPath()
		if g.FirstShadowAtMS() == 0 {
			g.NoteShadowStart(tempkeygate.ReadShadowStartMS(logPath))
		}
		decisions := g.PlanAt(entries, now)

		if shadow {
			rec := g.ShadowRecord(decisions, now)
			if err := tempkeygate.AppendShadowLog(logPath, rec); err != nil {
				writeJSONStatus(w, http.StatusInternalServerError, map[string]any{
					"ok": false, "code": "shadow_log_failed", "error": err.Error()})
				return
			}
			writeJSON(w, map[string]any{
				"ok": true, "shadow": true, "applied": false,
				"cutover_exit_at_ms": rec.CutoverExitAtMS,
				"cutover_max_ms":     rec.CutoverMaxMS,
				"cutover_overdue":    rec.CutoverOverdue,
				"decisions":          decisions,
			})
			return
		}
		if !apply {
			writeJSON(w, map[string]any{
				"ok": true, "shadow": false, "applied": false,
				"decisions": decisions,
			})
			return
		}
		applied, errs := c.applyTempKeyGate(r.Context(), principalName(r), rows, decisions)
		out := map[string]any{
			"ok": len(errs) == 0, "shadow": false, "applied": true,
			"decisions": applied,
		}
		if len(errs) > 0 {
			out["errors"] = errs
		}
		writeJSON(w, out)
	default:
		writeJSONStatus(w, http.StatusMethodNotAllowed, map[string]any{
			"ok": false, "error": "只接受 GET / POST"})
	}
}

// tempKeyGateSweep is the automatic apply tick. It reuses the same durable
// evidence and mutation path as POST /api/temp-keys/gate, but needs no admin
// request. Shadow mode is a no-op here (the explicit endpoint still records
// shadow decisions); the kill switch and in-flight leases are enforced by the
// shared gate/apply code.
func (c *Collector) tempKeyGateSweep(ctx context.Context) []string {
	if tempKeyGateDisabled() {
		return nil
	}
	g := c.tempKeyGate()
	if g.Policy().Shadow {
		return nil
	}
	entries, rows, err := c.tempKeyGateSnapshot(ctx)
	if err != nil {
		return []string{"snapshot: " + err.Error()}
	}
	if len(rows) == 0 {
		return nil
	}
	decisions := g.PlanAt(entries, time.Now().UTC())
	actionable := false
	for _, d := range decisions {
		if d.Action != tempkeygate.ActionHold {
			actionable = true
			break
		}
	}
	if !actionable {
		return nil
	}
	applied, errs := c.applyTempKeyGate(ctx, "temp-key-gate", rows, decisions)
	for _, d := range applied {
		if d.Applied || d.Deferred {
			fmt.Fprintf(os.Stderr, "dash: temp-key gate name=%s action=%s reason=%s in_flight=%d\n",
				d.Name, d.Action, d.Reason, d.InFlight)
		}
	}
	return errs
}

func filterTempKeyRows(rows []bridgedb.TempKeyPoolEntry, name string) []bridgedb.TempKeyPoolEntry {
	out := make([]bridgedb.TempKeyPoolEntry, 0, len(rows))
	for _, row := range rows {
		if row.Name == name {
			continue
		}
		out = append(out, row)
	}
	return out
}

// applyTempKeyGate mutates the pool only for non-shadow decisions. Isolate and
// retire remove the key from models.json but keep the DB row and secret so
// in-flight requests can finish; remove deletes all three with rollback.
func (c *Collector) applyTempKeyGate(ctx context.Context, actor string, rows []bridgedb.TempKeyPoolEntry, decisions []tempkeygate.Decision) ([]tempkeygate.Decision, []string) {
	c.tempKeyApplyMu.Lock()
	defer c.tempKeyApplyMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out := make([]tempkeygate.Decision, 0, len(decisions))
	var errs []string
	modelsPath := c.tempKeysModelsPath()
	snapshot, err := readTempKeyModelsSnapshot(modelsPath)
	if err != nil {
		return append(out, decisions...), []string{"models.json: " + err.Error()}
	}
	st, err := c.openTempKeyDBWrite()
	if err != nil {
		return append(out, decisions...), []string{"db: " + err.Error()}
	}
	defer st.Close()
	// Re-read under the apply mutex: the caller's snapshot may predate an
	// admission or deletion, and using it would drop that row from the
	// regenerated models.json projection.
	current, err := st.ListTempKeyPool(ctx)
	if err != nil {
		return append(out, decisions...), []string{"db list: " + err.Error()}
	}
	byName := make(map[string]bridgedb.TempKeyPoolEntry, len(current))
	for _, row := range current {
		byName[row.Name] = row
	}
	now := time.Now().UTC()

	for _, d := range decisions {
		row, ok := byName[d.Name]
		if !ok || (d.Action != tempkeygate.ActionIsolate && d.Action != tempkeygate.ActionRetire && d.Action != tempkeygate.ActionRemove) {
			out = append(out, d)
			continue
		}
		// A live lease always wins over a removal decision.
		if d.Action == tempkeygate.ActionRemove && c.tempKeyGate().InFlight(row.Name) > 0 {
			d.Action = tempkeygate.ActionRetire
			d.Deferred = true
			d.Reason += ":" + tempkeygate.ReasonInFlightDeferred
		}
		switch d.Action {
		case tempkeygate.ActionIsolate, tempkeygate.ActionRetire:
			next := row
			next.UpdatedAtMS = now.UnixMilli()
			next.IsolateReason = d.Reason
			next.ProbeStatus = d.Reason
			if d.Action == tempkeygate.ActionIsolate {
				next.State = bridgedb.TempKeyPoolStateIsolated
				next.IsolatedAtMS = now.UnixMilli()
			} else {
				next.State = bridgedb.TempKeyPoolStateRetiring
				next.RetireAtMS = now.UnixMilli()
			}
			if _, err := st.UpsertTempKeyPool(ctx, next); err != nil {
				errs = append(errs, d.Name+": db update: "+err.Error())
				out = append(out, d)
				continue
			}
			remaining := filterTempKeyRows(current, row.Name)
			modelsBytes, err := generateTempKeyModels(snapshot, current, remaining)
			if err == nil {
				err = writeTempKeyModelsAtomic(modelsPath, modelsBytes, snapshot.mode)
			}
			if err != nil {
				_, _ = st.UpsertTempKeyPool(ctx, row)
				errs = append(errs, d.Name+": models: "+err.Error())
				out = append(out, d)
				continue
			}
			snapshot.data, snapshot.existed = modelsBytes, true
			current = remaining
			d.Applied = true
		case tempkeygate.ActionRemove:
			remaining := filterTempKeyRows(current, row.Name)
			modelsBytes, err := generateTempKeyModels(snapshot, current, remaining)
			if err != nil {
				errs = append(errs, d.Name+": models precompute: "+err.Error())
				out = append(out, d)
				continue
			}
			deleted, err := st.DeleteTempKeyPool(ctx, row.Name)
			if err != nil || !deleted {
				errs = append(errs, fmt.Sprintf("%s: db delete: %v", d.Name, err))
				out = append(out, d)
				continue
			}
			if err := writeTempKeyModelsAtomic(modelsPath, modelsBytes, snapshot.mode); err != nil {
				_, _ = st.UpsertTempKeyPool(ctx, row)
				errs = append(errs, d.Name+": models: "+err.Error())
				out = append(out, d)
				continue
			}
			if err := c.tempKeyKeystoreDelete(actor, row.Entry); err != nil && !errors.Is(err, credbroker.ErrKeyNotFound) {
				_ = restoreTempKeyModels(snapshot)
				_, _ = st.UpsertTempKeyPool(ctx, row)
				errs = append(errs, d.Name+": keystore: "+err.Error())
				out = append(out, d)
				continue
			}
			snapshot.data, snapshot.existed = modelsBytes, true
			current = remaining
			d.Applied = true
		}
		out = append(out, d)
	}
	return out, errs
}
