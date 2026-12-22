package dashcollect

// DB collection layer for the dash unified-DB domains: components (router
// backends.json), leases (leases.json + colab/kaggle/modelscope lease files),
// sessions and events (sessions.jsonl). Legacy files remain authoritative;
// missing files are a clean empty/no-observation state rather than an error.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/fslock"
	"github.com/stickland1101/bridge/internal/relayctl"
	"github.com/stickland1101/bridge/internal/router"
	"github.com/stickland1101/bridge/internal/sched"
	"github.com/stickland1101/bridge/internal/sessionlog"
	"github.com/stickland1101/bridge/internal/stateowner"
)

// Options configures one collection pass. Explicit source paths keep tests and
// host overrides isolated; the CLI fills in the same defaults as dash.
type Options struct {
	DBPath                string
	Socket                string
	BackendsPath          string
	LeasesPath            string
	ColabLeasePath        string
	KaggleLeasePath       string
	ModelScopeLeasePath   string
	ModelScopeAILeasePath string
	SessionsPath          string
	Role                  string
	Now                   func() time.Time
	// SupplyPolicy overrides the env/default supply alert thresholds and
	// InboxRoot overrides the lane-inbox root (tests/keepers).
	SupplyPolicy bridgedb.SupplyPolicy
	InboxRoot    string
	// RelayStatusPath is the relay-status.json to mirror into the unified DB
	// before sampling supply. Empty disables the relay ingest.
	RelayStatusPath string
	// LockTimeout bounds waiting for the SQLite writer lock (or for a
	// configured owner socket to come back) before the pass fails. Zero uses
	// DefaultLockTimeout; a negative value keeps the old fail-fast behavior.
	LockTimeout time.Duration
	// SessionStaleAfter closes a session whose heartbeat stopped for this
	// long, even if the shim process still exists. Zero uses the default.
	SessionStaleAfter time.Duration
	// BranchRepo enables the read-only git-ref inventory for the dash. Empty
	// leaves the branch_metrics domain unobserved (no watermark, no zeros).
	BranchRepo string
	// BranchStaleAfter classifies old tips; zero uses DefaultBranchStaleAfter.
	BranchStaleAfter time.Duration
	// BranchRefs overrides the git reader in tests. Nil uses GitBranchRefs.
	BranchRefs BranchRefsFunc
}

// DomainResult reports one collected domain in a pass.
type DomainResult struct {
	Present bool `json:"present"`
	Rows    int  `json:"rows"`
	// LiveRows is the live-registry subset of Rows when the source carries
	// lifecycle state. It is a pointer so "not measured" (nil) stays distinct
	// from an observed zero; lifecycle history is never presented as live.
	LiveRows    *int                        `json:"live_rows,omitempty"`
	Observation *bridgedb.SourceObservation `json:"observation,omitempty"`
	// Reconcile is the post-commit read-back check for domains that support
	// it (branch_metrics). A diff/UNKNOWN is never reported as match.
	Reconcile *bridgedb.BranchMetricsReconcile `json:"reconcile,omitempty"`
}

// Result is the outcome of one collection pass.
type Result struct {
	OK            bool         `json:"ok"`
	Target        string       `json:"target"`
	ObservedAtMS  int64        `json:"observed_at_ms"`
	Components    DomainResult `json:"components"`
	Leases        DomainResult `json:"leases"`
	Sessions      DomainResult `json:"sessions"`
	Events        DomainResult `json:"events"`
	Telemetry     DomainResult `json:"telemetry"`
	BranchMetrics DomainResult `json:"branch_metrics"`
	Skipped       []string     `json:"skipped"`
}

func (r Result) Summary() string {
	return fmt.Sprintf("target=%s components=%d leases=%d sessions=%d events=%d telemetry=%d branch_metrics=%d skipped=%s",
		r.Target, r.Components.Rows, r.Leases.Rows, r.Sessions.Rows, r.Events.Rows, r.Telemetry.Rows,
		r.BranchMetrics.Rows, strings.Join(r.Skipped, ","))
}

// DefaultLockTimeout gives a collector time to retry while another writer
// commits or while the owner restarts. It is deliberately short: a live owner
// holds its exclusive lock for its whole lifetime, so indefinite waiting would
// only hide the deployment error.
const DefaultLockTimeout = 5 * time.Second

// DefaultSessionStaleAfter is deliberately longer than sessionlog.StaleAfter
// (90s, process liveness probe): this is the hard no-heartbeat closure that
// prevents an active row from staying active for hours after its writer died.
const DefaultSessionStaleAfter = 10 * time.Minute

func normalizeOptions(o Options) Options {
	if strings.TrimSpace(o.DBPath) == "" {
		o.DBPath = bridgedb.DefaultPath()
	}
	if strings.TrimSpace(o.Role) == "" {
		o.Role = "dash-collect"
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.LockTimeout == 0 {
		o.LockTimeout = DefaultLockTimeout
	} else if o.LockTimeout < 0 {
		o.LockTimeout = 0
	}
	if o.SessionStaleAfter <= 0 {
		o.SessionStaleAfter = DefaultSessionStaleAfter
	}
	return o
}

// CollectOnce reads all legacy dash sources and publishes one snapshot pass to
// the unified DB. Missing source files are skipped without error and are never
// recorded as an observed empty set; an existing empty file does publish an
// observed empty snapshot. The DB is always opened through bridgedb so schema
// and SQLite WAL are initialized even when every source is missing.
func CollectOnce(ctx context.Context, opts Options) (Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	opts = normalizeOptions(opts)
	nowMS := opts.Now().UnixMilli()
	res := Result{Target: opts.DBPath, ObservedAtMS: nowMS, Skipped: []string{}}
	var readErrs []error
	skipRead := func(domain string, err error) {
		res.Skipped = append(res.Skipped, domain+":"+err.Error())
		readErrs = append(readErrs, fmt.Errorf("%s: %w", domain, err))
	}

	// Source read failures are recorded but never abort the pass: supply
	// sampling and the relay mirror must still run, otherwise one malformed
	// legacy file silently freezes pool_watermark until someone fixes it.
	compsPresent, comps, err := ReadComponents(opts.BackendsPath, nowMS)
	if err != nil {
		skipRead("components", err)
		compsPresent, comps = false, nil
	}
	if !compsPresent {
		res.Skipped = append(res.Skipped, "components:"+opts.BackendsPath)
	}

	leasesPresent, leases, err := ReadLeases(opts.LeasesPath, nowMS)
	if err != nil {
		skipRead("leases", err)
		leasesPresent, leases = false, nil
	}
	legacyLeaseRows := append([]bridgedb.DashLease(nil), leases...)
	leaseSources := LeaseSources(opts.ColabLeasePath, opts.KaggleLeasePath, opts.ModelScopeLeasePath, opts.ModelScopeAILeasePath)
	colabPresent, err := LeaseSourcesPresent(leaseSources)
	if err != nil {
		skipRead("colab-leases", err)
		colabPresent = false
	}
	if colabPresent {
		if err := AppendColabLeases(leaseSources, nowMS, &leases); err != nil {
			skipRead("colab-leases", err)
			colabPresent = false
		}
	}
	if !leasesPresent {
		res.Skipped = append(res.Skipped, "leases:"+opts.LeasesPath)
	}
	allLeaseSourcesPresent := true
	for i, src := range leaseSources {
		if _, err := os.Stat(src.Path); errors.Is(err, os.ErrNotExist) {
			res.Skipped = append(res.Skipped, leaseSourceLabel(i)+":"+src.Path)
			allLeaseSourcesPresent = false
		}
	}
	leasesComplete := leasesPresent && colabPresent && allLeaseSourcesPresent
	leasesPresent = leasesPresent || colabPresent

	var telemetry *bridgedb.SchedTelemetryInput
	if leasesPresent {
		telLeases := legacyLeaseRows
		if colabPresent {
			telLeases = append(telLeases, rawColabTelemetryLeases(leaseSources, nowMS, legacyLeaseRows)...)
		}
		t := buildSchedTelemetry(telLeases, nowMS, leasesComplete)
		telemetry = &t
	}
	events, sessionsPresent, err := ReadSessionlog(opts.SessionsPath)
	if err != nil {
		skipRead("sessions", err)
		res.Skipped = append(res.Skipped, "events:"+err.Error())
		sessionsPresent, events = false, nil
	}
	if !sessionsPresent {
		res.Skipped = append(res.Skipped, "sessions:"+opts.SessionsPath)
		res.Skipped = append(res.Skipped, "events:"+opts.SessionsPath)
	}
	var sessions []bridgedb.DashSession
	var eventInputs []bridgedb.EventInput
	if sessionsPresent {
		sessions = SessionsFromEventsAt(events, nowMS, opts.SessionStaleAfter)
		eventInputs = EventInputs(events, nowMS)
	}
	now := opts.Now()
	branchPresent, branchRows, branchErr := ReadBranchMetrics(ctx, opts, now)
	if branchErr != nil {
		if errors.Is(branchErr, os.ErrNotExist) {
			res.Skipped = append(res.Skipped, "branch_metrics:"+opts.BranchRepo)
		} else {
			skipRead("branch_metrics", branchErr)
		}
		branchPresent, branchRows = false, nil
	}
	publishRelayStatus(ctx, opts, &res)
	supply := buildSupplyInput(opts, leases, leaseSources, leasesPresent, now)

	snap := bridgedb.DashSnapshot{
		ObservedAtMS:      nowMS,
		ComponentsPresent: compsPresent, Components: comps,
		LeasesPresent: leasesPresent, Leases: leases,
		SessionsPresent: sessionsPresent, Sessions: sessions,
		EventsPresent: sessionsPresent, Events: eventInputs,
		TelemetryPresent: telemetry != nil, Telemetry: telemetry,
		BranchMetricsPresent: branchPresent, BranchMetrics: branchRows,
		Supply: &supply,
	}
	sizes := dashDomainSizes{
		components: len(comps), leases: len(leases),
		sessions: len(sessions), events: len(eventInputs),
		branchMetrics: len(branchRows),
	}
	if err := publishDashSnapshot(ctx, opts, snap, &res, sizes); err != nil {
		return res, err
	}
	if len(readErrs) > 0 {
		return res, fmt.Errorf("collect-dash: %d source read error(s), partial snapshot published: %w",
			len(readErrs), errors.Join(readErrs...))
	}
	return res, nil
}

type dashDomainSizes struct {
	components, leases, sessions, events, branchMetrics int
}

// publishDashSnapshot prefers the owner socket when configured. If that
// socket is stale (owner crashed) or the owner is restarting, it retries a
// direct writer for a bounded time. A direct writer is only used after the
// cooperative writer lock is actually acquired, so this can never run beside a
// live owner: the lock is the authority, not the socket file.
func publishDashSnapshot(ctx context.Context, opts Options, snap bridgedb.DashSnapshot, res *Result, sizes dashDomainSizes) error {
	socket := strings.TrimSpace(opts.Socket)
	deadline := time.Now().Add(opts.LockTimeout)
	backoff := 25 * time.Millisecond
	var ownerErr error
	var lastErr error
	for {
		if socket != "" {
			out, err := stateowner.NewClient(socket).CollectDash(ctx, snap)
			if err == nil {
				applyDashSync(res, out, sizes, snap)
				finishDashSupply(res, opts, out)
				return nil
			}
			if errors.Is(err, bridgedb.ErrInvalid) || errors.Is(err, bridgedb.ErrConflict) {
				return fmt.Errorf("collect-dash/owner: %w", err)
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			ownerErr = fmt.Errorf("collect-dash/owner: %w", err)
		}
		wait := time.Until(deadline)
		if wait < 0 {
			wait = 0
		}
		// Keep each lock attempt short so a restarted owner socket gets a
		// chance to accept the write instead of us sleeping on its lock.
		if wait > 250*time.Millisecond {
			wait = 250 * time.Millisecond
		}
		store, err := bridgedb.Open(ctx, bridgedb.Options{
			Path: opts.DBPath, Role: opts.Role, WriterLockTimeout: wait,
		})
		if err == nil {
			if h := store.Health(ctx); h.Status != "ok" {
				store.Close()
				return fmt.Errorf("collect-dash: unified DB degraded=%s", h.DegradedReason)
			}
			out, publishErr := store.SyncDashSnapshot(ctx, snap)
			store.Close()
			if publishErr == nil {
				if ownerErr != nil {
					res.Skipped = append(res.Skipped, "owner:stale-takeover")
				}
				applyDashSync(res, out, sizes, snap)
				finishDashSupply(res, opts, out)
				return nil
			}
			lastErr = publishErr
			if !isSQLiteBusyError(publishErr) {
				return fmt.Errorf("collect-dash/publish: %w", publishErr)
			}
		} else {
			lastErr = err
			// A concurrent collector can hold the SQLite schema lock just
			// long enough for migrations to report SQLITE_BUSY even though
			// both processes share the cooperative writer lock. Retry that
			// transient form as well; the deadline still bounds a real
			// owner conflict.
			if !errors.Is(err, fslock.ErrSQLiteWriterBusy) && !isSQLiteBusyError(err) {
				return fmt.Errorf("collect-dash/open: %w", err)
			}
		}
		if !time.Now().Before(deadline) {
			if ownerErr != nil {
				return fmt.Errorf("%v; direct writer: %w", ownerErr, lastErr)
			}
			return fmt.Errorf("collect-dash/open: %w", lastErr)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
		if backoff < time.Second {
			backoff *= 2
		}
	}
}

// publishRelayStatus mirrors the authoritative relay-status.json into the
// unified DB before the supply watermark is sampled. Without this the supply
// alert path has no relay source in deployments where the relay process was
// not started with a DB mirror, so a thinning pool would never alert. Relay
// errors are diagnostics only: the dash domains and the watermark (with
// relay_observed=0) still proceed.
func publishRelayStatus(ctx context.Context, opts Options, res *Result) {
	path := strings.TrimSpace(opts.RelayStatusPath)
	if path == "" {
		return
	}
	st, err := relayctl.ObserveStatus(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			res.Skipped = append(res.Skipped, "relay:"+path)
		} else {
			res.Skipped = append(res.Skipped, "relay:"+err.Error())
		}
		return
	}
	observedAtMS := st.Updated * 1000
	if observedAtMS <= 0 {
		res.Skipped = append(res.Skipped, "relay:no-timestamp:"+path)
		return
	}
	if len(st.Groups) == 0 {
		res.Skipped = append(res.Skipped, "relay:no-groups:"+path)
		return
	}
	snap := relayctl.OwnerSnapshot(st, observedAtMS)
	if socket := strings.TrimSpace(opts.Socket); socket != "" {
		if _, err := stateowner.NewClient(socket).PublishRelay(ctx, snap); err != nil && !errors.Is(err, bridgedb.ErrConflict) {
			res.Skipped = append(res.Skipped, "relay:"+err.Error())
		}
		return
	}
	store, err := bridgedb.Open(ctx, bridgedb.Options{
		Path: opts.DBPath, Role: opts.Role, WriterLockTimeout: opts.LockTimeout,
	})
	if err != nil {
		res.Skipped = append(res.Skipped, "relay:"+err.Error())
		return
	}
	defer store.Close()
	if _, err := store.PublishRelaySnapshot(ctx, snap); err != nil && !errors.Is(err, bridgedb.ErrConflict) {
		res.Skipped = append(res.Skipped, "relay:"+err.Error())
	}
}

func isSQLiteBusyError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "database is locked") ||
		strings.Contains(msg, "sqlite_busy") ||
		strings.Contains(msg, "database table is locked")
}

func applyDashSync(res *Result, out bridgedb.DashSyncResult, sizes dashDomainSizes, snap bridgedb.DashSnapshot) {
	res.Target = out.Target
	res.ObservedAtMS = out.ObservedAtMS
	if snap.ComponentsPresent {
		res.Components = DomainResult{Present: true, Rows: sizes.components, Observation: out.Components}
	}
	if snap.LeasesPresent {
		liveRows, liveKnown := liveLeaseRows(snap.Leases, snap.ObservedAtMS/1000)
		res.Leases = leaseDomainResult(snap.Leases, out.Leases, liveRows, liveKnown)
	}
	if snap.SessionsPresent {
		res.Sessions = DomainResult{Present: true, Rows: sizes.sessions, Observation: out.Sessions}
		res.Events = DomainResult{Present: true, Rows: sizes.events, Observation: out.Events}
	}
	if out.Telemetry != nil {
		res.Telemetry = DomainResult{Present: true, Rows: out.Telemetry.LeaseLifecycleRows + out.Telemetry.ReplenishRows}
	}
	if snap.BranchMetricsPresent {
		res.BranchMetrics = DomainResult{Present: true, Rows: sizes.branchMetrics, Observation: out.BranchMetrics, Reconcile: out.BranchMetricsCheck}
	}
}

func finishDashSupply(res *Result, opts Options, out bridgedb.DashSyncResult) {
	if out.SupplyError != "" {
		res.Skipped = append(res.Skipped, "supply:"+out.SupplyError)
		res.OK = false
	} else {
		res.OK = true
	}
	if err := writeSupplyInbox(opts.InboxRoot, out.SupplyAlerts); err != nil {
		res.Skipped = append(res.Skipped, "supply-inbox:"+err.Error())
	}
}

// Run executes CollectOnce immediately and then on each interval until ctx is
// done. Per-pass errors are logged and the loop continues so a transient bad
// source file does not kill the collector.
func Run(ctx context.Context, opts Options, interval time.Duration, logf func(format string, args ...any)) error {
	return RunWithTimeout(ctx, opts, interval, 0, logf)
}

// RunWithTimeout is Run with a per-pass deadline. A zero timeout keeps the
// historical unbounded pass. Each pass gets its own context so one stuck
// collection cannot block the ticker forever, while ctx still stops the loop.
func RunWithTimeout(ctx context.Context, opts Options, interval, timeout time.Duration, logf func(format string, args ...any)) error {
	if interval <= 0 {
		interval = 10 * time.Second
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	runOnce := func() {
		passCtx := ctx
		cancel := func() {}
		if timeout > 0 {
			passCtx, cancel = context.WithTimeout(ctx, timeout)
		}
		res, err := CollectOnce(passCtx, opts)
		cancel()
		if err != nil {
			logf("collect-dash: %v", err)
			return
		}
		if !res.OK {
			logf("collect-dash: NOT OK (supply write failed): %s", res.Summary())
			return
		}
		logf("collect-dash: %s", res.Summary())
	}
	runOnce()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			runOnce()
		}
	}
}

// LeaseSourcesPresent reports whether any configured leased-runtime source
// file exists; missing files are empty state, other stat errors propagate.
// LeaseSources resolves the runtime lease sources from explicit CLI paths.
// Empty paths keep the dash defaults, so import-dash and collect-dash share
// exactly the same Colab/Kaggle/ModelScope path contract.
func LeaseSources(colab, kaggle, modelscope, modelscopeAI string) []sched.LeaseSource {
	sources := sched.DefaultLeaseSources()
	for i, p := range []string{colab, kaggle, modelscope} {
		if i < len(sources) && strings.TrimSpace(p) != "" {
			sources[i].Path = p
		}
	}
	// ModelScope 国际池是可选观测：空路径不追加，避免每轮都产生
	// “modelscope-ai-leases:” 的 missing 噪声；配置了路径就与国内池一起归入
	// modelscope 类别采集。
	if strings.TrimSpace(modelscopeAI) != "" {
		sources = append(sources, sched.LeaseSource{Kind: sched.LeaseKindModelScope, Path: modelscopeAI})
	}
	return sources
}

func leaseSourceLabel(i int) string {
	switch i {
	case 0:
		return "colab-leases"
	case 1:
		return "kaggle-leases"
	case 2:
		return "modelscope-leases"
	case 3:
		return "modelscope-ai-leases"
	default:
		return "leases"
	}
}

func LeaseSourcesPresent(sources []sched.LeaseSource) (bool, error) {
	present := false
	for _, src := range sources {
		if strings.TrimSpace(src.Path) == "" {
			continue
		}
		if _, err := os.Stat(src.Path); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return false, err
		}
		present = true
	}
	return present, nil
}

// ReadComponents parses backends.json into the safe components projection.
func ReadComponents(path string, now int64) (bool, []bridgedb.DashComponent, error) {
	var out []bridgedb.DashComponent
	if strings.TrimSpace(path) == "" {
		return false, out, nil
	}
	st, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, out, nil
		}
		return false, out, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return false, out, err
	}
	var cfg router.Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return false, out, fmt.Errorf("decode %s: %w", path, err)
	}
	updated := st.ModTime().Unix()
	if updated <= 0 {
		updated = now / 1000
	}
	seen := map[string]bool{}
	for _, b := range cfg.Backends {
		if b.Name == "" || seen[b.Name] {
			continue
		}
		seen[b.Name] = true
		kind := "remote"
		switch {
		case b.Local:
			kind = "local"
		case b.Kind == "resident":
			kind = "resident"
		case b.Kind == "leased" || b.Kind == "colab" || b.Kind == "kaggle" || b.Kind == "modelscope":
			kind = "leased"
		case b.Kind == "remote":
			kind = "remote"
		case b.Kind == "unknown" || b.Kind == "":
			kind = "remote"
		}
		meta, _ := json.Marshal(map[string]any{
			"provider":     b.Provider,
			"runtime_kind": b.Kind,
			"local":        b.Local,
			"env_tier":     b.EnvTier,
		})
		out = append(out, bridgedb.DashComponent{
			Name: b.Name, Kind: kind, URL: b.URL, Priority: b.Priority,
			SessionEnabled: b.Session, ExecEnabled: b.Exec,
			MaxSessions: b.MaxConcurrent, State: "active", UpdatedAt: updated,
			MetadataJSON: string(meta),
		})
	}
	return true, out, nil
}

// ReadLeases parses leases.json into prompt/token-free lease rows.
func ReadLeases(path string, now int64) (bool, []bridgedb.DashLease, error) {
	var out []bridgedb.DashLease
	if strings.TrimSpace(path) == "" {
		return false, out, nil
	}
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, out, nil
		}
		return false, out, err
	}
	list, err := sched.OpenStore(path).Observe()
	if err != nil {
		return false, out, err
	}
	seen := map[string]bool{}
	for _, l := range list {
		id := l.Key
		if id == "" {
			id = fmt.Sprintf("%s-%s-%d", l.Backend, l.Agent, l.CreatedAt)
		}
		for seen[id] {
			id += "-dup"
		}
		seen[id] = true
		safe := l
		safe.SessionID = ""
		safe.ResumeToken = ""
		nested, _ := json.Marshal(map[string]any{"lease": safe})
		var m map[string]any
		_ = json.Unmarshal(nested, &m)
		if m == nil {
			m = map[string]any{}
		}
		m["agent"] = l.Agent
		m["mode"] = l.Mode
		m["pid"] = l.PID
		m["start_ticks"] = l.StartTicks
		m["adapter_pid"] = l.AdapterPID
		m["est_local_mb"] = l.EstLocalMB
		m["est_remote_mb"] = l.EstRemoteMB
		meta, _ := json.Marshal(m)
		kind := "leased"
		if l.Mode == "local" || l.Backend == "local" {
			kind = "resident"
		}
		updated := l.HeartbeatAt
		if updated == 0 {
			updated = l.CreatedAt
		}
		if updated == 0 {
			updated = now / 1000
		}
		out = append(out, bridgedb.DashLease{
			LeaseID: id, Kind: kind, Source: "bridge", Backend: l.Backend,
			Role: "active", State: "active", RequestedAt: l.CreatedAt,
			HeartbeatAt: l.HeartbeatAt, UpdatedAt: updated,
			MetadataJSON: string(meta),
		})
	}
	return true, out, nil
}

// AppendColabLeases merges colab/kaggle/modelscope lease files into out.
func AppendColabLeases(sources []sched.LeaseSource, now int64, out *[]bridgedb.DashLease) error {
	existing := map[string]bool{}
	for _, l := range *out {
		existing[l.LeaseID] = true
	}
	st := sched.LoadColabRuntimeStateFromSources(sources, sched.DefaultColabControlPath(), sched.DefaultColabHealthPath())
	for _, cl := range st.ColabLeases() {
		kind := cl.LeaseKind()
		if kind == "" {
			kind = sched.LeaseKindColab
		}
		source := "bridge"
		switch kind {
		case sched.LeaseKindColab:
			source = "colab-lab"
		case sched.LeaseKindKaggle:
			source = "kaggle"
		case sched.LeaseKindModelScope:
			source = "modelscope"
		}
		id := cl.ID
		if id == "" {
			id = cl.Backend
		}
		if id == "" {
			continue
		}
		if existing[id] {
			id = "colab:" + id
		}
		existing[id] = true
		state := leaseState(cl, now/1000)
		role := cl.Role
		if role != "warm" && role != "pool" {
			role = "active"
		}
		meta, _ := json.Marshal(map[string]any{"colab": cl})
		updated := cl.Updated
		if updated == 0 {
			updated = cl.Started
		}
		if updated == 0 {
			updated = now / 1000
		}
		row := bridgedb.DashLease{
			LeaseID: id, Kind: kind, Source: source, Backend: cl.Backend,
			Account: cl.Account, Provider: kind, Role: role, State: state,
			Generation: cl.Generation, RequestedAt: cl.Started, ActiveAt: cl.Started,
			ExpiresAt: cl.ExpiresAt, HeartbeatAt: cl.Updated, UpdatedAt: updated,
			RelayGroup: cl.Relay, Endpoint: cl.Endpoint, MetadataJSON: string(meta),
		}
		if state == "draining" {
			row.DrainingAt = cl.DrainingSince
			if row.DrainingAt <= 0 {
				row.DrainingAt = updated
			}
		}
		if state == "lost" {
			row.LostAt = updated
		}
		if state == "stopped" {
			row.StoppedAt = updated
		}
		*out = append(*out, row)
	}
	return nil
}

// liveLeaseRows counts the live registry subset of collected lease rows using
// the scheduler's own rule. Known is false when no leased-runtime row carries
// liveness state, so callers can omit the field instead of publishing zero.
func liveLeaseRows(rows []bridgedb.DashLease, now int64) (live int, known bool) {
	for _, r := range rows {
		switch r.Kind {
		case sched.LeaseKindColab, sched.LeaseKindKaggle, sched.LeaseKindModelScope:
		default:
			continue
		}
		l := sched.ColabLease{Kind: r.Kind, Status: r.State, ExpiresAt: r.ExpiresAt}
		if sched.LeaseLivenessKnown(l) {
			known = true
		}
		if sched.LeaseLive(l, now) {
			live++
		}
	}
	return live, known
}

func leaseDomainResult(rows []bridgedb.DashLease, obs *bridgedb.SourceObservation, live int, liveKnown bool) DomainResult {
	out := DomainResult{Present: true, Rows: len(rows), Observation: obs}
	if liveKnown {
		out.LiveRows = &live
	}
	return out
}

func leaseState(cl sched.ColabLease, now int64) string {
	status := strings.ToLower(strings.TrimSpace(cl.Status))
	if cl.Draining || status == "draining" {
		return "draining"
	}
	switch status {
	case "active", "ready", "online":
		return "active"
	case "starting", "pending", "requested":
		return "starting"
	case "lost", "failed", "error":
		return "lost"
	case "stopped", "terminated", "expired", "cancelled":
		return "stopped"
	}
	if cl.ExpiresAt > 0 && cl.ExpiresAt <= now {
		return "stopped"
	}
	return "active"
}

// ReadSessionlog reads the bounded tail of sessions.jsonl.
func ReadSessionlog(path string) ([]sessionlog.Event, bool, error) {
	if strings.TrimSpace(path) == "" {
		return nil, false, nil
	}
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	events, _, err := sessionlog.ReadTailChecked(path, 4096)
	if err != nil {
		return nil, true, err
	}
	return events, true, nil
}

// SessionsFromEvents derives current session summary rows with the default
// stale-heartbeat closure.
func SessionsFromEvents(events []sessionlog.Event, nowMS int64) []bridgedb.DashSession {
	return SessionsFromEventsAt(events, nowMS, DefaultSessionStaleAfter)
}

// SessionsFromEventsAt derives current session summary rows. Identity fields
// come only from events that carried them; old rows keep empty identity.
// A session whose last heartbeat is older than staleAfter is no longer active.
func SessionsFromEventsAt(events []sessionlog.Event, nowMS int64, staleAfter time.Duration) []bridgedb.DashSession {
	if staleAfter <= 0 {
		staleAfter = DefaultSessionStaleAfter
	}
	sessions := sessionlog.BuildSessionsAt(events, time.Unix(nowMS/1000, 0), sessionlog.ShimAlive)
	out := make([]bridgedb.DashSession, 0, len(sessions))
	for _, s := range sessions {
		state := "active"
		switch s.State {
		case "running", "stale":
			state = "active"
		case "lost":
			state = "lost"
		default:
			state = "ended"
		}
		reason := s.Reason
		if len(reason) > 1024 {
			reason = reason[:1024]
		}
		meta := sessionMetadataJSON(s)
		sid := s.ID
		if sid == "" {
			sid = s.SID
		}
		if sid == "" {
			continue
		}
		if state == "active" && nowMS > 0 && s.LastActive > 0 &&
			nowMS-s.LastActive*1000 >= staleAfter.Milliseconds() {
			state = "lost"
			reason = fmt.Sprintf("heartbeat stale %s (last_active=%d)", staleAfter, s.LastActive)
		}
		out = append(out, bridgedb.DashSession{
			SessionID: sid, LaneID: s.LaneID, ExternalID: s.ExternalID,
			Trace: findSessionTrace(s), Backend: s.Backend,
			State: state, StartedAt: s.Start, HeartbeatAt: s.LastActive,
			EndedAt: s.End, ExitCode: s.Code, Reason: reason,
			MetadataJSON: meta,
		})
	}
	return out
}

// dashSessionMetadataBudget stays below the importer's 8 KiB metadata cap so
// the marker added by bridgedb still fits. The event history is already stored
// in the events table; embedding all of it in metadata is unbounded and used to
// abort the whole collection pass for a long-running session.
const dashSessionMetadataBudget = 8 << 10

// sessionMetadataJSON serializes the embedded session summary, keeping only
// the newest events that fit the metadata budget.
func sessionMetadataJSON(s sessionlog.Session) string {
	const budget = dashSessionMetadataBudget - 256
	render := func(events []sessionlog.Event) string {
		cp := s
		cp.Events = events
		b, _ := json.Marshal(map[string]any{"session": cp})
		return string(b)
	}
	if meta := render(s.Events); len(meta) <= budget {
		return meta
	}
	lo, hi := 0, len(s.Events)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if len(render(s.Events[len(s.Events)-mid:])) <= budget {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	events := s.Events[len(s.Events)-lo:]
	if events == nil {
		events = []sessionlog.Event{}
	}
	meta := render(events)
	// Free-form strings are the remaining unbounded fields; trim them
	// defensively if a single row still cannot fit.
	for len(meta) > budget && (len(s.Reason) > 0 || len(s.Cwd) > 0) {
		if len(s.Reason) > 0 {
			s.Reason = s.Reason[:len(s.Reason)/2]
		} else {
			s.Cwd = s.Cwd[:len(s.Cwd)/2]
		}
		meta = render(events)
	}
	if len(meta) > budget {
		// Last resort for a pathological row: keep only bounded identity
		// fields so one bad session cannot abort the whole collection pass.
		clip := func(v string, n int) string {
			if len(v) > n {
				return v[:n]
			}
			return v
		}
		b, _ := json.Marshal(map[string]any{"session": map[string]any{
			"id": clip(s.ID, 256), "state": clip(s.State, 64), "backend": clip(s.Backend, 256),
			"start": s.Start, "last_active": s.LastActive, "end": s.End, "code": s.Code,
		}})
		meta = string(b)
	}
	return meta
}

func findSessionTrace(s sessionlog.Session) string {
	for i := len(s.Events) - 1; i >= 0; i-- {
		if s.Events[i].Trace != "" {
			return s.Events[i].Trace
		}
	}
	return ""
}

// eventPayloadLimit matches the bridgedb events.payload_json schema CHECK.
// A single oversized session event must not abort the whole collect pass.
const eventPayloadLimit = 16 << 10

func boundedEventPayload(e sessionlog.Event, limit int) string {
	clip := func(v string, n int) string {
		if len(v) > n {
			return v[:n]
		}
		return v
	}
	render := func(x sessionlog.Event) string {
		b, _ := json.Marshal(x)
		return string(b)
	}
	payload := render(e)
	if len(payload) <= limit {
		return payload
	}
	// Preserve identity fields and reduce the variable text fields until the
	// JSON fits. This keeps the event row usable instead of dropping the pass.
	for _, field := range []*string{&e.Reason, &e.Cwd, &e.Backend, &e.Trace, &e.SID, &e.ID, &e.Kind, &e.LaneID, &e.ExternalID, &e.DispatchID} {
		if field == nil || len(*field) == 0 {
			continue
		}
		for len(payload) > limit && len(*field) > 0 {
			*field = (*field)[:len(*field)/2]
			payload = render(e)
		}
		if len(payload) <= limit {
			return payload
		}
	}
	// Last resort for pathological fixed fields: bounded identity envelope.
	fallback, _ := json.Marshal(map[string]any{
		"ts": e.TS, "id": clip(e.ID, 256), "kind": clip(e.Kind, 64),
		"backend": clip(e.Backend, 256), "sid": clip(e.SID, 256),
		"trace": clip(e.Trace, 256), "lane_id": clip(e.LaneID, 256),
		"external_id": clip(e.ExternalID, 256), "dispatch_id": clip(e.DispatchID, 256),
		"reason": clip(e.Reason, 1024), "cwd": clip(e.Cwd, 1024),
		"code": e.Code, "fail": e.Fail, "ms": e.MS,
	})
	return string(fallback)
}

// EventInputs converts sessionlog rows into idempotent unified-DB events.
func EventInputs(events []sessionlog.Event, nowMS int64) []bridgedb.EventInput {
	out := make([]bridgedb.EventInput, 0, len(events))
	for _, e := range events {
		payload := boundedEventPayload(e, eventPayloadLimit)
		level := "info"
		if e.Fail {
			level = "error"
		}
		msg := e.Reason
		if len(msg) > 4096 {
			msg = msg[:4096]
		}
		occ := e.TS * 1000
		if occ == 0 {
			occ = nowMS
		}
		out = append(out, bridgedb.EventInput{
			OccurredAt: occ, Source: "bridge", Level: level,
			Kind: "session." + strings.ToLower(e.Kind), Trace: e.Trace,
			SessionID: e.ID, LaneID: e.LaneID, Backend: e.Backend, Message: msg,
			PayloadJSON: string(payload),
			DedupeKey:   fmt.Sprintf("sessionlog:%s:%s:%d:%s:%d", e.ID, e.Kind, e.TS, e.Trace, e.MS),
		})
	}
	return out
}
