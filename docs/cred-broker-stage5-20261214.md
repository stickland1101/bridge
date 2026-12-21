# cred-broker Stage5 — delegated bundle push ("bundle 代推") (20261214)

Lane branch: `fix/cred-broker-stage5-20261214`
Baseline: `origin/beta` @ `3007c6ffc92abd06b10dc87db86f6be3e6b86f8f` (branch cut from it, push only,
no merge to `beta`).

Stage5 lets a lane that holds **no git credential at all** land a branch. The lane exports a git
bundle, posts the bytes plus its capability token to the broker, and the broker — the only party
that ever sees the upstream credential — verifies the capability, verifies the bundle, proves on
the trusted side that the update is a fast-forward, and performs the push itself.

Motivation: Kaggle/Colab-style leases cannot be trusted with a long-lived PAT, and they cannot go
through the smart-HTTP relay either (relaying `git-receive-pack` still requires the lane to hold
something pushable for the whole session). A bundle is a single, bounded, offline artifact; the
capability can expire in minutes and the credential never leaves the broker.

Everything here is additive. With `bundle_push` absent or `false` the broker behaves exactly as it
did in Stage4: the route is not mounted, so `/v1/bundle/...` falls through to the existing
catch-all 404 and is audited as `route-not-found`.

---

## 1. What was added

| Piece | File | Summary |
| --- | --- | --- |
| Bundle plane | `internal/credbroker/bundle.go` (new, 585 lines) | `POST /v1/bundle/<entry>/<owner>/<repo>.git`, capability gate, bundle verification, fast-forward proof, delegated push |
| Denial codes | `internal/credbroker/capability.go` | `bundle-invalid`, `bundle-too-large`, `bundle-incomplete`, `stale-base`, `upstream-error` |
| HTTP status mapping | `internal/credbroker/gitrelay.go` | `statusFor`: 400 / 413 / 409 / 502 for the new codes |
| Config | `internal/credbroker/config.go` | `bundle_push` (default **false**), `bundle_max_bytes` (default 32 MiB, hard ceiling 256 MiB) |
| Wiring | `internal/credbroker/server.go` | `Server.Bundle`, `EnableBundlePush`, route mounted only when enabled |
| Entry point | `cmd/cred-broker/main.go` | enables the plane only when `bundle_push` is true |
| Config example | `deploy/cred-broker.example.json` | `"bundle_push": false`, `"bundle_max_bytes": 33554432` |
| Backtest | `internal/credbroker/bundle_test.go` (new, 940 lines, 16 tests) | unit + integration over real git and a CGI smart-HTTP upstream |

No existing lane credential path changed: Stage1 git relay, Stage2 AI relay and Stage3 API relay are
byte-for-byte untouched apart from the added `statusFor` cases and the mount conditional.

## 2. Wire protocol

```
POST /v1/bundle/<entry>/<owner>/<repo>.git
Authorization: Bearer <cbt_ capability>
X-Cred-Ref:    refs/heads/fix/whatever      # required, must be refs/heads/*
X-Cred-Lane:   <lane id the capability is bound to>   # required, must match
X-Cred-Expect: <oid> | 40 zeros             # optional compare-and-swap base
X-Cred-Delete: <anything but "false">       # always refused, named explicitly
Content-Type:  application/x-git-bundle
<raw bundle bytes, <= bundle_max_bytes>
```

Success:

```json
{ "ok": true, "entry": "git/mock", "repo": "owner/demo.git",
  "ref": "refs/heads/fix/x", "old": "<tip before, \"\" if new>",
  "new": "<bundle head>", "bytes": 298 }
```

Refusals use the same `{"code","entry","op","scope","hint"}` shape as the other planes:

| code | HTTP | when |
| --- | --- | --- |
| `token-missing` / `token-invalid` / `token-expired` / `token-revoked` | 401 | capability unknown, elapsed or revoked |
| `lane-mismatch` | 403 | capability is lane-bound and the header/lane disagree, or the capability has no lane |
| `protected-ref` | 403 | `main` / `beta` / any protected ref |
| `op-not-authorized` / `entry-not-authorized` / `repo-not-allowed` / `scope-exceeded` | 403 | grant does not cover entry/repo/ref, or entry is not a git entry |
| `delete-denied` | 403 | `X-Cred-Delete` present |
| `bad-request` | 400 | not POST, missing/invalid `X-Cred-Ref`, malformed `X-Cred-Expect`, unreadable body |
| `bundle-invalid` | 400 | bad checksum, unparseable header, not exactly one head, head ref ≠ `X-Cred-Ref`, header oid ≠ imported commit, import failure |
| `bundle-incomplete` | 400 | prerequisites absent from the upstream |
| `bundle-too-large` | 413 | body above `bundle_max_bytes` (counted on bytes actually received) |
| `stale-base` | 409 | `X-Cred-Expect` does not match the current upstream tip |
| `non-fast-forward` | 403 | ancestry proof failed on the trusted side |
| `audit-unavailable` / `upstream-error` | 502 | audit write failed (push not attempted) / upstream ls-remote or push failed |

## 3. Trust flow

1. **Route** — longest configured entry prefix wins (entry names may be escaped or multi-segment);
   the remaining path must match `owner/repo.git` and the entry's `repo` pattern; the entry kind
   must be `git`.
2. **Capability** — one `Store.Authorize(token, entry, repo, push, ref)` call, the same gate the
   smart-HTTP plane uses, so the two planes cannot disagree. It covers token validity, entry, repo,
   operation, `ref_allow`/`ref_deny`, protected refs, expiry and revocation. The capability must be
   a git capability and must carry a non-empty lane; the request must present the same lane
   (case-insensitive). Lane-less capabilities are refused on this plane.
3. **Body** — streamed into a `0600` file inside a throwaway `0700` temp dir, with the limit applied
   to the bytes that actually arrived. Empty body refused.
4. **Integrity** — the bundle's own trailer is re-hashed here (see §4), then `git bundle list-heads`
   must report exactly one head, `refs/heads/*`, valid non-zero oid, equal to `X-Cred-Ref`.
5. **Verification mirror** — a throwaway bare repo: `ls-remote --heads` for the tip, `X-Cred-Expect`
   compare-and-swap, fetch the target ref (`--filter=blob:none`, full-fetch fallback) so
   prerequisites resolve, then `git bundle verify` with a missing-prerequisite recovery that fetches
   the other heads once. Missing prerequisite ⇒ `bundle-incomplete`; anything else ⇒ `bundle-invalid`.
6. **Import + ancestry** — the bundle is fetched into `refs/cred/incoming` (never a ref that could be
   pushed implicitly), the imported commit must equal the header oid, and `merge-base --is-ancestor
   <tip> <new>` must hold (an absent ref may be created). Force is not expressible.
7. **Audit, then push** — the allow row is written **before** the upstream is touched (same ordering
   as the smart-HTTP plane); the push is `--porcelain --no-force --no-follow-tags --atomic`, a single
   explicit refspec. The remote head is re-read afterwards and must equal the pushed oid, so a hook
   or a racing writer cannot make the plane report a success it did not achieve.

The audit row (`use.bundle`) carries entry, repo, ref, decision, token id, trace/session/lane and
`old`/`new` short oids plus the bundle size — no bundle content, no credential. Denials are audited
with `event=deny`, the code and the route, no body.

## 4. The integrity gap that the backtest found

`git bundle verify` answers one question: are the prerequisites present and are the advertised refs
sane. It does **not** re-hash the pack, and `git fetch <bundle>` skips objects it already has. During
the live demo a bundle tampered one byte in the middle — a different file, same objects — was
therefore accepted as a no-op replay: `bundle verify` passed and the fetch imported nothing.

The fix is in `bundleChecksumOK`: a v2/v3 bundle ends with the *pack's* object-format checksum (the
SHA-1 the earlier experiment confirmed: `sha1(raw[packStart:-20]) == raw[-20:]`, SHA-256 is handled
the same way). The plane hashes the pack itself, right after storing the body, so a corrupt or
tampered bundle is refused independently of what the mirror already contains. The header is not
covered by that checksum, so the plane additionally requires the header oid to equal the imported
commit and the header ref to equal `X-Cred-Ref`; a tampered header is caught there
(`bundle-invalid`, test `TestBundlePushRejectsBadBundles/header-oid`).

Belt and braces: even if a bundle got past both, the ancestry proof and the explicit non-forced
refspec remain.

## 5. Off by default

* `Config.BundlePush` defaults to `false`; `NewServer` never enables the plane.
* `main.go` calls `srv.EnableBundlePush` only when the config says so.
* `DataHandler` mounts `/v1/bundle/` only when `srv.Bundle != nil`; otherwise the existing catch-all
  answers 404 and audits `route-not-found`.
* `bundle_max_bytes` is rejected when negative or above `HardBundleMaxBytes` (256 MiB); when enabled
  and zero it becomes 32 MiB. The ceiling cannot be lifted from config.

`TestBundlePushOffByDefault` proves the zero-regression claim: with a server built exactly like
production (no `EnableBundlePush`), a valid capability and a valid bundle still get 404, nothing is
pushed, and the audit shows `route-not-found`. `deploy/cred-broker.example.json` ships the plane
disabled.

## 6. Backtest

Environment: lease host `63f6b3cca5a8`, isolated tree `/work/bridge-cred-stage5/repo` at
`origin/beta` @ `3007c6f`, Go 1.27.0 via `GOTOOLCHAIN=auto` (module requires 1.27), GOCACHE/GOPATH
and logs under `/tmp/lane-cred-stage5/`. Upstream for the demo is a local bare repo behind
`git-http-backend` on `127.0.0.1:18899`; the "credential" is a random placeholder written to a
`0600` file — no real credential was read at any point.

### 6.1 Automated

| Check | Command | Result |
| --- | --- | --- |
| Build | `go build ./...` | ok |
| Vet | `go vet ./...` | ok (no findings) |
| Full suite | `go test ./...` | 50 packages ok, 0 failures |
| Race, package | `go test -race ./internal/credbroker/ -count=1` | ok |
| Flake isolation | `go test ./internal/credbroker/ -run TestBundle -count=3 -shuffle=on` | ok |
| Race + shuffle | `go test -race ./internal/credbroker/ -run TestBundle -count=2 -shuffle=on` | ok |
| Baseline (no Stage5) | `origin/beta` worktree: `go build ./...`, `go test ./internal/credbroker/` | ok — so the branch adds, it does not repair |

16 tests in `bundle_test.go`:

* policy/unit — `TestBundlePushOffByDefault`, `TestConfigBundlePushDefaults`,
  `TestBundlePolicyDenials` (15 subcases: no token, forged token, protected `main`/`beta`, outside
  `ref_allow`, non-branch ref, wrong lane, no lane header, delete attempt, bad `X-Cred-Expect`,
  over limit, empty body, wrong repo, AI-kind capability, lane-less capability — each asserts the
  upstream refs are unchanged), `TestBundleExpiredAndRevoked`, `TestBundleWithoutGitBinary`,
  `TestBundlePushUnknownEntry`, `TestBundlePushTraversalRepo`;
* bundle content — `TestBundleChecksumTrailer` (real bundle passes; every pack byte flip, truncation
  and empty input fail), `TestBundlePushRejectsBadBundles` (`corrupt`, `truncated`, `multi-ref`,
  `ref-mismatch`, `not-a-bundle`, `header-oid`), `TestBundlePushOversized`;
* end-to-end over real git + a CGI smart-HTTP upstream — `TestBundlePushAccepted`,
  `TestBundlePushFastForward` (including an idempotent replay), `TestBundlePushNonFastForward`
  (amended commit), `TestBundlePushStaleBase`, `TestBundlePushCorruptAfterApply` (the §4 regression),
  `TestBundlePushLaneHoldsNoSecret` (audit file `0600`, state dir `0700`, no secret or token
  substring anywhere).

### 6.2 Live demo (`/tmp/lane-cred-stage5/demo.sh`, log `/tmp/lane-cred-stage5/logs/demo.log`)

A real `cred-broker` binary, a real bare upstream, a real capability from the admin unix socket, and
a lane whose `HOME` has no `.git-credentials`, no credential helper, no remote URL and no copy of the
upstream secret. It creates a root commit, bundles `refs/heads/fix/stage5-demo` (298 bytes) and posts
it.

| Step | Result |
| --- | --- |
| legal `fix/*` push | `200`, `old=""` → `new=84a954b1…`, upstream head equals the bundle head |
| `refs/heads/main` | `403 protected-ref` |
| `refs/heads/beta` | `403 protected-ref` |
| bundle head ≠ `X-Cred-Ref` | `400 bundle-invalid` |
| `X-Cred-Expect: 000…` on an existing ref | `409 stale-base` |
| `X-Cred-Delete: true` | `403 delete-denied` |
| wrong `X-Cred-Lane` | `403 lane-mismatch` |
| one byte flipped in the bundle | `400 bundle-invalid` (`checksum mismatch`) |
| 34 MB bundle (limit 32 MiB) | `413 bundle-too-large` |
| rewritten history (non-FF) | `403 non-fast-forward` |
| forged token | `401 token-missing` |
| expired capability | `401 token-expired` |
| revoked capability | `401 token-revoked` |

After all of that the upstream ref list is exactly the seed (`refs/heads/main`) plus
`refs/heads/fix/stage5-demo`; no other ref was created, moved or deleted. Audit log: `16` rows,
`0600`, contains `use.bundle` with `old`/`new`/`bytes`, contains neither the placeholder secret nor
anything matching a credential or token shape (checked three ways: substring of the secret, the
token regex, and a scan of the lane tree for `ghp_`/`github_pat_` shaped strings).

## 7. Residual risks and the next step

* **Bundle size/duration** — the upload is bounded (32 MiB default) and buffered to a `0600` temp
  file on the broker. A per-lane rate limit is still missing; a compromised lane can burn broker
  disk/IO at the configured ceiling. Mitigation today: the plane is opt-in per broker and the
  capability is short-lived.
* **Header is outside the pack checksum** — mitigated by cross-checking header ref/oid against the
  requested ref and the imported commit (§4). A future git version that adds a bundle-level hash
  should be adopted when available.
* **Audit before push** — as on the smart-HTTP plane, the allow row precedes the upstream call, so a
  crash between the two can leave an `allow` row for a push that did not happen. The reverse (push
  not accounted for) is impossible.
* **Prerequisite fetch breadth** — when a bundle's prerequisites are not in the target ref's
  history, the mirror fetches all heads once (`refs/heads/*`). That is a read-only operation on the
  trusted side and cannot move a ref; it does mean the broker reads more of the repo than the target
  branch.

**Next step (unblocks deleting the static lane PAT):** Stage5 covers the git half of the
credential-less lane. Before the static PAT can be removed from the lane image, two things still
need to land: (a) a lease-scoped capability issuer wired into the lease bootstrap (today the demo
mints from the admin socket), and (b) the same bundle path exercised from a real Kaggle/Colab
notebook against the mock upstream, with the PAT removed from that image. Until both exist, the
plane stays opt-in and the existing lane credential path remains the default — as required here.

## 8. Files

```
internal/credbroker/bundle.go          new
internal/credbroker/bundle_test.go     new
internal/credbroker/capability.go      +5 denial codes
internal/credbroker/gitrelay.go        statusFor: bundle codes
internal/credbroker/config.go          BundlePush, BundleMaxBytes + validation
internal/credbroker/server.go          Bundle field, EnableBundlePush, conditional mount
cmd/cred-broker/main.go                opt-in enable
deploy/cred-broker.example.json        disabled sample keys
docs/cred-broker-stage5-20261214.md    this document
```
