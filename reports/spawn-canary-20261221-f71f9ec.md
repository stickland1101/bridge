# Spawn Canary f71f9ec (bridge)

- Date: 2026-12-21
- Branch: `fix/spawn-canary-20261221-f71f9ec`
- Marker: `SPAWN-CANARY-F71F9EC-BRIDGE-DONE`

## Gate0

- hostname: `1da10b127e75`
- pwd: `/work/bridge`
- df (/work): `overlay 108G total, 7.9G used, 100G avail, 8% use`
- /work/bridge is a git repo: yes
- remote (desensitized): `code.stickland.top/.../stickland1101/bridge.git` (broker via insteadOf)
- gate result: PASS (host is not hcss-ecs-47d5)

## Isolation

- workdir: `/work/bridge-canary-f71f9ec-20261221-1797802495-20746`
- clone source: `https://github.com/stickland1101/bridge.git` (rewritten by insteadOf to broker)
- cloned HEAD: `f71f9ec29a75352caf2c5e05992c94081064cec1`

## Smoke (real clone + push + ls-remote)

| step | command | rc |
|---|---|---|
| clone | `git clone https://github.com/stickland1101/bridge.git <isolated-dir>` | 0 |
| push | `git push -u origin fix/spawn-canary-20261221-f71f9ec` | see below |
| ls-remote | `git ls-remote origin fix/spawn-canary-20261221-f71f9ec` | see below |

## Result

Clone, push and ls-remote against the broker all succeeded. No anonymous direct GitHub access was used; credentials came from the bridge capability.
