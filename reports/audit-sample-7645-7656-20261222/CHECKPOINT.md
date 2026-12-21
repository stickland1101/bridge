# Audit sample 7645-7656 checkpoint (IN PROGRESS)

- Branch: `fix/audit-sample-7645-7656-20261222`
- Base: `main` = `6e16c990f561f366b89eff60513c6ed94fa47a55`
- Status: gate0 passed; remote heads and target diffs indexed; test/smoke reproduction and final verdicts pending.
- Cross-repo access: `/work/newapi` and `/work/colab-lab` broker `ls-remote` returned HTTP 403, so items `7650` and `7652` default to `UNKNOWN` for remote-head verification unless otherwise independently proven.
- `/work/bridge` remains untouched/read-only; all audit work uses isolated worktrees under `/tmp`.

## Checkpoint 2 — 2026-12-21T17:22Z
- Recovered isolated clone/worktrees after session migration: `/work/audit-sample-7645-7656` plus detached `/work/audit-{7645,7646,7656,7625}`; `/work/bridge` left read-only.
- 7645: real binary smoke rc=0, deploy tests 8+11+13+11+9+16 OK, targeted Go tests rc=0; remote lane branch absent (commit `6217a43` is ancestor of `beta` `77e0890` via external merge), so direct lane-branch ls-remote gate cannot pass -> B- candidate.
- 7646: real binary embedded-owner smoke rc=0 (0 failures), targeted Go tests rc=0, deploy tests 11+9 OK -> PASS candidate.
- 7625: acceptance `--expect-pass` rc=0 (5/5), registry rc=0, acp-remote build rc=0, sched tests rc=0, targeted migration tests rc=0; temp-only real-binary 3-state harness not committed -> evidence gap B- candidate.
- 7656: head `bbd77e3` != main baseline, unique=3, marker line 145, pure report/evidence; 7651 double-comma claim matches committed evidence and prior direct local read -> PASS candidate, current cross-repo beta state UNKNOWN.
- 7650/7652: cross-repo `ls-remote` broker 403 rc=128, local target objects absent -> UNKNOWN (not PASS).
- Raw logs saved under `evidence/`.
