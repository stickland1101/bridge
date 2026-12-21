package channelhealth

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/stickland1101/bridge/internal/fslock"
)

const stateVersion = 1

// ChannelState is the persisted breaker state for one channel.
type ChannelState struct {
	ID                  string         `json:"id"`
	State               CircuitState   `json:"state"`
	Classification      Classification `json:"classification"`
	ConsecutiveFailures int            `json:"consecutive_failures"`
	LastProbeAtMS       int64          `json:"last_probe_at_ms"`
	LastOKAtMS          int64          `json:"last_ok_at_ms,omitempty"`
	CooldownUntilMS     int64          `json:"cooldown_until_ms,omitempty"`
	LastError           string         `json:"last_error,omitempty"`
	ConfigHash          string         `json:"config_hash,omitempty"`
	ObservedPass        bool           `json:"observed_pass"`
	Quota               int            `json:"quota"`
	LastTransitionAtMS  int64          `json:"last_transition_at_ms,omitempty"`
	LastEventPath       string         `json:"last_event_path,omitempty"`
}

// StateFile is the persisted state document. Missing file = empty state.
type StateFile struct {
	Version   int                      `json:"version"`
	UpdatedAt int64                    `json:"updated_at_ms"`
	Channels  map[string]*ChannelState `json:"channels"`
}

func newState() *StateFile {
	return &StateFile{Version: stateVersion, Channels: map[string]*ChannelState{}}
}

// LoadState reads path. A missing file is empty state and not an error.
func LoadState(path string) (*StateFile, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return newState(), nil
		}
		return newState(), err
	}
	var st StateFile
	if len(raw) == 0 {
		return newState(), nil
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return newState(), fmt.Errorf("channel-health state decode %s: %w", path, err)
	}
	if st.Version == 0 {
		st.Version = stateVersion
	}
	if st.Channels == nil {
		st.Channels = map[string]*ChannelState{}
	}
	return &st, nil
}

// SaveState atomically replaces path (0600). Caller should usually hold the
// state lock via withStateLock.
func SaveState(path string, st *StateFile) error {
	if path == "" {
		return fmt.Errorf("channel-health state path empty")
	}
	if st.Version == 0 {
		st.Version = stateVersion
	}
	if st.Channels == nil {
		st.Channels = map[string]*ChannelState{}
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".channel-health-*.tmp")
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
	if _, err := tmp.Write(data); err != nil {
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
	return os.Chmod(path, 0o600)
}

// withStateLock takes an exclusive flock next to the state file and invokes fn.
func withStateLock(path string, fn func() error) error {
	if path == "" {
		return fmt.Errorf("channel-health state path empty")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	lockPath := path + ".lock"
	f, err := os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := fslock.Lock(f, true); err != nil {
		return err
	}
	defer fslock.Unlock(f)
	return fn()
}

func nowMS(t time.Time) int64     { return t.UTC().UnixMilli() }
func msToTime(ms int64) time.Time { return time.UnixMilli(ms).UTC() }
func msToISO(ms int64) string {
	if ms <= 0 {
		return ""
	}
	return msToTime(ms).Format(time.RFC3339Nano)
}

// shortCooldown computes base*2^(failures-1), capped at max.
func shortCooldown(base, max time.Duration, failures int) time.Duration {
	if failures < 1 {
		failures = 1
	}
	if base <= 0 {
		base = DefaultShortCooldown
	}
	if max <= 0 {
		max = DefaultMaxCooldown
	}
	if max < base {
		max = base
	}
	d := base
	for i := 1; i < failures; i++ {
		if d >= max/2 {
			return max
		}
		d *= 2
	}
	if d > max {
		d = max
	}
	return d
}

var _ = errors.Is
