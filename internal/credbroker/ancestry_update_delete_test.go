package credbroker

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// push-options section: parsePushCommands must find the pack after the
// options pkt-lines, without breaking pushes that sent no options.
// ---------------------------------------------------------------------------

func TestParsePushCommandsPushOptions(t *testing.T) {
	oidA := strings.Repeat("a", 40)
	oidB := strings.Repeat("b", 40)
	zero := strings.Repeat("0", 40)
	cmd := oidA + " " + oidB + " refs/heads/fix/x\x00 report-status push-options\n"

	// With options: command flush, option lines, flush, then PACK.
	body := pktLine(cmd) + "0000" + pktLine("probe=1") + pktLine("ci=ok") + "0000" + "PACKDATA"
	cmds, off, d := parsePushCommands([]byte(body))
	if d != nil {
		t.Fatalf("with options: unexpected denial: %v", d)
	}
	if len(cmds) != 1 || cmds[0].Ref != "refs/heads/fix/x" {
		t.Fatalf("with options: unexpected commands: %+v", cmds)
	}
	if got := string([]byte(body)[off:]); got != "PACKDATA" {
		t.Fatalf("with options: pack offset wrong: %q", got)
	}

	// Negotiated capability but no options sent: PACK follows the command
	// flush directly (what a plain `git push` does).
	body = pktLine(cmd) + "0000" + "PACKDATA"
	cmds, off, d = parsePushCommands([]byte(body))
	if d != nil {
		t.Fatalf("no options: unexpected denial: %v", d)
	}
	if got := string([]byte(body)[off:]); got != "PACKDATA" {
		t.Fatalf("no options: pack offset wrong: %q", got)
	}

	// Pure deletion with options: body ends right after the options flush.
	body = pktLine(oidB+" "+zero+" refs/heads/fix/x\x00 push-options\n") + "0000" + pktLine("probe=1") + "0000"
	cmds, off, d = parsePushCommands([]byte(body))
	if d != nil {
		t.Fatalf("delete with options: unexpected denial: %v", d)
	}
	if len(cmds) != 1 || !isZeroOID(cmds[0].New) {
		t.Fatalf("delete with options: unexpected commands: %+v", cmds)
	}
	if off != len(body) {
		t.Fatalf("delete with options: pack offset %d, want end %d", off, len(body))
	}

	// Malformed options section fails closed.
	body = pktLine(cmd) + "0000" + "zzzz" + "PACKDATA"
	if _, _, d := parsePushCommands([]byte(body)); d == nil {
		t.Fatal("malformed push-options section must be denied")
	}
}

// TestE2EPushOptionsFFUpdateAndNonFFDenied covers the wire shape end to end:
// an upstream that advertises push-options plus a client sending `-o` must
// not turn a legitimate fast-forward into a non-fast-forward denial, and a
// rewritten history with `-o` must still be denied (the option lines are
// skipped for parsing only, never forwarded as pack or commands).
func TestE2EPushOptionsFFUpdateAndNonFFDenied(t *testing.T) {
	e := newE2E(t, defaultE2EGrants())
	e.mustRun(e.bare, "config", "receive.advertisePushOptions", "true")
	work := e.clone("work")
	e.mustRun(work, "checkout", "-q", "-b", "fix/po")
	e.commit(work, "T.md", "a\n", "A")
	if out, err := e.run(work, append(authArgs(e.token), "push", "-q", "origin", "HEAD:refs/heads/fix/po")...); err != nil {
		t.Fatalf("create: %v\n%s", err, out)
	}
	e.commit(work, "T2.md", "b\n", "B")
	if out, err := e.run(work, append(authArgs(e.token), "push", "-q", "-o", "probe=1", "origin", "HEAD:refs/heads/fix/po")...); err != nil {
		if ev := e.lastDeny(); ev != nil {
			t.Logf("deny code=%s scope=%s", ev.Code, ev.Scope)
		}
		t.Fatalf("FF update with push-option refused: %v\n%s", err, out)
	}
	tipB := e.bareRev("refs/heads/fix/po")

	// Rewrite history on top of A (divergent B') and force-push with -o:
	// --force makes the client actually send the update so the broker (not
	// the client's local fast-forward precheck) is the judge.
	e.mustRun(work, "reset", "-q", "--hard", "HEAD~1")
	e.commit(work, "T2.md", "rewritten\n", "B-rewritten")
	if out, err := e.run(work, append(authArgs(e.token), "push", "-q", "--force", "-o", "probe=1", "origin", "HEAD:refs/heads/fix/po")...); err == nil {
		t.Fatalf("non-FF push with push-option must be denied:\n%s", out)
	}
	if got := e.bareRev("refs/heads/fix/po"); got != tipB {
		t.Fatalf("non-FF push moved the ref: %s != %s", got, tipB)
	}
	if ev := e.lastDeny(); ev == nil || ev.Code != string(CodeNonFastForward) {
		t.Fatalf("want non-fast-forward denial, got %+v", ev)
	}
}

// TestE2EStrictUpstreamCreateFFDelete runs the lane workflow against an
// upstream that refuses OID wants and partial-clone filters (the shapes
// that minimal or non-GitHub servers present): create, fast-forward update,
// merge into beta, controlled delete of the merged source, and an
// empty-pack fast-forward onto a commit that already exists upstream must
// all keep working through the expansion fallbacks.
func TestE2EStrictUpstreamCreateFFDelete(t *testing.T) {
	e := newE2E(t, defaultE2EGrants())
	e.mustRun(e.bare, "config", "uploadpack.allowAnySHA1InWant", "false")
	e.mustRun(e.bare, "config", "uploadpack.allowTipSHA1InWant", "false")
	e.mustRun(e.bare, "config", "uploadpack.allowReachableSHA1InWant", "false")
	e.mustRun(e.bare, "config", "uploadpack.allowFilter", "false")

	work := e.clone("work")
	e.mustRun(work, "checkout", "-q", "-b", "fix/topic")
	e.commit(work, "T.md", "a\n", "A")
	if out, err := e.run(work, append(authArgs(e.token), "push", "-q", "origin", "HEAD:refs/heads/fix/topic")...); err != nil {
		t.Fatalf("create: %v\n%s", err, out)
	}
	e.commit(work, "T2.md", "b\n", "B")
	if out, err := e.run(work, append(authArgs(e.token), "push", "-q", "origin", "HEAD:refs/heads/fix/topic")...); err != nil {
		t.Fatalf("FF update: %v\n%s", err, out)
	}

	// Merge into beta (direct on the bare, as a merge lane's trusted side
	// would land it), then delete the merged source through the relay.
	e.mustRun(work, "checkout", "-q", "-b", "beta", "origin/main")
	e.mustRun(work, "merge", "-q", "--no-ff", "-m", "merge topic", "fix/topic")
	e.mustRun(work, "push", "-q", e.bare, "HEAD:refs/heads/beta")
	if out, err := e.run(work, append(authArgs(e.token), "push", "-q", "origin", "--delete", "refs/heads/fix/topic")...); err != nil {
		if ev := e.lastDeny(); ev != nil {
			t.Logf("deny code=%s scope=%s", ev.Code, ev.Scope)
		}
		t.Fatalf("delete merged source: %v\n%s", err, out)
	}
	if got := e.bareRev("refs/heads/fix/topic"); got != "" {
		t.Fatalf("fix/topic still present: %s", got)
	}

	// Empty-pack FF: recreate fix/topic at B, advance it with C and D, seed
	// fix/base at B directly, then fast-forward fix/base to C — a commit
	// that already exists upstream (as fix/topic's ancestor), so the push
	// pack carries no new objects.
	e.mustRun(work, "checkout", "-q", "fix/topic")
	e.commit(work, "T3.md", "c\n", "C")
	e.commit(work, "T4.md", "d\n", "D")
	if out, err := e.run(work, append(authArgs(e.token), "push", "-q", "origin", "HEAD:refs/heads/fix/topic")...); err != nil {
		t.Fatalf("recreate+advance topic: %v\n%s", err, out)
	}
	e.mustRun(work, "push", "-q", e.bare, "HEAD~2:refs/heads/fix/base")
	if out, err := e.run(work, append(authArgs(e.token), "push", "-q", "origin", "HEAD~1:refs/heads/fix/base")...); err != nil {
		if ev := e.lastDeny(); ev != nil {
			t.Logf("deny code=%s scope=%s", ev.Code, ev.Scope)
		}
		t.Fatalf("empty-pack FF onto existing upstream commit: %v\n%s", err, out)
	}
	if got, want := e.bareRev("refs/heads/fix/base"), e.bareRev("refs/heads/fix/topic"); got == "" || got != strings.TrimSpace(e.mustRun(work, "rev-parse", "HEAD~1")) {
		t.Fatalf("fix/base = %s, want HEAD~1 (topic tip %s)", got, want)
	}
}

// ---------------------------------------------------------------------------
// bundle plane controlled delete
// ---------------------------------------------------------------------------

func bundleDenialCode(t *testing.T, body []byte) DenialCode {
	t.Helper()
	var d struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(body, &d); err != nil {
		t.Fatalf("response is not a denial: %s", body)
	}
	return DenialCode(d.Code)
}

// mergeBundleTopicIntoBeta lands fix/topic (already created via bundle) into
// beta directly on the fixture bare, as a merge lane's trusted side would.
func mergeBundleTopicIntoBeta(t *testing.T, f *bundleE2E, topic string) {
	t.Helper()
	dir := f.laneRepo("merge-beta")
	f.mustRun(dir, "config", "user.email", "bundle-test@controller.invalid")
	f.mustRun(dir, "config", "user.name", "bundle-test")
	base := "origin/main"
	if f.upstreamHead(MergeRefBeta) != "" {
		base = "origin/beta"
	}
	f.mustRun(dir, "checkout", "-q", "-b", "beta", base)
	f.mustRun(dir, "merge", "-q", "--no-ff", "-m", "merge "+topic, "origin/"+topic)
	f.mustRun(dir, "push", "-q", f.bare, "HEAD:refs/heads/beta")
}

func bundleDelete(t *testing.T, f *bundleE2E, ref string, extra map[string]string) (int, []byte) {
	t.Helper()
	hdr := map[string]string{bundleHeaderDelete: "true"}
	for k, v := range extra {
		hdr[k] = v
	}
	status, body, _ := f.push(f.token, ref, nil, hdr)
	return status, body
}

func deleteBundleGrants() []Grant {
	grants := defaultBundleGrants()
	grants[0].Delete = true
	return grants
}

func TestBundleDeleteMergedSource(t *testing.T) {
	f := newBundleE2E(t, DefaultBundleMaxBytes, DefaultGrants("git/test"))
	for _, topic := range []string{"fix/topic", "feat/topic"} {
		bundle := f.makeBundle(t, topic, "one")
		if status, body, _ := f.push(f.token, "refs/heads/"+topic, bundle, nil); status != http.StatusOK {
			t.Fatalf("create %s via bundle: %d %s", topic, status, body)
		}
		mergeBundleTopicIntoBeta(t, f, topic)
	}
	ref := "refs/heads/fix/topic"
	tip := f.upstreamHead(ref)
	outside := []Grant{{Entry: "git/test", Ops: []string{OpPush}, RefAllow: []string{"refs/heads/fix/other"}, Delete: true}}
	token := f.issue(t, "lane-bundle", outside)
	status, body, _ := f.push(token, ref, nil, map[string]string{bundleHeaderDelete: "true"})
	if status != http.StatusForbidden || bundleDenialCode(t, body) != CodeScopeExceeded || f.upstreamHead(ref) != tip {
		t.Fatalf("delete outside scope: got %d %s", status, body)
	}

	// An ordinary delete-less lane capability deletes a beta-merged source
	// branch after ancestry confirmation.
	if rec, err := f.store.Lookup(f.token); err != nil || len(rec.Grants) != 1 || rec.Grants[0].Delete {
		t.Fatalf("default bundle capability must not carry Delete: rec=%+v err=%v", rec, err)
	}
	status, body = bundleDelete(t, f, ref, nil)
	if status != http.StatusOK {
		t.Fatalf("delete merged source with ordinary capability: %d %s", status, body)
	}
	if got := f.upstreamHead(ref); got != "" {
		t.Fatalf("%s still present after bundle delete: %s", ref, got)
	}

	// An explicit delete=false grant is not a deletion permission either:
	// the same static namespace + live ancestry proof governs it.
	f.token = f.issue(t, "lane-bundle", []Grant{{
		Entry: "git/test", Ops: []string{OpPush}, RefAllow: DefaultLaneRefAllow(), Delete: false,
	}})
	status, body = bundleDelete(t, f, "refs/heads/feat/topic", nil)
	if status != http.StatusOK {
		t.Fatalf("delete merged feat source with delete=false grant: %d %s", status, body)
	}
	if got := f.upstreamHead("refs/heads/feat/topic"); got != "" {
		t.Fatalf("feat/topic still present after bundle delete: %s", got)
	}
}

func TestBundleDeleteUnmergedDenied(t *testing.T) {
	for _, tc := range []struct {
		name   string
		grants []Grant
	}{
		{"ordinary lane capability", defaultBundleGrants()},
		{"explicit Delete grant", deleteBundleGrants()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBundleE2E(t, DefaultBundleMaxBytes, tc.grants)
			bundle := f.makeBundle(t, "fix/topic", "one")
			if status, body, _ := f.push(f.token, "refs/heads/fix/topic", bundle, nil); status != http.StatusOK {
				t.Fatalf("create via bundle: %d %s", status, body)
			}
			for _, wantHint := range []string{"beta ref is missing", "source branch is not merged"} {
				if wantHint == "source branch is not merged" {
					f.mustRun(f.bare, "update-ref", MergeRefBeta, f.upstreamHead("refs/heads/main"))
				}
				before := f.upstreamRefs()
				status, body := bundleDelete(t, f, "refs/heads/fix/topic", nil)
				if status != http.StatusForbidden || bundleDenialCode(t, body) != CodeDeleteDenied || !strings.Contains(string(body), wantHint) {
					t.Fatalf("want delete-denied (%s), got %d %s", wantHint, status, body)
				}
				if got := f.upstreamRefs(); got != before {
					t.Fatalf("unmerged delete changed upstream:\nbefore=%s\nafter=%s", before, got)
				}
			}
		})
	}
}

func TestBundleDeleteDenials(t *testing.T) {
	f := newBundleE2E(t, DefaultBundleMaxBytes, defaultBundleGrants())
	bundle := f.makeBundle(t, "fix/topic", "one")
	if status, body, _ := f.push(f.token, "refs/heads/fix/topic", bundle, nil); status != http.StatusOK {
		t.Fatalf("create via bundle: %d %s", status, body)
	}
	mergeBundleTopicIntoBeta(t, f, "fix/topic")
	tip := f.upstreamHead("refs/heads/fix/topic")
	before := f.upstreamRefs()

	cases := []struct {
		name  string
		ref   string
		extra map[string]string
		code  DenialCode
	}{
		{name: "protected main", ref: "refs/heads/main", code: CodeProtectedRef},
		{name: "protected beta", ref: "refs/heads/beta", code: CodeProtectedRef},
		{name: "outside ref_allow", ref: "refs/heads/release/x", code: CodeScopeExceeded},
		{name: "stale expect", ref: "refs/heads/fix/topic",
			extra: map[string]string{bundleHeaderExpect: strings.Repeat("1", 40)}, code: CodeStaleBase},
		{name: "zero expect on existing ref", ref: "refs/heads/fix/topic",
			extra: map[string]string{bundleHeaderExpect: strings.Repeat("0", 40)}, code: CodeStaleBase},
		{name: "absent source", ref: "refs/heads/fix/absent", code: CodeDeleteDenied},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, body := bundleDelete(t, f, tc.ref, tc.extra)
			if status != http.StatusForbidden && status != http.StatusConflict {
				t.Fatalf("status: got %d (%s)", status, body)
			}
			if got := bundleDenialCode(t, body); got != tc.code {
				t.Fatalf("code: want %s, got %s (%s)", tc.code, got, body)
			}
			if got := f.upstreamRefs(); got != before {
				t.Fatalf("denied delete changed upstream:\nbefore=%s\nafter=%s", before, got)
			}
		})
	}

	// The correct expect for the live tip is accepted.
	status, body := bundleDelete(t, f, "refs/heads/fix/topic",
		map[string]string{bundleHeaderExpect: tip})
	if status != http.StatusOK {
		t.Fatalf("delete with correct expect: %d %s", status, body)
	}
	if got := f.upstreamHead("refs/heads/fix/topic"); got != "" {
		t.Fatalf("fix/topic still present: %s", got)
	}
}

// TestBundleDeleteNamespaceGate pins plane parity with the relay: even when
// the grant's ref_allow covers crawl/* and the branch is proven merged into
// beta, deletion stays limited to fix/feat source branches.
func TestBundleDeleteNamespaceGate(t *testing.T) {
	grants := []Grant{{
		Entry:    "git/test",
		Ops:      []string{OpFetch, OpPush},
		RefAllow: []string{"refs/heads/fix/*", "refs/heads/crawl/*"},
		Delete:   true,
	}}
	f := newBundleE2E(t, DefaultBundleMaxBytes, grants)
	bundle := f.makeBundle(t, "crawl/topic", "one")
	if status, body, _ := f.push(f.token, "refs/heads/crawl/topic", bundle, nil); status != http.StatusOK {
		t.Fatalf("create crawl/topic via bundle: %d %s", status, body)
	}
	mergeBundleTopicIntoBeta(t, f, "crawl/topic")

	status, body := bundleDelete(t, f, "refs/heads/crawl/topic", nil)
	if status != http.StatusForbidden || bundleDenialCode(t, body) != CodeDeleteDenied {
		t.Fatalf("delete crawl source: want 403 delete-denied, got %d %s", status, body)
	}
	if got := f.upstreamHead("refs/heads/crawl/topic"); got == "" {
		t.Fatal("crawl/topic was deleted despite the namespace gate")
	}
}
