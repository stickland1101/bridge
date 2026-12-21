# Cred broker merge capability (2026-12-15)

## Scope

Adds a narrow, explicitly declared integration write grant so merge lanes can
fast-forward `beta` (or the okx integration ref `crawl/full-20261126`) without
weakening the normal lane policy.

### Grant forms

- Explicit new form: `"merge_ref": "refs/heads/beta"` or
  `"merge_ref": "refs/heads/crawl/full-20261126"`.
- Legacy form retained for compatibility: `allow_integration: true` with exactly
  one of those refs named as an exact entry in `ref_allow`.
- Both forms require a `push` operation and an exact repository binding
  (`owner/repo`, no wildcard). The target set is closed; `main` and `master` can
  never be merge targets. The grant is off unless the dispatcher/lease spec
  explicitly declares it.
- Existing `ref_allow` scope (`fix/*`, `crawl/*`, `investigate/*`, ...) is
  unchanged. A merge grant adds only its bound integration ref; unbound refs are
  still `scope-exceeded`.
- Lease derivation can inherit a merge target only when the parent lease has the
  same target; the target cannot be widened or switched. Revocation, expiry,
  TTL/renew ceilings, lane/lease bindings and keystore entry policy ceilings are
  unchanged and still enforced. The keystore entry's `refs` policy must cover
  the merge target before a merge grant can be issued.
- Force and all ref deletion remain denied on every plane. `ref_deny` still wins
  over a merge grant.

### Deletion decision

Optional `fix/*` deletion was intentionally omitted. The relay's receive-pack
handler refuses every delete command before any server-side ancestry proof
(`delete-denied`), and deleting merged topic branches is not required to unblock
the merge pipeline. This keeps the delete plane fail-closed with no new path.

Operational follow-up (2026-12-16): merge lanes must still delete the source
branch after the merge lands and verify absence with `ls-remote` (protected
`main`/`master`/`beta`/`backup*`/`live*` excluded). Because normal lane
capabilities cannot delete refs, a `delete-denied` / `protected-ref` / 403
result is reported as pending cleanup rather than bypassed with force or a
policy relaxation. See `docs/merge-branch-cleanup-20261216.md` and
`bridge branch cleanup` (`internal/branchcleanup`).

### Audit

`cap.issue`, `cap.bootstrap`, `cap.derive`, `cap.renew` and `use.git` rows now
carry `grant_type` (`merge` / `standard`) and `target_ref` (the bound integration
ref for merge operations, or the pushed ref for git use). Both fields pass
through the existing audit sanitizer; plaintext tokens and upstream secrets are
never written.

## Conflict surface with in-flight 5162 (`cred-helper-remote-rewrite`)

Only the policy/derive files needed for the capability change were touched:

- `internal/credbroker/{capability,store,keystore,dispatch,leasebootstrap,gitrelay,audit,server}.go`
- matching broker tests under `internal/credbroker/`

No helper/remote-rewrite files were changed: `internal/credtools/*`,
`cmd/acp-remote/cred_dispatch.go` and helper/bootstrap scripts remain untouched.
The closest semantic overlap is declaration/derive validation in
`dispatch.go` and `leasebootstrap.go`; those changes are limited to merge-grant
validation, narrowing and audit coordinates.
