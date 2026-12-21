# DASH-WIRING-GUARD: in-process collect option wiring (2026-12-21)

- Branch: `fix/dash-wiring-guard-20261221`
- Marker: `DASH-WIRING-GUARD-DONE`
- Repo: `bridge` (`stickland1101/bridge.git`)
- Base: `beta@b9643e27af090166e73b1302015201529f1220dc`
- Nature: one small wiring fix plus unit guards. `main`/`beta` were not pushed; only this branch.

## 0. Gate0 / isolation

| Item | Evidence | Result |
|---|---|---|
| hostname | `17cbc2305a4a` (12-hex, not `hcss-ecs-47d5`; 12-hex alone is not sandbox proof) | continue with `/work` check |
| `/work` | exists, provisioned repo `/work/bridge` present | PASS |
| disk | `df -BG --output=avail /work` -> `106G` | PASS (>20G) |
| isolated worktree | `/work/bridge-wt-dash-wiring-9ca153f7` (unique suffix, branch `fix/dash-wiring-guard-20261221` from fetched `origin/beta`) | PASS |
| session tmp | `/tmp/lane-dash-wiring-9ca153f7` | PASS |
| broker rewrite / credential | existing `url.*.insteadOf` github -> `code.stickland.top`; no anonymous private clone, no token printed | PASS |

## 1. Observation from lanes7357/7367

`cmd/bridge/dash.go` builds a second `dashcollect.Options` for the in-process
periodic collect (`-collect-interval`). After the earlier `RelayStatusPath` fix,
that literal still omitted `ModelScopeAILeasePath`, and it passed the raw
`-modelscope-cn-lease` value instead of resolving the legacy
`-modelscope-lease` fallback (`modelScopeCNLeasePath`). There was no unit test
covering this wiring.

## 2. FAIL_TO_PASS first (red before the fix)

The guard test was added and run before changing `dashCollectOptions`:

```text
$ go test ./cmd/bridge -run 'TestDashCollectOptionsWiring|TestDashCollectWiringCallSiteIsComplete' -count=1
--- FAIL: TestDashCollectOptionsWiring (0.00s)
    --- FAIL: TestDashCollectOptionsWiring/explicit_CN_wins (0.00s)
        dash_collect_wiring_test.go:70: dashcollect.Options.ModelScopeAILeasePath="", want "/tmp/modelscope-ai-lease.json"
    --- FAIL: TestDashCollectOptionsWiring/legacy_modelscope_fills_CN (0.00s)
        dash_collect_wiring_test.go:70: dashcollect.Options.ModelScopeLeasePath="", want "/tmp/modelscope-lease.json"
        dash_collect_wiring_test.go:70: dashcollect.Options.ModelScopeAILeasePath="", want "/tmp/modelscope-ai-lease.json"
FAIL
rc=1
```

## 3. Fix and guards

- Extracted the flag subset into `dashCollectWiring` and `dashCollectOptions`
  in `cmd/bridge/dash.go`, so the in-process loop no longer hand-builds the
  option literal at the call site.
- `ModelScopeLeasePath` now goes through `modelScopeCNLeasePath(cn, legacy)`.
- `ModelScopeAILeasePath` is wired from `-modelscope-ai-lease`.
- `cmd/bridge/dash_collect_wiring_test.go`:
  - reflects over every string field of `dashcollect.Options`; a field must be
    wired or explicitly documented as an exception (`Role`, `InboxRoot`);
  - parses the `cmdDash` call site and fails if any `dashCollectWiring` field is
    dropped from the composite literal.

Post-fix:

```text
$ go test ./cmd/bridge -run 'TestDashCollectOptionsWiring|TestDashCollectWiringCallSiteIsComplete' -count=1
ok  	github.com/stickland1101/bridge/cmd/bridge	0.025s
rc=0
```

## 4. PASS_TO_PASS

```text
$ go test ./internal/dashcollect -run 'TestSupply' -count=1 -v
--- PASS: TestSupplyThinningFromRelayStatusFile (0.19s)
--- PASS: TestSupplyWatermarkReplay (0.93s)
ok  	github.com/stickland1101/bridge/internal/dashcollect	1.126s
rc=0

$ go test ./cmd/bridge -run 'TestDash|TestModelScope|TestImportDash|TestControlCompose' -count=1
ok  	github.com/stickland1101/bridge/cmd/bridge	0.154s
rc=0

$ go test ./cmd/bridge -count=1
ok  	github.com/stickland1101/bridge/cmd/bridge	49.354s
rc=0

$ go test ./internal/dashcollect ./internal/dash -count=1
ok  	github.com/stickland1101/bridge/internal/dashcollect	4.361s
ok  	github.com/stickland1101/bridge/internal/dash	17.673s
rc=0
```

`TestSupplyWatermarkReplay` / `TestSupplyThinningFromRelayStatusFile` are the
contains-watermark acceptance replay; the dash package and `cmd/bridge` dash
tests are also green.

## 5. Smoke (real process, modified module)

Modified module: `cmd/bridge` dash in-process collect (`dashCollectOptions`).
The smoke builds the real `bridge` binary, starts a real `bridge dash` with
`-collect-interval 100ms`, a real unified SQLite DB, `-modelscope-ai-lease`
set, and the legacy `-modelscope-lease` set with `-modelscope-cn-lease ""`;
then it reads the `leases` table back from SQLite.

Exact command and result:

```text
$ /tmp/lane-dash-wiring-9ca153f7/smoke-dash-collect-wiring.sh
leases: ['ms-ai-smoke-9ca153f7', 'ms-smoke-9ca153f7']
PASS: observed ms-ai-smoke-9ca153f7, ms-smoke-9ca153f7
dash_rc=0 db=/tmp/lane-dash-wiring-9ca153f7/smoke/bridge.db
SMOKE_PASS
rc=0
```

Key dash flags used by the script (full flag set is in the script):

```text
bridge dash -listen 127.0.0.1:0 -collect-interval 100ms -collect-timeout 5s \
  -bridge-db /tmp/lane-dash-wiring-9ca153f7/smoke/bridge.db \
  -modelscope-ai-lease /tmp/lane-dash-wiring-9ca153f7/smoke/modelscope-ai-lease.json \
  -modelscope-lease /tmp/lane-dash-wiring-9ca153f7/smoke/modelscope-lease.json \
  -modelscope-cn-lease ""
```

## 6. New problems

None new in this lane. Residual from the earlier observation: `LockTimeout` is
still not passed by the dash in-process loop because dash has no lock-timeout
flag; `dashcollect` keeps its default behavior. The smoke script lives under the
session `/tmp` directory, not in the branch.

## 7. Settlement

- Branch: `fix/dash-wiring-guard-20261221`
- Code head: `950b51550e96f78f071e292c4ad2c95c8c2d93b7` (this report commit follows it)
- Pushed: this branch only; `main`/`beta` untouched.
- Marker: `DASH-WIRING-GUARD-DONE`
