package credbroker

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// lsRefsBody builds a protocol-v2 upload-pack ls-refs request carrying n
// prefix lines: the shape a multi-refspec fetch sends before the fetch
// itself (one prefix per requested ref). With dozens of long branch names
// the body crosses the size at which the git client gzip-compresses it.
func lsRefsBody(n int) []byte {
	var b strings.Builder
	b.WriteString(pktLine("command=ls-refs\n"))
	b.WriteString(pktLine("agent=git-test\n"))
	b.WriteString(pktLine("object-format=sha1\n"))
	b.WriteString("0001")
	b.WriteString(pktLine("symrefs\n"))
	b.WriteString(pktLine("peel\n"))
	b.WriteString(pktLine("unborn\n"))
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "%s", pktLine(fmt.Sprintf("prefix refs/heads/fix/multirefspec-branch-%03d-long-name\n", i)))
	}
	b.WriteString("0000")
	return []byte(b.String())
}

// TestUploadPackLsRefsGzipForwardedPlain pins the multi-refspec failure:
// fetching many branches in one command sends an ls-refs listing whose
// prefix lines push the POST body over the git client's gzip threshold.
// The relay dropped Content-Encoding while forwarding the compressed
// bytes, so the upstream ls-refs parser died with HTTP 400 ("expected
// flush after ref listing" on the client); single-refspec fetches stayed
// uncompressed and worked. The relay must hand the upstream the plain
// body — including when an ingress stripped the Content-Encoding header
// (gzip magic sniffing in decodeRequestBody) — and refuse corrupt or
// unsupported encodings locally instead of forwarding them blind. The
// command=fetch twin of this shape (batch promisor) is covered by
// TestFetchUploadPackGzipForwardedPlain.
func TestUploadPackLsRefsGzipForwardedPlain(t *testing.T) {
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
		_, _ = w.Write([]byte("ls-refs-bytes"))
	}))
	defer upstream.Close()

	const upstreamSecret = "upstream-secret-for-multirefspec-test"
	t.Setenv("CREDBROKER_TEST_MULTIREF_TOKEN", upstreamSecret)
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
		Trace: "tr-multiref", Lane: "lane-multiref", Repo: "owner/demo.git",
		TTL:    30 * time.Minute,
		Grants: []Grant{{Entry: "git/test", Ops: []string{OpFetch}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(store, audit, map[string]Entry{"git/test": {
		Name: "git/test", Upstream: upstream.URL, Username: "x-access-token",
		TokenEnv: "CREDBROKER_TEST_MULTIREF_TOKEN",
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

	plain := lsRefsBody(80)

	// Multi-refspec shape: many ls-refs prefixes, gzip-compressed.
	status, out := post(gzipBytes(t, plain), "gzip")
	if status != http.StatusOK || string(out) != "ls-refs-bytes" {
		t.Fatalf("gzip ls-refs: status %d body %q", status, out)
	}
	if got == nil {
		t.Fatal("upstream was not called for gzip ls-refs")
	}
	if !bytes.Equal(got.body, plain) {
		t.Fatalf("upstream received %d bytes, want the plain %d-byte ls-refs body (gzip forwarded?)", len(got.body), len(plain))
	}
	if got.encoding != "" {
		t.Fatalf("upstream received Content-Encoding %q with a plain body", got.encoding)
	}
	if strings.Contains(got.auth, token) || !strings.Contains(got.auth, "Basic ") {
		t.Fatalf("upstream must see the injected Basic credential, never the lane token: %q", got.auth)
	}

	// Same compressed body with the header stripped by an ingress: the
	// gzip magic still identifies it (a pkt-line body cannot start
	// 0x1f 0x8b), so it must be decoded, not forwarded blind.
	status, out = post(gzipBytes(t, plain), "")
	if status != http.StatusOK || string(out) != "ls-refs-bytes" {
		t.Fatalf("headerless gzip ls-refs: status %d body %q", status, out)
	}
	if got == nil || !bytes.Equal(got.body, plain) {
		t.Fatalf("headerless gzip ls-refs not forwarded plain: %+v", got)
	}

	// Comma-list Content-Encoding: applied in listed order, so a doubly
	// gzipped body declares "gzip, x-gzip" and must be decoded in reverse.
	status, out = post(gzipBytes(t, gzipBytes(t, plain)), "gzip, x-gzip")
	if status != http.StatusOK || string(out) != "ls-refs-bytes" {
		t.Fatalf("comma-list gzip,x-gzip ls-refs: status %d body %q", status, out)
	}
	if got == nil || !bytes.Equal(got.body, plain) {
		t.Fatalf("comma-list gzip ls-refs not forwarded plain: %+v", got)
	}

	// Plain small ls-refs (single-refspec shape) passes byte-identical.
	single := lsRefsBody(1)
	status, out = post(single, "")
	if status != http.StatusOK || string(out) != "ls-refs-bytes" {
		t.Fatalf("plain ls-refs: status %d body %q", status, out)
	}
	if got == nil || !bytes.Equal(got.body, single) {
		t.Fatalf("plain ls-refs not forwarded verbatim: %+v", got)
	}

	// Corrupt gzip and unsupported encodings are refused locally with a
	// clear 400; the upstream must not be called with unparseable bytes.
	status, out = post([]byte("not-gzip"), "gzip")
	if status != http.StatusBadRequest {
		t.Fatalf("corrupt gzip: status %d, want 400 (%s)", status, out)
	}
	if got != nil {
		t.Fatal("corrupt gzip body was forwarded upstream")
	}
	// Corrupt stream behind the gzip magic, header stripped: still a
	// clear local 400, never a blind forward.
	status, out = post(append([]byte{0x1f, 0x8b}, []byte("junk")...), "")
	if status != http.StatusBadRequest {
		t.Fatalf("corrupt headerless gzip: status %d, want 400 (%s)", status, out)
	}
	if got != nil {
		t.Fatal("corrupt headerless gzip body was forwarded upstream")
	}
	status, out = post(plain, "br")
	if status != http.StatusBadRequest {
		t.Fatalf("unsupported encoding: status %d, want 400 (%s)", status, out)
	}
	if got != nil {
		t.Fatal("unsupported-encoding body was forwarded upstream")
	}
}

// TestE2EMultiRefspecFetchOneShot covers the reported failure end to end:
// many branches fetched in ONE git fetch command through the relay — first
// by short names, then by explicit full refspecs. The 100 long branch
// names push the ls-refs prefix listing (and the fetch wants) over the
// git client's gzip threshold, which used to die with HTTP 400 "expected
// flush after ref listing" and force one-refspec-at-a-time workarounds.
func TestE2EMultiRefspecFetchOneShot(t *testing.T) {
	e := newE2E(t, defaultE2EGrants())

	seed := filepath.Join(t.TempDir(), "seed-multi")
	e.mustRun("", "clone", "-q", e.bare, seed)
	const nBranches = 100
	var names []string
	for i := 0; i < nBranches; i++ {
		br := fmt.Sprintf("fix/multirefspec-branch-%03d-long-name", i)
		names = append(names, br)
		e.mustRun(seed, "checkout", "-q", "-b", br, "origin/main")
		e.commit(seed, fmt.Sprintf("multi%03d.txt", i), "data "+br+"\n", "commit "+br)
		e.mustRun(seed, "push", "-q", "origin", br)
		e.mustRun(seed, "checkout", "-q", "main")
	}

	verify := func(dir string) {
		t.Helper()
		got := mustStdout(t, dir, e, "branch", "-r")
		for _, br := range names {
			if !strings.Contains(got, "origin/"+br) {
				t.Fatalf("missing remote branch %s after one-shot fetch in:\n%s", br, got)
			}
		}
		for _, br := range []string{names[0], names[nBranches/2], names[nBranches-1]} {
			tip := mustStdout(t, dir, e, "rev-parse", "refs/remotes/origin/"+br)
			if strings.TrimSpace(tip) != e.bareRev("refs/heads/"+br) {
				t.Fatalf("%s tip %s, want upstream %s", br, strings.TrimSpace(tip), e.bareRev("refs/heads/"+br))
			}
		}
	}

	// One fetch, many short names.
	dir := e.clone("multi-short")
	args := append(authArgs(e.token), "fetch", "--no-tags", "origin")
	args = append(args, names...)
	out, err := e.run(dir, args...)
	if err != nil {
		t.Fatalf("one-shot multi-refspec fetch (short names) failed: %v\n%s", err, out)
	}
	verify(dir)

	// One fetch, many explicit full refspecs, into a second clone.
	dir2 := e.clone("multi-full")
	args2 := append(authArgs(e.token), "fetch", "--no-tags", "origin")
	for _, br := range names {
		args2 = append(args2, "+refs/heads/"+br+":refs/remotes/origin/"+br)
	}
	out, err = e.run(dir2, args2...)
	if err != nil {
		t.Fatalf("one-shot multi-refspec fetch (full refspecs) failed: %v\n%s", err, out)
	}
	verify(dir2)
}
