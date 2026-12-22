package dash

import (
	"context"
	"net/http"
	"os"
	"strings"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

// flagsInventory is the read-only dash projection of the trunk flag registry.
// It is an explicit read side: missing DB/read permission is an error status,
// never a synthetic empty inventory.
type flagsInventory struct {
	OK      bool                 `json:"ok"`
	DB      string               `json:"db"`
	Flags   []bridgedb.Flag      `json:"flags"`
	Metrics bridgedb.FlagMetrics `json:"metrics"`
	Error   string               `json:"error,omitempty"`
}

func (c *Collector) handleFlagsInventory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	path := strings.TrimSpace(c.cfg.BridgeDBPath)
	if path == "" {
		http.Error(w, "flags DB not configured", http.StatusServiceUnavailable)
		return
	}
	if !c.cfg.LegacySQLiteReads {
		http.Error(w, "flags DB read requires -legacy-sqlite-reads", http.StatusServiceUnavailable)
		return
	}
	if _, err := os.Stat(path); err != nil {
		http.Error(w, "flags DB unavailable: "+err.Error(), http.StatusServiceUnavailable)
		return
	}
	ctx := context.Background()
	st, err := bridgedb.Open(ctx, bridgedb.Options{Path: path, Role: "dash-flags", ReadOnly: true, NoRegister: true})
	if err != nil {
		http.Error(w, "flags DB open: "+err.Error(), http.StatusServiceUnavailable)
		return
	}
	defer st.Close()
	flags, err := st.ListFlags(ctx, "")
	if err != nil {
		http.Error(w, "flags inventory: "+err.Error(), http.StatusInternalServerError)
		return
	}
	metrics, err := st.FlagMetrics(ctx, 0)
	if err != nil {
		http.Error(w, "flags metrics: "+err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, flagsInventory{OK: true, DB: path, Flags: flags, Metrics: metrics})
}
