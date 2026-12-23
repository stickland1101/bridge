// Lease bootstrap: the lane-host half of the credential plane.
//
// It is what a lease bootstrap/registration step runs on the lease host: it
// asks the broker (admin unix socket) for one capability bound to the lease,
// writes the lane's BRIDGE_CRED_* environment into a 0600 file, slides the
// capability while the lease lives, and revokes it when the lease ends. The
// lane never sees an upstream credential — only the capability token.
//
// Default off: without BRIDGE_CRED_LEASE_BOOTSTRAP=on the command prints that
// it is disabled and exits 0 without touching a socket, a file or the broker.
//
// Subcommands:
//
//	bootstrap  issue once, write the env file, exit (token discarded)
//	watch      issue once, write the env file, renew until SIGTERM/SIGINT,
//	           then revoke (the lease-bootstrap mode)
//	renew      one-shot renewal of an existing lease capability
//	end        revoke every capability of a lease (lease end / death)
//
// The same code backs two entry points: the standalone cmd/cred-lease binary
// (the docker lane/executor image) and `bridge cred-lease` (the single-binary
// Colab/Kaggle lane, which never receives extra artifacts). See
// docs/cred-dispatch-lane-env-20261214.md.
package credtools

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/credbroker"
	"github.com/stickland1101/bridge/internal/credevents"
)

// EnvToken is the capability token variable (same value as EnvCredToken;
// the lease client borrows the helper's name so one env describes both).
const EnvToken = EnvCredToken

// Deploy-friendly defaults. Each flag still wins; these let a compose/systemd
// unit describe the paths and the lane-reachable broker URL as environment
// variables instead of duplicating them in argv.
const (
	EnvLeaseSpec     = "BRIDGE_CRED_LEASE_SPEC"
	EnvLeaseEnvFile  = "BRIDGE_CRED_LEASE_ENV_FILE"
	EnvLeaseTokenOut = "BRIDGE_CRED_LEASE_TOKEN_FILE"
	EnvBrokerURL     = "BRIDGE_CRED_URL"
)

// EnvCapabilityOnly mirrors the acp-remote switch. The helper only needs to
// know whether the deployment claims "no static PAT": in that mode a missing
// lease plane is fatal instead of the usual silent disabled exit.
const EnvCapabilityOnly = "BRIDGE_CRED_CAPABILITY_ONLY"

func parseCapabilityOnly(raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return false, nil
	case "1", "true", "yes", "on":
		return true, nil
	case "0", "false", "no", "off":
		return false, nil
	default:
		return false, fmt.Errorf("want on/off (got %q)", raw)
	}
}

// leaseDeclaration is the on-disk declaration the lease bootstrap writes. It
// mirrors the admin wire shape (seconds, not Go durations) so a shell/python
// bootstrap can emit it without knowing Go's encoding.
type leaseDeclaration struct {
	Trace            string             `json:"trace"`
	Session          string             `json:"session,omitempty"`
	Lane             string             `json:"lane"`
	Backend          string             `json:"backend"`
	Lease            string             `json:"lease"`
	Repo             string             `json:"repo,omitempty"`
	Kind             string             `json:"kind,omitempty"`
	TTLSec           int                `json:"ttl_s,omitempty"`
	MaxTTLSec        int                `json:"max_ttl_s,omitempty"`
	RenewIntervalSec int                `json:"renew_interval_s,omitempty"`
	MaxRenews        int                `json:"max_renews,omitempty"`
	Grants           []credbroker.Grant `json:"grants"`
}

func (d leaseDeclaration) spec() credbroker.LeaseSpec {
	return credbroker.LeaseSpec{
		Trace: d.Trace, Session: d.Session, Lane: d.Lane, Backend: d.Backend,
		Lease: d.Lease, Repo: d.Repo, Kind: d.Kind,
		TTL:           time.Duration(d.TTLSec) * time.Second,
		MaxTTL:        time.Duration(d.MaxTTLSec) * time.Second,
		RenewInterval: time.Duration(d.RenewIntervalSec) * time.Second,
		MaxRenews:     d.MaxRenews,
		Grants:        d.Grants,
	}
}

// ParseLeaseSpec decodes and validates a lease declaration exactly as the
// bootstrap/watch path does. It is shared with dispatch generation/validation
// so both sides reject a wildcard repo binding with the same readable error
// before a broker call is made.
func ParseLeaseSpec(raw []byte) (credbroker.LeaseSpec, error) {
	var decl leaseDeclaration
	if err := json.Unmarshal(raw, &decl); err != nil {
		return credbroker.LeaseSpec{}, fmt.Errorf("parse spec: %w", err)
	}
	spec := decl.spec()
	if err := spec.Validate(nil); err != nil {
		return credbroker.LeaseSpec{}, err
	}
	return spec, nil
}

// LoadLeaseSpecFile reads and validates a lease declaration file from disk.
func LoadLeaseSpecFile(path string) (credbroker.LeaseSpec, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return credbroker.LeaseSpec{}, fmt.Errorf("read spec: %w", err)
	}
	return ParseLeaseSpec(raw)
}

// RunLease is the testable entry point shared by `cred-lease` and
// `bridge cred-lease`. It returns a process exit code.
func RunLease(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	// status is a read-only projection: it must work in a lane that has no
	// lease-bootstrap privilege, so it is handled before the enable gate.
	if len(args) > 0 && args[0] == "status" {
		return cmdStatus(ctx, args[1:], getenv("BRIDGE_CRED_ADMIN_SOCKET"), getenv, stdout, stderr)
	}
	capabilityOnly, err := parseCapabilityOnly(getenv(EnvCapabilityOnly))
	if err != nil {
		fmt.Fprintf(stderr, "cred-lease: %s: %v\n", EnvCapabilityOnly, err)
		return 2
	}
	enabled, err := credbroker.LeaseBootstrapEnabled(getenv)
	if err != nil {
		fmt.Fprintf(stderr, "cred-lease: %v\n", err)
		return 2
	}
	if !enabled {
		if capabilityOnly {
			// Fail closed: the deployment says capability-only, but this host
			// would keep whatever static PAT the lane image already staged.
			fmt.Fprintf(stderr, "cred-lease: %s=on but %s is off; refusing to continue on a static PAT\n",
				EnvCapabilityOnly, credbroker.EnvLeaseBootstrap)
			return 2
		}
		// Zero behaviour: no socket, no file, no broker call.
		fmt.Fprintf(stdout, "cred-lease: disabled (%s is off)\n", credbroker.EnvLeaseBootstrap)
		return 0
	}
	if len(args) == 0 {
		usage(stderr)
		return 2
	}
	cmd, rest := args[0], args[1:]
	socket := getenv("BRIDGE_CRED_ADMIN_SOCKET")
	switch cmd {
	case "bootstrap":
		return cmdBootstrap(ctx, rest, socket, false, getenv, stdout, stderr)
	case "watch":
		return cmdBootstrap(ctx, rest, socket, true, getenv, stdout, stderr)
	case "renew":
		return cmdRenew(ctx, rest, socket, stdout, stderr)
	case "end":
		return cmdEnd(ctx, rest, socket, stdout, stderr)
	case "-h", "--help", "help":
		usage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "cred-lease: unknown subcommand %q\n", cmd)
		usage(stderr)
		return 2
	}
}

func usage(w io.Writer) {
	fmt.Fprint(w, `usage: cred-lease <bootstrap|watch|renew|end|status> [flags]

  bootstrap  -spec file.json -broker-url URL [-env-out PATH | -print-env] [-token-out PATH]
  watch      -spec file.json -broker-url URL -env-out PATH [-token-out PATH]
  renew      -lease ID -lane ID [-token TOKEN] [-ttl-s N]
  end        -lease ID [-lane ID] [-reason text]
  status     [-socket PATH] [-token TOKEN | -token-file PATH] [-ledger PATH]

The admin socket comes from -socket or BRIDGE_CRED_ADMIN_SOCKET.
The command is inert unless BRIDGE_CRED_LEASE_BOOTSTRAP=on (status
is read-only and always available; BRIDGE_CRED_WINDOW_TRUTH=off makes
it inert without a broker read).
`)
}

// cmdBootstrap issues the lease capability and writes the lane env file. In
// watch mode it then keeps the capability alive and revokes it on exit.
func cmdBootstrap(ctx context.Context, args []string, socket string, watch bool,
	getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("bootstrap", flag.ContinueOnError)
	fs.SetOutput(stderr)
	specPath := fs.String("spec", getenv(EnvLeaseSpec), "lease declaration JSON ($"+EnvLeaseSpec+")")
	sock := fs.String("socket", socket, "broker admin unix socket")
	brokerURL := fs.String("broker-url", getenv(EnvBrokerURL), "broker data-plane URL the lane will use ($"+EnvBrokerURL+")")
	envOut := fs.String("env-out", getenv(EnvLeaseEnvFile), "write the lane env file here (0600, $"+EnvLeaseEnvFile+")")
	tokenOut := fs.String("token-out", getenv(EnvLeaseTokenOut), "write the single parent capability here (0600, $"+EnvLeaseTokenOut+")")
	printEnv := fs.Bool("print-env", false, "print the env pairs to stdout instead of a file")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *sock == "" {
		fmt.Fprintf(stderr, "cred-lease: admin socket is required (-socket or BRIDGE_CRED_ADMIN_SOCKET)\n")
		return 2
	}
	if *specPath == "" {
		fmt.Fprintf(stderr, "cred-lease: -spec is required\n")
		return 2
	}
	if err := credbroker.ValidateBrokerURL(*brokerURL); err != nil {
		fmt.Fprintf(stderr, "cred-lease: %v\n", err)
		return 2
	}
	if !*printEnv && *envOut == "" {
		fmt.Fprintf(stderr, "cred-lease: -env-out or -print-env is required\n")
		return 2
	}
	preserveWatcherFiles := false
	if watch {
		// Single watcher per lease on this host: claim the watch lock
		// BEFORE removing the env/token files or bootstrapping, so a
		// duplicate start (double container, manual second `watch`) fails
		// cleanly instead of deleting the first watcher's files, minting a
		// rival capability and burning MaxRenews with duplicate renewals.
		// The lock is keyed by every output path, so it can be claimed before
		// the spec is read; it is held until KeepAlive returns (defer).
		release, lerr := acquireWatchLocks(watchLockPaths(*envOut, *tokenOut, *specPath), "watch")
		if lerr != nil {
			fmt.Fprintf(stderr, "cred-lease: %v\n", lerr)
			return 1
		}
		defer release()
		// A watcher owns the files, but do not touch them until the broker
		// watcher slot is claimed. A cross-host/container duplicate that loses
		// the broker claim must leave the live owner's env/token files intact
		// and revoke only its own rival token. Every non-duplicate return path
		// cleans the files here so a failed start still fails closed.
		defer func() {
			if preserveWatcherFiles {
				return
			}
			if !*printEnv {
				RemoveSecretFile(*envOut)
			}
			RemoveSecretFile(*tokenOut)
		}()
	}
	raw, err := os.ReadFile(*specPath)
	if err != nil {
		fmt.Fprintf(stderr, "cred-lease: read spec: %v\n", err)
		return 1
	}
	spec, err := ParseLeaseSpec(raw)
	if err != nil {
		fmt.Fprintf(stderr, "cred-lease: %v\n", err)
		return 2
	}
	client, err := credbroker.NewLeaseClient(*sock)
	if err != nil {
		fmt.Fprintf(stderr, "cred-lease: %v\n", err)
		return 1
	}
	sess, err := client.Bootstrap(ctx, spec)
	if err != nil {
		fmt.Fprintf(stderr, "cred-lease: bootstrap: %v\n", err)
		return 1
	}
	if watch && credbroker.LeaseWatcherRunning(sess) {
		// Another watcher in this process already owns this lease/lane. Do not
		// write the env/token files (and do not remove them later): they may
		// still be the owner's. Revoke only the rival capability this
		// invocation just minted (EndLease would revoke the owner's too) and
		// exit with the reason.
		preserveWatcherFiles = true
		if rerr := client.RevokeToken(ctx, sess.Token, "duplicate-watcher"); rerr != nil {
			fmt.Fprintf(stderr, "cred-lease: duplicate watcher cleanup: %v\n", rerr)
		}
		fmt.Fprintf(stderr, "cred-lease: duplicate watcher for lease=%s lane=%s already running in this process; exiting without touching its env/token files\n",
			sess.Cap.Lease, sess.Cap.Lane)
		return 1
	}
	writeOutputs := func() error {
		env, token, err := sess.LeaseOutputs(*brokerURL)
		if err != nil {
			return err
		}
		if *printEnv {
			for _, kv := range env {
				fmt.Fprintln(stdout, kv)
			}
		} else if err := WriteEnvFile(*envOut, env); err != nil {
			return err
		}
		if strings.TrimSpace(*tokenOut) != "" {
			// A single-token file is what acp-remote reads per dispatch. It is
			// derived from the bootstrap response, never from a log line.
			if err := WriteSecretFile(*tokenOut, token); err != nil {
				if !watch && !*printEnv {
					RemoveSecretFile(*envOut)
				}
				return err
			}
		}
		// The summary never contains the token: it goes to the env file only.
		summary := map[string]any{
			"id": sess.Cap.ID, "lease": sess.Cap.Lease, "lane": sess.Cap.Lane,
			"repo": sess.Cap.Repo, "expires_at": sess.Cap.ExpiresAt,
			"max_expires_at": sess.Cap.MaxExpiresAt, "renew_interval_s": sess.Cap.RenewIntervalS,
		}
		if *printEnv {
			summary["env"] = "stdout"
		} else {
			summary["env_file"] = *envOut
		}
		if strings.TrimSpace(*tokenOut) != "" {
			summary["token_file"] = *tokenOut
		}
		_ = json.NewEncoder(stdout).Encode(summary)
		return nil
	}
	if !watch {
		if err := writeOutputs(); err != nil {
			fmt.Fprintf(stderr, "cred-lease: %v\n", err)
			_, _ = sess.End(context.Background(), "bootstrap-abort")
			return 1
		}
		// One-shot bootstrap: the env file is the deliverable; the token dies
		// with the TTL unless a watcher (or the lane host) renews it.
		return 0
	}
	interval := time.Duration(sess.Cap.RenewIntervalS) * time.Second
	watchSink := openWatchLogSink()
	logf := func(format string, a ...any) {
		line := fmt.Sprintf(format, a...)
		fmt.Fprintln(stderr, line)
		if watchSink == nil {
			return
		}
		// Renewal/lease-end watcher logs are also appended to the unified
		// cred_events table (spooled locally if bridge.db is unavailable). The
		// broker's own cap.renew allow/deny rows remain authoritative for
		// policy accounting; these rows are the client-side operational trail
		// that previously only reached stderr.
		decision, result, code := classifyWatchLine(line)
		wctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = watchSink.WriteEvent(wctx, credevents.Event{
			Actor: "cred-lease", Event: "lease.watch",
			Capability: sess.Cap.ID, Trace: sess.Cap.Trace, Session: sess.Cap.Session,
			Lane: sess.Cap.Lane, Lease: sess.Cap.Lease, Backend: sess.Cap.Backend,
			Repo: sess.Cap.Repo, Decision: decision, Code: code, Result: result,
			Detail: line,
		})
	}
	if watchSink != nil {
		defer watchSink.Close()
	}
	var onRenew func() error
	if !*printEnv || strings.TrimSpace(*tokenOut) != "" {
		// A successful renewal slides the capability expiry; rewrite the full
		// seven-value lane env atomically (and token-out when it rotates) so
		// readers never keep judging the lease expired from a stale bootstrap
		// timestamp. KeepAliveWithRenew retries failures with explicit logs
		// and backoff instead of dropping the writeback silently.
		onRenew = func() error {
			return writeLaneOutputs(*envOut, *tokenOut, *brokerURL, sess, !*printEnv)
		}
	}
	err = sess.KeepAliveWithRenewAfterClaim(ctx, interval, logf, onRenew, func() error {
		if werr := writeOutputs(); werr != nil {
			_, _ = sess.End(context.Background(), "bootstrap-abort")
			return werr
		}
		return nil
	})
	if errors.Is(err, credbroker.ErrDuplicateLeaseWatcher) {
		// Another watcher owns this lease/lane (in this process or across a
		// container/host boundary). This one never wrote the files, renewed,
		// or ended the lease: leave the live owner's env/token files alone.
		// Revoke only our own rival token and exit, saying why.
		preserveWatcherFiles = true
		if rerr := client.RevokeToken(ctx, sess.Token, "duplicate-watcher"); rerr != nil {
			fmt.Fprintf(stderr, "cred-lease: duplicate watcher cleanup: %v\n", rerr)
		}
		fmt.Fprintf(stderr, "cred-lease: duplicate watcher for lease=%s lane=%s already owns this lease/lane; exiting without touching its env/token files\n",
			sess.Cap.Lease, sess.Cap.Lane)
		return 1
	}
	// The lease is over (clean signal, refusal or broker loss). The deferred
	// cleanup removes the local capability copies so a later reader fails
	// closed instead of reusing a dead token. The broker already revoked it.
	if err != nil {
		fmt.Fprintf(stderr, "cred-lease: %v\n", err)
		return 1
	}
	return 0
}

// writeLaneOutputs atomically rewrites the watcher-owned env file (all seven
// BRIDGE_CRED_* values, 0600) and token file from the session's latest
// snapshot. writeEnv is false for -print-env watchers that only own a token
// file. Each file is written via temp+rename, so concurrent readers see either
// the old or the new complete file.
func writeLaneOutputs(envOut, tokenOut, brokerURL string, sess *credbroker.LeaseSession, writeEnv bool) error {
	env, token, err := sess.LeaseOutputs(brokerURL)
	if err != nil {
		return err
	}
	// Token first: when acp-remote sees the rotated env token, token-out is
	// already the matching value (both files are replaced atomically).
	if strings.TrimSpace(tokenOut) != "" {
		if err := WriteSecretFile(tokenOut, token); err != nil {
			return err
		}
	}
	if writeEnv {
		if err := WriteEnvFile(envOut, env); err != nil {
			return err
		}
	}
	return nil
}

// watchLockPath derives the single-watcher lock path for a watch invocation:
// alongside the file the watcher owns (env file preferred, then token file,
// then the spec as a passive anchor for -print-env watchers).
func watchLockPath(envOut, tokenOut, specPath string) string {
	for _, p := range []string{envOut, tokenOut, specPath} {
		if strings.TrimSpace(p) != "" {
			return p + ".watch.lock"
		}
	}
	return ""
}

// cmdRenew is the one-shot renewal used by a lease host that keeps the env file
// but runs the watcher separately.
func cmdRenew(ctx context.Context, args []string, socket string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("renew", flag.ContinueOnError)
	fs.SetOutput(stderr)
	token := fs.String("token", "", "capability token (defaults to $"+EnvToken+")")
	lease := fs.String("lease", "", "lease id")
	lane := fs.String("lane", "", "lane id")
	ttl := fs.Int("ttl-s", 0, "requested ttl in seconds")
	sock := fs.String("socket", socket, "broker admin unix socket")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	raw := strings.TrimSpace(*token)
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv(EnvToken))
	}
	if raw == "" || *lease == "" || *lane == "" || *sock == "" {
		fmt.Fprintf(stderr, "cred-lease: renew needs token, lease, lane and socket\n")
		return 2
	}
	client, err := credbroker.NewLeaseClient(*sock)
	if err != nil {
		fmt.Fprintf(stderr, "cred-lease: %v\n", err)
		return 1
	}
	sess := &credbroker.LeaseSession{
		Client: client, Token: raw, TTL: time.Duration(*ttl) * time.Second,
		Cap: &credbroker.Capability{Lease: *lease, Lane: *lane},
	}
	if err := sess.Renew(ctx); err != nil {
		fmt.Fprintf(stderr, "cred-lease: renew: %v\n", err)
		return 1
	}
	_ = json.NewEncoder(stdout).Encode(map[string]any{
		"id": sess.Cap.ID, "expires_at": sess.Cap.ExpiresAt,
		"max_expires_at": sess.Cap.MaxExpiresAt, "renew_count": sess.Cap.RenewCount,
	})
	return 0
}

// cmdStatus projects the broker's own MAX/EXPIRES/renew_count (the single
// truth source) and optionally compares a mutable ledger snapshot. It never
// prints a token: the ledger parser retains only the three window keys.
func cmdStatus(ctx context.Context, args []string, socket string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(stderr)
	sock := fs.String("socket", socket, "broker admin unix socket ($BRIDGE_CRED_ADMIN_SOCKET)")
	token := fs.String("token", getenv(EnvToken), "capability token ($"+EnvToken+"); never printed")
	tokenFile := fs.String("token-file", "", "read the capability token from this file")
	ledger := fs.String("ledger", "", "optional observed KEY=VALUE or flat JSON snapshot to compare")
	timeout := fs.Duration("timeout", 10*time.Second, "broker read timeout")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	enc := json.NewEncoder(stdout)
	enc.SetEscapeHTML(false)
	if !WindowTruthEnabled(getenv) {
		_ = enc.Encode(WindowProjection{Status: WindowDisabled, Source: "escape:" + EnvWindowTruth})
		return 0
	}
	raw := strings.TrimSpace(*token)
	if *tokenFile != "" {
		b, err := os.ReadFile(*tokenFile)
		if err != nil {
			fmt.Fprintf(stderr, "cred-lease: status: read token file: %v\n", err)
			return 2
		}
		raw = strings.TrimSpace(string(b))
	}
	if raw == "" {
		fmt.Fprintf(stderr, "cred-lease: status needs a capability token (-token, -token-file or %s)\n", EnvToken)
		return 2
	}
	if strings.TrimSpace(*sock) == "" {
		fmt.Fprintf(stderr, "cred-lease: status needs the broker admin socket (-socket or BRIDGE_CRED_ADMIN_SOCKET)\n")
		return 2
	}
	var observed *Window
	var problems []string
	if *ledger != "" {
		b, err := os.ReadFile(*ledger)
		if err != nil {
			fmt.Fprintf(stderr, "cred-lease: status: read ledger: %v\n", err)
			return 2
		}
		w, probs := ParseWindowSnapshot(b)
		observed, problems = &w, probs
	}
	client, err := credbroker.NewLeaseClient(*sock)
	if err != nil {
		fmt.Fprintf(stderr, "cred-lease: %v\n", err)
		return 2
	}
	cctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	got, err := client.SelfWindow(cctx, raw)
	if err != nil {
		p := WindowProjection{
			Status: WindowUnknown, Source: "broker:/v1/capability/self",
			Observed: observed, Problems: problems,
			Unknown: []string{"expires_at", "max_expires_at", "renew_count"},
			Detail:  credbroker.Sanitize(err.Error()),
		}
		_ = enc.Encode(p)
		return WindowExitCode(p.Status)
	}
	truth := WindowFrom(got.ExpiresAt, got.MaxExpiresAt, got.RenewCount, true)
	p := ProjectWindow(truth, observed)
	p.CapabilityID = got.ID
	p.Problems = problems
	if observed != nil {
		p.Source += "+observed:ledger"
	}
	_ = enc.Encode(p)
	return WindowExitCode(p.Status)
}

func cmdEnd(ctx context.Context, args []string, socket string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("end", flag.ContinueOnError)
	fs.SetOutput(stderr)
	lease := fs.String("lease", "", "lease id")
	lane := fs.String("lane", "", "lane id (narrows the revocation)")
	reason := fs.String("reason", "lease-end", "audit reason")
	sock := fs.String("socket", socket, "broker admin unix socket")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *lease == "" || *sock == "" {
		fmt.Fprintf(stderr, "cred-lease: end needs lease and socket\n")
		return 2
	}
	client, err := credbroker.NewLeaseClient(*sock)
	if err != nil {
		fmt.Fprintf(stderr, "cred-lease: %v\n", err)
		return 1
	}
	sess := &credbroker.LeaseSession{
		Client: client, Cap: &credbroker.Capability{Lease: *lease, Lane: *lane},
	}
	n, err := sess.End(ctx, *reason)
	if err != nil {
		fmt.Fprintf(stderr, "cred-lease: end: %v\n", err)
		return 1
	}
	_ = json.NewEncoder(stdout).Encode(map[string]any{"revoked": n})
	return 0
}

// openWatchLogSink opens the unified cred_events sink for client-side watcher
// logs when a database is configured or already exists. It avoids creating a
// stray default database in test/standalone environments that never opted in.
func openWatchLogSink() *credevents.Sink {
	path := credevents.DefaultPath()
	if strings.TrimSpace(os.Getenv(credevents.DefaultPathEnv)) == "" && strings.TrimSpace(os.Getenv(credevents.DefaultStateDirEnv)) == "" {
		if _, err := os.Stat(path); err != nil {
			return nil
		}
	}
	return credevents.OpenSink(credevents.Options{Path: path})
}

func classifyWatchLine(line string) (decision, result, code string) {
	low := strings.ToLower(line)
	switch {
	case strings.Contains(low, "renewed"):
		return "allow", "ok", "renewed"
	case strings.Contains(low, "too soon"):
		return "deny", "denied", "renew-too-soon"
	case strings.Contains(low, "renewal refused"):
		return "deny", "denied", "renew-refused"
	case strings.Contains(low, "lease ended"):
		return "allow", "ok", "lease-ended"
	case strings.Contains(low, "revoked after renewal failure"):
		return "allow", "ok", "revoked-after-failure"
	case strings.Contains(low, "duplicate watcher"):
		return "deny", "denied", "duplicate-watcher"
	default:
		return "info", "log", ""
	}
}

// writeEnvFile writes KEY=VALUE lines with 0600 through a temp file + rename so
// a reader never sees a half-written file and a crash never leaves it 0644.
func WriteEnvFile(path string, env []string) error {
	lines := make([]string, 0, len(env))
	for _, kv := range env {
		if i := strings.IndexByte(kv, '='); i <= 0 {
			return fmt.Errorf("cred-lease: malformed env pair")
		}
		lines = append(lines, kv)
	}
	// Stable order keeps the file diffable; LaneEnvironment already decided
	// which keys exist and in what shape.
	sort.Strings(lines)
	return writeFile0600(path, strings.Join(lines, "\n")+"\n", ".cred-env-*.tmp", "env")
}

// writeSecretFile writes exactly one line (the capability token) with 0600.
// It uses the same atomic rename as the env file, so acp-remote never observes
// a partial token.
func WriteSecretFile(path, token string) error {
	token = strings.TrimSpace(token)
	if token == "" || strings.ContainsAny(token, " \t\r\n") {
		return fmt.Errorf("cred-lease: refusing to write an invalid token file")
	}
	return writeFile0600(path, token+"\n", ".cred-token-*.tmp", "token")
}

func writeFile0600(path, content, pattern, label string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return fmt.Errorf("cred-lease: %s file path is empty", label)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("cred-lease: %s dir: %w", label, err)
	}
	tmp, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return fmt.Errorf("cred-lease: %s temp: %w", label, err)
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("cred-lease: %s chmod: %w", label, err)
	}
	if _, err := tmp.WriteString(content); err != nil {
		tmp.Close()
		return fmt.Errorf("cred-lease: %s write: %w", label, err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("cred-lease: %s sync: %w", label, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("cred-lease: %s close: %w", label, err)
	}
	if err := os.Rename(name, path); err != nil {
		return fmt.Errorf("cred-lease: %s rename: %w", label, err)
	}
	return nil
}

// removeSecretFile unlinks a capability copy. A missing file is success: the
// goal is merely that it is not there.
func RemoveSecretFile(path string) {
	if strings.TrimSpace(path) == "" {
		return
	}
	_ = os.Remove(path)
}
