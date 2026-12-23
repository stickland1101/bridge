package dash

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/fslock"
)

const (
	// DashDBReadMarkerEnv overrides the persistent applied marker path.
	DashDBReadMarkerEnv = "BRIDGE_DASH_DB_READ_MARKER"
	// DashDBReadShadowLedgerEnv overrides the append-only shadow ledger path.
	DashDBReadShadowLedgerEnv = "BRIDGE_DASH_DB_READ_SHADOW_LEDGER"
	// DashDBReadNowDateEnv is the test/ops date gate (YYYY-MM-DD); it lets a
	// lease verify the post-review-date switch without changing the clock.
	DashDBReadNowDateEnv = "DASH_DB_READ_NOW_DATE"

	dashDBReadMarkerVersion = 1
)

// DBReadAppliedMarker is the on-disk evidence of the cutover state reported by
// the dash process. It is written atomically with mode 0600 and only applied=true
// is emitted after the explicit enable flag clears the review-date gate.
type DBReadAppliedMarker struct {
	Version    int    `json:"version"`
	Applied    bool   `json:"applied"`
	Reason     string `json:"reason"`
	ComputedAt int64  `json:"computed_at"`
}

// DefaultDBReadMarkerPath resolves the persistent applied marker path.
func DefaultDBReadMarkerPath() string {
	if p := strings.TrimSpace(os.Getenv(DashDBReadMarkerEnv)); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Join(home, ".local", "state", "bridge", "dash-db-read-applied.json")
}

// DashDBReadNow returns the cutover gate clock. DASH_DB_READ_NOW_DATE is an
// explicit YYYY-MM-DD override used by read-only cutover verification; an
// invalid value fails closed as a zero time (still inside the shadow window).
func DashDBReadNow() time.Time {
	if raw := strings.TrimSpace(os.Getenv(DashDBReadNowDateEnv)); raw != "" {
		t, err := time.Parse("2006-01-02", raw)
		if err != nil {
			return time.Time{}
		}
		return t
	}
	return time.Now()
}

func readDBReadAppliedMarker(path string) (DBReadAppliedMarker, error) {
	st, err := os.Stat(path)
	if err != nil {
		return DBReadAppliedMarker{}, err
	}
	if st.IsDir() {
		return DBReadAppliedMarker{}, fmt.Errorf("marker path %s is a directory", path)
	}
	if mode := st.Mode().Perm(); mode&0o077 != 0 {
		return DBReadAppliedMarker{}, fmt.Errorf("marker mode %04o is group/world accessible (want 0600)", mode)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return DBReadAppliedMarker{}, err
	}
	var obj struct {
		Version    *int     `json:"version"`
		Applied    *bool    `json:"applied"`
		Reason     *string  `json:"reason"`
		ComputedAt *float64 `json:"computed_at"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return DBReadAppliedMarker{}, fmt.Errorf("malformed marker JSON: %w", err)
	}
	if obj.Version == nil || obj.Applied == nil || obj.Reason == nil || obj.ComputedAt == nil {
		return DBReadAppliedMarker{}, errors.New("marker missing required field")
	}
	if *obj.ComputedAt <= 0 {
		return DBReadAppliedMarker{}, errors.New("marker computed_at must be positive")
	}
	if *obj.Version != dashDBReadMarkerVersion {
		return DBReadAppliedMarker{}, fmt.Errorf("unsupported marker version %d", *obj.Version)
	}
	if strings.TrimSpace(*obj.Reason) == "" {
		return DBReadAppliedMarker{}, errors.New("marker reason is empty")
	}
	return DBReadAppliedMarker{
		Version:    *obj.Version,
		Applied:    *obj.Applied,
		Reason:     *obj.Reason,
		ComputedAt: int64(*obj.ComputedAt),
	}, nil
}

// syncDBReadAppliedMarker reconciles the on-disk marker with the current
// process state. Missing marker + applied=false is a no-op; a marker is only
// created once the explicit cutover switch is enabled. Existing malformed or
// over-permissive markers fail closed instead of being silently replaced.
func syncDBReadAppliedMarker(path string, applied bool, reason string, now time.Time) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "unknown"
	}
	if !applied {
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			return nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	_ = os.Chmod(lock.Name(), 0o600)
	if err := fslock.LockTimeout(lock, true, 5*time.Second); err != nil {
		return err
	}
	defer fslock.Unlock(lock)

	existing, err := readDBReadAppliedMarker(path)
	switch {
	case err == nil:
		if existing.Applied == applied && existing.Reason == reason {
			return nil
		}
	case errors.Is(err, os.ErrNotExist):
		if !applied {
			return nil
		}
	default:
		return fmt.Errorf("existing marker rejected: %w", err)
	}

	computedAt := now.UnixMilli()
	if computedAt <= 0 {
		computedAt = time.Now().UnixMilli()
	}
	raw, err := json.Marshal(DBReadAppliedMarker{
		Version:    dashDBReadMarkerVersion,
		Applied:    applied,
		Reason:     reason,
		ComputedAt: computedAt,
	})
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(path), ".dash-db-read-applied-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return err
	}
	return nil
}

// DBReadShadowLedgerRow is one append-only shadow observation. Applied is
// always false in the ledger: the ledger records observe-only comparisons even
// after an explicit cutover, so it never borrows authority from the live flag.
type DBReadShadowLedgerRow struct {
	TS         int64             `json:"ts"`
	Applied    bool              `json:"applied"`
	ReadOnly   bool              `json:"read_only"`
	Status     string            `json:"status"`
	Pools      map[string]string `json:"pools"`
	Freshness  string            `json:"freshness"`
	ReportedAt int64             `json:"generated_at_ms"`
}

func lastDBReadShadowLedgerTS(path string) (int64, bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() <= 0 {
		return 0, false
	}
	const tailBytes = 8192
	off := st.Size() - tailBytes
	if off < 0 {
		off = 0
	}
	buf := make([]byte, st.Size()-off)
	if _, err := f.ReadAt(buf, off); err != nil && len(buf) == 0 {
		return 0, false
	}
	lines := strings.Split(strings.TrimRight(string(buf), "\r\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		var row struct {
			TS *int64 `json:"ts"`
		}
		if err := json.Unmarshal([]byte(line), &row); err != nil || row.TS == nil {
			return 0, false
		}
		return *row.TS, true
	}
	return 0, false
}

func appendDBReadShadowLedger(path string, rep *DBReadShadowReport) error {
	path = strings.TrimSpace(path)
	if path == "" || rep == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	_ = os.Chmod(lock.Name(), 0o600)
	if err := fslock.LockTimeout(lock, true, 5*time.Second); err != nil {
		return err
	}
	defer fslock.Unlock(lock)

	ts := rep.GeneratedAtMS
	if ts <= 0 {
		ts = time.Now().UnixMilli()
	}
	if last, ok := lastDBReadShadowLedgerTS(path); ok && ts < last {
		ts = last
	}
	pools := make(map[string]string, len(rep.Pools))
	for _, p := range rep.Pools {
		pools[p.Pool] = p.Status
	}
	row := DBReadShadowLedgerRow{
		TS:         ts,
		Applied:    false,
		ReadOnly:   true,
		Status:     rep.Status,
		Pools:      pools,
		Freshness:  rep.Freshness.Status,
		ReportedAt: rep.GeneratedAtMS,
	}
	raw, err := json.Marshal(row)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_ = os.Chmod(path, 0o600)
	if _, err := f.Write(raw); err != nil {
		return err
	}
	return nil
}

func (c *Collector) dbReadMarkerPath() string {
	if c != nil && strings.TrimSpace(c.cfg.DBReadMarkerPath) != "" {
		return strings.TrimSpace(c.cfg.DBReadMarkerPath)
	}
	return DefaultDBReadMarkerPath()
}

// applyDBReadCutoverState is the only place that flips Applied=true. It
// requires the explicit switch, review date, and a successfully persisted
// marker; any marker error fails closed and leaves Applied=false.
func (c *Collector) applyDBReadCutoverState(rep *DBReadShadowReport) {
	if rep == nil {
		return
	}
	applied, reason := DashDBReadCutoverStatus(c.cfg.DashDBReadEnable, DashDBReadNow())
	rep.Applied = false
	markerPath := c.dbReadMarkerPath()
	if applied {
		if markerPath == "" {
			fmt.Fprintln(os.Stderr, "dash: db-read-cutover marker path unavailable; applied=false")
			return
		}
		if err := syncDBReadAppliedMarker(markerPath, true, reason, time.Now()); err != nil {
			fmt.Fprintf(os.Stderr, "dash: db-read-cutover marker write failed: %v\n", err)
			return
		}
		rep.Applied = true
		return
	}
	if markerPath != "" {
		if err := syncDBReadAppliedMarker(markerPath, false, reason, time.Now()); err != nil {
			fmt.Fprintf(os.Stderr, "dash: db-read-cutover marker clear failed: %v\n", err)
		}
	}
}
