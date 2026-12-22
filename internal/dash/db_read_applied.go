package dash

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Cutover evidence wiring. The shadow compare itself never mutates traffic;
// applied is resolved from the explicit read switch plus a persistent marker
// so an in-memory true can never be mistaken for a real cutover. The marker is
// only written when the switch is enabled (or explicitly rolled back), which
// keeps default-off processes and unit tests from touching the user's HOME.
const (
	DashDBReadMarkerEnv = "BRIDGE_DASH_DB_READ_MARKER"
	// DashDBReadNowEnv mirrors scripts/dash-db-read-cutover-status.sh so the
	// same review-date simulation can be used for smoke verification. It only
	// affects the date gate; the explicit enable switch is still required.
	DashDBReadNowEnv = "DASH_DB_READ_NOW_DATE"

	dashDBReadMarkerVersion = 1
)

func dashDBReadNow() time.Time {
	if raw := strings.TrimSpace(os.Getenv(DashDBReadNowEnv)); raw != "" {
		if t, err := time.Parse("2006-01-02", raw); err == nil {
			return t
		}
	}
	return time.Now()
}

func dashDBReadMarkerPath() string {
	if p := strings.TrimSpace(os.Getenv(DashDBReadMarkerEnv)); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Join(home, ".local", "state", "bridge", "dash-db-read-applied.json")
}

type dashDBReadAppliedMarker struct {
	Version    int    `json:"version"`
	Applied    bool   `json:"applied"`
	Reason     string `json:"reason"`
	ComputedAt int64  `json:"computed_at"`
}

// dashDBReadAppliedState resolves the cutover switch and, when enabled,
// persists then re-reads the marker. Any write/read failure is UNKNOWN
// (applied=false with a reason), never a hopeful PASS.
func (c *Collector) dashDBReadAppliedState(now time.Time) (bool, string) {
	enabled, reason := DashDBReadCutoverStatus(c.cfg.DashDBReadEnable, now)
	if !enabled {
		return false, reason
	}
	path := dashDBReadMarkerPath()
	if path == "" {
		return false, "marker_path_unavailable"
	}
	marker := dashDBReadAppliedMarker{
		Version: dashDBReadMarkerVersion, Applied: true, Reason: reason,
		ComputedAt: time.Now().Unix(),
	}
	if err := writeDashDBReadMarker(path, marker); err != nil {
		return false, "marker_write_failed"
	}
	if err := verifyDashDBReadMarker(path); err != nil {
		return false, "marker_verify_failed"
	}
	return true, reason
}

func writeDashDBReadMarker(path string, marker dashDBReadAppliedMarker) error {
	raw, err := json.Marshal(marker)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if old, err := os.ReadFile(path); err == nil && string(old) == string(raw) {
		return os.Chmod(path, 0o600)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".dash-db-read-applied-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

func verifyDashDBReadMarker(path string) error {
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("marker mode %04o is group/world accessible", fi.Mode().Perm())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var marker dashDBReadAppliedMarker
	if err := json.Unmarshal(raw, &marker); err != nil {
		return err
	}
	if marker.Version != dashDBReadMarkerVersion || !marker.Applied ||
		strings.TrimSpace(marker.Reason) == "" || marker.ComputedAt <= 0 {
		return fmt.Errorf("malformed applied marker")
	}
	return nil
}

// dbReadShadowLedgerEntry is the append-only audit record. applied is always
// false here: the ledger records the shadow compare even after the read switch
// is enabled, so it can never be mistaken for a traffic mutation.
type dbReadShadowLedgerEntry struct {
	TS        int64             `json:"ts"`
	Applied   bool              `json:"applied"`
	Status    string            `json:"status"`
	Pools     map[string]string `json:"pools"`
	Freshness string            `json:"freshness"`
}

func (c *Collector) appendDBReadShadowLedger(rep *DBReadShadowReport) error {
	path := strings.TrimSpace(c.cfg.DashDBReadShadowLedgerPath)
	if path == "" || rep == nil {
		return nil
	}
	entry := dbReadShadowLedgerEntry{
		TS: rep.GeneratedAtMS, Applied: false, Status: rep.Status,
		Pools: map[string]string{}, Freshness: rep.Freshness.Status,
	}
	for _, p := range rep.Pools {
		entry.Pools[p.Pool] = p.Status
	}
	raw, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(raw, '\n')); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
