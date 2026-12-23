package dash

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/lanelledger"
)

// laneLedgerDBPath resolves the unified DB used by the lane-ledger API.
func (c *Collector) laneLedgerDBPath() string {
	if strings.TrimSpace(c.cfg.LaneLedgerPath) != "" {
		return c.cfg.LaneLedgerPath
	}
	if strings.TrimSpace(c.cfg.BridgeDBPath) != "" {
		return c.cfg.BridgeDBPath
	}
	return bridgedb.DefaultPath()
}

func (c *Collector) openLaneLedgerRO(r *http.Request) (*lanelledger.Ledger, error) {
	path := c.laneLedgerDBPath()
	return lanelledger.Open(r.Context(), lanelledger.Options{
		Path: path, Role: "dash", ReadOnly: true,
	})
}

func emptyLedgerSnapshot(path string) lanelledger.Snapshot {
	return lanelledger.Snapshot{
		GeneratedAt: time.Now().UnixMilli(), Path: path,
		Lanes: []lanelledger.Lane{}, Evaluations: []lanelledger.Evaluation{},
		ByModel: []lanelledger.AggregateRow{}, ByTaskClass: []lanelledger.AggregateRow{},
		Counts: map[string]int{}, Empty: true,
		SpawnCanary: lanelledger.UnknownSpawnCanary("database not found", lanelledger.SpawnCanaryOptions{}),
	}
}

// handleLaneLedger serves GET /api/lane-ledger (and snapshot/lanes/evaluations/
// lane read-only views). Missing DB/empty ledger is a 200 empty state.
func (c *Collector) handleLaneLedger(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "只接受 GET", http.StatusMethodNotAllowed)
		return
	}
	path := c.laneLedgerDBPath()
	ctx := r.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	p := strings.TrimSuffix(r.URL.Path, "/")
	if strings.HasSuffix(p, "/api/lane-ledger/spawn-canary") {
		q := r.URL.Query()
		var sinceMS int64
		if raw := strings.TrimSpace(q.Get("since")); raw != "" {
			n, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || n < 0 {
				http.Error(w, "since 需要非负 Unix ms", http.StatusBadRequest)
				return
			}
			sinceMS = n
		}
		res, err := lanelledger.ReadSpawnCanary(ctx, path, lanelledger.SpawnCanaryOptions{
			SinceMS: sinceMS, Window: queryInt(q.Get("window"), lanelledger.DefaultSpawnCanaryWindow),
		})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, res)
		return
	}
	l, err := c.openLaneLedgerRO(r)
	if err != nil {
		if errors.Is(err, lanelledger.ErrNoDB) {
			writeJSON(w, emptyLedgerSnapshot(path))
			return
		}
		http.Error(w, "lane ledger unavailable: "+err.Error(), http.StatusInternalServerError)
		return
	}
	defer l.Close()
	switch {
	case strings.HasSuffix(p, "/api/lane-ledger/lanes"):
		q := r.URL.Query()
		limit := queryInt(q.Get("limit"), 200)
		lanes, err := l.List(ctx, lanelledger.LaneFilter{
			State: q.Get("state"), Model: q.Get("model"),
			TaskClass: q.Get("task_class"), Limit: limit,
		})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, lanes)
		return
	case strings.HasSuffix(p, "/api/lane-ledger/export.md") || strings.HasSuffix(p, "/api/lane-ledger/export"):
		var b strings.Builder
		if _, err := l.ExportMarkdown(ctx, &b, lanelledger.MarkdownOptions{
			View: r.URL.Query().Get("view"), Limit: queryInt(r.URL.Query().Get("limit"), 500),
		}); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		_, _ = w.Write([]byte(b.String()))
		return
	case strings.HasSuffix(p, "/api/lane-ledger/events"):
		q := r.URL.Query()
		evs, err := l.ListLaneEvents(ctx, q.Get("lane_id"), queryInt(q.Get("limit"), 100))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, evs)
		return
	case strings.HasSuffix(p, "/api/lane-ledger/evaluations") || strings.HasSuffix(p, "/api/lane-ledger/evals"):
		limit := queryInt(r.URL.Query().Get("limit"), 200)
		evs, err := l.ListEvaluations(ctx, limit)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, evs)
		return
	case strings.HasSuffix(p, "/api/lane-ledger/lane") || strings.Contains(p, "/api/lane-ledger/lanes/"):
		id := strings.TrimSpace(r.URL.Query().Get("id"))
		if id == "" && strings.Contains(p, "/api/lane-ledger/lanes/") {
			idx := strings.LastIndex(p, "/api/lane-ledger/lanes/")
			id = strings.TrimSpace(p[idx+len("/api/lane-ledger/lanes/"):])
		}
		if id == "" {
			http.Error(w, "需要 lane id", http.StatusBadRequest)
			return
		}
		lane, err := l.Get(ctx, id)
		if errors.Is(err, lanelledger.ErrNotFound) {
			http.Error(w, "lane not found", http.StatusNotFound)
			return
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		ev, has, _ := l.GetEvaluation(ctx, lane.LaneID)
		out := struct {
			Lane       lanelledger.Lane        `json:"lane"`
			Evaluation *lanelledger.Evaluation `json:"evaluation,omitempty"`
		}{Lane: lane}
		if has {
			out.Evaluation = &ev
		}
		writeJSON(w, out)
		return
	default:
		snap, err := l.Snapshot(ctx)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, snap)
		return
	}
}

func queryInt(s string, def int) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n <= 0 {
		return def
	}
	return n
}
