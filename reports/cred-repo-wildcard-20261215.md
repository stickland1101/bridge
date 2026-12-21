# Cred broker repo binding wildcard fix (lane 1248)

- Lane: `1248` (`cred-repo-wildcard-1248`)
- Branch: `fix/cred-repo-wildcard-20261215` (based on `beta` `dba1e135797274f6afe69a2a63db2ce0bea053d1`)
- Marker: `CRED-REPO-WILDCARD-DONE`

## Root cause

The production lease declaration binds the capability to `stickland1101/*.git`.
The data plane returned:

```json
{"code":"repo-not-allowed","entry":"git/github","hint":"capability is bound to a different repository","op":"fetch","scope":"stickland1101/bridge.git"}
```

for a fetch of `stickland1101/bridge.git`. Derive succeeded because the wildcard
was carried into the capability unchanged, but `Capability.AuthorizeOp` at
`internal/credbroker/capability.go:346` compared the request repo to `c.Repo`
with `strings.EqualFold(repo, c.Repo)` (literal equality). The keystore's
`matchAnyRepo` matcher was only used for the separate entry-policy check, never
for the capability's own repo binding.

## Fix

- Added shared repo binding parser/validator (`validateRepoBinding`) and matcher
  (`matchRepoBinding`) in `internal/credbroker/capability.go`.
- `Capability.AuthorizeOp` now calls `matchRepoBinding(c.Repo, repo)` instead of
  literal equality.
- Repo binding validation is applied consistently on the issue/bootstrap paths:
  - `Store.Issue` (for git capabilities with a repo binding), which also covers
    derived capabilities inherited from their parent lease;
  - `DispatchSpec.validate` (`cred-dispatch`);
  - `LeaseSpec.Validate` (`cred-lease`), replacing the old traversal-only check.
- Lease derivation still inherits `parent.Repo` unchanged; it does not accept a
  replacement repo and cannot widen the binding.

## Repo binding semantics

- Form: exactly `owner/repo` with two non-empty `/`-separated segments.
- Case-insensitive (`EqualFold`-equivalent) owner comparison.
- Optional `.git` suffix is ignored on both the capability binding and the
  concrete request repo (matching the existing keystore `matchAnyRepo` convention).
- Owner segment is literal: wildcards are not allowed in the owner.
- `*` is allowed only in the repo segment and matches any run of characters
  within that segment (for example `stickland1101/*.git` matches
  `stickland1101/bridge.git` and `stickland1101/other.git`). `?` is not a repo
  wildcard and is rejected.
- A concrete request repo must not contain wildcards.

### Rejected out-of-bounds bindings

Examples covered by tests (rejected by validation and/or never match):

- `*/*`, `*/*.git` (owner wildcard)
- `../repo.git`, `owner/../repo.git` (traversal)
- `/owner/repo.git`, `owner/`, `owner//repo.git`, `owner` (empty/missing segments)
- `owner/repo/extra`, `owner/*/*.git` (extra segments)
- `owner/re?o.git`, `owner\repo.git`, `owner/re po.git`, `owner/.git` (invalid characters/empty name)

## Tests

Added tests for wildcard match, sibling/case/`.git` semantics, owner mismatch,
extra/empty/traversal segments, concrete binding regression, validation across
store/dispatch/lease, and wildcard inheritance through lease derive.

Commands run (Go 1.27 toolchain selected by module via `/usr/local/go/bin/go`):

```text
/usr/local/go/bin/go test ./internal/credbroker -run 'TestAuthorizeWildcardRepoBinding|TestRepoBindingValidationRejectsOutOfBounds|TestLeaseSpecValidation|TestDispatchDeclarationRestrictions|TestLeaseDeriveInheritsWildcardRepoBinding' -count=1 -v
# PASS

/usr/local/go/bin/go test ./internal/credbroker/... -count=1
ok  github.com/stickland1101/bridge/internal/credbroker  11.100s
```

No credential values were read or printed. No production declaration, lease
configuration, or real branch was modified/deleted; this branch is push-only
and not merged/deployed.
