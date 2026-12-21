# LEASE-WATERMARK-VERIFY: supply watermark / thinning alert wiring recheck (2026-12-21)

- Lane: `fix/lease-watermark-verify-20261221`
- Marker: `LEASE-WATERMARK-VERIFY-DONE`
- Base: `origin/beta` at `6a15fbbd`
- Merge target: `beta` only; `main` is never pushed.
- Nature: verification. No wiring gap was found in the checked
  collect-cron -> `bridge.db` supply path, so no code was changed; this branch
  carries this evidence report only.

## 1. Gate0 / isolation

| Check | Evidence | Result |
|---|---|---|
| hostname | `bb407cafa46d` (12-hex alone is not sandbox proof) | observed |
| `/work` | exists; provisioned repo at `/work/bridge` | PASS |
| disk | `df -h /work`: overlay 108G, 1.6G used, 107G avail | PASS (>20G) |
| isolated clone | `/tmp/lane-LEASE-WATERMARK-VERIFY-DONE/bridge-lwv-4e90ebe0` | PASS |
| session tmp | `/tmp/lane-LEASE-WATERMARK-VERIFY-DONE/` | PASS |
| broker rewrite | `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof=https://github.com/` | PASS |
| credential helper | `credential.helper=!cred-git-helper` | PASS |

Clone was made with `git clone https://github.com/stickland1101/bridge.git`
and resolved through the broker rewrite; no anonymous private clone and no
token was printed.

## 2. Dispatch mapping and ancestry

The dispatch numbers are not git identifiers; mapping is by task semantics
(`7357` = contains-watermark lane, `7332` = lease supply/watermark lane).

Ancestry check against `origin/beta` (`git merge-base --is-ancestor <sha> origin/beta`):

| Commit | rc | Meaning |
|---|---|---|
| `9074cb0` | 0 | sample relay supply watermark + low-supply alerts |
| `6e6c478` | 0 | dash overview per-pool supply watermark |
| `e0a5d61` | 0 | per-pool reconcile, missing is not synthetic 0 |
| `971f062` | 0 | relay freshness from imported group `updated_at` |
| `f1f8876` | 0 | ingest relay-status before sampling watermarks |
| `e27651b` | 0 | beta merged into lease-watermark-alert branch |
| `cdd0471` | 0 | lease-supply-watermark-verify merged into integration |
| `0b56507` | 0 | settle relay-status alert wiring |
| `44fef2f` | 0 | dash in-process collect relay-status wiring |
| `cfc3dbf` | 0 | relay agents measured per pool |
| `b75415c` | 0 | supply watermark in periodic collect / keeper snapshot |

Conclusion: the lease supply/watermark line is merged in `beta`.

## 3. Wiring trace

- Cron: `deploy/cron/bridge-collect-dash.cron` runs
  `docker exec bridge-dash /usr/local/bin/bridge db collect-dash -once`.
- CLI: `cmd/bridge/db.go` defaults `-relay-status` to
  `relayctl.DefaultStatusPath()` and `-db` to `bridgedb.DefaultPath()`.
- Container: `deploy/docker/compose.control.yml` sets `HOME=/home/bridge`
  and mounts the state volume at `/home/bridge/.local/state/bridge`, so both
  defaults resolve to the same relay-status/DB files dash sees.
- Collect: `internal/dashcollect/collect.go` calls `publishRelayStatus`
  before `buildSupplyInput`, then publishes the dash snapshot.
- DB: `internal/bridgedb/dash_sources.go` calls
  `RecordSupplyWatermark`; `internal/bridgedb/supply_watermark.go` writes
  `pool_watermark` rows and evaluates `supply_alerts`; alert edges go to the
  lane inbox (hint only, table is authoritative).

## 4. Smoke (real CLI path, not a unit test)

Module: `cmd/bridge` -> `internal/dashcollect` -> `internal/bridgedb`.
Script: `/tmp/lane-LEASE-WATERMARK-VERIFY-DONE/smoke-cron-supply.sh`
(creates isolated HOME fixtures; invokes the built `bridge` binary with no
`-db`/`-relay-status` flags, exactly like the cron line).

Exact commands and results:

```
$ go build -o /tmp/lane-LEASE-WATERMARK-VERIFY-DONE/bridge-lwv-4e90ebe0-bin ./cmd/bridge
rc=0

$ bash /tmp/lane-LEASE-WATERMARK-VERIFY-DONE/smoke-cron-supply.sh
SMOKE_RC=0

# case steady-3-1-2
$ HOME=$home $BIN db collect-dash -once -json
rc=0
$ HOME=$home $BIN db supply -json
colab relay_agents=3 relay_observed=true
kaggle relay_agents=1 relay_observed=true
resident relay_agents=2 relay_observed=true
open_alerts=[pool_agents_low:kaggle]
pool_watermark latest: [('colab',3,1),('kaggle',1,1),('resident',2,1)]
supply_alerts: [('pool_agents_low','kaggle','open')]

# case thinning-3-to-1 (colab 3 -> 1)
$ HOME=$home $BIN db collect-dash -once -json   # twice, 1s apart
rc=0 (both)
$ HOME=$home $BIN db supply -json
colab relay_agents=1 relay_observed=true
kaggle relay_agents=3 relay_observed=true
resident relay_agents=3 relay_observed=true
open_alerts=[pool_agents_low:colab]
pool_watermark latest: [('colab',1,1),('kaggle',3,1),('resident',3,1)]
supply_alerts: [('pool_agents_low','colab','open')]
```

Freshness control (same CLI path, relay-status `updated=now-1h`):

```
$ HOME=$home $BIN db collect-dash -once -json
rc=0
$ HOME=$home $BIN db supply -json
latest: [('colab',3,0),('kaggle',1,0),('resident',2,0)]   # relay_observed=false
alerts: []
```

So a stale relay source is stored with `relay_observed=0` and does not open a
thinning alert; a fresh sample stores `relay_observed=1` and the alert path
opens. In the fresh runs the relay timestamp was the same second as the sample
(age ~0s, policy `RelayMaxAgeMS` = 5m).

## 5. Targeted tests

| Command | Result | rc |
|---|---|---|
| `go test ./internal/dashcollect -run TestSupplyThinningFromRelayStatusFile -v` | PASS | 0 |
| `go test ./internal/dashcollect -run TestSupplyWatermarkReplay -v` | PASS | 0 |
| `go test ./internal/bridgedb -run TestSupply -v` | PASS (2 tests, incl. imported-group freshness) | 0 |
| `go test ./cmd/bridge -run TestDashCollect -v` | PASS (options wiring + call-site completeness) | 0 |

## 6. Counts and freshness verdict

- Fixture relay counts: colab=3, kaggle=1, resident=2; they round-trip to
  `pool_watermark` as 3/1/2 with `relay_observed=1`.
- Thinning path: colab 3 -> 1 opens `pool_agents_low:colab`; 3/1/2 opens
  `pool_agents_low:kaggle` immediately (1 < immediate threshold 2).
- Freshness: fresh relay -> observed; 1h-old relay -> `relay_observed=0`, no
  alert.
- Production actual relay counts: **UNKNOWN** in this sandbox. There is no
  production `relay-status.json` or `bridge.db`, and the production relay is
  not observable here. Fixture counts are not production counts and are not
  reported as PASS.

## 7. New problems

- None introduced by this lane.
- Limitation: production three-pool counts remain UNKNOWN without the
  production relay-status/bridge.db; only the wiring, count attribution, and
  alert/freshness behavior were verified here.
- Observation (pre-existing, not changed): the dash in-process options leave
  `InboxRoot` and `LockTimeout` at their process defaults; the cron path sets
  `LockTimeout` from its flag. This does not affect the DB watermark rows
  verified above.

## 8. Settlement

- Base beta head: `6a15fbbd`.
- Branch: `fix/lease-watermark-verify-20261221` (pushed; head is the settlement
  commit reported in the lane done event).
- No code change: the checked collect-cron -> `bridge.db` supply/alert wiring
  is complete and smoked.
- `LEASE-WATERMARK-VERIFY-DONE`
