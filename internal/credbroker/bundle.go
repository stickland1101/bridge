package credbroker

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Stage5: "bundle 代推" (delegated bundle push).
//
// A lane that has no git credential at all (Kaggle/Colab leases) can still land
// a branch: it exports a git bundle, hands the bytes plus its capability token
// to the broker, and the broker — the only party that ever holds the upstream
// credential — verifies the capability, verifies the bundle, proves the update
// is a fast-forward on the *trusted* side and pushes it upstream.
//
// The plane is additive and off by default (Config.BundlePush). When it is off
// the route does not exist, which is exactly the behaviour lanes see today.
//
// Hard limits, all enforced here and none of them negotiable by the lane:
//   - only op=push with a git-kind capability bound to a lane;
//   - only refs the grant's ref_allow admits, protected refs always refused;
//   - the bundle must carry exactly one head and it must be the requested ref;
//   - the bundle must verify (git bundle verify) inside a trusted mirror, so a
//     corrupted or prerequisite-less bundle is refused before any push;
//   - deletion is expressible only as an explicit empty-body delete request
//     (X-Cred-Delete), under the same policy as the smart-HTTP plane: the ref
//     must be an authorized, non-protected fix/feat source
//     branch whose live tip is proven to be an ancestor of the live beta
//     tip (and equal to X-Cred-Expect when one is given); anything else is
//     refused as delete-denied before upstream is touched;
//   - non-fast-forward is refused by an ancestry walk, so force is impossible
//     even if the lane rewrites its own history;
//   - the pushed head must equal the bundle head after the push, otherwise the
//     update is reported as failed.
const (
	// DefaultBundleMaxBytes bounds one bundle upload. 32 MiB is far more than a
	// lane branch needs and small enough to buffer and fsync safely.
	DefaultBundleMaxBytes int64 = 32 << 20
	// HardBundleMaxBytes is the config ceiling: a broker operator can lower the
	// limit per config but never raise it past this.
	HardBundleMaxBytes int64 = 256 << 20

	// Bundle request headers. The lane never sends a credential; these three
	// headers are the whole request envelope next to the bundle body.
	bundleHeaderRef    = "X-Cred-Ref"
	bundleHeaderLane   = "X-Cred-Lane"
	bundleHeaderExpect = "X-Cred-Expect"
	bundleHeaderDelete = "X-Cred-Delete"
)

// BundlePush is the data plane for delegated bundle pushes. It reuses the
// Stage1 capability store and audit log; it holds no credential of its own.
type BundlePush struct {
	store    *Store
	audit    *AuditLog
	entries  map[string]Entry
	gitBin   string
	maxBytes int64
	locks    keyedMutex
}

// NewBundlePush builds the plane. maxBytes <= 0 selects the default; anything
// above the hard ceiling is clamped, so a bad config cannot lift the limit.
func NewBundlePush(store *Store, audit *AuditLog, entries map[string]Entry, maxBytes int64) *BundlePush {
	if maxBytes <= 0 {
		maxBytes = DefaultBundleMaxBytes
	}
	if maxBytes > HardBundleMaxBytes {
		maxBytes = HardBundleMaxBytes
	}
	bin, _ := exec.LookPath("git")
	return &BundlePush{
		store: store, audit: audit, entries: entries,
		gitBin: bin, maxBytes: maxBytes,
	}
}

// ServeHTTP handles POST /v1/bundle/<entry>/<owner>/<repo>.git.
func (b *BundlePush) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	entryName, entry, repo, d := b.route(r)
	if d != nil {
		b.deny(w, nil, d, r)
		return
	}
	if r.Method != http.MethodPost {
		b.deny(w, nil, &Denial{Code: CodeBadRequest, Entry: entryName, Op: OpPush,
			Hint: "bundle push requires POST"}, r)
		return
	}
	ref := strings.TrimSpace(r.Header.Get(bundleHeaderRef))
	if ref == "" {
		b.deny(w, nil, &Denial{Code: CodeBadRequest, Entry: entryName, Op: OpPush,
			Hint: bundleHeaderRef + " is required"}, r)
		return
	}
	if !strings.HasPrefix(ref, "refs/heads/") {
		b.deny(w, nil, &Denial{Code: CodeBadRequest, Entry: entryName, Op: OpPush, Scope: ref,
			Hint: "bundle push only targets refs/heads/*"}, r)
		return
	}
	isDelete := false
	if v := strings.TrimSpace(r.Header.Get(bundleHeaderDelete)); v != "" && !strings.EqualFold(v, "false") && v != "0" {
		isDelete = true
	}

	// One authorize call covers token, entry, operation, repo, ref pattern,
	// protected refs, expiry and revocation: the same gate the smart-HTTP plane
	// uses, so the two planes can never disagree about what a token may do.
	cap, d := b.store.AuthorizePush(tokenFromRequest(r), entryName, repo, ref, isDelete)
	if d != nil {
		b.deny(w, cap, d, r)
		return
	}
	if cap.KindOrDefault() != KindGit {
		b.deny(w, cap, &Denial{Code: CodeEntryNotAllowed, Entry: entryName, Op: OpPush,
			Hint: "capability is not a git capability"}, r)
		return
	}
	// Lane binding is strict on this plane: the whole point is that a
	// credential-less lane can push, so the token itself must name the lane and
	// the request must present the same lane.
	laneHeader := strings.TrimSpace(r.Header.Get(bundleHeaderLane))
	if strings.TrimSpace(cap.Lane) == "" {
		b.deny(w, cap, &Denial{Code: CodeLaneMismatch, Entry: entryName, Op: OpPush, Scope: ref,
			Hint: "bundle push needs a lane-bound capability"}, r)
		return
	}
	if !strings.EqualFold(cap.Lane, laneHeader) {
		b.deny(w, cap, &Denial{Code: CodeLaneMismatch, Entry: entryName, Op: OpPush, Scope: cap.Lane,
			Hint: "capability is bound to a different lane"}, r)
		return
	}
	expect := strings.TrimSpace(r.Header.Get(bundleHeaderExpect))
	if expect != "" && !isZeroOID(expect) && !isHexOID(expect) {
		b.deny(w, cap, &Denial{Code: CodeBadRequest, Entry: entryName, Op: OpPush, Scope: ref,
			Hint: bundleHeaderExpect + " must be an object id or zero"}, r)
		return
	}
	// A bundle cannot carry a deletion, so a credential-less lane expresses
	// one as an empty-body request with X-Cred-Delete set. It is judged by
	// exactly the relay's deletion policy (capability scope above, static
	// source-namespace/protected gates, and merged-into-beta ancestry proof in
	// deleteRef); no explicit Delete grant is required — never by the bundle
	// bytes, which are not even read. Any value other than "false"/"0" counts
	// as a delete request, matching the header's long-standing trigger
	// semantics.
	if isDelete {
		if d := cap.checkDeleteGrant(entryName, ref); d != nil {
			b.deny(w, cap, d, r)
			return
		}
	}

	// Serialize per capability: two bundles for the same token must not race the
	// trusted mirror or the upstream ref.
	unlock := b.locks.lock(cap.ID)
	defer unlock()

	tmp, err := os.MkdirTemp("", "cred-broker-bundle-*")
	if err != nil {
		b.deny(w, cap, &Denial{Code: CodeUpstreamError, Entry: entryName, Op: OpPush,
			Hint: "cannot create the verification mirror"}, r)
		return
	}
	defer os.RemoveAll(tmp)

	if isDelete {
		ready := func(old, new string) *Denial {
			return b.auditAllow(cap, entryName, repo, ref, 0, old, new)
		}
		old, d := b.deleteRef(r.Context(), entry, repo, ref, expect, tmp, ready)
		if d != nil {
			d.Entry, d.Op = entryName, OpPush
			b.deny(w, cap, d, r)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "entry": entryName, "repo": repo, "ref": ref,
			"old": old, "new": zeroOIDFor(old), "deleted": true, "bytes": 0,
		})
		return
	}

	path := filepath.Join(tmp, "push.bundle")
	size, d := b.saveBundle(r, path)
	if d != nil {
		d.Entry, d.Op = entryName, OpPush
		b.deny(w, cap, d, r)
		return
	}
	if d := b.checkBundleIntegrity(path, size); d != nil {
		d.Entry, d.Op = entryName, OpPush
		b.deny(w, cap, d, r)
		return
	}

	// The bundle must carry exactly one head, and that head must be the ref the
	// lane asked to update. Anything else (a bundle of every branch, a bundle of
	// main, a bundle whose ref does not match the header) is refused before git
	// touches the upstream.
	headOID, headRef, d := b.bundleHead(r.Context(), tmp, path)
	if d != nil {
		d.Entry, d.Op = entryName, OpPush
		b.deny(w, cap, d, r)
		return
	}
	if headRef != ref {
		b.deny(w, cap, &Denial{Code: CodeBundleInvalid, Entry: entryName, Op: OpPush, Scope: ref,
			Hint: "bundle head " + headRef + " does not match " + ref}, r)
		return
	}

	// The allow row is written before the upstream is touched (same ordering as
	// the smart-HTTP plane): a use we cannot account for must not happen.
	ready := func(old, new string) *Denial {
		return b.auditAllow(cap, entryName, repo, ref, size, old, new)
	}
	old, d := b.pushBundle(r.Context(), entry, repo, ref, headOID, expect, path, tmp, ready)
	if d != nil {
		d.Entry, d.Op = entryName, OpPush
		b.deny(w, cap, d, r)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "entry": entryName, "repo": repo, "ref": ref,
		"old": old, "new": headOID, "bytes": size,
	})
}

// route splits /v1/bundle/<entry>/<owner>/<repo>.git. The entry may be escaped
// or span several segments, so the longest configured prefix wins — same rule
// as the smart-HTTP plane.
func (b *BundlePush) route(r *http.Request) (string, Entry, string, *Denial) {
	esc := r.URL.EscapedPath()
	if !strings.HasPrefix(esc, "/v1/bundle/") {
		return "", Entry{}, "", &Denial{Code: CodeBadRequest, Hint: "unknown route"}
	}
	segs := strings.Split(strings.TrimPrefix(esc, "/v1/bundle/"), "/")
	for i := len(segs); i >= 1; i-- {
		cand, err := url.PathUnescape(strings.Join(segs[:i], "/"))
		if err != nil {
			continue
		}
		entry, ok := b.entries[cand]
		if !ok {
			continue
		}
		repo, err := url.PathUnescape(strings.Join(segs[i:], "/"))
		if err != nil || !repoPattern.MatchString(repo) {
			return "", Entry{}, "", &Denial{Code: CodeRepoNotAllowed,
				Hint: "repository must be owner/repo.git"}
		}
		if entry.KindOrDefault() != KindGit {
			return "", Entry{}, "", &Denial{Code: CodeRepoNotAllowed, Entry: cand,
				Hint: "bundle push needs a git entry"}
		}
		return cand, entry, repo, nil
	}
	return "", Entry{}, "", &Denial{Code: CodeRepoNotAllowed, Hint: "unknown entry"}
}

// saveBundle streams the body into a 0600 file, refusing anything above the
// configured limit. The limit is checked on the byte count that actually
// arrived, so a lying Content-Length cannot bypass it.
func (b *BundlePush) saveBundle(r *http.Request, path string) (int64, *Denial) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return 0, &Denial{Code: CodeUpstreamError, Hint: "cannot store the bundle"}
	}
	n, err := io.Copy(f, io.LimitReader(r.Body, b.maxBytes+1))
	cerr := f.Close()
	if err != nil {
		return 0, &Denial{Code: CodeBadRequest, Hint: "bundle body unreadable"}
	}
	if cerr != nil {
		return 0, &Denial{Code: CodeUpstreamError, Hint: "cannot store the bundle"}
	}
	if n > b.maxBytes {
		return 0, &Denial{Code: CodeBundleTooLarge, Scope: fmt.Sprintf("max_bytes=%d", b.maxBytes),
			Hint: "bundle exceeds the configured limit"}
	}
	if n == 0 {
		return 0, &Denial{Code: CodeBundleInvalid, Hint: "empty bundle"}
	}
	return n, nil
}

// bundleHead reads the bundle's advertised heads. Exactly one is accepted.
func (b *BundlePush) bundleHead(ctx context.Context, dir, path string) (string, string, *Denial) {
	if b.gitBin == "" {
		return "", "", &Denial{Code: CodeUpstreamError, Hint: "git binary unavailable"}
	}
	out, err := b.runGit(ctx, dir, nil, nil, "bundle", "list-heads", path)
	if err != nil {
		return "", "", &Denial{Code: CodeBundleInvalid, Hint: "bundle header is unreadable"}
	}
	var oid, ref string
	heads := 0
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		heads++
		oid, ref = fields[0], fields[1]
	}
	if heads != 1 {
		return "", "", &Denial{Code: CodeBundleInvalid,
			Hint: fmt.Sprintf("bundle must carry exactly one ref, got %d", heads)}
	}
	if !isHexOID(oid) || isZeroOID(oid) {
		return "", "", &Denial{Code: CodeBundleInvalid, Hint: "bundle head is not a valid object id"}
	}
	if !strings.HasPrefix(ref, "refs/") {
		return "", "", &Denial{Code: CodeBundleInvalid, Hint: "bundle head is not a ref"}
	}
	return oid, ref, nil
}

// bundleChecksumOK verifies the bundle's own integrity trailer. A git bundle
// ends with the pack's object-format checksum (SHA-1 or SHA-256) computed over
// the pack that follows the textual header. `git bundle verify` only answers
// "are the prerequisites here and are the refs sane"; it does not re-hash the
// pack, and `git fetch` skips objects it already has. A tampered bundle whose
// objects happen to exist upstream would therefore pass both. Hashing the pack
// here makes "forged bundle" a refusal in every case, independent of what the
// mirror already contains.
func bundleChecksumOK(raw []byte) bool {
	i := bytes.Index(raw, []byte("\nPACK"))
	if i < 0 {
		return false
	}
	pack := raw[i+1:]
	// SHA-1 is the default object format; SHA-256 repositories use 32 bytes.
	if len(pack) > 20 {
		sum := sha1.Sum(pack[:len(pack)-20])
		if subtle.ConstantTimeCompare(sum[:], pack[len(pack)-20:]) == 1 {
			return true
		}
	}
	if len(pack) > 32 {
		sum := sha256.Sum256(pack[:len(pack)-32])
		if subtle.ConstantTimeCompare(sum[:], pack[len(pack)-32:]) == 1 {
			return true
		}
	}
	return false
}

// checkBundleIntegrity reads the stored bundle and applies the trailer check.
func (b *BundlePush) checkBundleIntegrity(path string, size int64) *Denial {
	f, err := os.Open(path)
	if err != nil {
		return &Denial{Code: CodeBundleInvalid, Hint: "bundle is unreadable"}
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, size+1))
	if err != nil || int64(len(raw)) != size {
		return &Denial{Code: CodeBundleInvalid, Hint: "bundle is unreadable"}
	}
	if !bundleChecksumOK(raw) {
		return &Denial{Code: CodeBundleInvalid,
			Hint: "bundle checksum mismatch (corrupt or tampered)"}
	}
	return nil
}

// pushBundle is the trusted half: build a throwaway mirror of the upstream,
// verify the bundle inside it, prove fast-forwardness, then push with an
// explicit non-forced refspec and confirm the remote head afterwards.
func (b *BundlePush) pushBundle(ctx context.Context, entry Entry, repo, ref, headOID, expect, path, dir string, ready func(old, new string) *Denial) (string, *Denial) {
	if b.gitBin == "" {
		return "", &Denial{Code: CodeUpstreamError, Hint: "git binary unavailable"}
	}
	secret, err := entry.Secret()
	if err != nil {
		return "", &Denial{Code: CodeUpstreamError, Hint: "upstream credential unavailable"}
	}
	user := entry.Username
	if user == "" {
		user = "x-access-token"
	}
	basic := base64.StdEncoding.EncodeToString([]byte(user + ":" + secret))
	env := append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=http.extraHeader",
		"GIT_CONFIG_VALUE_0=Authorization: Basic "+basic,
	)
	upstream := strings.TrimSuffix(entry.Upstream, "/") + "/" + repo

	mirror := filepath.Join(dir, "mirror.git")
	if _, err := b.runGit(ctx, dir, nil, nil, "init", "--bare", "-q", mirror); err != nil {
		return "", &Denial{Code: CodeUpstreamError, Hint: "cannot init the verification mirror"}
	}

	// Read the current tip of the target ref. An empty answer means "the ref
	// does not exist yet", which is the only case where no ancestry exists.
	tip, d := b.remoteHead(ctx, mirror, env, upstream, ref)
	if d != nil {
		return "", d
	}
	if expect != "" {
		if isZeroOID(expect) {
			if tip != "" {
				return tip, &Denial{Code: CodeStaleBase, Scope: ref,
					Hint: "ref already exists upstream; " + bundleHeaderExpect + "=zero"}
			}
		} else if !strings.EqualFold(expect, tip) {
			return tip, &Denial{Code: CodeStaleBase, Scope: ref,
				Hint: "upstream tip moved past the expected base"}
		}
	}

	// Fetch the target ref's history (commits and trees only, no blobs) so the
	// bundle's prerequisites can be resolved. Fall back to a full fetch when the
	// upstream does not implement filters.
	if tip != "" {
		fetched := false
		if _, err := b.runGit(ctx, mirror, env, nil, "fetch", "-q", "--no-tags", "--filter=blob:none",
			upstream, "+"+ref+":refs/upstream/target"); err == nil {
			fetched = true
		}
		if !fetched {
			if _, err := b.runGit(ctx, mirror, env, nil, "fetch", "-q", "--no-tags",
				upstream, "+"+ref+":refs/upstream/target"); err != nil {
				return tip, &Denial{Code: CodeUpstreamError, Hint: "cannot read the upstream tip"}
			}
		}
		if got, err := b.runGit(ctx, mirror, nil, nil, "rev-parse", "--verify", "refs/upstream/target"); err == nil {
			tip = strings.TrimSpace(string(got))
		}
	}

	// git bundle verify semantics: the file's own hash must be intact and every
	// prerequisite must already exist here. Fail closed on both.
	verifyOut, verifyErr := b.runGit(ctx, mirror, nil, nil, "bundle", "verify", path)
	if verifyErr != nil {
		if tip != "" && looksLikeMissingPrereq(string(verifyOut)) {
			// The bundle builds on a commit that is not in the target ref's
			// history. A lane branching off main and bundling `main..fix/x`
			// lands here; resolve the prerequisites from the other upstream refs
			// before refusing.
			if _, err := b.runGit(ctx, mirror, env, nil, "fetch", "-q", "--no-tags", "--filter=blob:none",
				upstream, "+refs/heads/*:refs/upstream/heads/*"); err == nil {
				verifyOut, verifyErr = b.runGit(ctx, mirror, nil, nil, "bundle", "verify", path)
			} else if _, err := b.runGit(ctx, mirror, env, nil, "fetch", "-q", "--no-tags",
				upstream, "+refs/heads/*:refs/upstream/heads/*"); err == nil {
				verifyOut, verifyErr = b.runGit(ctx, mirror, nil, nil, "bundle", "verify", path)
			}
		}
		if verifyErr != nil {
			if looksLikeMissingPrereq(string(verifyOut)) {
				return tip, &Denial{Code: CodeBundleIncomplete, Scope: ref,
					Hint: "bundle prerequisites do not exist upstream"}
			}
			return tip, &Denial{Code: CodeBundleInvalid, Scope: ref,
				Hint: "bundle failed verification (corrupt or malformed)"}
		}
	}

	// Import the bundle's objects into the mirror, never into a ref that could
	// be pushed implicitly.
	if _, err := b.runGit(ctx, mirror, nil, nil, "fetch", "-q", "--no-tags", "--no-write-fetch-head",
		path, "+"+ref+":refs/cred/incoming"); err != nil {
		return tip, &Denial{Code: CodeBundleInvalid, Scope: ref, Hint: "bundle could not be imported"}
	}
	newTip, err := b.runGit(ctx, mirror, nil, nil, "rev-parse", "--verify", "refs/cred/incoming")
	if err != nil {
		return tip, &Denial{Code: CodeBundleInvalid, Scope: ref, Hint: "bundle head is not importable"}
	}
	newOID := strings.TrimSpace(string(newTip))
	// The header oid and the pack must agree. The header is not covered by the
	// pack checksum, so a tampered header line could otherwise ask for a
	// different commit than the one the pack actually carries.
	if !strings.EqualFold(newOID, headOID) {
		return tip, &Denial{Code: CodeBundleInvalid, Scope: ref,
			Hint: "bundle header and pack disagree about the head"}
	}

	// Fast-forward proof. A ref that does not exist yet can be created; an
	// existing ref may only move forward. This is what makes `--force`
	// impossible: the lane cannot even ask for it.
	if tip != "" && !strings.EqualFold(tip, newOID) {
		if _, err := b.runGit(ctx, mirror, nil, nil, "merge-base", "--is-ancestor", tip, newOID); err != nil {
			return tip, &Denial{Code: CodeNonFastForward, Scope: ref,
				Hint: "bundle head is not a fast-forward of the current upstream tip"}
		}
	}

	if ready != nil {
		if d := ready(tip, newOID); d != nil {
			return tip, d
		}
	}

	// Push exactly one ref, never forcibly, with no tags and no implicit
	// refspec. --atomic is moot for one ref but keeps the intent explicit.
	if _, err := b.runGit(ctx, mirror, env, nil, "push", "--porcelain", "--no-force", "--no-follow-tags",
		"--atomic", upstream, "refs/cred/incoming:"+ref); err != nil {
		return tip, &Denial{Code: CodeUpstreamError, Scope: ref, Hint: "upstream refused the push"}
	}

	// Confirm the upstream head. A hook or a racing writer must not be able to
	// make this plane report a success it did not achieve.
	after, d := b.remoteHead(ctx, mirror, env, upstream, ref)
	if d != nil {
		return tip, d
	}
	if !strings.EqualFold(after, newOID) {
		return tip, &Denial{Code: CodeUpstreamError, Scope: ref,
			Hint: "upstream head does not match the pushed bundle head"}
	}
	return tip, nil
}

// deleteRef is the trusted half of a bundle-plane deletion: it mirrors the
// relay's merged-source-branch policy on this plane, where a bundle payload
// cannot express a delete at all.
//
// Gates, in order, all fail-closed before upstream is touched:
//   - protected refs and refs outside the fix/feat source
//     namespaces are refused as delete-denied (capability scope has already
//     been judged by Authorize in ServeHTTP);
//   - the source ref must exist upstream, and beta must exist;
//   - a non-zero X-Cred-Expect must equal the live source tip
//     (CodeStaleBase otherwise); a zero expect asserts the ref is absent,
//     which contradicts a deletion and is likewise stale-base;
//   - the live source tip must be an ancestor of the live beta tip,
//     proven with merge-base in a mirror holding both commit graphs
//     (delete-denied when disproven or when the graph cannot be read).
//
// Only then is the audit allow-row written and exactly one non-forced
// refspec deletion pushed upstream; the ref's absence is re-read with
// ls-remote before success is reported.
func (b *BundlePush) deleteRef(ctx context.Context, entry Entry, repo, ref, expect, dir string, ready func(old, new string) *Denial) (string, *Denial) {
	if b.gitBin == "" {
		return "", &Denial{Code: CodeUpstreamError, Hint: "git binary unavailable"}
	}
	if protectedDelete(ref) || !deletableSourceRef(ref) {
		return "", &Denial{Code: CodeDeleteDenied, Scope: ref,
			Hint: "ref deletion is limited to merged fix/feat source branches; protected refs are never deletable"}
	}
	secret, err := entry.Secret()
	if err != nil {
		return "", &Denial{Code: CodeUpstreamError, Hint: "upstream credential unavailable"}
	}
	user := entry.Username
	if user == "" {
		user = "x-access-token"
	}
	basic := base64.StdEncoding.EncodeToString([]byte(user + ":" + secret))
	env := append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=http.extraHeader",
		"GIT_CONFIG_VALUE_0=Authorization: Basic "+basic,
	)
	upstream := strings.TrimSuffix(entry.Upstream, "/") + "/" + repo

	mirror := filepath.Join(dir, "mirror.git")
	if _, err := b.runGit(ctx, dir, nil, nil, "init", "--bare", "-q", mirror); err != nil {
		return "", &Denial{Code: CodeUpstreamError, Hint: "cannot init the verification mirror"}
	}

	tip, d := b.remoteHead(ctx, mirror, env, upstream, ref)
	if d != nil {
		return "", d
	}
	if tip == "" {
		return "", &Denial{Code: CodeDeleteDenied, Scope: ref,
			Hint: "source branch is not present upstream; cannot prove it is merged into beta"}
	}
	if expect != "" {
		if isZeroOID(expect) {
			return tip, &Denial{Code: CodeStaleBase, Scope: ref,
				Hint: "ref exists upstream; " + bundleHeaderExpect + "=zero asserts it is absent"}
		}
		if !strings.EqualFold(expect, tip) {
			return tip, &Denial{Code: CodeStaleBase, Scope: ref,
				Hint: "upstream tip moved past the expected base"}
		}
	}
	betaTip, d := b.remoteHead(ctx, mirror, env, upstream, MergeRefBeta)
	if d != nil {
		return tip, d
	}
	if betaTip == "" {
		return tip, &Denial{Code: CodeDeleteDenied, Scope: ref,
			Hint: "beta ref is missing upstream; cannot prove source branch is merged"}
	}

	// Commit graphs only: every filter variant carries the full ancestor
	// commit graph merge-base needs; fall back to a plain fetch when the
	// upstream does not implement filters.
	for _, fr := range [][2]string{{ref, "refs/upstream/source"}, {MergeRefBeta, "refs/upstream/beta"}} {
		fetched := false
		for _, filter := range []string{"--filter=tree:0", "--filter=blob:none"} {
			if _, err := b.runGit(ctx, mirror, env, nil, "fetch", "-q", "--no-tags", filter,
				upstream, "+"+fr[0]+":"+fr[1]); err == nil {
				fetched = true
				break
			}
		}
		if !fetched {
			if _, err := b.runGit(ctx, mirror, env, nil, "fetch", "-q", "--no-tags",
				upstream, "+"+fr[0]+":"+fr[1]); err != nil {
				return tip, &Denial{Code: CodeDeleteDenied, Scope: ref,
					Hint: "source branch merge into beta cannot be verified; refusing the delete"}
			}
		}
	}
	if _, err := b.runGit(ctx, mirror, nil, nil, "merge-base", "--is-ancestor", tip, betaTip); err != nil {
		return tip, &Denial{Code: CodeDeleteDenied, Scope: ref,
			Hint: "source branch is not merged into beta; refusing the delete"}
	}

	if ready != nil {
		if d := ready(tip, zeroOIDFor(tip)); d != nil {
			return tip, d
		}
	}
	if _, err := b.runGit(ctx, mirror, env, nil, "push", "--porcelain", "--no-force", "--no-follow-tags",
		upstream, ":"+ref); err != nil {
		return tip, &Denial{Code: CodeUpstreamError, Scope: ref, Hint: "upstream refused the delete"}
	}
	after, d := b.remoteHead(ctx, mirror, env, upstream, ref)
	if d != nil {
		return tip, d
	}
	if after != "" {
		return tip, &Denial{Code: CodeUpstreamError, Scope: ref,
			Hint: "upstream ref still present after the delete"}
	}
	return tip, nil
}

// zeroOIDFor renders the all-zero object id at the same width as oid
// (40 for SHA-1 repositories, 64 for SHA-256).
func zeroOIDFor(oid string) string {
	if len(oid) == 64 {
		return strings.Repeat("0", 64)
	}
	return strings.Repeat("0", 40)
}

// remoteHead reads one branch head with ls-remote. An absent ref yields "".
func (b *BundlePush) remoteHead(ctx context.Context, dir string, env []string, upstream, ref string) (string, *Denial) {
	out, err := b.runGit(ctx, dir, env, nil, "ls-remote", "--heads", upstream, ref)
	if err != nil {
		return "", &Denial{Code: CodeUpstreamError, Hint: "cannot read the upstream refs"}
	}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[1] == ref {
			return fields[0], nil
		}
	}
	return "", nil
}

// looksLikeMissingPrereq recognises git's wording for a prerequisite the local
// repository does not have.
func looksLikeMissingPrereq(out string) bool {
	s := strings.ToLower(out)
	return strings.Contains(s, "prerequisite") || strings.Contains(s, "need ")
}

func (b *BundlePush) runGit(ctx context.Context, dir string, env []string, stdin io.Reader, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, b.gitBin, args...)
	cmd.Dir = dir
	if env != nil {
		cmd.Env = env
	} else {
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=")
	}
	if stdin != nil {
		cmd.Stdin = stdin
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return append(stdout.Bytes(), stderr.Bytes()...), fmt.Errorf("git %s: %w", args[0], err)
	}
	return stdout.Bytes(), nil
}

// auditAllow writes the allow row before the upstream push: a use we cannot
// account for must not happen. The row carries coordinates and object ids only
// — never a credential, never bundle content.
func (b *BundlePush) auditAllow(cap *Capability, entry, repo, ref string, size int64, old, new string) *Denial {
	ev := eventFor(cap)
	ev.Event = "use.bundle"
	ev.Entry = entry
	ev.Op = OpPush
	ev.Scope = ref
	ev.Repo = repo
	ev.Ref = ref
	ev.Decision = "allow"
	ev.Result = "ok"
	ev.Detail = fmt.Sprintf("repo=%s old=%s new=%s bytes=%d", repo, shortOID(old), shortOID(new), size)
	if err := b.audit.Write(ev); err != nil {
		return &Denial{Code: CodeAuditDown, Entry: entry, Op: OpPush,
			Hint: "audit log unavailable; refusing the request"}
	}
	return nil
}

func (b *BundlePush) deny(w http.ResponseWriter, cap *Capability, d *Denial, r *http.Request) {
	ev := eventFor(cap)
	ev.Event = "deny"
	ev.Entry = d.Entry
	ev.Op = d.Op
	ev.Scope = d.Scope
	if d.Op == OpPush {
		ev.Ref = d.Scope
	}
	ev.Decision = "deny"
	ev.Result = "denied"
	ev.Code = string(d.Code)
	ev.Detail = "plane=bundle method=" + r.Method + " path=" + r.URL.Path
	_ = b.audit.Write(ev)
	writeDenial(w, statusFor(d.Code), d)
}

// shortOID renders an object id for an audit row without implying it is a
// secret; an absent ref is the literal "none".
func shortOID(oid string) string {
	if strings.TrimSpace(oid) == "" {
		return "none"
	}
	if len(oid) > 12 {
		return oid[:12]
	}
	return oid
}
