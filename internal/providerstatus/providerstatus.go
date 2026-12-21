// Package providerstatus is the provider-status JSON <-> unified DB adapter.
//
// The per-provider status JSON files remain the authoritative, unchanged read
// path for dash. Writers may use Writer to atomically publish the JSON file
// and then mirror the same snapshot into bridgedb (current state + history +
// lifecycle events). The DB mirror is strictly best-effort: failures are
// counted/logged and never fail or block the JSON publish. A missing unified
// DB file is treated as empty state and auto-created on the first mirror.
package providerstatus

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/dash"
)

// Domain is the bridgedb feature-switch domain for provider-status writes.
const Domain = "provider_status"

const (
	maxPayloadBytes       = 16384
	maxEventMessageBytes  = 4096
	defaultMirrorTimeout  = 3 * time.Second
	providerStatusFileExt = ".json"
)

// Status aliases the frozen provider-status JSON contract owned by dash.
// Keeping aliases (instead of duplicating structs) guarantees the writer and
// the unchanged dash reader share one contract.
type (
	Status   = dash.ProviderStatus
	Backend  = dash.ProviderBackendStatus
	Event    = dash.ProviderEvent
	Sessions = dash.ProviderSessions
	Lease    = dash.ProviderLease
	Balance  = dash.ProviderBalance
)

// DefaultDirs mirrors dash's discovery directories for explicit backfill.
func DefaultDirs() []string {
	if v := strings.TrimSpace(os.Getenv("BRIDGE_PROVIDER_STATUS_DIR")); v != "" {
		return []string{v}
	}
	if v := strings.TrimSpace(os.Getenv("COLAB_LAB_PROVIDER_STATUS_DIR")); v != "" {
		return []string{v}
	}
	var dirs []string
	seen := map[string]bool{}
	add := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" || seen[dir] {
			return
		}
		seen[dir] = true
		dirs = append(dirs, dir)
	}
	home, _ := os.UserHomeDir()
	if home != "" {
		add(filepath.Join(home, ".config", "bridge", "provider-status"))
	}
	if stateDir := strings.TrimSpace(os.Getenv("COLAB_LAB_STATE")); stateDir != "" {
		add(filepath.Join(stateDir, "provider-status"))
	} else if home != "" {
		add(filepath.Join(home, ".local", "state", "co"+"lab-lab", "provider-status"))
	}
	if home != "" {
		add(filepath.Join(home, ".config", "bridge", "provider-status.d"))
	}
	return dirs
}

// LoadFile decodes one provider-status JSON file using the frozen dash
// contract. Missing provider falls back to the filename like dash discovery.
func LoadFile(path string) (Status, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Status{}, err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return Status{}, fmt.Errorf("provider-status: empty file %s", path)
	}
	var st Status
	if err := json.Unmarshal(raw, &st); err != nil {
		return Status{}, fmt.Errorf("provider-status: decode %s: %w", path, err)
	}
	st.Provider = strings.TrimSpace(st.Provider)
	if st.Provider == "" {
		st.Provider = providerFromPath(path)
	}
	if st.Provider == "" {
		return Status{}, fmt.Errorf("provider-status: %s has no provider", path)
	}
	st.Kind = strings.TrimSpace(st.Kind)
	st.Path = path
	return st, nil
}

// LoadDir scans *.json files in dir in stable filename order. Missing dir is
// empty state; malformed/empty files are skipped just like the dash reader.
func LoadDir(dir string) ([]Status, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, nil
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	names := make([]string, 0, len(ents))
	for _, e := range ents {
		if e.IsDir() || !strings.EqualFold(filepath.Ext(e.Name()), providerStatusFileExt) {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)
	out := make([]Status, 0, len(names))
	for _, name := range names {
		st, err := LoadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		out = append(out, st)
	}
	return out, nil
}

func providerFromPath(path string) string {
	name := filepath.Base(strings.TrimSpace(path))
	if strings.EqualFold(filepath.Ext(name), providerStatusFileExt) {
		name = strings.TrimSuffix(name, filepath.Ext(name))
	}
	return strings.TrimSpace(name)
}

// wireStatus/wireBackend preserve the frozen JSON shape, including explicit
// null lease/balance fields and null-capacity sessions.max.
type wireStatus struct {
	Provider  string        `json:"provider"`
	Kind      string        `json:"kind,omitempty"`
	UpdatedAt int64         `json:"updated_at,omitempty"`
	Backends  []wireBackend `json:"backends"`
	Events    []Event       `json:"events"`
}

type wireBackend struct {
	Name       string   `json:"name"`
	State      string   `json:"state,omitempty"`
	HealthOK   bool     `json:"health_ok"`
	Load       float64  `json:"load,omitempty"`
	MemPct     float64  `json:"mem_pct,omitempty"`
	Sessions   Sessions `json:"sessions"`
	Lease      *Lease   `json:"lease"`
	Balance    *Balance `json:"balance"`
	Region     string   `json:"region,omitempty"`
	Size       string   `json:"size,omitempty"`
	InstanceID string   `json:"instance_id,omitempty"`
	Priority   int      `json:"priority,omitempty"`
}

// AtomicWriteFile writes st to path with 0600 permissions via temp+rename in
// the same directory. It does not touch the unified DB.
func AtomicWriteFile(path string, st Status) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return fmt.Errorf("%w: provider-status path required", bridgedb.ErrInvalid)
	}
	st.Path = ""
	st.Provider = strings.TrimSpace(st.Provider)
	if st.Provider == "" {
		st.Provider = providerFromPath(path)
	}
	if st.Provider == "" {
		return fmt.Errorf("%w: provider required", bridgedb.ErrInvalid)
	}
	backends := make([]wireBackend, 0, len(st.Backends))
	for _, b := range st.Backends {
		b.Name = strings.TrimSpace(b.Name)
		b.State = strings.TrimSpace(b.State)
		b.InstanceID = strings.TrimSpace(b.InstanceID)
		backends = append(backends, wireBackend{
			Name: b.Name, State: b.State, HealthOK: b.HealthOK,
			Load: b.Load, MemPct: b.MemPct, Sessions: b.Sessions,
			Lease: b.Lease, Balance: b.Balance, Region: b.Region,
			Size: b.Size, InstanceID: b.InstanceID, Priority: b.Priority,
		})
	}
	events := st.Events
	if events == nil {
		events = []Event{}
	}
	wire := wireStatus{
		Provider: st.Provider, Kind: strings.TrimSpace(st.Kind),
		UpdatedAt: st.UpdatedAt, Backends: backends, Events: events,
	}
	raw, err := json.MarshalIndent(wire, "", "  ")
	if err != nil {
		return fmt.Errorf("provider-status: encode %s: %w", path, err)
	}
	raw = append(raw, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("provider-status: create dir %s: %w", dir, err)
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("provider-status: create temp for %s: %w", path, err)
	}
	tmp := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return fmt.Errorf("provider-status: chmod temp: %w", err)
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		return fmt.Errorf("provider-status: write temp: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("provider-status: sync temp: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("provider-status: close temp: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("provider-status: rename %s: %w", path, err)
	}
	cleanup = false
	_ = syncDir(dir)
	return nil
}

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// InferSource picks a conservative provenance source when the caller did not
// specify one. Known provider families map to their platform; unknown
// providers are marked external rather than pretending to be bridge.
func InferSource(provider, kind string) string {
	p := strings.ToLower(strings.TrimSpace(provider))
	k := strings.ToLower(strings.TrimSpace(kind))
	switch {
	case p == "colab" || strings.HasPrefix(p, "colab-") || strings.HasPrefix(p, "colab_"):
		return bridgedb.SourceColabLab
	case p == "kaggle" || strings.HasPrefix(p, "kaggle-") || strings.HasPrefix(p, "kaggle_"):
		return bridgedb.SourceKaggle
	case p == "modelscope" || strings.HasPrefix(p, "modelscope-") || strings.HasPrefix(p, "modelscope_"):
		return bridgedb.SourceModelScope
	case p == "bridge":
		return bridgedb.SourceBridge
	case strings.Contains(k, "colab"):
		return bridgedb.SourceColabLab
	case strings.Contains(k, "kaggle"):
		return bridgedb.SourceKaggle
	case strings.Contains(k, "modelscope"):
		return bridgedb.SourceModelScope
	default:
		return bridgedb.SourceExternal
	}
}

// NormalizeSource validates an explicit source and otherwise infers one.
func NormalizeSource(raw, provider, kind string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case bridgedb.SourceBridge:
		return bridgedb.SourceBridge
	case bridgedb.SourceColabLab, "colab", "colab_lab":
		return bridgedb.SourceColabLab
	case bridgedb.SourceKaggle:
		return bridgedb.SourceKaggle
	case bridgedb.SourceModelScope, "model-scope":
		return bridgedb.SourceModelScope
	case bridgedb.SourceExternal, "other":
		return bridgedb.SourceExternal
	}
	return InferSource(provider, kind)
}

// UnifiedState maps the provider-status raw backend state to the unified
// provider_status.state enum. The original raw value stays in payload_json.
func UnifiedState(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "healthy", "active", "ready", "onboarded", "registered", "running":
		return "active"
	case "starting", "planned", "provisioning", "requested":
		return "starting"
	case "degraded", "unhealthy":
		return "degraded"
	case "draining":
		return "draining"
	case "lost", "missing":
		return "lost"
	case "offline", "stopped", "stopping", "deregistered", "deregistering", "offboarded", "disabled", "terminated":
		return "stopped"
	default:
		return "unknown"
	}
}

// UnifiedKind maps provider/resident|leased to the DB enum.
func UnifiedKind(providerKind string, b Backend) string {
	switch strings.ToLower(strings.TrimSpace(providerKind)) {
	case "resident":
		return "resident"
	case "leased":
		return "leased"
	}
	if b.Lease != nil {
		return "leased"
	}
	return "unknown"
}

func toMillis(ts int64) int64 {
	if ts <= 0 {
		return 0
	}
	if ts < 1_000_000_000_000 {
		return ts * 1000
	}
	return ts
}

// MirrorOptions controls one best-effort unified DB mirror.
type MirrorOptions struct {
	Source string    // empty => InferSource
	Now    time.Time // zero => time.Now (used when JSON timestamp missing)
}

// MirrorStats reports rows written during one Mirror call. History counts
// provider_status_history rows (one per current-state upsert); Events counts
// JSON lifecycle events; StateEvents counts inferred current-state transitions.
type MirrorStats struct {
	Backends    int `json:"backends"`
	History     int `json:"history"`
	Events      int `json:"events"`
	StateEvents int `json:"state_events"`
}

type backendPayload struct {
	Kind      string   `json:"provider_kind,omitempty"`
	State     string   `json:"state,omitempty"`
	Lease     *Lease   `json:"lease,omitempty"`
	Balance   *Balance `json:"balance,omitempty"`
	Region    string   `json:"region,omitempty"`
	Size      string   `json:"size,omitempty"`
	Priority  int      `json:"priority,omitempty"`
	UpdatedAt int64    `json:"updated_at,omitempty"`
}

// Mirror writes one provider-status snapshot into the unified DB:
//   - each backend upserts provider_status and appends provider_status_history;
//   - state changes append events(kind=provider_status.state_changed);
//   - each JSON lifecycle event appends events(kind=provider_status.<event>).
//
// All non-secret display metadata is stored as bounded JSON; free-text detail
// is clipped and scrubbed for common credential patterns before entering DB.
func Mirror(ctx context.Context, store *bridgedb.Store, st Status, opts MirrorOptions) (MirrorStats, error) {
	var stats MirrorStats
	if store == nil {
		return stats, fmt.Errorf("%w: nil unified DB store", bridgedb.ErrInvalid)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	provider := strings.TrimSpace(st.Provider)
	if provider == "" {
		return stats, fmt.Errorf("%w: provider required", bridgedb.ErrInvalid)
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	nowMS := now.UnixMilli()
	updatedAtMS := nowMS
	if st.UpdatedAt > 0 {
		updatedAtMS = toMillis(st.UpdatedAt)
	}
	source := NormalizeSource(opts.Source, provider, st.Kind)

	existing, err := store.ListProviderStatus(ctx, source)
	if err != nil {
		return stats, fmt.Errorf("provider-status mirror list current: %w", err)
	}
	prev := make(map[string]string, len(existing))
	for _, row := range existing {
		prev[row.Provider+"\x00"+row.Backend] = row.State
	}

	for _, b := range st.Backends {
		name := strings.TrimSpace(b.Name)
		if name == "" {
			continue
		}
		kind := UnifiedKind(st.Kind, b)
		state := UnifiedState(b.State)
		payload, err := backendPayloadJSON(st, b, updatedAtMS)
		if err != nil {
			return stats, err
		}
		_, err = store.UpsertProviderStatus(ctx, bridgedb.ProviderStatusInput{
			Source: source, Provider: provider, Backend: name,
			Kind: kind, State: state, HealthOK: b.HealthOK,
			Load: b.Load, MemPct: b.MemPct,
			SessionsActive: clampInt64ToInt(b.Sessions.Active),
			SessionsMax:    b.Sessions.Max,
			InstanceID:     strings.TrimSpace(b.InstanceID),
			PayloadJSON:    payload,
			UpdatedAt:      updatedAtMS,
		})
		if err != nil {
			return stats, fmt.Errorf("provider-status mirror %s/%s: %w", provider, name, err)
		}
		stats.Backends++
		stats.History++

		key := provider + "\x00" + name
		oldState, existed := prev[key]
		if !existed || oldState != state {
			ev, err := stateChangeEvent(source, provider, name, oldState, existed, state, b.State, updatedAtMS)
			if err != nil {
				return stats, err
			}
			if _, err := store.AppendEvent(ctx, ev); err != nil {
				return stats, fmt.Errorf("provider-status mirror state event %s/%s: %w", provider, name, err)
			}
			stats.StateEvents++
			prev[key] = state
		}
	}

	for _, event := range st.Events {
		ev, err := lifecycleEventInput(source, provider, st, event, updatedAtMS)
		if err != nil {
			return stats, err
		}
		if _, err := store.AppendEvent(ctx, ev); err != nil {
			return stats, fmt.Errorf("provider-status mirror event %s/%s: %w", provider, event.Event, err)
		}
		stats.Events++
	}
	return stats, nil
}

func backendPayloadJSON(st Status, b Backend, updatedAtMS int64) (string, error) {
	updated := st.UpdatedAt
	if updated <= 0 {
		updated = updatedAtMS
	}
	payload := backendPayload{
		Kind: strings.TrimSpace(st.Kind), State: strings.TrimSpace(b.State),
		Lease: b.Lease, Balance: b.Balance, Region: b.Region,
		Size: b.Size, Priority: b.Priority, UpdatedAt: updated,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("provider-status mirror encode payload: %w", err)
	}
	if len(raw) <= maxPayloadBytes {
		return string(raw), nil
	}
	// Preserve bounded metadata: drop large optional display objects first.
	payload.Lease = nil
	payload.Balance = nil
	payload.Region = ""
	payload.Size = ""
	if raw, err = json.Marshal(payload); err != nil {
		return "", fmt.Errorf("provider-status mirror encode compact payload: %w", err)
	}
	if len(raw) > maxPayloadBytes {
		return "", fmt.Errorf("%w: provider-status payload exceeds %d bytes", bridgedb.ErrInvalid, maxPayloadBytes)
	}
	return string(raw), nil
}

func stateChangeEvent(source, provider, backend, oldState string, existed bool, newState, rawState string, occurredAt int64) (bridgedb.EventInput, error) {
	from := oldState
	if !existed {
		from = "none"
	}
	payload, err := json.Marshal(struct {
		Provider  string `json:"provider"`
		Backend   string `json:"backend"`
		From      string `json:"from"`
		To        string `json:"to"`
		RawState  string `json:"raw_state,omitempty"`
		UpdatedAt int64  `json:"updated_at"`
	}{provider, backend, from, newState, strings.TrimSpace(rawState), occurredAt})
	if err != nil {
		return bridgedb.EventInput{}, fmt.Errorf("provider-status mirror encode state event: %w", err)
	}
	msg := ClipText(fmt.Sprintf("%s/%s: state %s -> %s (raw=%s)", provider, backend, from, newState, strings.TrimSpace(rawState)), maxEventMessageBytes)
	dedupe := fmt.Sprintf("provider-status-state:%s:%s:%s:%d:%s:%s",
		source, provider, backend, occurredAt, from, newState)
	return bridgedb.EventInput{
		OccurredAt: occurredAt, Source: source, Level: "info",
		Kind: "provider_status.state_changed", Backend: backend,
		Message: msg, PayloadJSON: string(payload), DedupeKey: dedupe,
	}, nil
}

func lifecycleEventInput(source, provider string, st Status, event Event, fallbackMS int64) (bridgedb.EventInput, error) {
	name := strings.TrimSpace(event.Event)
	if name == "" {
		name = "info"
	}
	backend := strings.TrimSpace(event.Backend)
	occurred := fallbackMS
	if event.TS > 0 {
		occurred = toMillis(event.TS)
	}
	detail := ClipText(SanitizeText(event.Detail), maxEventMessageBytes)
	msg := detail
	if strings.TrimSpace(msg) == "" {
		msg = strings.TrimSpace(name + " " + backend)
	}
	if msg == "" {
		msg = "provider-status event"
	}
	msg = ClipText(msg, maxEventMessageBytes)
	kind := "provider_status." + eventKindToken(name)
	instanceID := ""
	for _, b := range st.Backends {
		if strings.TrimSpace(b.Name) == backend {
			instanceID = strings.TrimSpace(b.InstanceID)
			break
		}
	}
	payload, err := json.Marshal(struct {
		Provider  string `json:"provider"`
		Event     string `json:"event"`
		Backend   string `json:"backend,omitempty"`
		TS        int64  `json:"ts,omitempty"`
		Detail    string `json:"detail,omitempty"`
		UpdatedAt int64  `json:"updated_at,omitempty"`
	}{provider, name, backend, event.TS, detail, st.UpdatedAt})
	if err != nil {
		return bridgedb.EventInput{}, fmt.Errorf("provider-status mirror encode event: %w", err)
	}
	sum := sha256.Sum256([]byte(detail))
	dedupe := fmt.Sprintf("provider-status-event:%s:%s:%s:%d:%s:%s",
		source, provider, backend, occurred, kind, hex.EncodeToString(sum[:8]))
	return bridgedb.EventInput{
		OccurredAt: occurred, Source: source, InstanceID: instanceID,
		Level: eventLevel(name), Kind: kind, Backend: backend,
		Message: msg, PayloadJSON: string(payload), DedupeKey: dedupe,
	}, nil
}

func eventKindToken(raw string) string {
	raw = strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	for _, r := range raw {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
		if b.Len() >= 96 {
			break
		}
	}
	out := strings.Trim(b.String(), "._-")
	if out == "" {
		return "event"
	}
	return out
}

func eventLevel(name string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	switch {
	case strings.Contains(n, "error"), strings.Contains(n, "fail"):
		return "error"
	case n == "drain", n == "offboard", n == "migrate", n == "degraded":
		return "warn"
	default:
		return "info"
	}
}

var secretPatterns = []struct {
	re   *regexp.Regexp
	repl string
}{
	{regexp.MustCompile(`gh[pousr]_[A-Za-z0-9_]{8,}`), "[redacted]"},
	{regexp.MustCompile(`github_pat_[A-Za-z0-9_]{8,}`), "[redacted]"},
	{regexp.MustCompile(`glpat-[A-Za-z0-9_-]{8,}`), "[redacted]"},
	{regexp.MustCompile(`sk-[A-Za-z0-9_-]{8,}`), "[redacted]"},
	{regexp.MustCompile(`(?i)(bearer\s+)[A-Za-z0-9._~+/=-]{6,}`), "${1}[redacted]"},
	{regexp.MustCompile(`(?i)(x-access-token:)[^\s@]+`), "${1}[redacted]"},
}

// SanitizeText removes common credential-looking substrings from free-text
// event details before they enter the unified DB. The JSON file is untouched.
func SanitizeText(s string) string {
	for _, p := range secretPatterns {
		s = p.re.ReplaceAllString(s, p.repl)
	}
	return s
}

// ClipText truncates s to at most max bytes without splitting a UTF-8 rune.
func ClipText(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	if max <= 3 {
		return s[:max]
	}
	limit := max - 3
	cut := 0
	for i := range s {
		if i > limit {
			break
		}
		cut = i
	}
	if cut == 0 {
		cut = limit
	}
	return s[:cut] + "..."
}

func clampInt64ToInt(v int64) int {
	if v > int64(^uint(0)>>1) {
		return int(^uint(0) >> 1)
	}
	if v < 0 {
		return 0
	}
	return int(v)
}

// Options configures a Writer.
type Options struct {
	Path          string // default JSON path for Write
	DBPath        string // explicit unified DB path; empty follows BRIDGE_DB_* opt-in
	Source        string // optional source override; empty => InferSource
	Role          string // unified DB instance role (default provider-status)
	Version       string // optional bridge binary version
	Logf          func(format string, args ...any)
	Now           func() time.Time
	MirrorTimeout time.Duration
}

// WriterStats is a snapshot of writer counters.
type WriterStats struct {
	JSONWrites     int64  `json:"json_writes"`
	MirrorWrites   int64  `json:"mirror_writes"`
	MirrorSkips    int64  `json:"mirror_skips"`
	MirrorFailures int64  `json:"mirror_failures"`
	LastMirrorErr  string `json:"last_mirror_error,omitempty"`
	DBPath         string `json:"db_path,omitempty"`
}

// Writer publishes provider-status JSON then mirrors it into the unified DB.
// It is safe for concurrent use. A mirror failure only increments counters and
// logs a warning; Write still returns nil once the JSON file is durable.
type Writer struct {
	mu         sync.Mutex
	opts       Options
	dbPath     string
	store      *bridgedb.Store
	jsonWrites int64
	mirrors    int64
	skips      int64
	failures   int64
	lastErr    error
}

// NewWriter builds a writer. When DBPath is empty it follows the same
// BRIDGE_DB/BRIDGE_DB_ENABLE/BRIDGE_DB_DUAL_WRITE opt-in switches as impl1,
// with BRIDGE_DB_ENABLE accepting provider_status/provider/provider-status.
func NewWriter(opts Options) *Writer {
	if opts.Logf == nil {
		opts.Logf = func(format string, args ...any) {
			fmt.Fprintf(os.Stderr, "provider-status: "+format+"\n", args...)
		}
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if strings.TrimSpace(opts.Role) == "" {
		opts.Role = "provider-status"
	}
	if opts.MirrorTimeout <= 0 {
		opts.MirrorTimeout = defaultMirrorTimeout
	}
	dbPath := strings.TrimSpace(opts.DBPath)
	if dbPath == "" {
		dbPath = bridgedb.WriteConfiguredPath(Domain)
	}
	return &Writer{opts: opts, dbPath: dbPath}
}

// DBPath returns the resolved unified DB path (empty when mirror is disabled).
func (w *Writer) DBPath() string {
	if w == nil {
		return ""
	}
	return w.dbPath
}

// Write atomically writes Options.Path and then mirrors best-effort.
func (w *Writer) Write(ctx context.Context, st Status) error {
	if w == nil {
		return fmt.Errorf("%w: nil provider-status writer", bridgedb.ErrInvalid)
	}
	path := strings.TrimSpace(w.opts.Path)
	if path == "" {
		return fmt.Errorf("%w: provider-status path required", bridgedb.ErrInvalid)
	}
	return w.WriteToPath(ctx, path, st)
}

// WriteToPath atomically writes the provider-status JSON to path (main path)
// and then mirrors it into the unified DB. JSON write errors are returned;
// unified DB mirror errors are fail-open (warn + count, return nil).
func (w *Writer) WriteToPath(ctx context.Context, path string, st Status) error {
	if w == nil {
		return fmt.Errorf("%w: nil provider-status writer", bridgedb.ErrInvalid)
	}
	path = strings.TrimSpace(path)
	if path == "" {
		return fmt.Errorf("%w: provider-status path required", bridgedb.ErrInvalid)
	}
	st.Path = ""
	st.Provider = strings.TrimSpace(st.Provider)
	if st.Provider == "" {
		st.Provider = providerFromPath(path)
	}
	if st.Provider == "" {
		return fmt.Errorf("%w: provider required", bridgedb.ErrInvalid)
	}
	if err := AtomicWriteFile(path, st); err != nil {
		return err
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	w.jsonWrites++
	if w.dbPath == "" {
		w.skips++
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	mctx, cancel := context.WithTimeout(ctx, w.opts.MirrorTimeout)
	defer cancel()
	if err := w.mirrorLocked(mctx, st); err != nil {
		w.failures++
		w.lastErr = err
		w.opts.Logf("unified DB mirror failed (JSON remains authoritative): %v", err)
		return nil
	}
	w.mirrors++
	return nil
}

func (w *Writer) mirrorLocked(ctx context.Context, st Status) error {
	if w.store == nil {
		store, err := bridgedb.Open(ctx, bridgedb.Options{
			Path: w.dbPath, Role: w.opts.Role, Version: w.opts.Version,
		})
		if err != nil {
			return fmt.Errorf("open %s: %w", w.dbPath, err)
		}
		if h := store.Health(ctx); h.Status != "ok" {
			_ = store.Close()
			return fmt.Errorf("open %s: degraded (%s)", w.dbPath, h.DegradedReason)
		}
		w.store = store
	}
	_, err := Mirror(ctx, w.store, st, MirrorOptions{
		Source: w.opts.Source, Now: w.opts.Now(),
	})
	if err != nil {
		_ = w.store.Close()
		w.store = nil
		return err
	}
	return nil
}

// Stats returns a snapshot of writer counters.
func (w *Writer) Stats() WriterStats {
	if w == nil {
		return WriterStats{}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	out := WriterStats{
		JSONWrites: w.jsonWrites, MirrorWrites: w.mirrors,
		MirrorSkips: w.skips, MirrorFailures: w.failures,
		DBPath: w.dbPath,
	}
	if w.lastErr != nil {
		out.LastMirrorErr = w.lastErr.Error()
	}
	return out
}

// MirrorError returns the most recent fail-open mirror error, if any.
func (w *Writer) MirrorError() error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.lastErr
}

// Close releases the unified DB handle, if opened.
func (w *Writer) Close() error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.store == nil {
		return nil
	}
	err := w.store.Close()
	w.store = nil
	return err
}
