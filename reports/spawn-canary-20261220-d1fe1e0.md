# Spawn Canary d1fe1e0

- Lane: `spawn-canary-20261220-d1fe1e0`
- Branch: `fix/spawn-canary-20261220-d1fe1e0`
- Marker: `SPAWN-CANARY-d1fe1e0-DONE`
- Date: 2026-12-20

## Gate0

| Check | Value |
| --- | --- |
| hostname | `62e348fb4cb0` (not `hcss-ecs-47d5`) |
| pwd | `/work/bridge` |
| df | `overlay 108G 4.4G 104G 5% /` |
| /work present | yes |
| /work/bridge git repo | yes |
| remote via insteadOf | `https://github.com/` -> `https://code.stickland.top/v1/cred/.../git/github/` (broker) |

Gate0 passed, canary continued.

## Isolation and clone

- Isolation dir: `/work/bridge-canary-d1fe1e0`
- Remote: `https://code.stickland.top/v1/cred/***/git/github/stickland1101/bridge.git`
  (credentials via capability; no anonymous direct GitHub access)
- Command: `git clone --depth 1 --single-branch --branch main <broker-url> /work/bridge-canary-d1fe1e0`
- Clone rc: `0`
- HEAD: `d7847e40723a06cfa32e2fc6a07ec839c2d4918e` (main)

## Smoke

Real clone + push + ls-remote is the smoke test. Clone rc=0; push and
ls-remote self-check are executed for this branch, with commands and rc
recorded in the lane settlement.
