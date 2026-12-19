# spawn canary: pool-recover-0645

- hostname: 1e488991306d
- pwd (workdir): /work/bridge-canary-20261220-pool-recover-0645
- timestamp: 2026-12-19T22:50:19Z
- remote (desensitized): https://code.stickland.top/v1/cred/.../stickland1101/bridge.git
- base HEAD: b2ae06c236b33b5636157762b85b4f2477aec147
- branch: fix/spawn-canary-20261220-pool-recover-0645

## Gate0
- hostname not hcss-ecs-47d5: OK
- /work exists: OK
- /work/bridge is git repo, insteadOf maps github to code.stickland.top broker: OK

## Disk (df -h /)
```
Filesystem      Size  Used Avail Use% Mounted on
overlay         108G  1.6G  107G   2% /
```

## Smoke test (real clone + push + ls-remote)
- clone: git clone https://github.com/stickland1101/bridge.git /work/bridge-canary-20261220-pool-recover-0645 -> rc=0
- push: git push -u origin fix/spawn-canary-20261220-pool-recover-0645
- ls-remote: git ls-remote origin refs/heads/fix/spawn-canary-20261220-pool-recover-0645
