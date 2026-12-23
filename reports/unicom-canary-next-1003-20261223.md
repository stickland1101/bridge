# Lane report: unicom canary next 1003 (2026-12-23)

- Branch: `fix/unicom-canary-next-1003-20261223`
- Marker: `UNICOM-CANARY-NEXT-1003-DONE`
- Repo: `stickland1101/bridge` (only this branch pushed; `main`/`beta` untouched)
- Base: `beta` = `4bfd38679382410fbf41a620e327ec831c2db6ae` (`ls-remote` 实测)
- Checkpoint head: `83a099f62503244d106fa4c474176b75c3dcaa8c` (final packaging
  head is the value in the `done` notification, self-checked with `ls-remote`)

## Gate0

Positive checks before any write:

```text
$ hostname
b55a6806427a
$ ls -d /work
/work
$ df -h /work | tail -1
overlay         108G  1.8G  106G   2% /
```

Host is not the control plane `hcss-ecs-47d5`, `/work` exists, disk is well above
20G. **GATE0-OK.**

## Clone / baseline

`insteadOf` rewrite and `credential.helper` were already present in the global
git config; the isolated clone used `--filter=blob:none` (never
`--no-filter`/`--unshallow`/`--find-object`):

```text
$ git ls-remote origin refs/heads/beta refs/heads/main
4bfd38679382410fbf41a620e327ec831c2db6ae	refs/heads/beta
02af4fc3906491071951aaa20bddd9a6ffafc338	refs/heads/main
$ git clone --filter=blob:none --branch beta https://github.com/stickland1101/bridge.git repo
$ git rev-parse HEAD
4bfd38679382410fbf41a620e327ec831c2db6ae
```

## 1. Precondition audit

Production state is not reachable from this lease. Absence is **UNKNOWN**, not
PASS:

```text
$ ls ~/.config/bridge
audit.jsonl
$ command -v codeg
(not found, rc=1)
$ ls -d ~/.local/share/codeg
ls: cannot access '/tmp/.local/share/codeg': No such file or directory
```

### 1.1 backends 配置是否仍隔离

Live `backends.json` / `sched.json` could not be read here. Code-level checks
(all in this branch):

- Environment-tier isolation is explicit: `client.Backend.EnvTier`
  (`internal/client/client.go:72`) is matched against the request tier with
  `envsep.ParseTier` (`internal/router/router.go:838,844`); a normal lane never
  uses a `backtest` executor.
- `routing.order` is a whitelist when dynamic routing is off
  (`internal/router/router.go:858`); `routing.dynamic` turns it into weights
  only (`internal/sched/dynamic.go:142`).
- `allowed_roots` is a top-level map keyed by backend name
  (`internal/router/router.go:72`), not an entry-level field. An entry-level
  copy is ignored by `CwdFits`.
- Per-backend token source is `token_file` / `token_env` / `token`
  (`internal/client/client.go`), not a global credential.

Live isolation of the unicom row remains **UNKNOWN** until read on the control
plane.

### 1.2 `-backend colab` 钉死位置

The flag is `acp-remote`'s (`cmd/acp-remote/main.go:1638`), default empty
(`auto`). The actual production pin is in the codeg custom-agent spec args, as
documented in `docs/unicom-codeg-auto-canary-20261220.md:107`:

```text
-cwd /tmp -backend colab -adapter /work/pi-acp-pkg.cjs -fallback
```

`-backend auto` merges candidates and orders `resident > colab > kaggle`
(`cmd/acp-remote/main.go:4929`). No codeg binary/spec exists in this lease, so
the live pin value is **UNKNOWN**; it was not changed.

### 1.3 installed_version 对齐

- codeg keeps `installed_version` in server memory; remote custom agents show
  `None` and the UI preflight blocks with SDK-missing
  (`docs/codeg-ui-sdk-preflight-nginx-patch.md:5-6`).
- Writing the DB, DB+restart, preferences API, and re-register are documented
  ineffective; `acp_connect` API bypasses the preflight, or the nginx UI chunk
  patch can be used (`docs/codeg-ui-sdk-preflight-nginx-patch.md:7,11-15`).
- No refresh command exists. Live value: **UNKNOWN** (no codeg here).

### 1.4 capability / 凭据注入形态

- `acp-remote` loads `ACP_REMOTE_ENV_FILE` (or `~/.config/bridge/acp-remote.env`)
  with a strict 0600 / <=64KiB check (`cmd/acp-remote/main.go:82,186-200`),
  whitelists env keys, falls back to `settings.json`, then applies `-set`
  overrides (`collectAcpEnv`, `cmd/acp-remote/main.go:1844`).
- Capability-only is fail-closed and validated **after** the env file is parsed
  (`BRIDGE_CRED_CAPABILITY_ONLY`, `cmd/acp-remote/cred_dispatch.go:410-425`;
  call site `cmd/acp-remote/main.go:2793`).
- One lane holds at most one capability; migration reissues for the new lease
  and revokes the old one (`cmd/acp-remote/cred_dispatch.go:444-445`).
- `relay_agents` mirrors relay-status JSON and never stores tokens, enrollment
  codes or remote addresses (`internal/bridgedb/relay_agents.go:5,13`).

The live env-file contents, grants and capability handle on unicom are
**UNKNOWN**; only key names and file-mode checks were used.

## 2. Remote branch check (C/D)

`ls-remote` for the known unicom settlement branches:

```text
$ git ls-remote origin 'refs/heads/fix/unicom*'
e5a1c65b... refs/heads/fix/unicom-backend-align-20261222
ffb3fad4... refs/heads/fix/unicom-canary-align-20261223
114a04bb... refs/heads/fix/unicom-canary-next-20261222
ab3f1831... refs/heads/fix/unicom-true-canary-20261222
a4668cdc... refs/heads/fix/unicom-windows-lane-paths-20261219
```

Both settlement branches exist remotely (`fix/unicom-true-canary-20261222` @
`ab3f1831`, `fix/unicom-canary-align-20261223` @ `ffb3fad4`) but neither is in
`beta`. The specific names “C/D” from lane 8068 are not recorded anywhere in the
repo, so which branches they meant is **UNKNOWN**; no known unicom branch was
found missing by `ls-remote`.

## 3. Minimal wiring landed

New optional `routing.unicom_canary` policy (`internal/sched/unicomcanary.go`,
field in `internal/sched/policy.go:272`):

- **flag default off**: `enabled` nil/false -> gate is nil, behavior unchanged.
- **escape hatch**: `BRIDGE_UNICOM_CANARY=0/off` forces off (also `1/on` for
  explicit gray enable).
- **single lane**: only the exact `lane_id` is allowed; empty `lane_id` fails
  closed; no wildcard.
- **scope**: only the configured `backend` (default `unicom`, existing aliases
  equivalent). Other backends always pass.
- **shadow <=24h**: `shadow` records `would_deny` but keeps the candidate;
  `cutover_at_ms` is clamped to `now+24h`, after which the same gate enforces.
- Wired into `sched.Manager.decideLocked` (candidate pruning + rejection code
  `unicom_canary`), `router.CandidatesFor` / `QueuedCandidatesFor`, and
  `preflight` (`Options.LaneID` -> `router.Request.LaneID`). Lane identity is
  read from `BRIDGE_LANE_ID` / `BRIDGE_LANE` / `CODEG_LANE_ID`; empty is UNKNOWN,
  never guessed.
- Not covered by design: pin/affinity direct selection bypasses the candidate
  gate. The canary entry is a candidate/preflight path.

Executable plan and config examples:
`docs/unicom-canary-next-1003-20261223.md`.

## 4. Smoke (real binary, real HTTP health server)

Built `/tmp/lane-1003-cndLZi/bridge` and ran `bridge sched why` against a real
loopback `/v1/health` server (port 59053, `ok=true`, `sessions=0/4`,
`mem_avail_mb=3000`, `cpu=4`, `load1=0.1`) and a one-backend
`backends.json` (`unicom-win`, session+exec). `BRIDGE_SCHED` pointed at each
policy file; `BRIDGE_LANE_ID` is the only lane input.

```text
$ BRIDGE_SCHED=.../sched-enforce.json BRIDGE_LANE_ID=lane-other \
  /tmp/lane-1003-cndLZi/bridge sched why sid:smoke -config .../backends.json -agent pi
would be:   local / local
reason:     remote_first local fallback
rejected unicom-win   unicom canary: not-canary-lane code=unicom_canary
backend unicom-win   ok=true sessions=0/4 ... wait=unicom_canary
RC=0

$ BRIDGE_SCHED=.../sched-enforce.json BRIDGE_LANE_ID=lane-8068 \
  /tmp/lane-1003-cndLZi/bridge sched why sid:smoke -config .../backends.json -agent pi
would be:   remote / unicom-win
reason:     remote_first
remote order: [unicom-win]
RC=0

$ BRIDGE_SCHED=.../sched-shadow.json BRIDGE_LANE_ID=lane-other \
  /tmp/lane-1003-cndLZi/bridge sched why sid:smoke -config .../backends.json -agent pi
would be:   remote / unicom-win
rejected unicom-win   unicom canary: shadow:not-canary-lane code=unicom_canary
RC=0

$ BRIDGE_SCHED=.../sched-enforce.json BRIDGE_LANE_ID=lane-other BRIDGE_UNICOM_CANARY=0 \
  /tmp/lane-1003-cndLZi/bridge sched why sid:smoke -config .../backends.json -agent pi
would be:   remote / unicom-win
remote order: [unicom-win]
RC=0
```

This is the real CLI decision path, not a stub: enforce prunes unicom for a
non-canary lane, the canary lane keeps it, shadow keeps it while recording the
would-deny, and the escape hatch restores it immediately.

Tests (raw rc):

```text
$ go build ./...
BUILD_RC=0
$ go test ./internal/sched ./internal/router ./internal/preflight -count=1
ok  .../internal/sched
ok  .../internal/router
ok  .../internal/preflight
$ go test ./cmd/bridge -run 'Sched|Preflight|Exec' -count=1
ok  .../cmd/bridge
$ go test ./cmd/acp-remote -run 'Canary|Preflight|Pin|Dispatch' -count=1
ok  .../cmd/acp-remote
```

## 5. Registration surfaces

- **registry**: none. No lifecycle alias/service/lease was added or changed; this
  is an optional routing policy field, default off. No registry row is warranted.
- **env**: one new read-side override `BRIDGE_UNICOM_CANARY` (0/1, escape/gray).
  Lane identity reuses `BRIDGE_LANE_ID` / `BRIDGE_LANE` / `CODEG_LANE_ID`; no
  credential env was added or printed.
- **double-write**: none. No DB write, no new `relay_agents` column; the
  relay-status JSON remains authoritative and the mirror is untouched.
- **conflict**: none new. The gate reuses `backendname.Equal` for existing
  `unicom` / `unicom-win` / `agent` aliases; it never renames or drops another
  backend. Empty canary lane fails closed.
- **schema**: `sched.json` `routing` gains optional `unicom_canary` (JSON
  round-trip test); no DB migration. Default policy still serializes without the
  field (asserted by test).

## 6. New problems

1. **Live unicom/codeg state is unreachable from this lease.** `backends.json`,
   `sched.json`, codeg spec, `installed_version`, relay/capability grants remain
   **UNKNOWN**, not PASS. They must be read on the control plane.
2. **The `-backend colab` pin is codeg-side**; without codeg here it cannot be
   inspected or safely removed. Unpin still requires a real probe PASS and
   shadow evidence.
3. **Lane 8068's “C/D” branch names are not recorded in the repo.** The two
   known settlement branches exist remotely and are not in beta; mapping them to
   C/D is UNKNOWN.
4. **Pin/affinity direct selection bypasses the canary gate by design.** If the
   canary must also cover pinned sessions, that is a separate slice.
5. A session migration during this lane lost the first isolated `/tmp` clone;
   it was re-cloned from the broker and no pushed work was lost (nothing had been
   pushed yet).

## 7. PLAN debts

1. On the control plane, read-only verify `backends.json`, `sched.json`,
   codeg spec args, `installed_version`, and credential key/file-mode shape.
2. Run the shadow window (<=24h) with real traffic, then dispatch exactly one
   canary lane and record `turn_end` + host/OS evidence.
3. Only after probe PASS: unpin `-backend colab`, restore the unicom backend row
   if needed, then widen beyond one lane.
4. Decide whether pinned/affinity sessions need the same canary gate.

## 8. Process / resources

- Touched: `internal/sched/unicomcanary.go` (+test),
  `internal/sched/{policy,decide}.go`, `internal/router/router.go` (+test),
  `internal/preflight/preflight.go`, `cmd/acp-remote/main.go`,
  `cmd/bridge/{shim,sched,agentwrap,exec}.go`,
  `docs/unicom-canary-next-1003-20261223.md`, this report.
- Read-only: backends/sched defaults, codeg docs, `relay_agents`, cred-dispatch
  code; no credential value was read or printed.
- Not changed: production `backends.json`, `sched.json`, codeg spec,
  `-backend colab` pin, `routing.order`, `relay_agents`/DB schema.
- Git: branch from `beta` `4bfd386`; only this branch pushed. `main`/`beta`
  untouched and not merged.
