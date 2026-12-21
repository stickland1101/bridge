package credbroker

import (
	"bytes"
	"compress/gzip"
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

// promisorFetchBody builds a protocol-v2 upload-pack fetch request carrying
// n blob wants: the shape a lazy promisor fetch issues on checkout of a
// tree:0 partial clone (one --stdin batch, filter blob:none).
func promisorFetchBody(n int) []byte {
	var b strings.Builder
	b.WriteString(pktLine("command=fetch\n"))
	b.WriteString(pktLine("agent=git-test\n"))
	b.WriteString(pktLine("object-format=sha1\n"))
	b.WriteString("0001")
	b.WriteString(pktLine("thin-pack\n"))
	b.WriteString(pktLine("filter blob:none\n"))
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "%s", pktLine(fmt.Sprintf("want %040x\n", i+1)))
	}
	b.WriteString(pktLine("done\n"))
	b.WriteString("0000")
	return []byte(b.String())
}

func gzipBytes(t *testing.T, raw []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestFetchUploadPackGzipForwardedPlain pins the batch-promisor failure: git
// gzip-compresses large upload-pack POST bodies (Content-Encoding: gzip), but
// the relay used to forward the compressed bytes while dropping the header,
// so the upstream parsed gzip as pkt-lines and answered HTTP 400
// ("expected packfile" on the client). The relay must hand the upstream the
// plain body with no Content-Encoding, exactly as it already does for
// receive-pack. Unsupported/corrupt encodings must be refused locally with a
// clear 400, never forwarded blind.
func TestFetchUploadPackGzipForwardedPlain(t *testing.T) {
	type seen struct {
		body        []byte
		encoding    string
		auth        string
		contentType string
	}
	var got *seen
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = &seen{body: body, encoding: r.Header.Get("Content-Encoding"),
			auth: r.Header.Get("Authorization"), contentType: r.Header.Get("Content-Type")}
		w.Header().Set("Content-Type", "application/x-git-upload-pack-result")
		_, _ = w.Write([]byte("pack-bytes"))
	}))
	defer upstream.Close()

	const upstreamSecret = "upstream-secret-for-promisor-test"
	t.Setenv("CREDBROKER_TEST_PROMISOR_TOKEN", upstreamSecret)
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
		Trace: "tr-promisor", Lane: "lane-promisor", Repo: "owner/demo.git",
		TTL:    30 * time.Minute,
		Grants: []Grant{{Entry: "git/test", Ops: []string{OpFetch}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(store, audit, map[string]Entry{"git/test": {
		Name: "git/test", Upstream: upstream.URL, Username: "x-access-token",
		TokenEnv: "CREDBROKER_TEST_PROMISOR_TOKEN",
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

	// Batch promisor shape: many wants, gzip-compressed by the client.
	plain := promisorFetchBody(3000)
	status, out := post(gzipBytes(t, plain), "gzip")
	if status != http.StatusOK || string(out) != "pack-bytes" {
		t.Fatalf("gzip batch fetch: status %d body %q", status, out)
	}
	if got == nil {
		t.Fatal("upstream was not called for gzip batch fetch")
	}
	if !bytes.Equal(got.body, plain) {
		t.Fatalf("upstream received %d bytes, want the plain %d-byte body (gzip bytes forwarded?)", len(got.body), len(plain))
	}
	if got.encoding != "" {
		t.Fatalf("upstream received Content-Encoding %q with a plain body", got.encoding)
	}
	if got.contentType != "application/x-git-upload-pack-request" {
		t.Fatalf("upstream Content-Type %q not forwarded verbatim", got.contentType)
	}
	if strings.Contains(got.auth, token) || !strings.Contains(got.auth, "Basic ") {
		t.Fatalf("upstream must see the injected Basic credential, never the lane token: %q", got.auth)
	}

	// Single-want shape: small bodies arrive uncompressed and must pass
	// through byte-identical.
	single := promisorFetchBody(1)
	status, out = post(single, "")
	if status != http.StatusOK || string(out) != "pack-bytes" {
		t.Fatalf("plain single fetch: status %d body %q", status, out)
	}
	if got == nil || !bytes.Equal(got.body, single) {
		t.Fatalf("plain single fetch not forwarded verbatim: %+v", got)
	}

	// Corrupt gzip and unsupported encodings are refused locally; the
	// upstream must not be called with bytes it cannot parse.
	status, out = post([]byte("not-gzip"), "gzip")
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

// TestE2EPromisorTreeZeroCheckoutBatch covers the reported failure end to
// end: a tree:0 clone through the relay, a single lazy blob, then a checkout
// whose promisor batch (thousands of wants, gzip-compressed on the wire)
// must materialise the whole tree. True non-fast-forward/force-push refusal
// is covered by TestE2EThinPackPushAncestry and TestE2EDenyMatrix and must
// not regress.
func TestE2EPromisorTreeZeroCheckoutBatch(t *testing.T) {
	e := newE2E(t, defaultE2EGrants())

	// Seed many files upstream, directly outside the relay, so the checkout
	// batch is large enough that the git client gzip-compresses the
	// promisor fetch body (the production trigger).
	const nFiles = 3000
	upstreamWork := filepath.Join(t.TempDir(), "upstream-many")
	e.mustRun("", "clone", "-q", e.bare, upstreamWork)
	for i := 0; i < nFiles; i++ {
		name := filepath.Join(upstreamWork, fmt.Sprintf("f%04d.txt", i))
		if err := os.WriteFile(name, []byte(fmt.Sprintf("file %d\n", i)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	e.mustRun(upstreamWork, "add", "-A")
	e.mustRun(upstreamWork, "commit", "-q", "-m", "many files")
	e.mustRun(upstreamWork, "push", "-q", "origin", "HEAD:refs/heads/main")

	authEnv := []string{
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=http.extraHeader",
		"GIT_CONFIG_VALUE_0=Authorization: Bearer " + e.token,
	}

	partial := e.clone("tree0", "--filter=tree:0", "--no-checkout")
	if _, err := os.Stat(filepath.Join(partial, "f0000.txt")); !os.IsNotExist(err) {
		t.Fatalf("tree:0 clone must start without checked-out files, stat err=%v", err)
	}
	// Missing-looking trees/blobs are the promisor contract of tree:0.
	missing := mustStdout(t, partial, e, "rev-list", "--objects", "--missing=print", "HEAD")
	if !strings.Contains(missing, "?") {
		t.Fatalf("expected missing objects in tree:0 clone, got:\n%s", missing)
	}

	// Single lazy blob first.
	body, err := e.runWithEnv(partial, authEnv, "cat-file", "-p", "HEAD:f0001.txt")
	if err != nil {
		t.Fatalf("single lazy blob fetch failed: %v\n%s", err, body)
	}
	if strings.TrimSpace(body) != "file 1" {
		t.Fatalf("single lazy blob returned %q", body)
	}

	// Batch checkout: this is the request that used to die with
	// "RPC failed; HTTP 400 / fatal: expected 'packfile'".
	out, err := e.runWithEnv(partial, authEnv, "checkout", "-q", "-f", "main")
	if err != nil {
		t.Fatalf("tree:0 checkout batch promisor fetch failed: %v\n%s", err, out)
	}
	for _, name := range []string{"f0000.txt", "f1500.txt", "f2999.txt", "README.md"} {
		raw, err := os.ReadFile(filepath.Join(partial, name))
		if err != nil {
			t.Fatalf("after checkout %s missing: %v", name, err)
		}
		if name != "README.md" && strings.TrimSpace(string(raw)) == "" {
			t.Fatalf("after checkout %s is empty", name)
		}
	}
	status := mustStdout(t, partial, e, "status", "--porcelain")
	if strings.TrimSpace(status) != "" {
		t.Fatalf("expected clean tree after batch checkout, got:\n%s", status)
	}
}
