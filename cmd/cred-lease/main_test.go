package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/credbroker"
	"github.com/stickland1101/bridge/internal/credtools"
	"github.com/stickland1101/bridge/internal/testsock"
)

// shortSocketDir returns a short directory for the fixture's unix socket. A
// socket path must fit sockaddr_un.sun_path (107 bytes on Linux), but
// t.TempDir() honours $TMPDIR, which may itself be longer than that —
// net.Listen then fails (previously masked as a skip here). Regular files
// (audit, watch env/token files) stay in t.TempDir(); only socket paths
// need the short prefix.
func shortSocketDir(t *testing.T) string {
	t.Helper()
	return testsock.Dir(t, "b-sock-")
}

// cliFixture is one broker admin plane on a real 0600 unix socket, exactly the
// way the lease bootstrap reaches it in production.
type cliFixture struct {
	socket string
	store  *credbroker.Store
	audit  string
}

func newCLIFixture(t *testing.T, enable bool) *cliFixture {
	t.Helper()
	store, err := credbroker.OpenStore("")
	if err != nil {
		t.Fatal(err)
	}
	auditFn := filepath.Join(t.TempDir(), "state", "audit.jsonl")
	audit, err := credbroker.OpenAuditLog(auditFn)
	if err != nil {
		t.Fatal(err)
	}
	entries := map[string]credbroker.Entry{
		"git/test": {Name: "git/test", Upstream: "http://127.0.0.1:1", TokenEnv: "CLI_TEST_TOKEN"},
	}
	srv := credbroker.NewServer(store, audit, entries)
	if enable {
		srv.EnableLeaseBootstrap()
	}
	socket := filepath.Join(shortSocketDir(t), "admin.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Skipf("unix sockets unavailable: %v", err)
	}
	if err := os.Chmod(socket, 0o600); err != nil {
		t.Fatal(err)
	}
	hs := httptest.NewUnstartedServer(srv.AdminHandler())
	hs.Listener.Close() // the httptest listener is TCP; replace it with the socket
	hs.Listener = ln
	hs.Start()
	t.Cleanup(hs.Close)
	return &cliFixture{socket: socket, store: store, audit: auditFn}
}

func writeDecl(t *testing.T, dir string) string {
	t.Helper()
	decl := map[string]any{
		"trace": "tr-cli", "lane": "lane-cli", "backend": "colab-cli",
		"lease": "lease-cli", "repo": "owner/demo.git",
		"ttl_s": 300, "max_ttl_s": 900, "renew_interval_s": 60, "max_renews": 4,
		"grants": []map[string]any{{
			"entry": "git/test", "ops": []string{"fetch", "push"},
			"ref_allow": []string{"refs/heads/fix/*"},
		}},
	}
	raw, err := json.Marshal(decl)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "lease.json")
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func envFunc(kv map[string]string) func(string) string {
	return func(k string) string { return kv[k] }
}

func TestRunDisabledIsInert(t *testing.T) {
	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"bootstrap", "-spec", "/nonexistent"}, envFunc(nil), &out, &errb)
	if code != 0 {
		t.Fatalf("exit = %d, want 0 (disabled is not an error)", code)
	}
	if !strings.Contains(out.String(), "disabled") {
		t.Fatalf("output %q does not say disabled", out.String())
	}
	if errb.Len() != 0 {
		t.Fatalf("disabled run wrote to stderr: %s", errb.String())
	}
}

func TestRunUnknownSubcommand(t *testing.T) {
	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"nope"}, envFunc(map[string]string{
		credbroker.EnvLeaseBootstrap: "on",
	}), &out, &errb)
	if code != 2 {
		t.Fatalf("exit = %d want 2", code)
	}
}

func TestRunBootstrapAndEnd(t *testing.T) {
	f := newCLIFixture(t, true)
	dir := t.TempDir()
	spec := writeDecl(t, dir)
	envPath := filepath.Join(dir, "cred.env")
	env := map[string]string{
		credbroker.EnvLeaseBootstrap: "on",
		"BRIDGE_CRED_ADMIN_SOCKET":   f.socket,
	}
	var out, errb bytes.Buffer
	code := run(context.Background(), []string{
		"bootstrap", "-spec", spec, "-broker-url", "http://127.0.0.1:18996", "-env-out", envPath,
	}, envFunc(env), &out, &errb)
	if code != 0 {
		t.Fatalf("bootstrap exit = %d stderr=%s", code, errb.String())
	}
	raw, err := os.ReadFile(envPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, want := range []string{
		"BRIDGE_CRED_URL=http://127.0.0.1:18996",
		"BRIDGE_CRED_TOKEN=cbt_",
		"BRIDGE_CRED_LEASE=lease-cli",
		"BRIDGE_CRED_LANE=lane-cli",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("env file missing %q:\n%s", want, text)
		}
	}
	if strings.Count(text, "BRIDGE_CRED_TOKEN=") != 1 {
		t.Fatalf("env file has %d token keys", strings.Count(text, "BRIDGE_CRED_TOKEN="))
	}
	if strings.Contains(out.String(), "cbt_") {
		t.Fatal("stdout summary leaked the token")
	}
	if fi, err := os.Stat(envPath); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("env file mode = %v err=%v, want 0600", fi.Mode(), err)
	}
	if caps := f.store.List(); len(caps) != 1 || caps[0].Lease != "lease-cli" {
		t.Fatalf("store has %d caps: %+v", len(caps), caps)
	}

	// end revokes by lease; the token is never needed on the command line.
	out.Reset()
	errb.Reset()
	code = run(context.Background(), []string{"end", "-lease", "lease-cli", "-lane", "lane-cli"}, envFunc(env), &out, &errb)
	if code != 0 {
		t.Fatalf("end exit = %d stderr=%s", code, errb.String())
	}
	if !strings.Contains(out.String(), `"revoked":1`) {
		t.Fatalf("end output %q", out.String())
	}
	if caps := f.store.List(); caps[0].Status != credbroker.StatusRevoked {
		t.Fatalf("capability not revoked: %+v", caps[0])
	}
}

func TestRunBootstrapEnvDefaultsAndTokenFile(t *testing.T) {
	f := newCLIFixture(t, true)
	dir := t.TempDir()
	spec := writeDecl(t, dir)
	envPath := filepath.Join(dir, "state", "cred.env")
	tokenPath := filepath.Join(dir, "state", "lease.token")
	env := map[string]string{
		credbroker.EnvLeaseBootstrap: "on",
		"BRIDGE_CRED_ADMIN_SOCKET":   f.socket,
		envLeaseSpec:                 spec,
		envLeaseEnvFile:              envPath,
		envLeaseTokenOut:             tokenPath,
		envBrokerURL:                 "https://code.example/v1/cred",
	}
	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"bootstrap"}, envFunc(env), &out, &errb)
	if code != 0 {
		t.Fatalf("bootstrap exit = %d stderr=%s", code, errb.String())
	}
	envRaw, err := os.ReadFile(envPath)
	if err != nil {
		t.Fatal(err)
	}
	var envToken string
	for _, line := range strings.Split(string(envRaw), "\n") {
		if strings.HasPrefix(line, "BRIDGE_CRED_TOKEN=") {
			envToken = strings.TrimPrefix(line, "BRIDGE_CRED_TOKEN=")
		}
	}
	if envToken == "" {
		t.Fatal("env file has no capability token")
	}
	tokRaw, err := os.ReadFile(tokenPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(tokRaw)); got != envToken || strings.ContainsAny(got, " \t\r\n") {
		t.Fatal("token file does not hold exactly the one capability token")
	}
	fi, err := os.Stat(tokenPath)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("token file mode = %v, want 0600", fi.Mode())
	}
	if strings.Contains(out.String(), envToken) || strings.Contains(out.String(), "cbt_") {
		t.Fatal("stdout summary leaked the token")
	}
	if !strings.Contains(out.String(), tokenPath) {
		t.Fatalf("summary does not name the token file: %s", out.String())
	}
}

func TestWriteSecretFileRefusesMultiline(t *testing.T) {
	dir := t.TempDir()
	for _, bad := range []string{"", "a b", "one\ntwo"} {
		if err := writeSecretFile(filepath.Join(dir, "lease.token"), bad); err == nil {
			t.Fatalf("%q must be refused", bad)
		}
	}
}

func TestRunWatchRemovesStaleFilesBeforeBootstrap(t *testing.T) {
	dir := t.TempDir()
	envPath := filepath.Join(dir, "cred.env")
	tokenPath := filepath.Join(dir, "lease.token")
	for _, p := range []string{envPath, tokenPath} {
		if err := os.WriteFile(p, []byte("stale\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// No admin socket: bootstrap cannot succeed. A watcher must still scrub
	// the previous capability before it tries, so a healthcheck cannot report
	// a dead lease as ready.
	env := map[string]string{
		credbroker.EnvLeaseBootstrap: "on",
		"BRIDGE_CRED_ADMIN_SOCKET":   filepath.Join(shortSocketDir(t), "missing.sock"),
		envLeaseSpec:                 filepath.Join(dir, "missing.json"),
		envLeaseEnvFile:              envPath,
		envLeaseTokenOut:             tokenPath,
		envBrokerURL:                 "https://code.example/v1/cred",
	}
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"watch"}, envFunc(env), &out, &errb); code == 0 {
		t.Fatal("watch without a broker must fail")
	}
	for _, p := range []string{envPath, tokenPath} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("stale file %s survived a failed watch start", p)
		}
	}
}

func TestRunCapabilityOnlyRequiresLeasePlane(t *testing.T) {
	// Stage8: capability-only claims there is no static PAT, so a host that
	// would otherwise print "disabled" and exit 0 must fail closed instead.
	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"bootstrap", "-spec", "/nonexistent"}, envFunc(map[string]string{
		envCapabilityOnly: "on",
	}), &out, &errb)
	if code != 2 {
		t.Fatalf("exit = %d, want 2 (capability-only without lease plane)", code)
	}
	if !strings.Contains(errb.String(), "refusing to continue on a static PAT") {
		t.Fatalf("stderr %q does not name the fail-closed reason", errb.String())
	}
	if out.Len() != 0 {
		t.Fatalf("fail-closed run wrote to stdout: %s", out.String())
	}

	// Explicitly off keeps the legacy inert exit.
	var out2, errb2 bytes.Buffer
	code = run(context.Background(), []string{"bootstrap", "-spec", "/nonexistent"}, envFunc(map[string]string{
		envCapabilityOnly: "off",
	}), &out2, &errb2)
	if code != 0 || !strings.Contains(out2.String(), "disabled") || errb2.Len() != 0 {
		t.Fatalf("off must stay inert: code=%d stdout=%q stderr=%q", code, out2.String(), errb2.String())
	}
}

func TestRunBootstrapDisabledPlane(t *testing.T) {
	// Broker side is off: the CLI is enabled but the admin routes do not exist.
	f := newCLIFixture(t, false)
	dir := t.TempDir()
	spec := writeDecl(t, dir)
	var out, errb bytes.Buffer
	code := run(context.Background(), []string{
		"bootstrap", "-spec", spec, "-broker-url", "http://127.0.0.1:18996",
		"-env-out", filepath.Join(dir, "cred.env"),
	}, envFunc(map[string]string{
		credbroker.EnvLeaseBootstrap: "on",
		"BRIDGE_CRED_ADMIN_SOCKET":   f.socket,
	}), &out, &errb)
	if code != 1 {
		t.Fatalf("exit = %d want 1 (broker refused)", code)
	}
	if !strings.Contains(errb.String(), "404") && !strings.Contains(errb.String(), "status=404") {
		t.Fatalf("stderr %q does not mention the 404 refusal", errb.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "cred.env")); !os.IsNotExist(err) {
		t.Fatal("a refused bootstrap must not leave an env file")
	}
	if caps := f.store.List(); len(caps) != 0 {
		t.Fatalf("refused bootstrap minted %d caps", len(caps))
	}
}

// TestRunWatchDuplicateLeavesOwnerFilesAlone pins the in-process duplicate
// path: a second watch for the same lease/lane must exit with a reason before
// writing (or later removing) the env/token files of the watcher that already
// owns the lease.
func TestRunWatchDuplicateLeavesOwnerFilesAlone(t *testing.T) {
	f := newCLIFixture(t, true)
	dir := t.TempDir()
	specPath := writeDecl(t, dir)
	raw, err := os.ReadFile(specPath)
	if err != nil {
		t.Fatal(err)
	}
	// A copy at another path: the duplicate then shares no watch-lock file with
	// the owner and really reaches the in-process watcher check.
	spec2 := filepath.Join(dir, "lease-copy.json")
	if err := os.WriteFile(spec2, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	client, err := credbroker.NewLeaseClient(f.socket)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := credtools.LoadLeaseSpecFile(specPath)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := client.Bootstrap(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ownerDone := make(chan error, 1)
	go func() { ownerDone <- owner.KeepAlive(ctx, time.Hour, nil) }()
	deadline := time.Now().Add(5 * time.Second)
	for !credbroker.LeaseWatcherRunning(owner) {
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("owner watcher never claimed its slot")
		}
		time.Sleep(time.Millisecond)
	}

	env2 := filepath.Join(dir, "dup.env")
	tok2 := filepath.Join(dir, "dup.token")
	var out, errb bytes.Buffer
	code := run(context.Background(), []string{
		"watch", "-spec", spec2, "-broker-url", "http://127.0.0.1:18996",
		"-env-out", env2, "-token-out", tok2,
	}, envFunc(map[string]string{
		credbroker.EnvLeaseBootstrap: "on",
		"BRIDGE_CRED_ADMIN_SOCKET":   f.socket,
	}), &out, &errb)

	if code != 1 {
		t.Fatalf("duplicate watch exit = %d, want 1 (stderr=%s)", code, errb.String())
	}
	if !strings.Contains(errb.String(), "duplicate watcher") || !strings.Contains(errb.String(), "lease-cli") {
		t.Fatalf("stderr %q does not name the duplicate watcher reason", errb.String())
	}
	// The rival token is revoked by token, not by lease: the owner (still
	// running) keeps its active capability.
	var active, revoked int
	for _, cap := range f.store.List() {
		switch cap.Status {
		case credbroker.StatusActive:
			active++
		case credbroker.StatusRevoked:
			revoked++
		}
	}
	if active != 1 || revoked != 1 {
		t.Fatalf("caps active/revoked = %d/%d, want 1/1 (owner active, rival revoked)", active, revoked)
	}
	for _, p := range []string{env2, tok2} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("duplicate watcher wrote/kept %s (it must leave the owner's files alone)", p)
		}
	}
	cancel()
	if err := <-ownerDone; err != nil {
		t.Fatalf("owner KeepAlive: %v", err)
	}
}

// TestRunWatchBrokerDuplicateLeavesOwnerFilesAlone covers the cross-host /
// cross-container duplicate path. The owner already holds the broker watcher
// slot but not this process's in-process slot or host flock, so the rival
// bootstrap succeeds, writes no files until it claims the broker slot, then
// loses the claim. It must preserve the owner's env/token files byte-for-byte
// while revoking only its own rival capability; before the fix it overwrote
// the files before KeepAlive discovered the broker duplicate and then left a
// revoked token behind, which made dispatch fail with 401 token-revoked.
func TestRunWatchBrokerDuplicateLeavesOwnerFilesAlone(t *testing.T) {
	f := newCLIFixture(t, true)
	dir := t.TempDir()
	specPath := writeDecl(t, dir)
	raw, err := os.ReadFile(specPath)
	if err != nil {
		t.Fatal(err)
	}
	spec2 := filepath.Join(dir, "lease-copy.json")
	if err := os.WriteFile(spec2, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	client, err := credbroker.NewLeaseClient(f.socket)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := credtools.ParseLeaseSpec(raw)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := client.Bootstrap(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	// Claim the broker-side watcher slot as an external owner would (a second
	// host/container sharing the lease but not this process or host flock).
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", f.socket)
	}}
	defer tr.CloseIdleConnections()
	hc := &http.Client{Transport: tr, Timeout: 5 * time.Second}
	claimBody, err := json.Marshal(map[string]any{
		"token": owner.Token, "lease": spec.Lease, "lane": spec.Lane,
		"owner": "external-owner", "action": "claim", "ttl_s": 300,
	})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := hc.Post("http://broker/v1/lease/watch", "application/json", bytes.NewReader(claimBody))
	if err != nil {
		t.Fatalf("claim owner watcher slot: %v", err)
	}
	rawResp, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("claim owner watcher slot status=%d body=%s", resp.StatusCode, rawResp)
	}

	env2 := filepath.Join(dir, "lane.env")
	tok2 := filepath.Join(dir, "lease.token")
	const ownerEnv = "BRIDGE_CRED_LANE=lane-cli\nBRIDGE_CRED_TOKEN=owner-env-sentinel\n"
	const ownerTok = "owner-token-sentinel\n"
	for path, body := range map[string]string{env2: ownerEnv, tok2: ownerTok} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var out, errb bytes.Buffer
	code := run(context.Background(), []string{
		"watch", "-spec", spec2, "-broker-url", "http://127.0.0.1:18996",
		"-env-out", env2, "-token-out", tok2,
	}, envFunc(map[string]string{
		credbroker.EnvLeaseBootstrap: "on",
		"BRIDGE_CRED_ADMIN_SOCKET":   f.socket,
	}), &out, &errb)

	if code != 1 {
		t.Fatalf("duplicate watch exit = %d, want 1 (stderr=%s)", code, errb.String())
	}
	if !strings.Contains(errb.String(), "duplicate watcher") || !strings.Contains(errb.String(), "lease-cli") {
		t.Fatalf("stderr %q does not name the duplicate watcher reason", errb.String())
	}
	for path, want := range map[string]string{env2: ownerEnv, tok2: ownerTok} {
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("owner file %s was removed: %v", path, err)
		}
		if string(got) != want {
			t.Fatalf("duplicate watcher clobbered owner file %s", path)
		}
	}
	var active, revoked int
	for _, cap := range f.store.List() {
		switch cap.Status {
		case credbroker.StatusActive:
			active++
		case credbroker.StatusRevoked:
			revoked++
		}
	}
	if active != 1 || revoked != 1 {
		t.Fatalf("caps active/revoked = %d/%d, want 1/1 (owner active, rival revoked)", active, revoked)
	}
}

func TestWriteEnvFilePermissions(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "sub", "cred.env")
	if err := writeEnvFile(p, []string{"B=2", "A=1"}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "A=1\nB=2\n" {
		t.Fatalf("env file = %q", raw)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %04o want 0600", fi.Mode().Perm())
	}
	if err := writeEnvFile(filepath.Join(dir, "bad.env"), []string{"noequals"}); err == nil {
		t.Fatal("malformed pair must be refused")
	}
}

// windowKV reads a KEY=VALUE lane env file for the status test. It is test
// plumbing only: values are never printed by the test.
func windowKV(t *testing.T, path string) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok {
			out[k] = v
		}
	}
	return out
}

func TestRunStatusUsesBrokerTruthAndSurfacesStaleLedger(t *testing.T) {
	f := newCLIFixture(t, true)
	dir := t.TempDir()
	spec := writeDecl(t, dir)
	envPath := filepath.Join(dir, "cred.env")
	bootEnv := map[string]string{
		credbroker.EnvLeaseBootstrap: "on",
		"BRIDGE_CRED_ADMIN_SOCKET":   f.socket,
	}
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{
		"bootstrap", "-spec", spec, "-broker-url", "http://127.0.0.1:18996", "-env-out", envPath,
	}, envFunc(bootEnv), &out, &errb); code != 0 {
		t.Fatalf("bootstrap exit=%d stderr=%s", code, errb.String())
	}
	kv := windowKV(t, envPath)
	tok := kv["BRIDGE_CRED_TOKEN"]
	if tok == "" || kv["BRIDGE_CRED_MAX_EXPIRES"] == "" {
		t.Fatal("bootstrap env file lacks token or MAX")
	}

	// status must work with the bootstrap switch off: it is read-only.
	out.Reset()
	errb.Reset()
	code := run(context.Background(), []string{"status", "-socket", f.socket, "-token", tok}, envFunc(nil), &out, &errb)
	if code != 0 {
		t.Fatalf("status exit=%d stderr=%s out=%s", code, errb.String(), out.String())
	}
	var p credtools.WindowProjection
	if err := json.Unmarshal(out.Bytes(), &p); err != nil {
		t.Fatalf("decode status: %v (%s)", err, out.String())
	}
	if p.Status != credtools.WindowOK || p.MaxExpiresAt == nil || p.RenewCount == nil || *p.RenewCount != 0 {
		t.Fatalf("projection=%+v", p)
	}
	if strings.Contains(out.String(), "cbt_") || strings.Contains(out.String(), tok) {
		t.Fatal("status output leaked the capability token")
	}

	// A mutable ledger five hours behind the broker's immutable MAX is stale,
	// and its token key is ignored (never echoed).
	ledger := filepath.Join(dir, "ledger.env")
	max, err := time.Parse(time.RFC3339, kv["BRIDGE_CRED_MAX_EXPIRES"])
	if err != nil {
		t.Fatal(err)
	}
	ledgerBody := "BRIDGE_CRED_MAX_EXPIRES=" + max.Add(-5*time.Hour).Format(time.RFC3339) + "\n" +
		"BRIDGE_CRED_EXPIRES=" + kv["BRIDGE_CRED_EXPIRES"] + "\n" +
		"BRIDGE_CRED_TOKEN=cbt_ledger_secret_must_not_leak\n"
	if err := os.WriteFile(ledger, []byte(ledgerBody), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errb.Reset()
	code = run(context.Background(), []string{"status", "-socket", f.socket, "-token", tok, "-ledger", ledger}, envFunc(nil), &out, &errb)
	if code != 1 {
		t.Fatalf("stale status exit=%d want 1 stderr=%s out=%s", code, errb.String(), out.String())
	}
	p = credtools.WindowProjection{}
	if err := json.Unmarshal(out.Bytes(), &p); err != nil {
		t.Fatalf("decode stale status: %v (%s)", err, out.String())
	}
	if p.Status != credtools.WindowStale || len(p.Stale) == 0 {
		t.Fatalf("stale projection=%+v", p)
	}
	if strings.Contains(out.String(), "cbt_") || strings.Contains(out.String(), "ledger_secret") {
		t.Fatal("ledger token leaked into status output")
	}

	// Escape hatch: no socket/token needed and no broker read happens.
	out.Reset()
	errb.Reset()
	code = run(context.Background(), []string{"status"}, envFunc(map[string]string{credtools.EnvWindowTruth: "off"}), &out, &errb)
	if code != 0 || !strings.Contains(out.String(), `"status":"disabled"`) {
		t.Fatalf("escape exit=%d out=%s stderr=%s", code, out.String(), errb.String())
	}
}
