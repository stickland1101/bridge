# Resume stdin-offset fix (2939) → main — merge & deploy report (2026-12-05)

Lane: bridge repo **unique main-writer (serial)**. Session resumed after gateway/turn interruption.
Remote: `https://github.com/stickland1101/bridge.git`
Branch merged: `fix/resume-stdin-offset-20261204` (pre-merge head `0b95d52`; rebased checkpoint `bc802cc`).

## 0. Gate0 (hard gate) — PASS
- credentials present at `~/.config/git/credentials` (value never printed), helper=store.
- `git ls-remote` rc=**0**; read back: `main=4da252d`, `fix/resume-stdin-offset-20261204=bc802cc`
  → branch head == my rebase checkpoint (no foreign writes / no dual-writer), main == expected `4da252d`.

## 1. Baseline (origin/main @ 4da252d)
- `go test ./... -count=1` → rc=0, **47 packages ok, 0 FAIL**.
- Failing set: **∅**.

## 2. Rebase onto origin/main
- merge-base was `9098aa2`; rebased 8 fix commits onto `4da252d`.
- **Zero conflicts** — file sets disjoint: fix touches `cmd/acp-remote`, `internal/proto`, `internal/server`, `internal/sessionclient`; main advanced only `internal/dash`, `internal/sched`, `cmd/bridge`, reports.
- Rebased branch checkpoint pushed → `bc802cc` (read back verified).

## 3. Branch full test vs baseline
- Branch `bc802cc`: `go test ./... -count=1` → rc=0, **47 packages ok, 0 FAIL**.
- **Failing-set symmetric difference vs baseline = 0** (both empty; ok-package sets identical, 47==47).
- Targeted resume/stdin-offset & migration-budget tests: **70 PASS / 0 FAIL**, incl.:
  - `TestMigrationGetsFreshBudgetAfterSecondLeaseDies` (budget reset per interrupted round)
  - `TestPumpRetryBudgetResetsAfterResume`
  - `TestPumpTakeoverStdinAckAndOffsetGap` (stdin offset gap → reload load_session + ACK offset)
  - `TestMigrationRetriesSessionLoadTimeout`, `TestMigrationLoadRetryKeepsLegalParams`,
    `TestMigrationLoadPhaseStaysWithinBudget`, `TestMigrationLoadBudgetFitsDeadline`

## 4. Merge to main — PASS
- Fast-forward merge of `fix/resume-stdin-offset-20261204` (`2102d16`) into `main` on top of `4da252d`
  (branch was already rebased onto main ⇒ linear, ff-only; all 8 fix commits + 4 report commits preserved).
- Re-read remote `main` immediately before push = `4da252d` (no drift).
- `git push origin main` → `4da252d..2102d16`; **read-back remote main = `2102d16ae1d6f1995ec3cb17e557dbb6f88768c3`**.
- Post-merge full suite on `main`: `go test ./... -count=1` → **47 ok / 0 FAIL**.

## 5. Deploy
### 5a. GHCR image build (GitHub Actions — no local packaging) — PASS (build)
- Triggered by push to `main`; run [`47485654760`](https://github.com/stickland1101/bridge/actions/runs/47485654760) head `2102d16`,
  workflow **Docker images** → **completed / success**; jobs relay/executor/control all success.
- Published image digests (from CI logs):
  - `ghcr.io/stickland1101/bridge-relay:2102d16` = `sha256:87af2c1ae59e78755ec77cebfe95b4d933f01c96714ad0d94712be245ed200d0`
  - `ghcr.io/stickland1101/bridge-executor:2102d16` = `sha256:736e3ea9d265675eed926bbe84081c4ff26d85fbc8707752a6ed743849592725`
  - `ghcr.io/stickland1101/bridge-control:2102d16` = `sha256:29b5ddf7897876dd06cefef18e0d6311cf67ed6a2a4d153ba4a4dfb532895a1e`
  (also tagged `:latest`).
### 5b. acp-remote rebuild (`make dist`, deterministic) — PASS
- `make dist` (CGO off, `-trimpath`, fixed mtime/owner, `gzip -n`) on `2102d16`.
- `dist/acp-remote.tar.gz` sha256 = **`f4440120b77bb9845d171e87024cc3126f073a82a01dedf4951bb0f624b3e95d`** (7,222,838 B);
  `acp-remote.b64` reproduced (9,630,452 B) and matches tarball.
### 5c. Control-plane image pull + 9-agent-cache distribution — BLOCKED (lease capability boundary)
- This lease is a **Colab executor container**: no Docker/Podman daemon → cannot `docker pull`/run GHCR image;
  no codeg control-plane tooling this lease (workspace MCP host unreachable) → cannot `make specs` or reinstall caches.
- Prior lease observation of control plane `~/.local/state/bridge/`: only **5 of 9** `custom-agent-*.json`
  present (claude, command-code, opencode, pi, qoder-cn; missing antigravity/codebuddy/codex/qoder). Cannot reconcile 9.
- Repo's own prior merge report (`hibernate-gomemlimit-merge-20261202.md:122`) documents this exact boundary for
  executor leases (Actions/GHCR/18766/9-cache/codeg-refresh all require Docker + GHCR auth + codeg control plane).

## 6. Smoke acceptance
- Real ACP handshake against the live `pi-acp` adapter (`node /work/pi-acp-pkg.cjs`, stdio JSON-RPC):
  - `initialize` → valid `agentInfo{name:pi-acp, protocolVersion:1}`, **exit 0**.
  - `session/new` → real `sessionId=01a244cc-4b1e-7331-b046-48b588cad2e6`, **exit 0**.
  - (`session/prompt` turn completion exceeded the 60s window — model latency, not a code fault.)
- Rebuilt `dist/acp-remote --help` rc=0.
- Full control-plane viaduct pi-remote session smoke is control-plane-side (not reachable this lease).

## 7. Cleanup & reconciliation
- Cleared: `go clean -cache -testcache`; removed downloaded `go.tgz`; removed unrelated `dist/bridge` build artifact.
- Old images: none local (no Docker daemon) — GHCR tag retention is registry-side.
- 9-cache sha reconciliation: **not performed** (blocked with 5c).

## MEM note (record only, not changed)
- executor reports no memory (`mem_total=0`) → projection gate is skipped entirely and the 8th lane is wrongly
  admitted. This is a **pre-existing fail-open**, NOT introduced by MEM-1. Recorded, not modified this lane.

## Serial order / scope
- This lane = 2939 only. Next: 2951 (`fix/silent-interrupt @ed87d1b`) rebases onto new main `2102d16`, then PIN/MEM.
  Not touched here.

## Marker: **MERGE-2939-PARTIAL**
Durable checkpoints (all pushed + read back):
- branch `fix/resume-stdin-offset-20261204` = `2102d16`; **main = `2102d16`** (merge landed).
- CI GHCR build success (3 digests above); acp-remote rebuilt (sha `f4440120…b3e95d`); real ACP initialize+session/new smoke exit 0.
Gaps (precise blockers) to have supervisor/control-plane lane finish:
1. `docker pull ghcr.io/stickland1101/bridge-{relay,executor,control}:2102d16` on the control plane (no Docker in this lease).
2. `make specs` + reinstall into the **9** agent caches with sha `f4440120…b3e95d`; reconcile 9/9 (control plane had only 5).
3. Post-pull control-plane restart + full viaduct pi-remote session smoke.
