// Package stateowner is the opt-in local SQLite ownership boundary. The v1
// socket deliberately exposes a typed relay snapshot, not SQL or arbitrary
// event payloads. Filesystem permissions are its only authorization boundary.
package stateowner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/spawnverdict"
	"golang.org/x/net/netutil"
)

const (
	SocketEnv        = "BRIDGE_DB_SOCKET"
	relayPath        = "/v1/relay"
	deployCanaryPath = "/v1/deploy-canary"
	dashCollectPath  = "/v1/dash-collect"
	maxCanaryBody    = 64 << 10
	maxCanaryReply   = 1 << 20
	maxCanaryList    = 8 << 20
	maxDashReply     = 1 << 20
)

// Serve runs the database owner until ctx is canceled. It accepts one trusted
// local principal (same UID); use a private runtime directory and do not
// expose this socket to untrusted code or proxy it onto a network listener.
// A stale socket is not removed on startup: the operator must check liveness.
func Serve(ctx context.Context, socket string, opts bridgedb.Options) error {
	if !filepath.IsAbs(socket) || socket != filepath.Clean(socket) || opts.ReadOnly {
		return errors.New("state owner: require a clean absolute socket path and a writable DB")
	}
	if err := checkPrivateDir(filepath.Dir(socket)); err != nil {
		return err
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		return fmt.Errorf("state owner: listen: %w", err)
	}
	defer ln.Close()
	if err := os.Chmod(socket, 0o600); err != nil {
		return fmt.Errorf("state owner: chmod socket: %w", err)
	}
	opts.ExclusiveWriter = true
	opts.Role = "state-owner"
	startup, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	store, err := bridgedb.Open(startup, opts)
	if err != nil {
		return err
	}
	defer store.Close()
	if store.DegradedReason() != "" {
		return bridgedb.ErrSchemaTooNew
	}
	h := &ownerHandler{store: store, writer: make(chan struct{}, 1)}
	initial, err := store.ReadRelayObservation(startup)
	cancel()
	if err == nil {
		h.relay.Store(&initial)
	} else if !errors.Is(err, bridgedb.ErrNotFound) {
		return fmt.Errorf("state owner: load relay observation: %w", err)
	}

	srv := &http.Server{
		Handler:           h,
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: time.Second,
		ReadTimeout:       3 * time.Second,
		WriteTimeout:      4 * time.Second,
		IdleTimeout:       5 * time.Second,
		MaxHeaderBytes:    8 << 10,
	}
	defer srv.Close()
	stopped := make(chan error, 1)
	go func() { stopped <- srv.Serve(netutil.LimitListener(ln, 16)) }()
	select {
	case err := <-stopped:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutdown)
	}
}

type ownerHandler struct {
	store  *bridgedb.Store
	writer chan struct{} // serializes the transaction and subsequent publication
	relay  atomic.Pointer[bridgedb.RelayObservation]
}

func (h *ownerHandler) publish(ctx context.Context, in bridgedb.RelaySnapshot) (int64, error) {
	select {
	case h.writer <- struct{}{}:
		defer func() { <-h.writer }()
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	out, err := h.store.PublishRelaySnapshot(ctx, in)
	if err != nil {
		return 0, err
	}
	h.relay.Store(&out) // immutable; commit happened before it became visible
	return out.Revision, nil
}

func (h *ownerHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	switch r.URL.Path {
	case relayPath:
		h.serveRelay(w, r)
	case deployCanaryPath:
		h.serveDeployCanary(w, r)
	case dashCollectPath:
		h.serveDashCollect(w, r)
	case spawnverdict.Path:
		h.serveSpawnVerdict(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (h *ownerHandler) serveRelay(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		http.NotFound(w, r)
		return
	}
	switch r.Method {
	case http.MethodGet:
		// Cache-only: no SQL, WAL sidecars, checkpoints, or disk repairs.
		out := h.relay.Load()
		if out == nil {
			http.Error(w, "relay not observed", http.StatusNotFound)
			return
		}
		writeJSON(w, out)
	case http.MethodPut:
		if r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "expected application/json", http.StatusUnsupportedMediaType)
			return
		}
		var in bridgedb.RelaySnapshot
		if err := decodeJSON(http.MaxBytesReader(w, r.Body, bridgedb.MaxRelaySnapshotBytes), &in); err != nil {
			code := http.StatusBadRequest
			var size *http.MaxBytesError
			if errors.As(err, &size) {
				code = http.StatusRequestEntityTooLarge
			}
			http.Error(w, "invalid relay request", code)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		revision, err := h.publish(ctx, in)
		switch {
		case errors.Is(err, bridgedb.ErrInvalid):
			http.Error(w, "invalid relay snapshot", http.StatusBadRequest)
		case errors.Is(err, bridgedb.ErrConflict):
			http.Error(w, "relay observation too old or conflicts", http.StatusConflict)
		case err != nil:
			http.Error(w, "relay write unavailable", http.StatusServiceUnavailable)
		default:
			writeJSON(w, publishResult{Revision: revision})
		}
	default:
		w.Header().Set("Allow", "GET, PUT")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (h *ownerHandler) recordCanary(ctx context.Context, in bridgedb.DeployCanaryResult) (bridgedb.DeployCanaryResult, error) {
	select {
	case h.writer <- struct{}{}:
		defer func() { <-h.writer }()
	case <-ctx.Done():
		return bridgedb.DeployCanaryResult{}, ctx.Err()
	}
	return h.store.RecordDeployCanaryResult(ctx, in)
}

// serveSpawnVerdict exposes the typed spawn-verdict record over the same
// single-writer socket. The spawn path is best-effort: a failed write must
// never fail a spawn, but a successful write is durable and idempotent.
func (h *ownerHandler) serveSpawnVerdict(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		values, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			http.Error(w, "invalid query", http.StatusBadRequest)
			return
		}
		limit := 20
		for key := range values {
			if key != "limit" && key != "trace" {
				http.Error(w, "unknown query parameter", http.StatusBadRequest)
				return
			}
		}
		if raw := values.Get("limit"); raw != "" {
			limit, err = strconv.Atoi(raw)
			if err != nil || limit < 1 || limit > 200 {
				http.Error(w, "limit must be 1..200", http.StatusBadRequest)
				return
			}
		}
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		items, err := h.store.ListSpawnVerdicts(ctx, values.Get("trace"), limit)
		if err != nil {
			http.Error(w, "spawn verdict read unavailable", http.StatusServiceUnavailable)
			return
		}
		if items == nil {
			items = []spawnverdict.Verdict{}
		}
		writeJSON(w, spawnVerdictListResult{Verdicts: items})
	case http.MethodPost:
		if r.URL.RawQuery != "" {
			http.Error(w, "unexpected query", http.StatusBadRequest)
			return
		}
		if r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "expected application/json", http.StatusUnsupportedMediaType)
			return
		}
		var in spawnverdict.Verdict
		if err := decodeJSON(http.MaxBytesReader(w, r.Body, spawnverdict.MaxBody), &in); err != nil {
			code := http.StatusBadRequest
			var size *http.MaxBytesError
			if errors.As(err, &size) {
				code = http.StatusRequestEntityTooLarge
			}
			http.Error(w, "invalid spawn verdict", code)
			return
		}
		select {
		case h.writer <- struct{}{}:
			defer func() { <-h.writer }()
		case <-r.Context().Done():
			http.Error(w, "spawn verdict write cancelled", http.StatusServiceUnavailable)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		out, err := h.store.RecordSpawnVerdict(ctx, in)
		switch {
		case errors.Is(err, bridgedb.ErrInvalid), errors.Is(err, spawnverdict.ErrInvalid):
			http.Error(w, "invalid spawn verdict", http.StatusBadRequest)
		case errors.Is(err, bridgedb.ErrConflict), errors.Is(err, spawnverdict.ErrConflict):
			http.Error(w, "spawn verdict id reused with different content", http.StatusConflict)
		case err != nil:
			http.Error(w, "spawn verdict write unavailable", http.StatusServiceUnavailable)
		default:
			writeJSON(w, out)
		}
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (h *ownerHandler) serveDeployCanary(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		values, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			http.Error(w, "invalid query", http.StatusBadRequest)
			return
		}
		limit := 20
		for key := range values {
			if key != "limit" {
				http.Error(w, "unknown query parameter", http.StatusBadRequest)
				return
			}
		}
		if raw := values.Get("limit"); raw != "" {
			limit, err = strconv.Atoi(raw)
			if err != nil || limit < 1 || limit > 200 {
				http.Error(w, "limit must be 1..200", http.StatusBadRequest)
				return
			}
		}
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		items, err := h.store.ListDeployCanaryResults(ctx, limit)
		if err != nil {
			http.Error(w, "deploy canary read unavailable", http.StatusServiceUnavailable)
			return
		}
		if items == nil {
			items = []bridgedb.DeployCanaryResult{}
		}
		writeJSON(w, canaryListResult{Results: items})
	case http.MethodPost:
		if r.URL.RawQuery != "" {
			http.Error(w, "unexpected query", http.StatusBadRequest)
			return
		}
		if r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "expected application/json", http.StatusUnsupportedMediaType)
			return
		}
		var in bridgedb.DeployCanaryResult
		if err := decodeJSON(http.MaxBytesReader(w, r.Body, maxCanaryBody), &in); err != nil {
			code := http.StatusBadRequest
			var size *http.MaxBytesError
			if errors.As(err, &size) {
				code = http.StatusRequestEntityTooLarge
			}
			http.Error(w, "invalid deploy canary request", code)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		out, err := h.recordCanary(ctx, in)
		switch {
		case errors.Is(err, bridgedb.ErrInvalid):
			http.Error(w, "invalid deploy canary result", http.StatusBadRequest)
		case errors.Is(err, bridgedb.ErrConflict):
			http.Error(w, "deploy canary run_id conflict", http.StatusConflict)
		case err != nil:
			http.Error(w, "deploy canary write unavailable", http.StatusServiceUnavailable)
		default:
			writeJSON(w, out)
		}
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

type canaryListResult struct {
	Results []bridgedb.DeployCanaryResult `json:"results"`
}

type spawnVerdictListResult struct {
	Verdicts []spawnverdict.Verdict `json:"verdicts"`
}

func (h *ownerHandler) collectDash(ctx context.Context, in bridgedb.DashSnapshot) (bridgedb.DashSyncResult, error) {
	select {
	case h.writer <- struct{}{}:
		defer func() { <-h.writer }()
	case <-ctx.Done():
		return bridgedb.DashSyncResult{}, ctx.Err()
	}
	return h.store.SyncDashSnapshot(ctx, in)
}

// serveDashCollect publishes one bounded, typed dash snapshot. It is the only
// write path for collect-dash and runs inside the owner's writer serialization.
func (h *ownerHandler) serveDashCollect(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if r.Header.Get("Content-Type") != "application/json" {
		http.Error(w, "expected application/json", http.StatusUnsupportedMediaType)
		return
	}
	var in bridgedb.DashSnapshot
	if err := decodeJSON(http.MaxBytesReader(w, r.Body, bridgedb.MaxDashSnapshotBytes), &in); err != nil {
		code := http.StatusBadRequest
		var size *http.MaxBytesError
		if errors.As(err, &size) {
			code = http.StatusRequestEntityTooLarge
		}
		http.Error(w, "invalid dash snapshot", code)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	out, err := h.collectDash(ctx, in)
	switch {
	case errors.Is(err, bridgedb.ErrInvalid):
		http.Error(w, "invalid dash snapshot", http.StatusBadRequest)
	case errors.Is(err, bridgedb.ErrConflict):
		http.Error(w, "dash snapshot conflict", http.StatusConflict)
	case err != nil:
		http.Error(w, "dash collect unavailable", http.StatusServiceUnavailable)
	default:
		writeJSON(w, out)
	}
}

func decodeJSON(r io.Reader, dst any) error {
	d := json.NewDecoder(r)
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil {
		return err
	}
	if err := d.Decode(new(any)); err != io.EOF {
		if err != nil {
			return err
		}
		return errors.New("trailing JSON value")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

type publishResult struct {
	Revision int64 `json:"revision"`
}

// Client speaks v1 only over a local socket, with no proxy or redirects.
// ReadRelay and CollectDash never create or open a SQLite connection in the
// client process.
type Client struct{ http *http.Client }

func NewClient(socket string) *Client {
	return &Client{http: &http.Client{
		Timeout:       3 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", socket)
			},
			DisableKeepAlives:      true, // no idle connections per dashboard/publisher
			DisableCompression:     true,
			MaxResponseHeaderBytes: 8 << 10,
		},
	}}
}

func (c *Client) ReadRelay(ctx context.Context) (bridgedb.RelayObservation, error) {
	var result bridgedb.RelayObservation
	err := c.call(ctx, http.MethodGet, relayPath, nil, &result, bridgedb.MaxRelaySnapshotBytes)
	if err == nil && (result.ObservedAtMS <= 0 || result.Groups == nil || result.Revision <= 0) {
		err = errors.New("state owner: invalid relay observation")
	}
	return result, err
}

func (c *Client) PublishRelay(ctx context.Context, in bridgedb.RelaySnapshot) (int64, error) {
	var result publishResult
	err := c.call(ctx, http.MethodPut, relayPath, &in, &result, bridgedb.MaxRelaySnapshotBytes)
	if err == nil && result.Revision <= 0 {
		err = errors.New("state owner: missing relay write acknowledgement")
	}
	return result.Revision, err
}

// RecordDeployCanary writes one deploy canary result through the single-writer
// owner. The owner validates verdict consistency and is idempotent by run_id.
func (c *Client) RecordDeployCanary(ctx context.Context, in bridgedb.DeployCanaryResult) (bridgedb.DeployCanaryResult, error) {
	var out bridgedb.DeployCanaryResult
	err := c.call(ctx, http.MethodPost, deployCanaryPath, &in, &out, maxCanaryReply)
	if err == nil && out.RunID == "" {
		err = errors.New("state owner: missing deploy canary acknowledgement")
	}
	return out, err
}

// CollectDash submits one typed dash snapshot to the single-writer owner.
func (c *Client) CollectDash(ctx context.Context, in bridgedb.DashSnapshot) (bridgedb.DashSyncResult, error) {
	var out bridgedb.DashSyncResult
	err := c.call(ctx, http.MethodPost, dashCollectPath, &in, &out, maxDashReply)
	if err == nil {
		consistent := out.Target != "" && out.ObservedAtMS > 0 &&
			in.ComponentsPresent == (out.Components != nil) &&
			in.LeasesPresent == (out.Leases != nil) &&
			in.SessionsPresent == (out.Sessions != nil) &&
			in.EventsPresent == (out.Events != nil)
		if !consistent {
			err = errors.New("state owner: invalid dash collect acknowledgement")
		}
	}
	return out, err
}

// ListDeployCanary reads recent deploy canary results from the owner.
func (c *Client) ListDeployCanary(ctx context.Context, limit int) ([]bridgedb.DeployCanaryResult, error) {
	if limit < 0 || limit > 200 {
		return nil, bridgedb.ErrInvalid
	}
	path := deployCanaryPath
	if limit > 0 {
		path += "?limit=" + strconv.Itoa(limit)
	}
	var envelope canaryListResult
	if err := c.call(ctx, http.MethodGet, path, nil, &envelope, maxCanaryList); err != nil {
		return nil, err
	}
	if envelope.Results == nil {
		envelope.Results = []bridgedb.DeployCanaryResult{}
	}
	return envelope.Results, nil
}

func (c *Client) call(ctx context.Context, method, path string, in, out any, maxResponse int64) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		if len(raw) > maxCanaryBody && path == deployCanaryPath {
			return bridgedb.ErrInvalid
		}
		if len(raw) > bridgedb.MaxRelaySnapshotBytes && path == relayPath {
			return bridgedb.ErrInvalid
		}
		if len(raw) > bridgedb.MaxDashSnapshotBytes && path == dashCollectPath {
			return bridgedb.ErrInvalid
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://state-owner"+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		if maxResponse <= 0 {
			maxResponse = bridgedb.MaxRelaySnapshotBytes
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
		if err != nil {
			return err
		}
		if int64(len(raw)) > maxResponse {
			return errors.New("state owner: oversized response")
		}
		return decodeJSON(bytes.NewReader(raw), out)
	case http.StatusNotFound:
		return bridgedb.ErrNotFound
	case http.StatusConflict:
		return bridgedb.ErrConflict
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge:
		return bridgedb.ErrInvalid
	default:
		return fmt.Errorf("state owner: HTTP %d", resp.StatusCode)
	}
}
