# Independent audit: next-train3 payloads (7734 / 7725 / 7736)

- Auditor lane: `fix/audit-next-train3-7734-7725-7736-20261222`
- Marker: `AUDIT-NEXT-TRAIN3-DONE`
- Repo: `bridge` (only this audit branch is pushed; `main`/`beta` untouched)
- Baseline for payload comparison: `176a35c` (`beta`), with `main` = `2fc3e39`
- Auditor is independent of the three payload authors. Read-only deep check; settlement prose is not trusted.

## Gate0 (positive checks before any write)

```text
$ hostname
cb7081a1a437
$ ls -ld /work
drwxr-xr-x 13 root root 4096 Dec 21 22:33 /work
$ git -C /work/bridge rev-parse --is-inside-work-tree
true
$ git -C /work/bridge remote -v
origin  https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git (fetch)
origin  https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git (push)
$ git -C /work/bridge config --get-regexp 'url\..*\.insteadof'
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof https://github.com/
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof git@github.com:
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof https://cnb.cool/
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof git@cnb.cool:
$ df -h /work | tail -1
overlay  108G  1.8G  106G   2% /
```

Host is not the control plane `hcss-ecs-47d5`; `/work` exists and `/work/bridge` is a real
git checkout; origin is rewritten to the `code.stickland.top` broker; disk is ample.
The 12-hex hostname is only a hint, not sandbox proof. **GATE0-OK.**

## Payloads under audit

| Lane | Branch | Claimed head | ls-remote head | Unique vs beta |
|---|---|---|---|---|
| 7734 | `fix/disk-alert-recovery-20261222` | `70ed8827` | `70ed882753f881b798e2f06961becde01a316a22` | 8 commits |
| 7725 | `fix/pool-watermark-stale-20261222` | `83607f94` | `83607f943533c54d0c86635a13fe4647b465aa02` | 6 commits |
| 7736 | `fix/unicom-canary-next-20261222` | `114a04bb` | `114a04bbb0ca7a5bc84042dcba2f9005e6d9cc19` | 1 commit |

Head shas match `ls-remote`. Counts are `git rev-list --count 176a35c..<branch>`; the
task-stated `unique2`/`unique6` labels are not reproduced literally for 7734 and are
treated as labels, not evidence. Per-lane verdicts and evidence follow in later
checkpoints.

## Status

IN PROGRESS - no verdict yet. UNKNOWN is not PASS.
