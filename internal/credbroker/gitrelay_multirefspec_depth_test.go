package credbroker

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// newStrippingIngress puts an ingress-shaped reverse proxy in front of the
// relay. It deletes Content-Encoding from gzip-compressed upload-pack POSTs
// while leaving the compressed bytes untouched, which is the shape observed
// at the production edge: the git client sends Content-Encoding: gzip and the
// broker sees a headerless gzip body. The counter proves the test actually
// exercised that path instead of only small uncompressed bodies.
func newStrippingIngress(t *testing.T, target string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	targetURL, err := url.Parse(target)
	if err != nil {
		t.Fatalf("parse relay URL: %v", err)
	}
	var compressed atomic.Int32
	proxy := httputil.NewSingleHostReverseProxy(targetURL)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		encoding := strings.ToLower(r.Header.Get("Content-Encoding"))
		if r.Method == http.MethodPost && strings.Contains(encoding, "gzip") {
			compressed.Add(1)
			r.Header.Del("Content-Encoding")
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, &compressed
}

// TestE2EMultiRefspecFetchAllAfterShallowClone reproduces the production
// fetch sequence: clone one branch shallowly through the relay, then fetch
// every branch in one command. With dozens of long branch names the fetch
// negotiation body crosses the git client's gzip threshold. The old relay
// dropped Content-Encoding while forwarding the compressed body, so the
// upstream parsed gzip as pkt-lines and returned HTTP 400; the client died
// with "expected 'acknowledgments'" and forced one-refspec-at-a-time
// workarounds. This test additionally strips Content-Encoding at an
// ingress-shaped proxy, covering the production edge that removes the header
// before the broker's handler runs.
func TestE2EMultiRefspecFetchAllAfterShallowClone(t *testing.T) {
	e := newE2E(t, defaultE2EGrants())

	seed := filepath.Join(t.TempDir(), "seed-multi-depth")
	e.mustRun("", "clone", "-q", e.bare, seed)
	for i := 1; i <= 10; i++ {
		e.commit(seed, fmt.Sprintf("main-%02d.txt", i), fmt.Sprintf("main %02d\n", i), fmt.Sprintf("main %02d", i))
	}
	e.mustRun(seed, "push", "-q", "origin", "HEAD:refs/heads/main")
	const nBranches = 80
	var names []string
	for i := 0; i < nBranches; i++ {
		br := fmt.Sprintf("fix/multirefspec-depth-%03d-long-name", i)
		names = append(names, br)
		e.mustRun(seed, "checkout", "-q", "-B", br, "HEAD")
		e.commit(seed, fmt.Sprintf("multi-depth%03d.txt", i), "data "+br+"\n", "commit "+br)
		e.mustRun(seed, "push", "-q", "origin", br)
	}
	e.mustRun(seed, "checkout", "-q", "main")

	ingress, compressed := newStrippingIngress(t, e.relay.URL)
	e.url = ingress.URL + "/v1/git/git%2Ftest/owner/demo.git"

	shallow := e.clone("multi-depth-shallow", "--depth=5", "--single-branch", "--branch", "main")
	if got := strings.TrimSpace(mustStdout(t, shallow, e, "rev-list", "--count", "HEAD")); got != "5" {
		t.Fatalf("shallow clone depth=%q want 5", got)
	}

	// The production command: one fetch for every branch, into the existing
	// shallow clone, through the header-stripping ingress.
	out, err := e.run(shallow, append(authArgs(e.token), "fetch", "--no-tags", "origin",
		"+refs/heads/*:refs/remotes/origin/*")...)
	if err != nil {
		t.Fatalf("one-shot fetch-all after shallow clone failed: %v\n%s", err, out)
	}
	if got := compressed.Load(); got == 0 {
		t.Fatal("test did not exercise a gzip upload-pack POST through the stripping ingress")
	}

	got := mustStdout(t, shallow, e, "branch", "-r")
	for _, br := range names {
		if !strings.Contains(got, "origin/"+br) {
			t.Fatalf("missing remote branch %s after fetch-all in:\n%s", br, got)
		}
	}
	for _, br := range []string{names[0], names[nBranches/2], names[nBranches-1]} {
		tip := strings.TrimSpace(mustStdout(t, shallow, e, "rev-parse", "refs/remotes/origin/"+br))
		if want := e.bareRev("refs/heads/" + br); tip != want {
			t.Fatalf("%s tip %s, want upstream %s", br, tip, want)
		}
	}
}
