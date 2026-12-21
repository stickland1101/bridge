package credbroker

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// seedDeepenHistory creates 30 linear commits on main in the bare upstream
// (direct, never through the relay) plus refs/heads/fix/second diverging
// from commit 10 with 25 commits of its own.
func seedDeepenHistory(t *testing.T, e *e2e) {
	t.Helper()
	seed := filepath.Join(t.TempDir(), "seed-deepen")
	e.mustRun("", "clone", "-q", e.bare, seed)
	appendCommit := func(file, line, msg string) {
		name := filepath.Join(seed, file)
		f, err := os.OpenFile(name, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fmt.Fprintln(f, line)
		_ = f.Close()
		e.mustRun(seed, "add", file)
		e.mustRun(seed, "commit", "-q", "-m", msg)
	}
	for i := 1; i <= 30; i++ {
		appendCommit("seq.txt", fmt.Sprintf("line %d", i), fmt.Sprintf("c%02d", i))
	}
	e.mustRun(seed, "push", "-q", "origin", "HEAD:refs/heads/main")
	e.mustRun(seed, "checkout", "-q", "-b", "fix/second", "HEAD~20")
	for i := 1; i <= 25; i++ {
		appendCommit("second.txt", fmt.Sprintf("second %d", i), fmt.Sprintf("s%02d", i))
	}
	e.mustRun(seed, "push", "-q", "origin", "HEAD:refs/heads/fix/second")
	e.mustRun(seed, "checkout", "-q", "main")
}

// deepenFetchBody builds a protocol-v2 upload-pack fetch request in the exact
// shape a deepen negotiation round produces: capabilities, shallow lines for
// the local grafts, a deepen line, one want, and many have lines (the first
// negotiation round sends up to 16 haves; tests use more to cross the git
// client's 1024-byte gzip threshold deterministically).
func deepenFetchBody(nHaves int) []byte {
	var b strings.Builder
	b.WriteString(pktLine("command=fetch\n"))
	b.WriteString(pktLine("agent=git-test\n"))
	b.WriteString(pktLine("object-format=sha1\n"))
	b.WriteString("0001")
	b.WriteString(pktLine("thin-pack\n"))
	b.WriteString(pktLine("no-progress\n"))
	b.WriteString(pktLine("ofs-delta\n"))
	b.WriteString(pktLine(fmt.Sprintf("shallow %040x\n", 0xaa)))
	b.WriteString(pktLine(fmt.Sprintf("shallow %040x\n", 0xbb)))
	b.WriteString(pktLine("deepen 20\n"))
	b.WriteString(pktLine(fmt.Sprintf("want %040x\n", 0xcc)))
	for i := 0; i < nHaves; i++ {
		fmt.Fprintf(&b, "%s", pktLine(fmt.Sprintf("have %040x\n", i+1)))
	}
	b.WriteString("0000")
	return []byte(b.String())
}

// TestUploadPackDeepenFetchGzipForwardedPlain pins the deepen failure at the
// handler level. A deepen fetch on an already-shallow clone is a negotiation
// round (no "done" yet): it carries shallow/deepen lines plus up to 16 have
// lines, which pushes the POST body over the 1024 bytes at which the git
// client gzip-compresses it (Content-Encoding: gzip). The old relay dropped
// the header and forwarded the compressed bytes, so the upstream parsed
// gzip as pkt-lines and answered HTTP 400; the client then died with
// "expected 'acknowledgments'" waiting for the first response section. A
// fresh depth-1 clone (one want, no haves) and a first single-refspec depth
// fetch (one have) stay under the threshold and used to work, which is why
// only deepen / incremental fetches into a clone with history failed.
// The relay must hand the upstream the plain body with shallow/deepen/have
// lines intact — including headerless gzip (ingress-stripped) — and refuse
// corrupt encodings locally with a clear 400 instead of forwarding blind.
func TestUploadPackDeepenFetchGzipForwardedPlain(t *testing.T) {
	type seen struct {
		body     []byte
		encoding string
		auth     string
	}
	var got *seen
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = &seen{body: body, encoding: r.Header.Get("Content-Encoding"),
			auth: r.Header.Get("Authorization")}
		w.Header().Set("Content-Type", "application/x-git-upload-pack-result")
		_, _ = w.Write([]byte("acknowledgments-bytes"))
	}))
	defer upstream.Close()

	const upstreamSecret = "upstream-secret-for-deepen-test"
	t.Setenv("CREDBROKER_TEST_DEEPEN_TOKEN", upstreamSecret)
	store, err := OpenStore("")
	if err != nil {
		t.Fatal(err)
	}
	audit, err := OpenAuditLog(filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	audit.AddSecret(upstreamSecret)
	token, _, err := store.Issue(IssueInput{
		Trace: "tr-deepen", Lane: "lane-deepen", Repo: "owner/demo.git",
		TTL:    30 * time.Minute,
		Grants: []Grant{{Entry: "git/test", Ops: []string{OpFetch}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(store, audit, map[string]Entry{"git/test": {
		Name: "git/test", Upstream: upstream.URL, Username: "x-access-token",
		TokenEnv: "CREDBROKER_TEST_DEEPEN_TOKEN",
	}})
	relay := httptest.NewServer(srv.DataHandler())
	defer relay.Close()
	url := relay.URL + "/v1/git/git%2Ftest/owner/demo.git/git-upload-pack"

	post := func(body []byte, encoding string) (int, []byte) {
		t.Helper()
		got = nil
		req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/x-git-upload-pack-request")
		req.Header.Set("Accept", "application/x-git-upload-pack-result")
		req.Header.Set("Git-Protocol", "version=2")
		if encoding != "" {
			req.Header.Set("Content-Encoding", encoding)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, out
	}

	// Negotiation-round deepen shape, gzip-compressed by the client.
	plain := deepenFetchBody(32)
	if len(plain) <= 1024 {
		t.Fatalf("test body %d bytes must cross the 1024-byte gzip threshold", len(plain))
	}
	for _, tc := range []struct {
		name     string
		body     []byte
		encoding string
	}{
		{"gzip deepen fetch", gzipBytes(t, plain), "gzip"},
		{"headerless gzip deepen fetch", gzipBytes(t, plain), ""},
		{"plain deepen fetch", plain, ""},
	} {
		status, out := post(tc.body, tc.encoding)
		if status != http.StatusOK || string(out) != "acknowledgments-bytes" {
			t.Fatalf("%s: status %d body %q", tc.name, status, out)
		}
		if got == nil {
			t.Fatalf("%s: upstream was not called", tc.name)
		}
		if !bytes.Equal(got.body, plain) {
			t.Fatalf("%s: upstream received %d bytes, want the plain %d-byte body (gzip forwarded?)", tc.name, len(got.body), len(plain))
		}
		for _, want := range []string{"deepen 20\n", "shallow ", "have ", "want "} {
			if !bytes.Contains(got.body, []byte(want)) {
				t.Fatalf("%s: forwarded body lost %q line:\n%s", tc.name, want, got.body)
			}
		}
		if got.encoding != "" {
			t.Fatalf("%s: upstream received Content-Encoding %q with a plain body", tc.name, got.encoding)
		}
		if strings.Contains(got.auth, token) || !strings.Contains(got.auth, "Basic ") {
			t.Fatalf("%s: upstream must see the injected Basic credential, never the lane token: %q", tc.name, got.auth)
		}
	}

	// Malformed bodies are refused locally; the upstream must not be called
	// with bytes it cannot parse as a negotiation request.
	status, out := post([]byte("not-gzip"), "gzip")
	if status != http.StatusBadRequest {
		t.Fatalf("corrupt gzip: status %d, want 400 (%s)", status, out)
	}
	if got != nil {
		t.Fatal("corrupt gzip body was forwarded upstream")
	}
	status, out = post(plain, "br")
	if status != http.StatusBadRequest {
		t.Fatalf("unsupported encoding: status %d, want 400 (%s)", status, out)
	}
	if got != nil {
		t.Fatal("unsupported-encoding body was forwarded upstream")
	}
}

// TestE2EDeepenFetchAfterDepth1Clone reproduces the reported failure end to
// end, in the production sequence: depth-1 clone OK, a single-refspec
// depth-20 fetch of a second branch OK (small body, one have), then a
// deepen fetch (--depth=20) on the already-shallow clone — now carrying
// shallow lines for two grafts plus a full first round of have lines,
// crossing the gzip threshold — which used to die with HTTP 400 /
// "expected 'acknowledgments'". A pristine depth-1 clone's incremental
// second-branch fetch and a fresh depth-20 clone are the controls.
func TestE2EDeepenFetchAfterDepth1Clone(t *testing.T) {
	e := newE2E(t, defaultE2EGrants())
	seedDeepenHistory(t, e)

	// Control: ordinary single-branch depth fetch in a fresh clone.
	fresh := e.clone("fresh-depth20", "--depth=20", "--single-branch", "--branch", "main")
	if got := strings.TrimSpace(mustStdout(t, fresh, e, "rev-list", "--count", "HEAD")); got != "20" {
		t.Fatalf("fresh depth20 clone count=%q want 20", got)
	}

	// Pristine depth-1 clone: incremental second-branch fetch (small body).
	pristine := e.clone("pristine1", "--depth=1", "--single-branch", "--branch", "main")
	out, err := e.run(pristine, append(authArgs(e.token), "fetch", "--depth=20", "origin", "+refs/heads/fix/second:refs/remotes/origin/fix/second")...)
	if err != nil {
		t.Fatalf("incremental second-branch fetch into pristine depth1 clone failed: %v\n%s", err, out)
	}
	if tip := strings.TrimSpace(mustStdout(t, pristine, e, "rev-parse", "refs/remotes/origin/fix/second")); tip != e.bareRev("refs/heads/fix/second") {
		t.Fatalf("second tip (pristine) %q want %q", tip, e.bareRev("refs/heads/fix/second"))
	}

	// Protocol-v0 control: a v0 deepen round (ACK/NAK lines instead of
	// v2 sections) through the same relay must also deepen cleanly.
	v0 := e.clone("v0shallow", "--depth=1", "--single-branch", "--branch", "main")
	v0args := append(authArgs(e.token), "-c", "protocol.version=0", "fetch", "--depth=10", "origin", "main")
	out, err = e.run(v0, v0args...)
	if err != nil {
		t.Fatalf("protocol-v0 deepen fetch failed: %v\n%s", err, out)
	}
	if got := strings.TrimSpace(mustStdout(t, v0, e, "rev-list", "--count", "HEAD")); got != "10" {
		t.Fatalf("protocol-v0 after deepen count=%q want 10", got)
	}

	// Production sequence: depth-1 clone, fetch second branch, then deepen.
	shallow := e.clone("shallow1", "--depth=1", "--single-branch", "--branch", "main")
	if got := strings.TrimSpace(mustStdout(t, shallow, e, "rev-list", "--count", "HEAD")); got != "1" {
		t.Fatalf("depth1 clone count=%q want 1", got)
	}
	tipBefore := strings.TrimSpace(mustStdout(t, shallow, e, "rev-parse", "HEAD"))
	shallowBefore, err := os.ReadFile(filepath.Join(shallow, ".git", "shallow"))
	if err != nil {
		t.Fatal(err)
	}

	out, err = e.run(shallow, append(authArgs(e.token), "fetch", "--depth=20", "origin", "+refs/heads/fix/second:refs/remotes/origin/fix/second")...)
	if err != nil {
		t.Fatalf("single-refspec second-branch depth20 fetch failed: %v\n%s", err, out)
	}
	if tip := strings.TrimSpace(mustStdout(t, shallow, e, "rev-parse", "refs/remotes/origin/fix/second")); tip != e.bareRev("refs/heads/fix/second") {
		t.Fatalf("second tip %q want %q", tip, e.bareRev("refs/heads/fix/second"))
	}

	// Deepen in place. This is the step that died in production.
	out, err = e.run(shallow, append(authArgs(e.token), "fetch", "--depth=20", "origin", "main")...)
	if err != nil {
		t.Fatalf("deepen fetch --depth=20 in depth1 clone failed: %v\n%s", err, out)
	}
	if got := strings.TrimSpace(mustStdout(t, shallow, e, "rev-list", "--count", "HEAD")); got != "20" {
		t.Fatalf("after deepen count=%q want 20", got)
	}
	// The shallow response must have been applied: the old graft (the tip
	// itself) is unshallowed and a new boundary 20 deep was grafted.
	shallowAfter, err := os.ReadFile(filepath.Join(shallow, ".git", "shallow"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(shallowAfter), tipBefore) {
		t.Fatalf("old shallow graft %s still present after deepen:\n%s", tipBefore, shallowAfter)
	}
	if string(shallowAfter) == string(shallowBefore) {
		t.Fatalf("shallow file unchanged after deepen:\n%s", shallowAfter)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(shallowAfter)), "\n") {
		if line == "" {
			continue
		}
		if got := strings.TrimSpace(mustStdout(t, shallow, e, "rev-parse", "--verify", "-q", line+"^{commit}")); got != line {
			t.Fatalf("shallow graft %q does not resolve to itself (%q)", line, got)
		}
	}
}
