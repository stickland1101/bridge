package lanequeue

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/dispatch"
	"github.com/stickland1101/bridge/internal/laneinbox"
	"github.com/stickland1101/bridge/internal/router"
)

var (
	// ErrDispatchNotConfigured is the default fail-closed error: no endpoint or
	// token means no dispatch, never a silent local fallback.
	ErrDispatchNotConfigured = errors.New("lanequeue: dispatcher is not configured")
	// ErrDispatchUnknown means the request may have reached the endpoint, so
	// the ticket must not be retried automatically.
	ErrDispatchUnknown = errors.New("lanequeue: dispatch outcome unknown")
	// ErrDispatchRejected means the endpoint explicitly rejected the request
	// (4xx other than 408/429); the ticket is terminal failed.
	ErrDispatchRejected = errors.New("lanequeue: dispatch rejected")
)

// Request is what a Dispatcher receives for one granted ticket.
type Request struct {
	TicketID    string   `json:"ticket_id"`
	DispatchID  string   `json:"dispatch_id"`
	ClaimToken  string   `json:"claim_token"`
	AgentType   string   `json:"agent_type"`
	EnvTier     string   `json:"env_tier,omitempty"`
	LaneID      string   `json:"lane_id,omitempty"`
	WorkingDir  string   `json:"working_dir"`
	SessionTmp  string   `json:"session_tmp,omitempty"`
	MaxMemMB    int64    `json:"max_mem_mb,omitempty"`
	MaxCPUPct   int      `json:"max_cpu_pct,omitempty"`
	MaxDiskMB   int64    `json:"max_disk_mb,omitempty"`
	MaxRuntimeS int      `json:"max_runtime_s,omitempty"`
	PromptRef   string   `json:"prompt_ref,omitempty"`
	Prompt      string   `json:"prompt,omitempty"`
	Model       string   `json:"model,omitempty"`
	Backend     string   `json:"backend"`
	Priority    int      `json:"priority"`
	EstMB       int64    `json:"est_mb,omitempty"`
	TaskClass   string   `json:"task_class,omitempty"`
	DependsOn   []string `json:"depends_on,omitempty"`
}

// Result is returned by a successful Dispatcher call.
type Result struct {
	ExternalID string `json:"external_id,omitempty"`
	Detail     string `json:"detail,omitempty"`
}

// Dispatcher is the seam between the queue and the control plane's dispatch
// mechanism (phase two HTTP adapter today; codeg/acp adapters can implement
// the same interface later).
type Dispatcher interface {
	Dispatch(ctx context.Context, req Request) (Result, error)
}

// ConfigChecker lets the engine fail closed before touching any ticket.
type ConfigChecker interface {
	Check() error
}

// FailClosedDispatcher is the default dispatcher when no endpoint is
// configured. It always refuses to dispatch.
type FailClosedDispatcher struct {
	Reason string
}

func (d FailClosedDispatcher) Check() error {
	reason := strings.TrimSpace(d.Reason)
	if reason == "" {
		reason = "no dispatch endpoint configured"
	}
	return fmt.Errorf("%w: %s", ErrDispatchNotConfigured, reason)
}

func (d FailClosedDispatcher) Dispatch(ctx context.Context, req Request) (Result, error) {
	return Result{}, d.Check()
}

// RateLimitError signals endpoint backpressure (HTTP 429) with an optional
// retry delay.
type RateLimitError struct {
	RetryAfter time.Duration
	Detail     string
}

func (e *RateLimitError) Error() string {
	d := e.Detail
	if d == "" {
		d = "rate limited"
	}
	if e.RetryAfter > 0 {
		return fmt.Sprintf("%s (retry after %s)", d, e.RetryAfter)
	}
	return d
}

// HTTPConfig configures the HTTP dispatch adapter. The token is read from
// Token or TokenEnv at call time and is never logged or persisted.
type HTTPConfig struct {
	URL      string
	Token    string
	TokenEnv string
	Client   *http.Client
	Timeout  time.Duration
}

// HTTPDispatcher POSTs a dispatch request to an external control endpoint.
// It is fail-closed: missing URL/token returns ErrDispatchNotConfigured.
type HTTPDispatcher struct {
	cfg HTTPConfig
}

// NewHTTPDispatcher creates the adapter. Configuration errors are reported by
// Check/Dispatch (so the CLI can run and surface fail-closed errors clearly).
func NewHTTPDispatcher(cfg HTTPConfig) *HTTPDispatcher {
	if cfg.TokenEnv == "" {
		cfg.TokenEnv = "BRIDGE_LANE_DISPATCH_TOKEN"
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 15 * time.Second
	}
	return &HTTPDispatcher{cfg: cfg}
}

// Endpoint returns the configured URL (no token).
func (d *HTTPDispatcher) Endpoint() string { return strings.TrimSpace(d.cfg.URL) }

func (d *HTTPDispatcher) token() string {
	if strings.TrimSpace(d.cfg.Token) != "" {
		return strings.TrimSpace(d.cfg.Token)
	}
	if d.cfg.TokenEnv != "" {
		return strings.TrimSpace(os.Getenv(d.cfg.TokenEnv))
	}
	return ""
}

// Check validates configuration without printing the token value.
func (d *HTTPDispatcher) Check() error {
	raw := strings.TrimSpace(d.cfg.URL)
	if raw == "" {
		return fmt.Errorf("%w: dispatch URL is empty (set -dispatch-url or BRIDGE_LANE_DISPATCH_URL)", ErrDispatchNotConfigured)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("%w: invalid dispatch URL", ErrDispatchNotConfigured)
	}
	if d.token() == "" {
		envName := d.cfg.TokenEnv
		if envName == "" {
			envName = "BRIDGE_LANE_DISPATCH_TOKEN"
		}
		return fmt.Errorf("%w: dispatch token is empty (set env %s)", ErrDispatchNotConfigured, envName)
	}
	return nil
}

type dispatchPayload struct {
	TicketID    string   `json:"ticket_id"`
	DispatchID  string   `json:"dispatch_id"`
	ClaimToken  string   `json:"claim_token"`
	AgentType   string   `json:"agent_type"`
	EnvTier     string   `json:"env_tier,omitempty"`
	LaneID      string   `json:"lane_id,omitempty"`
	WorkingDir  string   `json:"working_dir"`
	SessionTmp  string   `json:"session_tmp,omitempty"`
	MaxMemMB    int64    `json:"max_mem_mb,omitempty"`
	MaxCPUPct   int      `json:"max_cpu_pct,omitempty"`
	MaxDiskMB   int64    `json:"max_disk_mb,omitempty"`
	MaxRuntimeS int      `json:"max_runtime_s,omitempty"`
	PromptRef   string   `json:"prompt_ref,omitempty"`
	Prompt      string   `json:"prompt,omitempty"`
	Model       string   `json:"model,omitempty"`
	Backend     string   `json:"backend"`
	Priority    int      `json:"priority"`
	EstMB       int64    `json:"est_mb,omitempty"`
	TaskClass   string   `json:"task_class,omitempty"`
	DependsOn   []string `json:"depends_on,omitempty"`
}

type dispatchResponse struct {
	ExternalID string `json:"external_id"`
	SessionID  string `json:"session_id"`
	Detail     string `json:"detail"`
}

// Dispatch sends the ticket to the configured endpoint with Idempotency-Key
// and Bearer authentication. Non-2xx classification follows the fail-closed
// rules documented in docs/lane-queue-mvp-20261216.md.
func (d *HTTPDispatcher) Dispatch(ctx context.Context, r Request) (Result, error) {
	if err := d.Check(); err != nil {
		return Result{}, err
	}
	payload := dispatchPayload{
		TicketID: r.TicketID, DispatchID: r.DispatchID, ClaimToken: r.ClaimToken,
		AgentType: r.AgentType, EnvTier: r.EnvTier, LaneID: r.LaneID,
		WorkingDir: r.WorkingDir, SessionTmp: r.SessionTmp,
		MaxMemMB: r.MaxMemMB, MaxCPUPct: r.MaxCPUPct,
		MaxDiskMB: r.MaxDiskMB, MaxRuntimeS: r.MaxRuntimeS,
		PromptRef: r.PromptRef, Prompt: r.Prompt, Model: r.Model, Backend: r.Backend,
		Priority: r.Priority, EstMB: r.EstMB,
		TaskClass: r.TaskClass, DependsOn: append([]string(nil), r.DependsOn...),
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return Result{}, fmt.Errorf("lanequeue: encode dispatch payload: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSpace(d.cfg.URL), bytes.NewReader(body))
	if err != nil {
		return Result{}, fmt.Errorf("%w: build request: %v", ErrDispatchNotConfigured, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+d.token())
	req.Header.Set("Idempotency-Key", r.DispatchID)
	req.Header.Set("X-Bridge-Dispatch-ID", r.DispatchID)
	req.Header.Set("X-Bridge-Ticket-ID", r.TicketID)

	hc := d.cfg.Client
	if hc == nil {
		hc = &http.Client{Timeout: d.cfg.Timeout}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return Result{}, classifyTransportError(err)
	}
	defer resp.Body.Close()
	respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if readErr != nil {
		return Result{}, fmt.Errorf("%w: read response: %v", ErrDispatchUnknown, readErr)
	}
	status := resp.StatusCode
	switch {
	case status >= 200 && status < 300:
		var out dispatchResponse
		trimmed := bytes.TrimSpace(respBody)
		if len(trimmed) > 0 {
			// A 2xx means the endpoint accepted the dispatch. A malformed body
			// must not turn an accepted dispatch into an automatic retry.
			if err := json.Unmarshal(trimmed, &out); err != nil {
				out.Detail = "non-JSON 2xx response"
			}
		}
		ext := strings.TrimSpace(out.ExternalID)
		if ext == "" {
			ext = strings.TrimSpace(out.SessionID)
		}
		if out.Detail == "" {
			out.Detail = fmt.Sprintf("http %d", status)
		}
		return Result{ExternalID: ext, Detail: out.Detail}, nil
	case status == http.StatusTooManyRequests:
		return Result{}, &RateLimitError{RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After")), Detail: "http 429"}
	case status == http.StatusRequestTimeout || status >= 500:
		return Result{}, fmt.Errorf("%w: http %d", ErrDispatchUnknown, status)
	case status >= 400 && status < 500:
		return Result{}, fmt.Errorf("%w: http %d: %s", ErrDispatchRejected, status, clip(strings.TrimSpace(string(respBody)), 200))
	default:
		return Result{}, fmt.Errorf("%w: unexpected http %d", ErrDispatchUnknown, status)
	}
}

func classifyTransportError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: request deadline exceeded", ErrDispatchUnknown)
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return fmt.Errorf("%w: transport timeout", ErrDispatchUnknown)
	}
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("%w: request canceled", ErrDispatchUnknown)
	}
	// Definite pre-send failures are safe to retry.
	var dnsErr *net.DNSError
	var certErr *tls.CertificateVerificationError
	var unknownAuthority x509.UnknownAuthorityError
	var hostnameErr x509.HostnameError
	if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ENETUNREACH) ||
		errors.Is(err, syscall.EHOSTUNREACH) || errors.As(err, &dnsErr) ||
		errors.As(err, &certErr) || errors.As(err, &unknownAuthority) || errors.As(err, &hostnameErr) {
		return fmt.Errorf("dispatch transport error: %w", err)
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) {
		return fmt.Errorf("%w: connection interrupted: %v", ErrDispatchUnknown, err)
	}
	// Unknown transport errors are treated as possibly delivered.
	return fmt.Errorf("%w: transport error: %v", ErrDispatchUnknown, err)
}

func parseRetryAfter(v string) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(v); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

// Slot is one backend with free session slots.
type Slot struct {
	Backend string `json:"backend"`
	Free    int    `json:"free"`
}

// DefaultInflightTTL is the best-effort reservation window used after a lane
// ticket is claimed. It matches sched.InflightTTL without importing sched.
const DefaultInflightTTL = 60 * time.Second

// InflightState is the subset of sched.ColabRuntimeState that lanequeue needs
// to share the persisted in-flight reservation file with other dispatchers.
// The methods are implemented by *sched.ColabRuntimeState; keeping the
// interface local avoids a lanequeue -> sched dependency.
type InflightState interface {
	InflightCounts(now time.Time) map[string]int
	ReserveInflightMB(backend string, ttl time.Duration, now time.Time, estMB int64) error
	ReleaseInflight(backend string) error
}

// InflightBinder is the optional id-aware extension of InflightState. It ties
// one reservation to one ticket/dispatch so it can be released exactly when
// that ticket reaches a terminal state, and lets capacity discount sessions
// the health snapshot already accounts for (no double deduction).
type InflightBinder interface {
	ReserveInflightFor(backend, id string, ttl time.Duration, now time.Time, estMB, baseSessions int64) error
	ReleaseInflightFor(backend, id string, now time.Time) (bool, error)
	InflightIDs(now time.Time) map[string][]string
	InflightCountsAt(backend string, now time.Time, liveSessions int64) int
}

// InflightReserver is implemented by capacity sources that can persist a
// reservation and release it again when a dispatch definitely did not happen.
type InflightReserver interface {
	ReserveInflight(ctx context.Context, backend string, estMB int64) error
	ReleaseInflight(ctx context.Context, backend string) error
}

// InflightBinderReserver is the optional id-aware extension of
// InflightReserver: reserve for one dispatch id, release that same id.
type InflightBinderReserver interface {
	ReserveInflightFor(ctx context.Context, backend, dispatchID string, estMB int64) error
	ReleaseInflightFor(ctx context.Context, backend, dispatchID string) error
}

// InflightReconciler lists id-bound reservations so the engine can release
// the ones whose ticket already reached a terminal state.
type InflightReconciler interface {
	InflightIDs() map[string][]string
	ReleaseInflightFor(ctx context.Context, backend, dispatchID string) error
}

// CapacityRequest describes the ticket whose capacity is being queried.
type CapacityRequest struct {
	AgentType        string
	EnvTier          string
	LaneID           string
	WorkingDir       string
	Priority         int
	EstMB            int64
	RequestedBackend string
}

// Capacity reports backends with free session slots.
type Capacity interface {
	FreeSlots(ctx context.Context, req CapacityRequest) ([]Slot, error)
}

// Refresher optionally lets a Capacity implementation refresh probes once per
// tick before FreeSlots is called for individual tickets.
type Refresher interface {
	Refresh(ctx context.Context) error
}

// FreeSessions derives free session slots from a backend health snapshot.
func FreeSessions(h client.Health) int {
	if h.FreeSessions > 0 {
		return h.FreeSessions
	}
	if h.MaxSessions > 0 {
		free := h.MaxSessions - int(h.Sessions) - h.Queued
		if free < 0 {
			return 0
		}
		return free
	}
	return 0
}

// RouterCapacity adapts internal/router health probing to the queue.
type RouterCapacity struct {
	Router *router.Router
	// Inflight optionally shares the sched in-flight file so a laneq grant is
	// visible to other admission paths (and to the next laneq tick) before the
	// execution endpoint has created the session health will report.
	Inflight InflightState
	// Now is injectable for tests; nil means time.Now.
	Now func() time.Time
}

func (c *RouterCapacity) now() time.Time {
	if c != nil && c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// Refresh invalidates health caches and probes all configured backends once.
func (c *RouterCapacity) Refresh(ctx context.Context) error {
	if c == nil || c.Router == nil {
		return errors.New("lanequeue: router is not configured")
	}
	for _, b := range c.Router.Config().Backends {
		c.Router.Invalidate(b.Name)
	}
	_ = c.Router.All(ctx)
	return nil
}

// FreeSlots returns eligible session backends with free slots in router order.
func (c *RouterCapacity) FreeSlots(ctx context.Context, req CapacityRequest) ([]Slot, error) {
	if c == nil || c.Router == nil {
		return nil, errors.New("lanequeue: router is not configured")
	}
	cands := c.Router.CandidatesFor(ctx, router.Request{
		NeedSession: true, Agent: req.AgentType, EstMB: req.EstMB,
		EnvTier: req.EnvTier,
	})
	out := make([]Slot, 0, len(cands))
	for _, b := range cands {
		if req.RequestedBackend != "" && b.Name != req.RequestedBackend {
			continue
		}
		h, ok := c.Router.Cached(b.Name)
		if !ok || !h.OK {
			continue
		}
		free := FreeSessions(h)
		if c.Inflight != nil {
			if binder := c.binder(); binder != nil {
				// health 已反映的会话不再被预留重复扣减（不双扣）；
				// 没反映的预留照常占位（不超派）。
				free -= binder.InflightCountsAt(b.Name, c.now(), h.Sessions)
			} else {
				free -= c.Inflight.InflightCounts(c.now())[b.Name]
			}
		}
		if free <= 0 {
			continue
		}
		out = append(out, Slot{Backend: b.Name, Free: free})
	}
	return out, nil
}

// binder 返回 InflightState 的 id 感知扩展（不支持时 nil，走旧计数）。
func (c *RouterCapacity) binder() InflightBinder {
	if c == nil || c.Inflight == nil {
		return nil
	}
	b, _ := c.Inflight.(InflightBinder)
	return b
}

// ReserveInflight records one in-flight slot for a claimed ticket. It is
// best-effort: callers log the error but must not turn a reservation failure
// into a double dispatch.
func (c *RouterCapacity) ReserveInflight(ctx context.Context, backend string, estMB int64) error {
	if c == nil || c.Inflight == nil {
		return nil
	}
	return c.Inflight.ReserveInflightMB(backend, DefaultInflightTTL, c.now(), estMB)
}

// ReserveInflightFor records one in-flight slot bound to dispatchID and to the
// health session baseline seen right now (see InflightBinder).
func (c *RouterCapacity) ReserveInflightFor(ctx context.Context, backend, dispatchID string, estMB int64) error {
	binder := c.binder()
	if binder == nil {
		return c.ReserveInflight(ctx, backend, estMB)
	}
	var sessions int64
	if c.Router != nil {
		if h, ok := c.Router.Cached(backend); ok {
			sessions = h.Sessions
		}
	}
	return binder.ReserveInflightFor(backend, dispatchID, DefaultInflightTTL, c.now(), estMB, sessions)
}

// ReleaseInflight removes one earlier reservation after a definite failure.
func (c *RouterCapacity) ReleaseInflight(ctx context.Context, backend string) error {
	if c == nil || c.Inflight == nil {
		return nil
	}
	return c.Inflight.ReleaseInflight(backend)
}

// ReleaseInflightFor removes the reservation bound to dispatchID (idempotent).
func (c *RouterCapacity) ReleaseInflightFor(ctx context.Context, backend, dispatchID string) error {
	binder := c.binder()
	if binder == nil {
		return c.ReleaseInflight(ctx, backend)
	}
	_, err := binder.ReleaseInflightFor(backend, dispatchID, c.now())
	return err
}

// InflightIDs exposes unexpired id-bound reservations for terminal release.
func (c *RouterCapacity) InflightIDs() map[string][]string {
	binder := c.binder()
	if binder == nil {
		return nil
	}
	return binder.InflightIDs(c.now())
}

// Engine drives the queue: recover/expire, probe capacity, claim, dispatch.
type Engine struct {
	Store      *Store
	Dispatcher Dispatcher
	Capacity   Capacity
	// Reserver optionally overrides capacity-provided in-flight reservation.
	Reserver      InflightReserver
	LeaseTTL      time.Duration
	DispatchedTTL time.Duration
	RetryBackoff  time.Duration
	MaxAttempts   int
	MaxBatch      int
	RefillRate    time.Duration
	Now           func() time.Time
	// InboxWake optionally polls the lane inbox each tick for done/blocked
	// wake events (see internal/laneinbox). Polling is fail-open: watcher
	// problems are surfaced in TickResult.Errors (once per distinct change)
	// and never abort the tick. A woken batch marks a refill trigger via
	// Store.RequestRefill, so both Tick and Refill treat an inbox completion
	// like a ticket Complete. Nil disables the watcher.
	InboxWake *laneinbox.Watcher
	// Settler optionally closes dispatched tickets from transcript/inbox
	// evidence before the dispatched-TTL fallback runs. It runs even while
	// the queue is paused: pause stops new dispatch, not settlement.
	Settler *Settler
	// OnTick optionally observes each completed Tick attempt from Run
	// (including storage/settle errors). It must be fast and non-blocking;
	// deploy health uses it as a loop heartbeat without altering Tick.
	OnTick func(res TickResult, err error)

	lastWakeErr string // joined watcher errors last reported to TickResult
}

// TickResult summarizes one dispatcher tick.
type TickResult struct {
	TS         int64    `json:"ts_ms"`
	Expired    int      `json:"expired"`
	Reclaimed  int      `json:"reclaimed"`
	Recovered  int      `json:"recovered"`
	FreeSlots  int      `json:"free_slots"`
	Attempted  int      `json:"attempted"`
	Dispatched []Ticket `json:"dispatched,omitempty"`
	Requeued   int      `json:"requeued"`
	Failed     int      `json:"failed"`
	Errors     []string `json:"errors,omitempty"`

	Paused            bool `json:"paused,omitempty"`
	SlotLimit         int  `json:"slot_limit,omitempty"`
	SlotWatermark     int  `json:"slot_watermark,omitempty"`
	SlotWatermarkLow  bool `json:"slot_watermark_low,omitempty"`
	ActiveSlots       int  `json:"active_slots,omitempty"`
	RefillTriggered   bool `json:"refill_triggered,omitempty"`
	RefillRateLimited bool `json:"refill_rate_limited,omitempty"`

	InboxWakeEvents int      `json:"inbox_wake_events,omitempty"`
	InboxWakeLanes  []string `json:"inbox_wake_lanes,omitempty"`

	Settle *SettleResult `json:"settle,omitempty"`
}

func (e *Engine) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func (e *Engine) leaseTTL() time.Duration {
	if e.LeaseTTL > 0 {
		return e.LeaseTTL
	}
	return DefaultGrantLease
}

func (e *Engine) dispatchedTTL() time.Duration {
	if e.DispatchedTTL > 0 {
		return e.DispatchedTTL
	}
	return DefaultDispatchedTTL
}

func (e *Engine) reserver() InflightReserver {
	if e.Reserver != nil {
		return e.Reserver
	}
	if r, ok := e.Capacity.(InflightReserver); ok {
		return r
	}
	return nil
}

func (e *Engine) retryBackoff() time.Duration {
	if e.RetryBackoff > 0 {
		return e.RetryBackoff
	}
	return DefaultRetryBackoff
}

func (e *Engine) maxAttempts() int {
	if e.MaxAttempts > 0 {
		return e.MaxAttempts
	}
	return DefaultMaxAttempts
}

func (e *Engine) maxBatch() int {
	if e.MaxBatch > 0 {
		return e.MaxBatch
	}
	return 0 // 0 = unlimited; admission is bounded by measured capacity/slots
}

func (e *Engine) refillRate() time.Duration {
	if e.RefillRate > 0 {
		return e.RefillRate
	}
	return DefaultRefillRate
}

// Tick runs one recover/expire/dispatch pass. Dispatcher and capacity errors
// are reported in TickResult.Errors (fail-closed: tickets stay queued or
// unknown) while storage errors are returned.
func (e *Engine) Tick(ctx context.Context) (TickResult, error) {
	return e.tick(ctx, false)
}

// Refill runs a dispatch pass only when a done-event refill request is due.
// Without a pending done trigger it does not dispatch backlog, and within the
// 30s refill rate window it reports RefillRateLimited without claiming tickets.
func (e *Engine) Refill(ctx context.Context) (TickResult, error) {
	return e.tick(ctx, true)
}

func (e *Engine) tick(ctx context.Context, requireTrigger bool) (TickResult, error) {
	res := TickResult{TS: e.now().UnixMilli()}
	if e.Store == nil {
		return res, errors.New("lanequeue: engine has no store")
	}
	expired, err := e.Store.Expire(ctx)
	if err != nil {
		return res, err
	}
	res.Expired = len(expired)
	if e.Settler != nil {
		settleRes, serr := e.Settler.Run(ctx)
		if serr != nil {
			return res, serr
		}
		res.Settle = &settleRes
		res.Errors = append(res.Errors, settleRes.Errors...)
	}
	reclaimed, err := e.Store.RecoverStaleDispatched(ctx, e.dispatchedTTL())
	if err != nil {
		return res, err
	}
	res.Reclaimed = len(reclaimed)
	rec, err := e.Store.RecoverStale(ctx, e.leaseTTL())
	if err != nil {
		return res, err
	}
	res.Recovered = rec
	e.releaseTerminalInflight(ctx, &res)

	pause, err := e.Store.Paused(ctx)
	if err != nil {
		return res, err
	}
	if pause.Paused {
		res.Paused = true
		return res, nil
	}

	// Fail-open lane-inbox wake poll: a missing/corrupt inbox must never
	// block dispatch (see pollInboxWake). Running it before the refill
	// claim below lets a single Refill call act on a freshly woken batch.
	e.pollInboxWake(ctx, &res)

	disp := e.Dispatcher
	if disp == nil {
		disp = FailClosedDispatcher{Reason: "no dispatcher configured"}
	}
	if checker, ok := disp.(ConfigChecker); ok {
		if err := checker.Check(); err != nil {
			res.Errors = append(res.Errors, err.Error())
			return res, nil
		}
	}
	if e.Capacity == nil {
		res.Errors = append(res.Errors, "capacity source is not configured")
		return res, nil
	}
	if refresher, ok := e.Capacity.(Refresher); ok {
		if err := refresher.Refresh(ctx); err != nil {
			res.Errors = append(res.Errors, err.Error())
			return res, nil
		}
	}

	policy, err := e.Store.SlotPolicy(ctx)
	if err != nil {
		return res, err
	}
	limit := policy.Effective()
	res.SlotLimit = limit
	if wm := policy.Watermark(); wm > 0 {
		res.SlotWatermark = wm
		res.SlotWatermarkLow = limit < wm
		if _, err := e.Store.NoteSlotWatermark(ctx, limit, wm); err != nil {
			res.Errors = append(res.Errors, err.Error())
		}
	}
	decision, err := e.Store.ClaimRefillTrigger(ctx, e.now(), e.refillRate())
	if err != nil {
		return res, err
	}
	res.RefillTriggered = decision.Triggered
	res.RefillRateLimited = decision.RateLimited
	if requireTrigger && !decision.Triggered {
		return res, nil
	}
	if decision.RateLimited && decision.Pending {
		// A completion arrived inside the 30s refill window; hold the
		// done-triggered backfill until the trigger is due. Maintenance ran
		// above; other periodic ticks continue normally once no trigger is
		// pending.
		return res, nil
	}

	ledger := e.Store.LedgerPath()
	reserver := e.reserver()
	// remaining is this tick's per-backend budget. The first health snapshot
	// for a backend sets the budget; successful claims decrement it. A later
	// capacity snapshot may already subtract the reservation we just wrote, so
	// take the smaller value instead of double-counting it.
	remaining := map[string]int{}
	seen := map[string]bool{}
	blockedTiers := map[string]bool{}
	cursor := 0
	maxBatch := e.maxBatch()
	for attempted := 0; maxBatch <= 0 || attempted < maxBatch; attempted++ {
		if ctx.Err() != nil {
			break
		}
		// Re-check the pause switch on every iteration: an operator pause
		// landing mid-tick (between slow endpoint dispatches) must stop new
		// claims in this tick, not only at the next one. The in-flight ticket
		// that triggered the pause is already dispatched and stays counted.
		pauseNow, err := e.Store.Paused(ctx)
		if err != nil {
			return res, err
		}
		if pauseNow.Paused {
			res.Paused = true
			break
		}
		active, err := e.Store.ActiveSlots(ctx)
		if err != nil {
			return res, err
		}
		res.ActiveSlots = active
		if active >= limit {
			break
		}
		next, err := e.Store.PeekNextExcluding(ctx, blockedTiers)
		if err != nil {
			return res, err
		}
		if next == nil {
			break
		}
		slots, err := e.Capacity.FreeSlots(ctx, CapacityRequest{
			AgentType: next.AgentType, EnvTier: next.EnvTier, LaneID: next.LaneID,
			WorkingDir: next.WorkingDir,
			Priority:   next.Priority, EstMB: next.EstMB,
			RequestedBackend: next.RequestedBackend,
		})
		if err != nil {
			res.Errors = append(res.Errors, err.Error())
			break
		}
		eligible := make([]Slot, 0, len(slots))
		freeTotal := 0
		for _, sl := range slots {
			if sl.Free <= 0 {
				continue
			}
			if next.RequestedBackend != "" && sl.Backend != next.RequestedBackend {
				continue
			}
			if !seen[sl.Backend] {
				seen[sl.Backend] = true
				remaining[sl.Backend] = sl.Free
			} else if sl.Free < remaining[sl.Backend] {
				// The capacity source already folded in a reservation made
				// by this tick; never let the budget exceed the fresh view.
				remaining[sl.Backend] = sl.Free
			}
			if remaining[sl.Backend] <= 0 {
				continue
			}
			eligible = append(eligible, Slot{Backend: sl.Backend, Free: remaining[sl.Backend]})
			freeTotal += remaining[sl.Backend]
		}
		if freeTotal > res.FreeSlots {
			res.FreeSlots = freeTotal
		}
		if len(eligible) == 0 {
			// This tier has no capacity in this tick; skip it and let other
			// tiers (e.g. prod lanes while backtest has no dedicated backend)
			// continue instead of head-of-line blocking.
			blockedTiers[next.EnvTier] = true
			continue
		}
		// Claim the exact ticket whose capacity we just checked. ClaimNext
		// could hand us a different ticket after PeekNext, making the slot
		// decision describe the wrong agent/estimation.
		t, err := e.Store.ClaimTicket(ctx, next.TicketID)
		if err != nil {
			return res, err
		}
		if t == nil {
			continue // another dispatcher won the race; re-peek
		}
		res.Attempted++
		if t.AgentType != next.AgentType || t.WorkingDir != next.WorkingDir ||
			t.EnvTier != next.EnvTier || t.LaneID != next.LaneID ||
			t.EstMB != next.EstMB || t.RequestedBackend != next.RequestedBackend {
			if _, err := e.Store.RequeueFenced(ctx, t.TicketID, t.Epoch, "ticket changed after claim; requeued", 0, false); err != nil {
				return res, err
			}
			res.Requeued++
			continue
		}
		slot, nextCursor := pickSlot(eligible, cursor)
		cursor = nextCursor
		token := randomToken()
		claimRes, claimErr := dispatch.Claim(ledger, dispatch.ClaimRequest{
			DispatchID: t.DispatchID, ClaimToken: token, Agent: t.AgentType,
			WorkingDir: t.WorkingDir, Backend: slot.Backend, LaneID: t.LaneID,
			PromptSHA256: promptHash(t.Prompt), Trace: "laneq:" + t.TicketID,
			PID: os.Getpid(),
		})
		if claimErr != nil {
			// Fail closed: without a durable ledger row the dispatch cannot be
			// audited or deduplicated across processes, so do not send it. The
			// ticket is requeued (not lost) and the whole tick stops: a ledger
			// write failure is endpoint-wide (disk/permission), not per ticket.
			reason := "ledger claim failed: " + claimErr.Error()
			if _, err := e.Store.RequeueFenced(ctx, t.TicketID, t.Epoch, reason, e.retryBackoff(), false); err != nil {
				return res, err
			}
			res.Requeued++
			res.Errors = append(res.Errors, reason)
			break
		} else if claimRes.Status == dispatch.ClaimDuplicate || claimRes.Status == dispatch.ClaimAdopted {
			reason := "dispatch ledger duplicate: " + t.DispatchID
			if _, err := e.Store.RequeueFenced(ctx, t.TicketID, t.Epoch, reason, 0, true); err != nil {
				return res, err
			}
			res.Failed++
			res.Errors = append(res.Errors, reason)
			continue
		}

		reserved := false
		reservedID := ""
		if reserver != nil {
			var rerr error
			if binder, ok := reserver.(InflightBinderReserver); ok {
				rerr = binder.ReserveInflightFor(ctx, slot.Backend, t.DispatchID, t.EstMB)
				if rerr == nil {
					reservedID = t.DispatchID
				}
			} else {
				rerr = reserver.ReserveInflight(ctx, slot.Backend, t.EstMB)
			}
			if rerr != nil {
				res.Errors = append(res.Errors, "inflight reserve warning: "+rerr.Error())
			} else {
				reserved = true
			}
		}

		result, derr := disp.Dispatch(ctx, Request{
			TicketID: t.TicketID, DispatchID: t.DispatchID, ClaimToken: token,
			AgentType: t.AgentType, EnvTier: t.EnvTier, LaneID: t.LaneID,
			WorkingDir: t.WorkingDir, SessionTmp: t.SessionTmp,
			MaxMemMB: t.MaxMemMB, MaxCPUPct: t.MaxCPUPct,
			MaxDiskMB: t.MaxDiskMB, MaxRuntimeS: t.MaxRuntimeS,
			PromptRef: t.PromptRef, Prompt: t.Prompt, Model: t.Model, Backend: slot.Backend,
			Priority: t.Priority, EstMB: t.EstMB,
			TaskClass: t.TaskClass, DependsOn: append([]string(nil), t.DependsOn...),
		})
		if derr != nil {
			backoff := e.retryBackoff()
			permanent := false
			unknown := errors.Is(derr, ErrDispatchUnknown)
			rejected := errors.Is(derr, ErrDispatchRejected)
			notConfigured := errors.Is(derr, ErrDispatchNotConfigured)
			var rl *RateLimitError
			if errors.As(derr, &rl) {
				if rl.RetryAfter > 0 {
					backoff = rl.RetryAfter
				}
			}
			if !unknown && reserved {
				// A definite failure did not consume the slot; unknown may
				// still be running and is left to the reservation TTL.
				var rerr error
				if binder, ok := reserver.(InflightBinderReserver); ok && reservedID != "" {
					rerr = binder.ReleaseInflightFor(ctx, slot.Backend, reservedID)
				} else {
					rerr = reserver.ReleaseInflight(ctx, slot.Backend)
				}
				if rerr != nil {
					res.Errors = append(res.Errors, "inflight release warning: "+rerr.Error())
				}
			}
			if unknown {
				permanent = true
				reason := "unknown: " + derr.Error()
				if _, err := e.Store.RequeueFenced(ctx, t.TicketID, t.Epoch, reason, 0, true); err != nil {
					return res, err
				}
				res.Failed++
				res.Errors = append(res.Errors, reason)
				// Leave the started row in the ledger; do not abandon an
				// ambiguous dispatch.
				break
			}
			e.Store.AbandonDispatch(t.DispatchID, "dispatch failed: "+derr.Error())
			if rejected || notConfigured || t.Attempts >= e.maxAttempts() {
				permanent = true
			}
			reason := derr.Error()
			if !permanent {
				reason = fmt.Sprintf("attempt %d/%d: %s", t.Attempts, e.maxAttempts(), derr.Error())
			}
			if _, err := e.Store.RequeueFenced(ctx, t.TicketID, t.Epoch, reason, backoff, permanent); err != nil {
				return res, err
			}
			if permanent {
				res.Failed++
			} else {
				res.Requeued++
			}
			res.Errors = append(res.Errors, derr.Error())
			// Configuration/backpressure/transport errors apply to the whole
			// endpoint; stop this tick instead of burning the rest of the queue.
			break
		}

		if _, lerr := dispatch.AppendEvent(ledger, dispatch.Event{
			DispatchID: t.DispatchID, Kind: dispatch.KindAccepted,
			Trace: "laneq:" + t.TicketID, Agent: t.AgentType, WorkingDir: t.WorkingDir,
			Backend: slot.Backend, ExternalID: result.ExternalID,
			PromptSHA256: promptHash(t.Prompt), Attempt: t.Attempts,
			Detail: "lanequeue dispatch: " + clip(result.Detail, 300),
		}); lerr != nil {
			res.Errors = append(res.Errors, "ledger accepted warning: "+lerr.Error())
		}
		updated, merr := e.Store.MarkDispatchedFenced(ctx, t.TicketID, t.Epoch, slot.Backend, result.ExternalID, result.Detail)
		if merr != nil {
			res.Errors = append(res.Errors, "mark dispatched failed: "+merr.Error())
			break
		}
		remaining[slot.Backend]--
		res.Dispatched = append(res.Dispatched, updated)
	}
	if active, aerr := e.Store.ActiveSlots(ctx); aerr == nil {
		res.ActiveSlots = active
	}
	return res, nil
}

// releaseTerminalInflight frees id-bound in-flight reservations whose ticket
// already reached a terminal state (completed/failed/cancelled/expired). It is
// the single terminal funnel for every path that ends a ticket, including a
// Complete performed by another process while this one was idle.
//
// unknown is deliberately NOT terminal: the dispatch may still be running and
// releasing its reservation early would over-dispatch. Its reservation stays
// until the TTL fallback (60s) and the ticket is never auto-resent.
func (e *Engine) releaseTerminalInflight(ctx context.Context, res *TickResult) {
	reconciler, ok := e.reserver().(InflightReconciler)
	if !ok {
		return
	}
	for backend, ids := range reconciler.InflightIDs() {
		for _, id := range ids {
			t, err := e.Store.Get(ctx, id)
			if err != nil {
				if errors.Is(err, ErrNotFound) {
					// Ticket is gone: the reservation is an orphan, free it.
					if rerr := reconciler.ReleaseInflightFor(ctx, backend, id); rerr != nil {
						res.Errors = append(res.Errors, "inflight release warning: "+rerr.Error())
					}
				}
				continue
			}
			if !terminalTicketState(t.State) {
				continue
			}
			if rerr := reconciler.ReleaseInflightFor(ctx, backend, id); rerr != nil {
				res.Errors = append(res.Errors, "inflight release warning: "+rerr.Error())
			}
		}
	}
}

// terminalTicketState reports ticket states that can no longer consume a
// slot. unknown is excluded on purpose (ambiguous outcome, may still run).
func terminalTicketState(state string) bool {
	switch state {
	case StateCompleted, StateFailed, StateCancelled, StateExpired:
		return true
	}
	return false
}

// pollInboxWake runs one watcher Poll for this tick. It never fails the
// tick: watcher status errors are reported once per distinct change
// (a missing inbox dir would otherwise spam every tick), and a failure to
// record the refill trigger is a warning in res.Errors. Dispatch proceeds
// either way.
func (e *Engine) pollInboxWake(ctx context.Context, res *TickResult) {
	if e.InboxWake == nil {
		return
	}
	batch, st := e.InboxWake.Poll()
	if joined := strings.Join(st.Errors, "\n"); joined != e.lastWakeErr {
		if joined != "" {
			res.Errors = append(res.Errors, "inbox-wake: "+joined)
		}
		e.lastWakeErr = joined
	}
	if !batch.Woken {
		return
	}
	res.InboxWakeEvents = len(batch.Events)
	res.InboxWakeLanes = batch.Lanes
	parts := make([]string, 0, len(batch.Events))
	for _, ev := range batch.Events {
		parts = append(parts, fmt.Sprintf("%s:%s#%d", ev.LaneID, ev.Kind, ev.Seq))
	}
	detail := clip(fmt.Sprintf("lane-inbox wake events=%d lanes=%s [%s]",
		len(batch.Events), strings.Join(batch.Lanes, ","), strings.Join(parts, " ")), 300)
	if err := e.Store.RequestRefill(ctx, detail); err != nil {
		res.Errors = append(res.Errors, "inbox-wake refill request: "+err.Error())
	}
}

// pickSlot rotates through the eligible backends so one tick does not keep
// selecting eligible[0] (the ROOTFIX-L3FIX5 batch-sharding failure).
func pickSlot(eligible []Slot, cursor int) (Slot, int) {
	if len(eligible) == 0 {
		return Slot{}, 0
	}
	if cursor < 0 || cursor >= len(eligible) {
		cursor = 0
	}
	return eligible[cursor], (cursor + 1) % len(eligible)
}

// Run ticks immediately then on interval until ctx is cancelled.
func (e *Engine) Run(ctx context.Context, interval time.Duration, logf func(string, ...any)) {
	if interval <= 0 {
		interval = 3 * time.Second
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	tick := func() {
		res, err := e.Tick(ctx)
		if e.OnTick != nil {
			e.OnTick(res, err)
		}
		if err != nil {
			logf("laneq tick error: %v", err)
			return
		}
		if len(res.Errors) > 0 {
			for _, msg := range res.Errors {
				logf("laneq tick: %s", msg)
			}
		}
		if res.InboxWakeEvents > 0 {
			logf("laneq tick: inbox-wake events=%d lanes=%s refill_triggered=%v refill_rate_limited=%v",
				res.InboxWakeEvents, strings.Join(res.InboxWakeLanes, ","), res.RefillTriggered, res.RefillRateLimited)
		}
		if len(res.Dispatched) > 0 || res.Expired > 0 || res.Recovered > 0 {
			logf("laneq tick: dispatched=%d expired=%d recovered=%d requeued=%d failed=%d free_slots=%d",
				len(res.Dispatched), res.Expired, res.Recovered, res.Requeued, res.Failed, res.FreeSlots)
		}
		if st := res.Settle; st != nil && (st.Completed+st.Failed+st.Unknown+st.Baseline+st.Live+st.Annotated) > 0 {
			logf("laneq settle: scanned=%d completed=%d failed=%d unknown=%d baseline=%d live=%d annotated=%d",
				st.Scanned, st.Completed, st.Failed, st.Unknown, st.Baseline, st.Live, st.Annotated)
			for _, d := range st.Details {
				if d.Outcome == "completed" || d.Outcome == "failed" || d.Outcome == "unknown" {
					logf("laneq settle: %s %s %s tail=%s bytes=%d %s",
						d.TicketID, d.Outcome, d.Kind, d.Tail, d.Bytes, d.Detail)
				}
			}
		}
	}
	tick()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			tick()
		}
	}
}

func randomToken() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

func promptHash(prompt string) string {
	if prompt == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(prompt))
	return hex.EncodeToString(sum[:])[:16]
}
