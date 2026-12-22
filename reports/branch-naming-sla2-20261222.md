# Branch naming closed set + SLA determination (batch 1C)

- Lane: `fix/branch-naming-sla2-20261222`
- Marker: `BRANCH-SLA2-DONE`
- Repo: `bridge`
- Continuation: 7858 `branch-naming-sla` (cancelled repetition, 3.15 MB, no
  settlement). This lane is split into small checkpoints instead of replaying it.

## Gate0 (2026-12-22)

| Check | Result |
|---|---|
| hostname | `16cd0cfef580` (not control-plane `hcss-ecs-47d5`; 12-hex alone is not sandbox proof) |
| /work | exists; `/work/bridge` is a git checkout (`git rev-parse --show-toplevel` = `/work/bridge`) |
| remote | `origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`; `url.*.insteadOf` rewrites `https://github.com/` and `git@github.com:` to the same broker prefix |
| credentials | `credential.helper=!cred-git-helper` (capability broker); no credential values read or recorded |
| disk | overlay 108G, 106G available |
| checkout | present; no isolated clone needed |

Gate0 passes.

## 7858 continuation check

- `git ls-remote origin 'refs/heads/fix/branch-naming-sla*'` -> rc=0, empty
  output: no pushed checkpoint branch.
- Local `git branch --list '*branch-naming*'` -> empty.
- Conclusion: no 7858 checkpoint exists to resume. Start batch 1C fresh on this
  branch from `main@7b63ea2`, in small checkpoints (as ordered for the cancelled
  repetition). Nothing is replayed wholesale.

## Scope

Bring the branch-management 1C pieces into `bridge`:

1. **Naming closed set**: total, deterministic classification of branch names
   into an enumerated set, with `unknown` as a declared member (never an
   implicit pass).
2. **SLA determination**: per-class warn/max age, deterministic clock
   injection, explicit `exempt`/`unknown` states. `UNKNOWN` is not a pass.
3. CLI wiring under `bridge branch` (real binary path), JSON + human output,
   exit contract.
4. Registry / env / schema checklist, conflict surface, shadow/dual-write
   statement.

## Plan / checkpoints

| # | Content | State |
|---|---|---|
| CKPT1 | Gate0 + 7858 continuation check + scope | this commit |
| CKPT2 | failing fixtures for naming/SLA | pending |
| CKPT3 | implementation + package tests | pending |
| CKPT4 | CLI wiring + CLI tests | pending |
| CKPT5 | whole-tree build/vet + real-binary smoke | pending |
| CKPT6 | docs/registry + settlement | pending |

## Checkpoint log

- CKPT1 `BRANCH-SLA2-CKPT1-DONE`: branch created from `main@7b63ea2`; Gate0 pass;
  7858 branch absent on origin, so no checkpoint to resume.

## Settlement

Pending.
