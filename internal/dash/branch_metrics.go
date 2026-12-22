package dash

import (
	"errors"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/branchmetrics"
	"github.com/stickland1101/bridge/internal/bridgedb"
)

func (c *Collector) branchMetricsDBPath() string {
	if strings.TrimSpace(c.cfg.BranchMetricsDBPath) != "" {
		return c.cfg.BranchMetricsDBPath
	}
	if strings.TrimSpace(c.cfg.LaneLedgerPath) != "" {
		return c.cfg.LaneLedgerPath
	}
	if strings.TrimSpace(c.cfg.BridgeDBPath) != "" {
		return c.cfg.BridgeDBPath
	}
	return bridgedb.DefaultPath()
}

// BranchMetricsKeeper is one named keeper pointer emitted by the metrics view.
type BranchMetricsKeeper struct {
	Repo    string `json:"repo"`
	Alert   string `json:"alert"`
	Pointer string `json:"pointer"`
}

// BranchMetricsView is the DB-only dash payload. It never probes git: every
// repo is present, missing rows are UNKNOWN with explicit freshness.
type BranchMetricsView struct {
	AtMS      int64                   `json:"at_ms"`
	DBPath    string                  `json:"db_path"`
	DBPresent bool                    `json:"db_present"`
	MaxAgeS   int64                   `json:"max_age_s"`
	Repos     []branchmetrics.Metrics `json:"repos"`
	Keeper    []BranchMetricsKeeper   `json:"keeper"`
	Error     string                  `json:"error,omitempty"`
}

func (c *Collector) branchMetricsRepoNames() []string {
	raw := strings.TrimSpace(c.cfg.BranchMetricsRepos)
	if raw == "" {
		raw = branchmetrics.DefaultRepoList
	}
	var names []string
	for _, p := range strings.Split(raw, ",") {
		if p = strings.TrimSpace(p); p != "" {
			names = append(names, p)
		}
	}
	return names
}

func (c *Collector) branchMetricsMaxAge() time.Duration {
	if c.cfg.BranchMetricsMaxAge > 0 {
		return c.cfg.BranchMetricsMaxAge
	}
	return branchmetrics.DefaultMaxAge
}

func (c *Collector) unknownBranchMetricsRepos(view *BranchMetricsView, now time.Time, maxAge time.Duration) {
	for _, name := range c.branchMetricsRepoNames() {
		view.Repos = append(view.Repos, branchmetrics.Refresh(branchmetrics.Metrics{Repo: name}, now, maxAge))
	}
}

// handleBranchMetrics serves GET /api/branch-metrics from the unified DB only.
func (c *Collector) handleBranchMetrics(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "只接受 GET", http.StatusMethodNotAllowed)
		return
	}
	now := time.Now().UTC()
	maxAge := c.branchMetricsMaxAge()
	path := c.branchMetricsDBPath()
	view := BranchMetricsView{
		AtMS: now.UnixMilli(), DBPath: path, MaxAgeS: int64(maxAge / time.Second),
		Keeper: []BranchMetricsKeeper{},
	}
	if _, err := os.Stat(path); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			view.Error = err.Error()
		}
		c.unknownBranchMetricsRepos(&view, now, maxAge)
		writeJSON(w, view)
		return
	}
	view.DBPresent = true
	store, err := bridgedb.OpenSnapshotReadOnly(r.Context(), path)
	if err != nil {
		view.Error = err.Error()
		c.unknownBranchMetricsRepos(&view, now, maxAge)
		writeJSON(w, view)
		return
	}
	defer store.Close()
	rows, err := store.ListBranchMetrics(r.Context())
	if err != nil {
		view.Error = err.Error()
		c.unknownBranchMetricsRepos(&view, now, maxAge)
		writeJSON(w, view)
		return
	}
	byRepo := map[string]branchmetrics.Metrics{}
	for _, row := range rows {
		byRepo[row.Repo] = branchmetrics.MetricsFromRow(row)
	}
	for _, name := range c.branchMetricsRepoNames() {
		m, ok := byRepo[name]
		if !ok {
			m = branchmetrics.Metrics{Repo: name}
		}
		m = branchmetrics.Refresh(m, now, maxAge)
		view.Repos = append(view.Repos, m)
		if m.KeeperAlert != "" {
			view.Keeper = append(view.Keeper, BranchMetricsKeeper{Repo: name, Alert: m.KeeperAlert, Pointer: m.KeeperPointer})
		}
	}
	writeJSON(w, view)
}
