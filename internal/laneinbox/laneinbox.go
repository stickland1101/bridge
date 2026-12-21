// Package laneinbox implements the built-in lane-inbox wake signal for the
// bridge control plane.
//
// Lane executors report progress by appending events to
// <state>/lane-inbox/<lane_id>/<seq>-<kind>-<ts>.json (see the lane_notify
// tool; kinds are start/milestone/done/blocked). Historically the keeper
// learned about done/blocked completions by watching that directory with an
// external script. This package moves the signal inside bridge: a Watcher
// polls the inbox root, persists a per-lane watermark, debounces bursts of
// done/blocked events (~60s quiet window, capped by a max-wait), and emits a
// single coalesced wake Batch the lanequeue dispatcher can turn into a
// refill trigger. Status (watermark, recent events, pending wakes) is
// queryable via Peek / the dash endpoint / `bridge laneq inbox-wake`.
//
// Semantics and invariants:
//
//   - Only done/blocked wake. start/milestone (and unknown kinds) advance
//     the watermark silently so they are never replayed as wakes.
//   - The first Poll with no usable watermark file baselines every lane to
//     its current max seq and emits nothing. Deploying the watcher never
//     replays history that accumulated before it existed.
//   - After a wake fires, the watermark advances past the woken events and
//     is persisted atomically (tmp+rename, 0600). Restarting the process
//     never re-emits seqs at or below the persisted watermark.
//   - Lanes with a pending (not yet emitted) wake keep their watermark
//     frozen, and the pending set + debounce timestamps are persisted with
//     the watermark, so a crash mid-debounce — or short-lived CLI
//     invocations polling one shot at a time — rediscovers the same pending
//     wake with its original debounce clock instead of restarting it.
//   - Fail-open everywhere: a missing/unreadable inbox root, a corrupt
//     watermark file, or a persist failure is reported in Status.Errors and
//     never blocks the caller. Poll never returns an error; dispatch must
//     not depend on the inbox being readable.
//   - Inbox events are a hint channel only. A "done" filename is a claim the
//     keeper verifies against git/tasks facts; this package never asserts
//     completion itself.
package laneinbox

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Version is the on-disk watermark + status schema version.
const Version = 1

// WatermarkFileName is the persisted watermark file, written next to the
// inbox root (i.e. "<state>/lane-inbox-wake.json" for the default root
// "<state>/lane-inbox").
const WatermarkFileName = "lane-inbox-wake.json"

// DefaultDebounce is the default quiet window after the last wake event
// before a coalesced batch fires.
const DefaultDebounce = 60 * time.Second

// DefaultMaxRecent caps how many recent events Status carries.
const DefaultMaxRecent = 50

const (
	maxScanFiles       = 50000
	maxPayloadBytes    = 1 << 20
	defaultMaxWaitMult = 5
)

// eventFileRe matches lane_notify inbox filenames:
// <seq>-<kind>-<yyyymmddThhmmssZ>.json
var eventFileRe = regexp.MustCompile(`^(\d+)-([a-z]+)-(\d{8}T\d{6}Z)\.json$`)

// Config configures a Watcher. Zero fields take defaults (see normalize).
type Config struct {
	// Root is the lane-inbox directory. Empty => DefaultRoot().
	Root string
	// WatermarkPath is the persisted watermark file. Empty =>
	// DefaultWatermarkPath(Root).
	WatermarkPath string
	// Debounce is the quiet window before pending wakes fire. Zero =>
	// DefaultDebounce; negative => 0 (fire on first poll after discovery).
	Debounce time.Duration
	// MaxWait caps total debounce delay from the first pending wake.
	// Zero => 5*Debounce; negative => no cap.
	MaxWait time.Duration
	// MaxRecent caps Status.Recent. Zero => DefaultMaxRecent.
	MaxRecent int
	// Now overrides the clock (tests). Nil => time.Now.
	Now func() time.Time
}

// DefaultConfig returns a Config with the default root derived from
// BRIDGE_STATE_DIR / ~/.local/state/bridge.
func DefaultConfig() Config {
	root := DefaultRoot()
	return Config{Root: root, WatermarkPath: DefaultWatermarkPath(root)}
}

// DefaultRoot is <state>/lane-inbox where <state> is $BRIDGE_STATE_DIR or
// ~/.local/state/bridge.
func DefaultRoot() string {
	return filepath.Join(defaultStateDir(), "lane-inbox")
}

// DefaultWatermarkPath is the watermark file living next to the inbox root.
func DefaultWatermarkPath(root string) string {
	if strings.TrimSpace(root) == "" {
		root = DefaultRoot()
	}
	return filepath.Join(filepath.Dir(root), WatermarkFileName)
}

func defaultStateDir() string {
	if v := strings.TrimSpace(os.Getenv("BRIDGE_STATE_DIR")); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join(".local", "state", "bridge")
	}
	return filepath.Join(home, ".local", "state", "bridge")
}

type normalized struct {
	root          string
	watermarkPath string
	debounce      time.Duration
	maxWait       time.Duration // 0 = disabled
	maxRecent     int
	now           func() time.Time
}

func normalize(cfg Config) normalized {
	root := strings.TrimSpace(cfg.Root)
	if root == "" {
		root = DefaultRoot()
	}
	wp := strings.TrimSpace(cfg.WatermarkPath)
	if wp == "" {
		wp = DefaultWatermarkPath(root)
	}
	debounce := cfg.Debounce
	switch {
	case debounce == 0:
		debounce = DefaultDebounce
	case debounce < 0:
		debounce = 0
	}
	maxWait := cfg.MaxWait
	switch {
	case maxWait == 0:
		maxWait = defaultMaxWaitMult * debounce
	case maxWait < 0:
		maxWait = 0
	}
	maxRecent := cfg.MaxRecent
	if maxRecent <= 0 {
		maxRecent = DefaultMaxRecent
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return normalized{
		root:          root,
		watermarkPath: wp,
		debounce:      debounce,
		maxWait:       maxWait,
		maxRecent:     maxRecent,
		now:           now,
	}
}

// Event is one lane-inbox event file, enriched with fields parsed from its
// JSON payload when available. Kind always comes from the filename (the
// authoritative routing signal); a malformed payload sets ParseErr but does
// not suppress the wake.
type Event struct {
	LaneID  string `json:"lane_id"`
	Seq     int    `json:"seq"`
	Kind    string `json:"kind"`
	TS      string `json:"ts"`
	File    string `json:"file"`
	Summary string `json:"summary,omitempty"`
	Branch  string `json:"branch,omitempty"`
	Commit  string `json:"commit,omitempty"`
	Marker  string `json:"marker,omitempty"`
	// ExternalID identifies the writer that owns this event (e.g.
	// disk-watermark-governor vs disk-retention) so one writer's done event
	// does not close another writer's still-open alert.
	ExternalID string `json:"external_id,omitempty"`
	ParseErr   string `json:"parse_err,omitempty"`
}

// Wake reports whether this event kind should wake the keeper/dispatcher.
func (e Event) Wake() bool { return e.Kind == "done" || e.Kind == "blocked" }

// Batch is one coalesced wake emission.
type Batch struct {
	Woken  bool     `json:"woken"`
	Events []Event  `json:"events,omitempty"`
	Lanes  []string `json:"lanes,omitempty"`
	AtMS   int64    `json:"at_ms"`
}

// LaneStatus is the per-lane slice of Status.
type LaneStatus struct {
	LaneID       string `json:"lane_id"`
	MaxSeq       int    `json:"max_seq"`
	Watermark    int    `json:"watermark"`
	PendingWakes int    `json:"pending_wakes"`
}

// Status is the queryable watcher state. It is safe to marshal directly.
type Status struct {
	V              int            `json:"v"`
	TSMS           int64          `json:"ts_ms"`
	Available      bool           `json:"available"`
	Root           string         `json:"root"`
	WatermarkPath  string         `json:"watermark_path"`
	DebounceMS     int64          `json:"debounce_ms"`
	Baseline       bool           `json:"baseline"`
	Watermark      map[string]int `json:"watermark"`
	Lanes          []LaneStatus   `json:"lanes"`
	Recent         []Event        `json:"recent"`
	Pending        []Event        `json:"pending"`
	PendingSinceMS int64          `json:"pending_since_ms,omitempty"`
	LastPollAtMS   int64          `json:"last_poll_at_ms"`
	LastWakeAtMS   int64          `json:"last_wake_at_ms"`
	Errors         []string       `json:"errors"`
}

// Watcher polls one inbox root. The zero value is not usable; use New.
// Poll and Peek are safe for concurrent use. A Watcher is expected to be
// long-lived in the serve loop, but correctness (no replay, debounce clock)
// survives process restarts and one-shot CLI invocations via the persisted
// watermark + pending state.
type Watcher struct {
	cfg normalized

	mu              sync.Mutex
	loaded          bool
	fileExisted     bool
	baselineDone    bool
	loadErr         string
	persistErr      string
	watermark       map[string]int
	known           map[string]bool // lane|seq already folded into recent/pending
	pending         []Event
	pendingSince    time.Time
	lastWakeSeenAt  time.Time
	recent          []Event
	lastPoll        time.Time
	lastWake        time.Time
	restoredPending map[string]bool // keys pending at load; consumed by first steady Poll
}

// New creates a Watcher (no disk I/O until the first Poll/Peek).
func New(cfg Config) *Watcher {
	return &Watcher{
		cfg:       normalize(cfg),
		watermark: map[string]int{},
		known:     map[string]bool{},
	}
}

func eventKey(lane string, seq int) string { return lane + "|" + strconv.Itoa(seq) }

// --- watermark file -------------------------------------------------------

type watermarkFile struct {
	V                 int                      `json:"v"`
	UpdatedAtMS       int64                    `json:"updated_at_ms"`
	Lanes             map[string]watermarkLane `json:"lanes"`
	PendingSinceMS    int64                    `json:"pending_since_ms,omitempty"`
	PendingLastSeenMS int64                    `json:"pending_last_seen_ms,omitempty"`
	PendingEvents     []watermarkPending       `json:"pending_events,omitempty"`
}

type watermarkLane struct {
	MaxSeq int `json:"max_seq"`
}

type watermarkPending struct {
	LaneID string `json:"lane_id"`
	Seq    int    `json:"seq"`
	Kind   string `json:"kind"`
}

type loadedWatermark struct {
	lanes      map[string]int
	existed    bool
	errStr     string
	pending    []watermarkPending
	sinceMS    int64
	lastSeenMS int64
}

// loadWatermark reads the persisted watermark. Missing file => existed=false.
// Any other failure (unreadable, corrupt JSON, bad shapes) => existed=true
// with errStr set and an empty watermark; callers treat that like a first
// run (baseline) so a corrupt file can neither replay history nor block.
func loadWatermark(path string) loadedWatermark {
	out := loadedWatermark{lanes: map[string]int{}}
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return out
		}
		out.existed = true
		out.errStr = fmt.Sprintf("watermark: read %s: %v", path, err)
		return out
	}
	out.existed = true
	var doc struct {
		Lanes             map[string]json.RawMessage `json:"lanes"`
		PendingSinceMS    int64                      `json:"pending_since_ms"`
		PendingLastSeenMS int64                      `json:"pending_last_seen_ms"`
		PendingEvents     []watermarkPending         `json:"pending_events"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		out.errStr = fmt.Sprintf("watermark: parse %s: %v", path, err)
		out.lanes = map[string]int{}
		return out
	}
	for lane, raw := range doc.Lanes {
		var n int
		if err := json.Unmarshal(raw, &n); err == nil {
			// Tolerate a flat lane->seq shape.
			if n > 0 {
				out.lanes[lane] = n
			}
			continue
		}
		var obj watermarkLane
		if err := json.Unmarshal(raw, &obj); err != nil {
			out.errStr = fmt.Sprintf("watermark: parse lane %q in %s: %v", lane, path, err)
			out.lanes = map[string]int{}
			out.pending = nil
			out.sinceMS, out.lastSeenMS = 0, 0
			return out
		}
		if obj.MaxSeq > 0 {
			out.lanes[lane] = obj.MaxSeq
		}
	}
	out.pending = doc.PendingEvents
	out.sinceMS = doc.PendingSinceMS
	out.lastSeenMS = doc.PendingLastSeenMS
	return out
}

// persistLocked atomically writes watermark + pending state (0600,
// tmp+rename). Errors are recorded for Status and otherwise swallowed
// (fail-open): the in-memory watermark still suppresses replays within this
// process.
func (w *Watcher) persistLocked(now time.Time) {
	w.persistErr = ""
	doc := watermarkFile{
		V:           Version,
		UpdatedAtMS: now.UnixMilli(),
		Lanes:       make(map[string]watermarkLane, len(w.watermark)),
	}
	for lane, seq := range w.watermark {
		doc.Lanes[lane] = watermarkLane{MaxSeq: seq}
	}
	if len(w.pending) > 0 {
		doc.PendingSinceMS = w.pendingSince.UnixMilli()
		doc.PendingLastSeenMS = w.lastWakeSeenAt.UnixMilli()
		for _, ev := range w.pending {
			doc.PendingEvents = append(doc.PendingEvents, watermarkPending{LaneID: ev.LaneID, Seq: ev.Seq, Kind: ev.Kind})
		}
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		w.persistErr = fmt.Sprintf("watermark: encode: %v", err)
		return
	}
	dir := filepath.Dir(w.cfg.watermarkPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		w.persistErr = fmt.Sprintf("watermark: create dir %s: %v", dir, err)
		return
	}
	tmp, err := os.CreateTemp(dir, ".lane-inbox-wake-*")
	if err != nil {
		w.persistErr = fmt.Sprintf("watermark: create temp in %s: %v", dir, err)
		return
	}
	tmpName := tmp.Name()
	fail := func(format string, args ...any) {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		w.persistErr = fmt.Sprintf(format, args...)
	}
	if err := tmp.Chmod(0o600); err != nil {
		fail("watermark: chmod temp: %v", err)
		return
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		fail("watermark: write temp: %v", err)
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		w.persistErr = fmt.Sprintf("watermark: close temp: %v", err)
		return
	}
	if err := os.Rename(tmpName, w.cfg.watermarkPath); err != nil {
		_ = os.Remove(tmpName)
		w.persistErr = fmt.Sprintf("watermark: rename to %s: %v", w.cfg.watermarkPath, err)
		return
	}
}

// ensureLoadedLocked loads the persisted watermark once. Caller holds mu.
func (w *Watcher) ensureLoadedLocked() {
	if w.loaded {
		return
	}
	w.loaded = true
	lw := loadWatermark(w.cfg.watermarkPath)
	w.watermark = lw.lanes
	w.fileExisted = lw.existed
	w.loadErr = lw.errStr
	if lw.existed && lw.errStr == "" {
		w.baselineDone = true
		if len(lw.pending) > 0 && lw.sinceMS > 0 {
			w.restoredPending = map[string]bool{}
			for _, ev := range lw.pending {
				w.restoredPending[eventKey(ev.LaneID, ev.Seq)] = true
			}
			w.pendingSince = time.UnixMilli(lw.sinceMS)
			if lw.lastSeenMS > 0 {
				w.lastWakeSeenAt = time.UnixMilli(lw.lastSeenMS)
			}
		}
	}
}

// --- scan -----------------------------------------------------------------

type scanResult struct {
	exists    bool
	available bool
	errors    []string
	laneNames []string           // sorted
	events    map[string][]Event // per lane, seq ascending, payloads NOT read
	maxSeq    map[string]int     // per lane
}

type laneScan struct {
	events    []Event
	maxSeq    int
	errs      []string
	used      int
	truncated bool
	readable  bool
}

// scanLaneDir reads one lane directory. budget caps how many entries may be
// consumed (the caller's remaining global scan budget). Hidden .json control
// files (for example .keeper-seen.json) are not events and are ignored. A
// missing lane directory is an empty lane, not an error.
func scanLaneDir(root, lane string, budget int) laneScan {
	var out laneScan
	files, err := os.ReadDir(filepath.Join(root, lane))
	if err != nil {
		if !os.IsNotExist(err) {
			out.errs = append(out.errs, fmt.Sprintf("lane-inbox: read lane %s: %v", lane, err))
		}
		return out
	}
	out.readable = true
	seen := map[int]bool{}
	dupWarned := map[int]bool{}
	for _, f := range files {
		if f.IsDir() {
			continue
		}
		name := f.Name()
		if out.used >= budget {
			out.truncated = true
			return out
		}
		out.used++
		m := eventFileRe.FindStringSubmatch(name)
		if m == nil {
			if strings.HasSuffix(name, ".json") && !strings.HasPrefix(name, ".") {
				out.errs = append(out.errs, fmt.Sprintf("lane-inbox: lane %s: malformed event file %q ignored", lane, name))
			}
			continue
		}
		seq, _ := strconv.Atoi(m[1])
		if seen[seq] {
			if !dupWarned[seq] {
				dupWarned[seq] = true
				out.errs = append(out.errs, fmt.Sprintf("lane-inbox: lane %s: duplicate seq %d, keeping first", lane, seq))
			}
			continue
		}
		seen[seq] = true
		out.events = append(out.events, Event{
			LaneID: lane,
			Seq:    seq,
			Kind:   m[2],
			TS:     m[3],
			File:   filepath.Join(root, lane, name),
		})
		if seq > out.maxSeq {
			out.maxSeq = seq
		}
	}
	sort.Slice(out.events, func(i, j int) bool { return out.events[i].Seq < out.events[j].Seq })
	return out
}

func scanInbox(root string) scanResult {
	res := scanResult{
		events: map[string][]Event{},
		maxSeq: map[string]int{},
	}
	info, err := os.Stat(root)
	if err != nil {
		res.errors = append(res.errors, fmt.Sprintf("lane-inbox: stat %s: %v", root, err))
		return res
	}
	res.exists = true
	if !info.IsDir() {
		res.errors = append(res.errors, fmt.Sprintf("lane-inbox: %s is not a directory", root))
		return res
	}
	res.available = true
	laneEntries, err := os.ReadDir(root)
	if err != nil {
		res.available = false
		res.errors = append(res.errors, fmt.Sprintf("lane-inbox: read %s: %v", root, err))
		return res
	}
	total := 0
	truncated := false
	for _, le := range laneEntries {
		if !le.IsDir() {
			continue
		}
		lane := le.Name()
		ls := scanLaneDir(root, lane, maxScanFiles-total)
		total += ls.used
		if ls.readable {
			res.laneNames = append(res.laneNames, lane)
		}
		res.errors = append(res.errors, ls.errs...)
		if len(ls.events) > 0 {
			res.events[lane] = ls.events
			res.maxSeq[lane] = ls.maxSeq
		}
		if ls.truncated && !truncated {
			truncated = true
			res.errors = append(res.errors, fmt.Sprintf("lane-inbox: scan truncated at %d files", maxScanFiles))
		}
	}
	sort.Strings(res.laneNames)
	return res
}

type eventPayload struct {
	Summary    string `json:"summary"`
	Branch     string `json:"branch"`
	Commit     string `json:"commit"`
	Marker     string `json:"marker"`
	ExternalID string `json:"external_id"`
}

// fillPayload best-effort reads the event JSON payload. Failures set
// ParseErr; the filename kind still drives Wake().
func fillPayload(ev *Event) {
	b, err := os.ReadFile(ev.File)
	if err != nil {
		ev.ParseErr = fmt.Sprintf("read payload: %v", err)
		return
	}
	if len(b) > maxPayloadBytes {
		b = b[:maxPayloadBytes]
	}
	var p eventPayload
	if err := json.Unmarshal(b, &p); err != nil {
		ev.ParseErr = fmt.Sprintf("parse payload: %v", err)
		return
	}
	ev.Summary = clipRunes(p.Summary, 300)
	ev.Branch = clipRunes(p.Branch, 300)
	ev.Commit = clipRunes(p.Commit, 300)
	ev.Marker = clipRunes(p.Marker, 300)
	ev.ExternalID = clipRunes(p.ExternalID, 300)
}

func clipRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func sortEvents(evs []Event) {
	sort.Slice(evs, func(i, j int) bool {
		if evs[i].LaneID != evs[j].LaneID {
			return evs[i].LaneID < evs[j].LaneID
		}
		return evs[i].Seq < evs[j].Seq
	})
}

// --- Poll -----------------------------------------------------------------

// Poll scans the inbox once, advances/persists the watermark, and returns a
// coalesced wake Batch when the debounce window for pending done/blocked
// events has elapsed. It never fails: problems are reported in
// Status.Errors and Poll degrades to a no-wake no-op (fail-open).
func (w *Watcher) Poll() (Batch, Status) {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.cfg.now()
	w.ensureLoadedLocked()
	scan := scanInbox(w.cfg.root)

	if !scan.available {
		if !w.baselineDone && (!w.fileExisted || w.loadErr != "") {
			// First run with no readable inbox: baseline immediately so a
			// later-appearing inbox is baselined correctly, not replayed.
			w.baselineDone = true
			w.persistLocked(now)
			w.lastPoll = now
			st := w.statusLocked(now, scan, true)
			if w.persistErr == "" {
				w.loadErr = "" // rewritten valid; stop reporting the corrupt load
			}
			return Batch{}, st
		}
		w.lastPoll = now
		return Batch{}, w.statusLocked(now, scan, false)
	}

	if !w.baselineDone && (!w.fileExisted || w.loadErr != "") {
		for _, lane := range scan.laneNames {
			w.watermark[lane] = scan.maxSeq[lane]
		}
		w.baselineDone = true
		w.pending = nil
		w.pendingSince = time.Time{}
		w.lastWakeSeenAt = time.Time{}
		w.restoredPending = nil
		w.persistLocked(now)
		w.lastPoll = now
		st := w.statusLocked(now, scan, true)
		if w.persistErr == "" {
			w.loadErr = "" // rewritten valid; stop reporting the corrupt load
		}
		return Batch{}, st
	}

	// Steady state.
	preExisting := map[string]bool{}
	for _, ev := range w.pending {
		preExisting[eventKey(ev.LaneID, ev.Seq)] = true
	}
	for k := range w.restoredPending {
		preExisting[k] = true
	}
	changed := false
	newWake := false
	pendingDirty := false
	for _, lane := range scan.laneNames {
		wm := w.watermark[lane]
		for _, ev := range scan.events[lane] {
			if ev.Seq <= wm {
				continue
			}
			key := eventKey(ev.LaneID, ev.Seq)
			if w.known[key] {
				continue
			}
			w.known[key] = true
			e := ev
			fillPayload(&e)
			w.addRecentLocked(e)
			if e.Wake() {
				w.pending = append(w.pending, e)
				if !preExisting[key] {
					newWake = true
				}
			}
		}
		// Lanes with a pending wake keep their watermark frozen until the
		// batch emits (so a crash mid-debounce rediscovers the wake);
		// lanes without one advance past progress events immediately.
		if w.lanePendingLocked(lane) == 0 && scan.maxSeq[lane] > wm {
			w.watermark[lane] = scan.maxSeq[lane]
			changed = true
		}
	}
	w.restoredPending = nil // consumed by this first steady poll

	if len(w.pending) == 0 {
		if !w.pendingSince.IsZero() || !w.lastWakeSeenAt.IsZero() {
			// Restored pending whose events vanished from disk (or were
			// already emitted): drop the stale debounce clock.
			w.pendingSince = time.Time{}
			w.lastWakeSeenAt = time.Time{}
			pendingDirty = true
		}
	} else {
		if w.pendingSince.IsZero() {
			w.pendingSince = now
			pendingDirty = true
		}
		if newWake {
			w.lastWakeSeenAt = now
			pendingDirty = true
		} else if w.lastWakeSeenAt.IsZero() {
			w.lastWakeSeenAt = now
			pendingDirty = true
		}
		// A newly discovered wake that was NOT pending at load reset
		// lastWakeSeenAt above; rediscovered restored events keep the
		// persisted clock (pendingSince/lastWakeSeenAt were restored in
		// ensureLoadedLocked).
		due := w.lastWakeSeenAt.Add(w.cfg.debounce)
		if w.cfg.maxWait > 0 {
			if capAt := w.pendingSince.Add(w.cfg.maxWait); capAt.Before(due) {
				due = capAt
			}
		}
		if !now.Before(due) {
			events := append([]Event(nil), w.pending...)
			sortEvents(events)
			laneSet := map[string]bool{}
			for _, ev := range events {
				laneSet[ev.LaneID] = true
			}
			for lane := range laneSet {
				if scan.maxSeq[lane] > w.watermark[lane] {
					w.watermark[lane] = scan.maxSeq[lane]
					changed = true
				}
			}
			w.pending = nil
			w.pendingSince = time.Time{}
			w.lastWakeSeenAt = time.Time{}
			w.lastWake = now
			w.pruneKnownLocked()
			w.persistLocked(now) // always: clears persisted pending state
			w.lastPoll = now
			lanes := make([]string, 0, len(laneSet))
			for lane := range laneSet {
				lanes = append(lanes, lane)
			}
			sort.Strings(lanes)
			batch := Batch{Woken: true, Events: events, Lanes: lanes, AtMS: now.UnixMilli()}
			return batch, w.statusLocked(now, scan, false)
		}
	}

	if changed {
		w.pruneKnownLocked()
		w.persistLocked(now)
	} else if pendingDirty {
		// Watermark unchanged but pending/debounce state is new: persist so
		// a restart (or next one-shot CLI poll) resumes the same window.
		w.persistLocked(now)
	}
	w.lastPoll = now
	return Batch{}, w.statusLocked(now, scan, false)
}

func (w *Watcher) addRecentLocked(e Event) {
	w.recent = append(w.recent, e)
	if len(w.recent) > w.cfg.maxRecent*2 {
		w.recent = append([]Event(nil), w.recent[len(w.recent)-w.cfg.maxRecent:]...)
	}
}

func (w *Watcher) lanePendingLocked(lane string) int {
	n := 0
	for _, ev := range w.pending {
		if ev.LaneID == lane {
			n++
		}
	}
	return n
}

func (w *Watcher) pruneKnownLocked() {
	for key := range w.known {
		var lane string
		var seq int
		if _, err := fmt.Sscanf(key, "%[^|]|%d", &lane, &seq); err != nil {
			continue
		}
		if seq <= w.watermark[lane] {
			delete(w.known, key)
		}
	}
}

// --- status / Peek --------------------------------------------------------

func (w *Watcher) statusLocked(now time.Time, scan scanResult, baseline bool) Status {
	st := Status{
		V:             Version,
		TSMS:          now.UnixMilli(),
		Available:     scan.available,
		Root:          w.cfg.root,
		WatermarkPath: w.cfg.watermarkPath,
		DebounceMS:    w.cfg.debounce.Milliseconds(),
		Baseline:      baseline,
		Watermark:     map[string]int{},
		Errors:        []string{},
	}
	for lane, seq := range w.watermark {
		st.Watermark[lane] = seq
	}
	pendingByLane := map[string]int{}
	for _, ev := range w.pending {
		pendingByLane[ev.LaneID]++
	}
	for _, lane := range scan.laneNames {
		st.Lanes = append(st.Lanes, LaneStatus{
			LaneID:       lane,
			MaxSeq:       scan.maxSeq[lane],
			Watermark:    w.watermark[lane],
			PendingWakes: pendingByLane[lane],
		})
	}
	if st.Lanes == nil {
		st.Lanes = []LaneStatus{}
	}
	st.Recent = append([]Event(nil), w.recent...)
	sortRecent(st.Recent)
	if len(st.Recent) > w.cfg.maxRecent {
		st.Recent = st.Recent[:w.cfg.maxRecent]
	}
	if st.Recent == nil {
		st.Recent = []Event{}
	}
	st.Pending = append([]Event(nil), w.pending...)
	sortEvents(st.Pending)
	if st.Pending == nil {
		st.Pending = []Event{}
	}
	if len(w.pending) > 0 && !w.pendingSince.IsZero() {
		st.PendingSinceMS = w.pendingSince.UnixMilli()
	}
	if !w.lastPoll.IsZero() {
		st.LastPollAtMS = w.lastPoll.UnixMilli()
	}
	if !w.lastWake.IsZero() {
		st.LastWakeAtMS = w.lastWake.UnixMilli()
	}
	st.Errors = append(st.Errors, scan.errors...)
	if w.loadErr != "" {
		st.Errors = append(st.Errors, w.loadErr)
	}
	if w.persistErr != "" {
		st.Errors = append(st.Errors, w.persistErr)
	}
	return st
}

func sortRecent(evs []Event) {
	sort.SliceStable(evs, func(i, j int) bool {
		if evs[i].TS != evs[j].TS {
			return evs[i].TS > evs[j].TS
		}
		if evs[i].LaneID != evs[j].LaneID {
			return evs[i].LaneID < evs[j].LaneID
		}
		return evs[i].Seq > evs[j].Seq
	})
}

// Peek returns the current status without advancing anything: a fresh scan
// plus the persisted watermark, no writes. It must not consume wakes, so
// calling Peek in a loop (keeper status polling) is safe. Pending wakes are
// derived from events above the persisted watermark; on baseline (no usable
// watermark file) Pending is empty because the first Poll will baseline
// past them rather than wake.
func (w *Watcher) Peek() Status {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.cfg.now()
	lw := loadWatermark(w.cfg.watermarkPath)
	scan := scanInbox(w.cfg.root)
	baseline := !lw.existed || lw.errStr != ""

	st := Status{
		V:             Version,
		TSMS:          now.UnixMilli(),
		Available:     scan.available,
		Root:          w.cfg.root,
		WatermarkPath: w.cfg.watermarkPath,
		DebounceMS:    w.cfg.debounce.Milliseconds(),
		Baseline:      baseline,
		Watermark:     map[string]int{},
		Errors:        []string{},
	}
	wm := lw.lanes
	if w.loaded && w.baselineDone {
		wm = w.watermark
	}
	for lane, seq := range wm {
		st.Watermark[lane] = seq
	}
	pendingByLane := map[string]int{}
	var pending []Event
	for _, lane := range scan.laneNames {
		for _, ev := range scan.events[lane] {
			if ev.Seq <= wm[lane] {
				continue
			}
			e := ev
			fillPayload(&e)
			if e.Wake() && !baseline {
				pending = append(pending, e)
				pendingByLane[lane]++
			}
		}
		st.Lanes = append(st.Lanes, LaneStatus{
			LaneID:       lane,
			MaxSeq:       scan.maxSeq[lane],
			Watermark:    wm[lane],
			PendingWakes: pendingByLane[lane],
		})
	}
	if st.Lanes == nil {
		st.Lanes = []LaneStatus{}
	}
	if baseline {
		// Baseline peek: surface the newest events as Recent (with payloads)
		// so a keeper can see what is in the inbox before any Poll. Sort and
		// trim before reading payloads to bound the work on huge inboxes.
		var recents []Event
		for _, lane := range scan.laneNames {
			recents = append(recents, scan.events[lane]...)
		}
		sortRecent(recents)
		if len(recents) > w.cfg.maxRecent {
			recents = recents[:w.cfg.maxRecent]
		}
		for i := range recents {
			fillPayload(&recents[i])
		}
		st.Recent = recents
	} else if w.loaded && len(w.recent) > 0 {
		st.Recent = append([]Event(nil), w.recent...)
		sortRecent(st.Recent)
		if len(st.Recent) > w.cfg.maxRecent {
			st.Recent = st.Recent[:w.cfg.maxRecent]
		}
	} else {
		var recents []Event
		for _, lane := range scan.laneNames {
			for _, ev := range scan.events[lane] {
				if ev.Seq > wm[lane] {
					recents = append(recents, ev)
				}
			}
		}
		sortRecent(recents)
		if len(recents) > w.cfg.maxRecent {
			recents = recents[:w.cfg.maxRecent]
		}
		for i := range recents {
			fillPayload(&recents[i])
		}
		st.Recent = recents
	}
	if st.Recent == nil {
		st.Recent = []Event{}
	}
	sortEvents(pending)
	st.Pending = pending
	if st.Pending == nil {
		st.Pending = []Event{}
	}
	if len(st.Pending) > 0 && lw.sinceMS > 0 {
		st.PendingSinceMS = lw.sinceMS
	}
	if w.loaded && len(w.pending) > 0 {
		// In-memory pending (this process already discovered them) wins.
		st.Pending = append([]Event(nil), w.pending...)
		sortEvents(st.Pending)
		st.PendingSinceMS = w.pendingSince.UnixMilli()
		for i := range st.Lanes {
			st.Lanes[i].PendingWakes = w.lanePendingLocked(st.Lanes[i].LaneID)
		}
	}
	if w.loaded && !w.lastPoll.IsZero() {
		st.LastPollAtMS = w.lastPoll.UnixMilli()
	}
	if w.loaded && !w.lastWake.IsZero() {
		st.LastWakeAtMS = w.lastWake.UnixMilli()
	}
	st.Errors = append(st.Errors, scan.errors...)
	if lw.errStr != "" {
		st.Errors = append(st.Errors, lw.errStr)
	}
	return st
}

// LaneView is a focused, read-only consumer view of one inbox lane. It never
// advances the persisted wake watermark. Numeric fields that could not be
// measured stay nil (UNKNOWN) instead of being reported as 0.
type LaneView struct {
	LaneID     string   `json:"lane_id"`
	Root       string   `json:"root"`
	RootExists bool     `json:"root_exists"`
	Available  bool     `json:"available"`
	Present    bool     `json:"present"`
	Baseline   bool     `json:"baseline"`
	MaxSeq     int      `json:"max_seq"`
	Watermark  *int     `json:"watermark,omitempty"`
	Unacked    *int     `json:"unacked,omitempty"`
	Events     []Event  `json:"events"`
	Errors     []string `json:"errors"`
}

// ViewLane scans root and returns the newest limit events for laneID with
// payloads filled. Missing root/lane is an empty view; a missing or corrupt
// watermark leaves Watermark/Unacked nil (UNKNOWN), never 0. This composes
// the same scan/watermark parsing as Poll/Peek instead of duplicating the
// lane-inbox format in each consumer.
func ViewLane(cfg Config, laneID string, limit int) LaneView {
	n := normalize(cfg)
	if limit <= 0 {
		limit = 1
	}
	out := LaneView{
		LaneID: laneID,
		Root:   n.root,
		Events: []Event{},
		Errors: []string{},
	}
	var events []Event
	var maxSeq int
	info, err := os.Stat(n.root)
	if err != nil {
		if !os.IsNotExist(err) {
			out.Errors = append(out.Errors, fmt.Sprintf("lane-inbox: stat %s: %v", n.root, err))
		}
	} else {
		out.RootExists = true
		if !info.IsDir() {
			out.Errors = append(out.Errors, fmt.Sprintf("lane-inbox: %s is not a directory", n.root))
		} else {
			out.Available = true
			ls := scanLaneDir(n.root, laneID, maxScanFiles)
			out.Errors = append(out.Errors, ls.errs...)
			events = ls.events
			maxSeq = ls.maxSeq
		}
	}

	lw := loadWatermark(n.watermarkPath)
	out.Baseline = !lw.existed || lw.errStr != ""
	if lw.errStr != "" {
		out.Errors = append(out.Errors, lw.errStr)
	}
	if seq, ok := lw.lanes[laneID]; ok {
		s := seq
		out.Watermark = &s
	}

	out.Present = len(events) > 0
	if len(events) == 0 {
		return out
	}
	out.MaxSeq = maxSeq
	if out.Watermark != nil {
		unacked := out.MaxSeq - *out.Watermark
		if unacked < 0 {
			unacked = 0
		}
		out.Unacked = &unacked
	}
	start := len(events) - limit
	if start < 0 {
		start = 0
	}
	for i := len(events) - 1; i >= start; i-- {
		ev := events[i]
		fillPayload(&ev)
		out.Events = append(out.Events, ev)
	}
	return out
}
