// Package toolwatch implements the unclosed-tool watchdog and dead-lane
// reclaim path.
//
// It deliberately reuses existing evidence primitives instead of adding a
// second taxonomy:
//   - transcript open tools / waiting_token: dispatch.InspectTranscript
//   - heartbeat state: proto.Heartbeat (7414 frame extension) / sessionlog
//   - dead outcomes: lanelledger.RecordOutcomeWithState (7512 lane_outcomes)
//   - queue/requeue: lanequeue.EnqueueRequest (original ticket + checkpoint)
//   - executor death marks: execstate.DeadView
//
// Core rules:
//   - "stop-long" with a live heartbeat is only SUSPECT: never killed/dead.
//   - DEAD requires connection-state evidence (relay no session, lease dead,
//     executor dead mark, failed session end, or no heartbeat/data-plane
//     progress beyond the dead threshold). A long tool with heartbeat present
//     is never dead.
//   - waiting_token exempts a tool from timeout/silence death; explicit
//     connection death still wins.
//   - zero threshold = UNLIMITED (escape hatch): when any threshold field is
//     non-zero the struct is used verbatim, so a zero field disables that check.
package toolwatch

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/dispatch"
	"github.com/stickland1101/bridge/internal/execstate"
	"github.com/stickland1101/bridge/internal/lanelledger"
	"github.com/stickland1101/bridge/internal/sessionlog"
)

const (
	StateAlive   = "alive"
	StateSuspect = "suspect"
	StateDead    = "dead"
)

const (
	ReasonNoUnclosedTool           = "no_unclosed_tool"
	ReasonWaitingTokenExempt       = "waiting_token_exempt"
	ReasonRunningHeartbeatPresent  = "tool_running_heartbeat_present"
	ReasonStopLongHeartbeatPresent = "stop_long_heartbeat_present"
	ReasonNoHeartbeatDead          = "no_heartbeat_unclosed_tool_dead"
	ReasonNoHeartbeatSuspect       = "no_heartbeat_unclosed_tool_suspect"
	ReasonHeartbeatNoProgress      = "heartbeat_no_dataplane_progress"
	ReasonHeartbeatMissing         = "heartbeat_missing"
	ReasonConnectionDead           = "connection_dead"
	ReasonToolTimeoutNoHeartbeat   = "tool_timeout_no_heartbeat"
	ReasonHeartbeatWithinThreshold = "tool_running_within_threshold"
)

// Default thresholds sourced from measured repository constants:
//   - SuspectAfter 10m == lanequeue.DefaultSettleAfter
//   - ToolTimeout 10m == same measured settle grace; escalation only without heartbeat
//   - DeadAfter 30m == execstate.StaleAfter / sched remote queued timeout 1800s
//   - HeartbeatStaleAfter 75s == 3 * sessionclient.Config.PingEvery default 25s
const (
	DefaultSuspectAfter        = 10 * time.Minute
	DefaultToolTimeout         = 10 * time.Minute
	DefaultDeadAfter           = 30 * time.Minute
	DefaultHeartbeatStaleAfter = 75 * time.Second
)

// Thresholds controls suspect/dead escalation. Zero-value struct -> defaults;
// otherwise used verbatim and zero field = UNLIMITED (disabled check).
type Thresholds struct {
	SuspectAfter        time.Duration
	ToolTimeout         time.Duration
	DeadAfter           time.Duration
	HeartbeatStaleAfter time.Duration
}

func DefaultThresholds() Thresholds {
	return Thresholds{
		SuspectAfter:        DefaultSuspectAfter,
		ToolTimeout:         DefaultToolTimeout,
		DeadAfter:           DefaultDeadAfter,
		HeartbeatStaleAfter: DefaultHeartbeatStaleAfter,
	}
}

func (t Thresholds) Normalize() Thresholds {
	if t == (Thresholds{}) {
		return DefaultThresholds()
	}
	return t
}

func (t Thresholds) enabled(d time.Duration) bool { return d > 0 }

// Evidence is one watchdog decision input. Unknown timestamps stay zero and
// are never treated as proof of death.
type Evidence struct {
	LaneID     string
	TicketID   string
	DispatchID string
	SessionID  string
	Trace      string
	Branch     string
	Folder     string

	CurrentTool   string
	ToolCallID    string
	ToolElapsedMS int64
	WaitingToken  string
	OpenTools     []string

	HeartbeatAt    time.Time
	HeartbeatSeen  bool
	LastProgressAt time.Time
	LastEventAt    time.Time

	RelayNoSession     bool
	LeaseDead          bool
	LeaseExpiresAt     time.Time
	ExecutorDead       bool
	ExecutorDeadReason string
	SessionEnded       bool
	SessionEndedFail   bool

	TranscriptPath string
	EstimatedAt    time.Time
}

type Decision struct {
	State           string     `json:"state"`
	Reason          string     `json:"reason"`
	Suspect         bool       `json:"suspect"`
	Dead            bool       `json:"dead"`
	WaitingExempt   bool       `json:"waiting_exempt"`
	HeartbeatFresh  bool       `json:"heartbeat_fresh"`
	ToolElapsedMS   int64      `json:"tool_elapsed_ms,omitempty"`
	UnclosedTools   []string   `json:"unclosed_tools,omitempty"`
	ConnectionProof []string   `json:"connection_proof,omitempty"`
	Thresholds      Thresholds `json:"thresholds"`
	Now             time.Time  `json:"now"`
}

// Evaluate is the pure deterministic watchdog state machine.
func Evaluate(ev Evidence, th Thresholds, now time.Time) Decision {
	th = th.Normalize()
	if now.IsZero() {
		now = time.Now()
	}
	dec := Decision{State: StateAlive, Thresholds: th, Now: now, UnclosedTools: append([]string(nil), ev.OpenTools...)}
	hasOpen := len(ev.OpenTools) > 0 || strings.TrimSpace(ev.CurrentTool) != "" || strings.TrimSpace(ev.ToolCallID) != ""
	if !hasOpen {
		dec.Reason = ReasonNoUnclosedTool
		return dec
	}
	dec.HeartbeatFresh = ev.HeartbeatSeen && !ev.HeartbeatAt.IsZero()
	if dec.HeartbeatFresh && th.enabled(th.HeartbeatStaleAfter) && now.Sub(ev.HeartbeatAt) > th.HeartbeatStaleAfter {
		dec.HeartbeatFresh = false
	}
	elapsed := time.Duration(ev.ToolElapsedMS) * time.Millisecond
	if dec.HeartbeatFresh && elapsed <= 0 && !ev.HeartbeatAt.IsZero() && !ev.EstimatedAt.IsZero() {
		elapsed = now.Sub(ev.EstimatedAt)
	}
	if elapsed <= 0 && !ev.EstimatedAt.IsZero() {
		elapsed = now.Sub(ev.EstimatedAt)
	}
	if elapsed > 0 {
		dec.ToolElapsedMS = elapsed.Milliseconds()
	}
	progressAt := ev.LastProgressAt
	if progressAt.IsZero() {
		progressAt = ev.LastEventAt
	}
	conn := make([]string, 0, 4)
	if ev.RelayNoSession {
		conn = append(conn, "relay_no_session")
	}
	if ev.LeaseDead {
		conn = append(conn, "lease_dead")
	}
	if !ev.LeaseExpiresAt.IsZero() && !now.Before(ev.LeaseExpiresAt) {
		conn = append(conn, "lease_expired")
	}
	if ev.ExecutorDead {
		if ev.ExecutorDeadReason != "" {
			conn = append(conn, "executor_dead:"+ev.ExecutorDeadReason)
		} else {
			conn = append(conn, "executor_dead")
		}
	}
	if ev.SessionEnded && ev.SessionEndedFail {
		conn = append(conn, "session_end_failed")
	}
	dec.ConnectionProof = conn
	waiting := strings.TrimSpace(ev.WaitingToken) != ""
	dec.WaitingExempt = waiting
	if len(conn) > 0 {
		dec.State, dec.Reason = StateDead, ReasonConnectionDead
		dec.Dead = true
		return dec
	}
	if waiting {
		dec.State, dec.Reason = StateAlive, ReasonWaitingTokenExempt
		return dec
	}
	if ev.HeartbeatSeen && dec.HeartbeatFresh {
		// Fresh data-plane progress keeps even a very long tool ALIVE.
		// Fresh heartbeat without recent progress may be SUSPECT, never dead.
		progressFresh := false
		if !progressAt.IsZero() {
			progressFresh = true
			if th.enabled(th.SuspectAfter) && now.Sub(progressAt) >= th.SuspectAfter {
				progressFresh = false
			}
			if th.enabled(th.ToolTimeout) && now.Sub(progressAt) >= th.ToolTimeout {
				progressFresh = false
			}
		}
		if th.enabled(th.SuspectAfter) && !progressFresh && (elapsed >= th.SuspectAfter || !progressAt.IsZero()) {
			dec.State, dec.Reason = StateSuspect, ReasonStopLongHeartbeatPresent
			dec.Suspect = true
			return dec
		}
		if th.enabled(th.ToolTimeout) && !progressFresh && elapsed >= th.ToolTimeout {
			dec.State, dec.Reason = StateSuspect, ReasonStopLongHeartbeatPresent
			dec.Suspect = true
			return dec
		}
		dec.State, dec.Reason = StateAlive, ReasonRunningHeartbeatPresent
		return dec
	}
	// Heartbeat missing/stale beyond threshold = dead (with proof).
	noProgress := !progressAt.IsZero() && th.enabled(th.DeadAfter) && now.Sub(progressAt) >= th.DeadAfter
	hbAge := time.Duration(0)
	hbHasAge := ev.HeartbeatSeen && !ev.HeartbeatAt.IsZero()
	if hbHasAge {
		hbAge = now.Sub(ev.HeartbeatAt)
	}
	deadByHB := hbHasAge && th.enabled(th.DeadAfter) && hbAge >= th.DeadAfter
	deadBySilence := !hbHasAge && th.enabled(th.DeadAfter) && elapsed >= th.DeadAfter
	if deadByHB || noProgress || deadBySilence {
		dec.State, dec.Reason = StateDead, ReasonHeartbeatNoProgress
		if deadBySilence {
			dec.Reason = ReasonNoHeartbeatDead
		}
		if !hbHasAge {
			dec.ConnectionProof = append(dec.ConnectionProof, "heartbeat_missing")
		} else if deadByHB {
			dec.ConnectionProof = append(dec.ConnectionProof, "heartbeat_stale")
		}
		dec.Dead = true
		return dec
	}
	toolLate := th.enabled(th.ToolTimeout) && elapsed >= th.ToolTimeout
	if toolLate || (th.enabled(th.SuspectAfter) && elapsed >= th.SuspectAfter) {
		dec.State, dec.Reason = StateSuspect, ReasonNoHeartbeatSuspect
		if toolLate {
			dec.Reason = ReasonToolTimeoutNoHeartbeat
		}
		dec.Suspect = true
		return dec
	}
	if hbHasAge {
		dec.State, dec.Reason = StateSuspect, ReasonHeartbeatMissing
		dec.Suspect = true
		return dec
	}
	dec.State, dec.Reason = StateAlive, ReasonHeartbeatWithinThreshold
	return dec
}

type Options struct {
	Now            time.Time
	SessionLogPath string
	DeadPath       string
	Executor       string
	LeaseGrace     time.Duration
	SkipLog        bool
	SkipExecDead   bool
}

// CollectEvidence gathers evidence from a ledger lane plus live files.
// Missing files are UNKNOWN, never death.
func CollectEvidence(lane lanelledger.Lane, opts Options) Evidence {
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	ev := Evidence{
		LaneID: lane.LaneID, TicketID: lane.TicketID, DispatchID: lane.DispatchID,
		SessionID: lane.SessionID, Branch: lane.Branch, Folder: lane.Folder,
		TranscriptPath: lane.TranscriptPath,
	}
	if v, ok := lane.Metadata["trace"].(string); ok {
		ev.Trace = strings.TrimSpace(v)
	}
	if lane.LeaseExpiresAt > 0 {
		ev.LeaseExpiresAt = time.UnixMilli(lane.LeaseExpiresAt)
	}
	if lane.HeartbeatAt > 0 {
		ev.HeartbeatAt = unixMillisOrSeconds(lane.HeartbeatAt)
		ev.HeartbeatSeen = true
	}
	if lane.LastProgressAt > 0 {
		ev.LastProgressAt = unixMillisOrSeconds(lane.LastProgressAt)
	}
	if tr := strings.TrimSpace(lane.TranscriptPath); tr != "" {
		if info, err := dispatch.InspectTranscript(tr); err == nil && info.Exists {
			for _, t := range info.OpenTools {
				item := "tool_call " + t.ID
				if t.Title != "" {
					item += " (" + t.Title + ")"
				}
				ev.OpenTools = append(ev.OpenTools, item)
				if ev.ToolCallID == "" {
					ev.ToolCallID, ev.CurrentTool = t.ID, t.Title
				}
				if t.Opened > 0 {
					ev.EstimatedAt = unixMillisOrSeconds(t.Opened)
				}
			}
			if len(info.WaitingTokens) > 0 {
				ev.WaitingToken = info.WaitingTokens[len(info.WaitingTokens)-1]
			}
			if st, err := os.Stat(tr); err == nil {
				ev.LastEventAt = st.ModTime()
			}
		}
	}
	if !opts.SkipLog {
		path := opts.SessionLogPath
		if path == "" {
			path = sessionlog.DefaultPath()
		}
		if events, _, err := sessionlog.ReadTailChecked(path, 4096); err == nil {
			matches := func(e sessionlog.Event) bool {
				if e.Trace != "" && (e.Trace == ev.Trace || e.Trace == lane.ExternalID || e.Trace == lane.DispatchID) {
					return true
				}
				if ev.SessionID != "" && (e.ID == ev.SessionID || e.SID == ev.SessionID) {
					return true
				}
				if lane.ExternalID != "" && (e.ID == lane.ExternalID || e.SID == lane.ExternalID) {
					return true
				}
				return false
			}
			var lastHB sessionlog.Event
			hasHB := false
			for _, e := range events {
				if !matches(e) {
					continue
				}
				ts := eventTime(e)
				if ts.IsZero() {
					continue
				}
				switch e.Kind {
				case sessionlog.KindHeartbeat:
					if !hasHB || !ts.Before(eventTime(lastHB)) {
						lastHB, hasHB = e, true
					}
				case sessionlog.KindDisconnect:
					ev.SessionEnded, ev.SessionEndedFail = true, true
				case sessionlog.KindEnd:
					ev.SessionEnded = true
					if e.Fail || e.Code != 0 {
						ev.SessionEndedFail = true
					}
				}
			}
			if hasHB {
				ts := eventTime(lastHB)
				if ev.HeartbeatAt.IsZero() || ts.After(ev.HeartbeatAt) {
					ev.HeartbeatAt = ts
				}
				ev.HeartbeatSeen = true
				if lastHB.CurrentTool != "" {
					ev.CurrentTool = lastHB.CurrentTool
				}
				if lastHB.ToolCallID != "" {
					ev.ToolCallID = lastHB.ToolCallID
				}
				if lastHB.ToolElapsedMS > 0 {
					ev.ToolElapsedMS = lastHB.ToolElapsedMS
				}
				if lastHB.WaitingToken != "" {
					ev.WaitingToken = lastHB.WaitingToken
				}
				if lastHB.Progress && ts.After(ev.LastProgressAt) {
					ev.LastProgressAt = ts
				}
			}
		}
	}
	if !opts.SkipExecDead && strings.TrimSpace(opts.Executor) != "" {
		path := opts.DeadPath
		if path == "" {
			path = execstate.DefaultDeadPath()
		}
		v := execstate.LoadDeadView(path)
		if mark, ok := v.Mark(strings.TrimSpace(opts.Executor), now); ok {
			if now.Sub(mark.Time()) <= execstate.StaleAfter {
				ev.ExecutorDead = true
				ev.ExecutorDeadReason = strings.TrimSpace(mark.Reason)
			}
		}
	}
	if ev.LastProgressAt.IsZero() && lane.LastProgressAt > 0 {
		ev.LastProgressAt = unixMillisOrSeconds(lane.LastProgressAt)
	}
	return ev
}

func unixMillisOrSeconds(v int64) time.Time {
	if v <= 0 {
		return time.Time{}
	}
	if v > 1e12 {
		return time.UnixMilli(v)
	}
	return time.Unix(v, 0)
}

func eventTime(e sessionlog.Event) time.Time {
	if e.TSMS > 0 {
		return time.UnixMilli(e.TSMS)
	}
	if e.TS > 0 {
		return time.Unix(e.TS, 0)
	}
	return time.Time{}
}

type SnapshotRef struct {
	Path      string `json:"path,omitempty"`
	Status    string `json:"status"`
	ModTimeMS int64  `json:"mod_time_ms,omitempty"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
	Key       string `json:"key,omitempty"`
}

func DefaultSnapshotDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".local", "state", "bridge", "session-git")
}

func sanitizeKey(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	return strings.NewReplacer("/", "_", "\\", "_", " ", "_").Replace(s)
}

// FindSnapshot scans candidate flat <key>.json and history dirs under dir.
// It only stats files (never full-reads snapshot contents).
func FindSnapshot(dir string, lane lanelledger.Lane, extraKeys ...string) SnapshotRef {
	ref := SnapshotRef{Status: "missing"}
	if dir == "" {
		return ref
	}
	keys := make([]string, 0, 8)
	add := func(s string) {
		if k := sanitizeKey(s); k != "" {
			for _, x := range keys {
				if x == k {
					return
				}
			}
			keys = append(keys, k)
		}
	}
	for _, s := range extraKeys {
		add(s)
	}
	add(lane.SessionID)
	add(lane.ExternalID)
	add(lane.DispatchID)
	add(lane.TicketID)
	add(lane.LaneID)
	if v, ok := lane.Metadata["trace"].(string); ok {
		add(v)
	}
	var bestRef SnapshotRef
	var bestMod time.Time
	consider := func(path, key string) {
		st, err := os.Stat(path)
		if err != nil || st.IsDir() || st.Size() == 0 {
			return
		}
		if bestRef.Path == "" || st.ModTime().After(bestMod) {
			bestMod = st.ModTime()
			bestRef = SnapshotRef{Path: path, Status: "found", ModTimeMS: st.ModTime().UnixMilli(), SizeBytes: st.Size(), Key: key}
		}
	}
	for _, k := range keys {
		consider(filepath.Join(dir, k+".json"), k)
		hdir := filepath.Join(dir, k)
		entries, err := os.ReadDir(hdir)
		if err != nil {
			continue
		}
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			if !e.IsDir() && strings.HasPrefix(e.Name(), "snapshot-") && strings.HasSuffix(e.Name(), ".json") {
				names = append(names, e.Name())
			}
		}
		sort.Strings(names)
		if len(names) > 0 {
			consider(filepath.Join(hdir, names[len(names)-1]), k)
		}
	}
	if bestRef.Path == "" {
		return ref
	}
	return bestRef
}

func shortHash(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		_, _ = h.Write([]byte(p))
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func marshalFileAtomic(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".watchdog-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
