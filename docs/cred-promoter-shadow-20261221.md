# Trusted credential promoter (shadow first) — 2026-12-21

Task: `fix/cred-promoter-shadow-20261221` / marker `CRED-PROMOTER-SHADOW-DONE`.

## Placement and reuse

The promoter is **broker-internal trusted logic**, not a second service and not a
second credential pathway. It is mounted only when `promoter` is present in the
broker JSON config (`Config.Validate` validates it; `cmd/cred-broker` calls
`srv.EnablePromoter` at startup). With no `promoter` block, all
`/v1/promoter/*` routes are unregistered and behavior is unchanged.

Reused broker code:

| Reused component | Used for |
| --- | --- |
| `Server.AdminHandler()` unix socket (0600) | Only promoter transport; routes are absent from `DataHandler()` |
| `Config.Entry` + `Entry.Secret()` (`token_env` / `token_file` / keystore `key_ref`) | Existing configured git entry credential; no caller credential accepted, no second credential pathway, secret never returned/logged |
| `GitRelay` git/upstream helpers (`remoteTip`, OID fetch, ancestry `cat-file --batch` walk, push timeout) | Fetch/ancestry/FF proof and upstream push using the same relay mechanisms |
| `AuditLog` + `Event` (and secret-redaction via `AddSecret`) | Existing broker audit trail (`promote` / `promote.drill` events; shadow detail says `would fast-forward to <sha>`) |
| `Store.clock()` | Injectable clock for PASS expiry and audit timestamps |
| `modernc.org/sqlite` (already in `go.mod`) | Broker-local promoter audit SQLite DB and read-only `check_runs` lookup |

Created files:

- `internal/credbroker/promoter.go` — config validation, promoter core, probe,
  FF drill, audit SQLite table and admin handlers.
- `internal/credbroker/promoter_test.go` — fail-first fixture suite.
- `scripts/acceptance-cred-promoter-shadow-20261221.sh` — real broker process
  smoke over the admin unix socket.
- `docs/cred-promoter-shadow-20261221.md` — this document.

Modified existing files (small additive edits only):

- `internal/credbroker/config.go` — `Config.Promoter *PromoterConfig` and
  validation hook.
- `internal/credbroker/server.go` — `Server.Promoter`,
  `Server.EnablePromoter`, and admin-only route registration.
- `cmd/cred-broker/main.go` — enable promoter from config at startup.

## Trust boundary and inputs

Promoter inputs are **only**:

1. Admin-socket JSON request (`repo`, `target_sha`, optional `real_push` bool).
2. Broker configured entry credential (resolved internally by `Entry.Secret()`).
3. Check ledger PASS rows (SQLite `check_runs`/`check_cases`, or documented
   registry-file fallback when the 7476 table is not deployed).

There is no lane, capability, token, or caller-supplied credential input:

- Requests carrying `lane`/`capability` or other unknown JSON fields get
  `400 bad-request` (`DisallowUnknownFields`).
- Requests with `Authorization` or `X-Capability` headers (for example a lane
  `cbt_` capability token) get `403 lane-capability-not-accepted`.
- `/v1/promoter/*` is never registered on the TCP data plane (404 there).
- Lane capability policy is not relaxed.

## Promotion rules

`POST /v1/promoter/promote`:

1. Full 40-hex `target_sha` required; repo must be `owner/repo.git`.
2. `target_sha` must equal upstream `beta` head or be proven an ancestor of
   upstream `beta` (`not-ancestor-of-beta` otherwise).
3. Fast-forward only: upstream `main` must be an ancestor of `target_sha`
   (`non-fast-forward` otherwise). `main == target_sha` is an idempotent
   `result:"idempotent"`, `pushed:false`.
4. Latest PASS ledger row for `(repo, target_sha)` required:
   - missing → `untested-sha`
   - latest row not `PASS` (or any `FAIL`/`UNKNOWN` case in the run) → `not-pass`
   - expiry source is `check_runs.finished_at_ms` (PASS completion time) +
     `promoter.pass_max_age_seconds` (default 21600s = 6h); stale →
     `expired-pass`
5. Shadow is the default: returns `mode:"shadow"`,
   `result:"would-fast-forward"`, `would_fast_forward_to`, `pushed:false`, and
   never pushes upstream. It records `would-fast-forward` in the promoter audit
   DB and the broker audit log detail `would fast-forward to <sha>`.
6. Real push requires **both** explicit switches:
   - config `promoter.real_push: true`, otherwise `real-push-disabled`;
   - repo listed in `promoter.real_push_repos`, otherwise
     `repo-not-allowlisted`.
   Then it pushes the exact temp-mirror target ref to `refs/heads/main`,
   verifies upstream `main` equals target, records `mode:"real"`,
   `result:"fast-forwarded"`, `pushed:true`, and refreshes audit to the final
   result. Push failure records `push-failed`; no force option exists.
7. Audit rows store time, repo, old/new SHA, PASS row ref
   (`check_runs:<run_id>` or `registry:<run_id>`), mode (`shadow`/`real`),
   result, and reason. Query via `GET /v1/promoter/audit?repo=owner/repo.git`
   (also persisted at `promoter.audit_db`, default
   `<state_dir>/promoter-audit.db`).

### Check ledger compatibility / fallback

The 7476 `check_runs` schema (`schemaV14` on
`fix/check-tracking-db-20261221`) is not merged into this lane's beta base.
The lookup reads the 7476 columns `run_id`, `repo`, `head_sha`, `started_at_ms`,
`finished_at_ms`, `conclusion` (and `check_cases.conclusion` for FAIL/UNKNOWN
cases), selecting the latest run by `started_at_ms`/`finished_at_ms`/`run_id`.
If the DB file/table is absent, it falls back to the configured JSONL registry
(`promoter.check_registry_file`) with fields `run_id`, `repo`, `head_sha`,
`suite`, `started_at_ms`, `finished_at_ms`, `conclusion`, `source_ref`.
This fallback is shadow-compatible: when 7476 lands, the SQLite table is
preferred automatically and the fallback remains opt-in. Watch schema version
renumbering against in-flight 7465/7455.

## Admin probe and FF drill

`GET|POST /v1/promoter/probe?repo=owner/repo.git` (read-only against GitHub;
fake API used in tests/smoke):

- Calls only `GET /repos/<owner>/<repo>/branches/main` and
  `GET /repos/<owner>/<repo>` with the broker's existing git entry token.
- Returns `read_only:true`, `main_branch_protected: yes|no|unknown`,
  `pat_kind: classic|fine_grained|unknown` (format classification only, never
  the value), `pat_permissions` shape (`contents_write` /
  `pull_requests_write`, `granted|denied|unknown`), and `ff_drill_guard`
  (`main_rejected:true`, `beta_rejected:true`).
- Fine-grained PAT permissions and branch-protection rules requiring admin
  scopes may be `unknown`; absence of scope headers is reported as unknown, not
  guessed.

`POST /v1/promoter/probe/ff` (`repo`, `drill_ref`, `target_sha`) proves the
fast-forward push path on a disposable test branch only. Code-level guard
rejects `main`/`beta` (`protectedPush`/`protectedDelete` plus drill prefix
`refs/heads/probe/ff-drill-`) with `403 drill-ref-denied`; updates only the
prefixed drill branch, verifies remote tip, and audits `promote.drill`.

**Deployment-time UNKNOWN:** this lane cannot reach the production broker
credential/admin socket; real GitHub branch-protection presence and the
production PAT permission shape for repo `bridge` were not probed here. Unit
tests and the local smoke exercise the broker-internal probe/FF-drill code
against fixtures. Run the probe on the deployed broker before enabling real
push.

## Config shape (example; keep `real_push` off for shadow rollout)

```json
{
  "promoter": {
    "entry": "git/github",
    "check_db": "/var/lib/cred-broker/bridge.db",
    "check_registry_file": "/var/lib/cred-broker/check-registry.jsonl",
    "pass_max_age_seconds": 21600,
    "real_push": false,
    "real_push_repos": ["stickland1101/bridge.git"],
    "api_base": "https://api.github.com",
    "audit_db": "/var/lib/cred-broker/promoter-audit.db"
  }
}
```

`real_push_repos` must be a single-repo allowlist when `real_push` is true;
config validation fails closed otherwise.

## Settlement switch order and branch-protection fallback

1. Deploy the whole-merge batch to beta; verify merge-in before promoting.
2. Merge beta back so main and beta are aligned (main ancestor of beta, beta
   merge commit verified).
3. Deploy promoter with `real_push:false` (pure shadow). Reconcile shadow audit
   rows (`would-fast-forward` / `would fast-forward to <sha>`) against expected
   `beta` head and PASS row refs; confirm no ref movement.
4. Enable `real_push:true` with the single-repo allowlist only after probe shows
   the expected branch protection/PAT shape (or the agreed fallback below).
5. Branch-protection fallback: if branch protection requires PR-only writes or
   blocks direct main updates for the broker credential, do **not** bypass or
   weaken protection and do **not** switch to a second credential pathway; keep
   shadow enabled, record the refusal in the audit, and use the normal no-PR
   exception / browser escape hatch only as separately approved. If the broker
   token lacks required write permission, resolve credential permissions via
   keystore/admin rotation (value unchanged in code/logs), not via an extra
   token path.
