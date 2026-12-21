package credbroker

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestE2EProductionEdgeDeepenIncrementalPromisorBatch covers the three
// request shapes that production reported as HTTP 400 "expected
// 'acknowledgments'" / "expected 'packfile'" through the broker:
//
//  1. a depth-1 shallow clone,
//  2. a one-refspec incremental depth fetch into that clone, and
//  3. a deepen fetch of the already-shallow branch,
//  4. a tree:0 partial clone whose checkout lazily fetches a large blob batch.
//
// The relay sits behind an ingress-shaped proxy that removes Content-Encoding
// from gzip upload-pack POSTs, matching the production edge. The old relay
// forwarded those compressed bytes while dropping the header, so the upstream
// parsed gzip as pkt-lines and returned HTTP 400. The fix is already in beta
// (decode the body before forwarding); this test keeps the production
// sequence covered together rather than only as isolated unit shapes.
func TestE2EProductionEdgeDeepenIncrementalPromisorBatch(t *testing.T) {
	e := newE2E(t, defaultE2EGrants())
	seedDeepenHistory(t, e)

	// Put enough files at the main tip that checkout's lazy blob fetch is a
	// large batch (git gzip-compresses the upload-pack POST above ~1 KiB).
	const nFiles = 1500
	seed := filepath.Join(t.TempDir(), "seed-promisor-400")
	e.mustRun("", "clone", "-q", e.bare, seed)
	for i := 0; i < nFiles; i++ {
		name := filepath.Join(seed, fmt.Sprintf("f%04d.txt", i))
		if err := os.WriteFile(name, []byte(fmt.Sprintf("file %d\n", i)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	e.mustRun(seed, "add", "-A")
	e.mustRun(seed, "commit", "-q", "-m", "bulk files for promisor batch")
	e.mustRun(seed, "push", "-q", "origin", "HEAD:refs/heads/main")

	ingress, compressed := newStrippingIngress(t, e.relay.URL)
	e.url = ingress.URL + "/v1/git/git%2Ftest/owner/demo.git"

	// 1. Depth-1 clone. This is small and worked even on the old relay.
	shallow := e.clone("prod-edge-shallow", "--depth=1", "--single-branch", "--branch", "main", "--no-checkout")
	if got := strings.TrimSpace(mustStdout(t, shallow, e, "rev-list", "--count", "HEAD")); got != "1" {
		t.Fatalf("depth1 clone count=%q want 1", got)
	}
	tipBefore := strings.TrimSpace(mustStdout(t, shallow, e, "rev-parse", "HEAD"))

	// 2. Incremental one-refspec depth fetch into the shallow clone. It must
	// keep working; this shape stays under the gzip threshold in production.
	out, err := e.run(shallow, append(authArgs(e.token), "fetch", "--depth=20", "origin",
		"+refs/heads/fix/second:refs/remotes/origin/fix/second")...)
	if err != nil {
		t.Fatalf("incremental single-refspec depth fetch failed: %v\n%s", err, out)
	}
	if tip, want := strings.TrimSpace(mustStdout(t, shallow, e, "rev-parse", "refs/remotes/origin/fix/second")), e.bareRev("refs/heads/fix/second"); tip != want {
		t.Fatalf("second branch tip=%q want %q", tip, want)
	}

	// 3. Deepen the already-shallow branch. The request carries shallow +
	// deepen + have lines, crosses the gzip threshold, and used to die with
	// HTTP 400 / "expected 'acknowledgments'" when the compressed body was
	// forwarded without Content-Encoding.
	before := compressed.Load()
	out, err = e.run(shallow, append(authArgs(e.token), "fetch", "--depth=20", "origin", "main")...)
	if err != nil {
		t.Fatalf("deepen fetch through stripping ingress failed: %v\n%s", err, out)
	}
	if got := compressed.Load(); got <= before {
		t.Fatalf("deepen fetch did not send a gzip upload-pack POST through the stripping ingress (%d -> %d)", before, got)
	}
	if got := strings.TrimSpace(mustStdout(t, shallow, e, "rev-list", "--count", "HEAD")); got != "20" {
		t.Fatalf("after deepen count=%q want 20", got)
	}
	shallowAfter, err := os.ReadFile(filepath.Join(shallow, ".git", "shallow"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(shallowAfter), tipBefore) {
		t.Fatalf("old shallow graft %s still present after deepen:\n%s", tipBefore, shallowAfter)
	}

	// 4. tree:0 partial clone + checkout: one small lazy blob works, then the
	// checkout issues a large batch whose compressed body must also be decoded.
	before = compressed.Load()
	partial := e.clone("prod-edge-promisor", "--filter=tree:0", "--no-checkout", "--single-branch", "--branch", "main")
	missing := mustStdout(t, partial, e, "rev-list", "--objects", "--missing=print", "HEAD")
	if !strings.Contains(missing, "?") {
		t.Fatalf("expected missing objects in tree:0 clone, got:\n%s", missing)
	}
	authEnv := []string{
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=http.extraHeader",
		"GIT_CONFIG_VALUE_0=Authorization: Bearer " + e.token,
	}
	body, err := e.runWithEnv(partial, authEnv, "cat-file", "-p", "HEAD:f0001.txt")
	if err != nil {
		t.Fatalf("single lazy promisor blob failed: %v\n%s", err, body)
	}
	if strings.TrimSpace(body) != "file 1" {
		t.Fatalf("single lazy promisor blob returned %q", body)
	}
	out, err = e.runWithEnv(partial, authEnv, "checkout", "-q", "-f", "main")
	if err != nil {
		t.Fatalf("batch promisor checkout through stripping ingress failed: %v\n%s", err, out)
	}
	if got := compressed.Load(); got <= before {
		t.Fatalf("promisor batch did not send a gzip upload-pack POST through the stripping ingress (%d -> %d)", before, got)
	}
	for _, name := range []string{"f0000.txt", "f0750.txt", "f1499.txt", "seq.txt"} {
		raw, err := os.ReadFile(filepath.Join(partial, name))
		if err != nil {
			t.Fatalf("after promisor checkout %s missing: %v", name, err)
		}
		if name != "seq.txt" && strings.TrimSpace(string(raw)) == "" {
			t.Fatalf("after promisor checkout %s is empty", name)
		}
	}
	if status := strings.TrimSpace(mustStdout(t, partial, e, "status", "--porcelain")); status != "" {
		t.Fatalf("expected clean tree after batch checkout, got:\n%s", status)
	}
}
