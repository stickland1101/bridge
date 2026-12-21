# Independent Audit Report — samples 7704 / 7706 / 7695

- Audit lane branch: `fix/audit-sample-7704-7706-20261222` (report only)
- Marker: `AUDIT-SAMPLE-7704-7706-DONE`
- Audit date: 2026-12-21 UTC
- Repo: `bridge`; cross-repo target: `okx` (7704)
- Scope: Gate0, per-route independent audit of 7704 (okx-validate-co), 7706 (prior audit report lane), 7695 (precursor-b silent length), remote/unique-commit verification, conclusion evidence, new-issue registration, all-phases resource/PLAN accounting.
- Write scope: this audit branch only. No beta/main merge, no deploy, no credential values in logs/reports/commits.
- **Pure-report note:** this lane changes no product code and ran no module smoke. All commands below are read-only verification/evidence commands; no build/deploy/unit smoke is claimed.

## 1. Verdict summary

| Route | Target | Verdict | Basis |
|---|---|---|---|
| **7704** okx-validate-co | receipt branch `fix/okx-validate-co-20261222` @ `bd53665` (marker `OKX-VALIDATE-CO-DONE`, claimed 10/10 all C) | **UNKNOWN** | Control-plane done receipt exists with matching branch/commit/marker/claimed 10/10 summary, but cross-repo `ls-remote` returns broker **403**; local `/work/okx` is shallow `main@8a00167` and lacks `bd53665`. Cannot verify remote head, unique commits, report, diff, or smoke. `UNKNOWN` is never `PASS`. |
| **7706** audit-sample-7701-7703 | branch `fix/audit-sample-7701-7703-20261222` @ `ca205f9e` (marker `AUDIT-SAMPLE-7701-7703-DONE`) | **PASS** | Remote head matches done receipt; branch unique over `main@2fc3e39c` = **2** (>0), over checkpoint `22504a0d` = **1**; report marker present; report tree is report-only; conclusions are backed by non-empty evidence logs and independently spot-checked refs (`c1abaee1` 5 unique over `47def9e9`; beta `9ac21124` and `8562fc3c` ancestors of `176a35c2`; 7698/7703 403 evidence). |
| **7695** precursor-b | remote branch `fix/pipeline-precursor-audit-b-20261222` | **D** | Target branch absent from `ls-remote` (rc=0, empty stdout) and local; control-plane lane inbox has only `1-start`, **no** milestone/done/blocked completion event. No pushed head/report/diff/evidence/completion; silent-length route with no completion inbox. |

- **Counts:** PASS 1 (7706); UNKNOWN 1 (7704); D 1 (7695); B- 0; 退回 0.
- **False-DONE check (7706 audit):** none found; 7706 explicitly discloses all known caveats/debts in its report and PLAN, and its UNKNOWN verdicts are not promoted to PASS.

## 2. Gate0 (PASS)

Raw: `evidence/gate0.txt`.

- hostname `bf6fb2986fbd` != control-plane `hcss-ecs-47d5` (12-hex alone is not proof; positive checks below).
- `/work` exists; `/work/bridge` is a git repo, baseline `main=2fc3e39c8fd111998f2e4d8f648d9d6ce2f83f21`; audit branch created from `main`.
- Origin is `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`; global `insteadOf` rewrites GitHub URLs to broker; `credential.helper=!cred-git-helper`.
- `df /work /tmp`: 107G available (2% used).
- All audit writes confined to this audit branch's report directory; `/work/bridge/.pi/mcp.json` remains untracked and untouched.

## 3. 7704 — okx-validate-co (UNKNOWN)

Evidence handles:
- Control-plane done receipt: `evidence/control-plane-inbox-receipts.txt` (read-only via MCP workspace from `/home/collin/.local/state/bridge/lane-inbox/okx-validate-co-20261222/2-done-20261221T191049Z.json`).
- Cross-repo raw checks: `evidence/7704-cross-repo-403.txt`.

Receipt facts (not independently verified remotely):
- `lane_id=okx-validate-co-20261222`, `branch=fix/okx-validate-co-20261222`, `commit=bd53665aaa65676cb7f09b231245bf75c4449691`, `marker=OKX-VALIDATE-CO-DONE`, summary claims `10/10 cards online ... all C, B+ 0` and smoke/pytest 37 passed.

Independent checks:
- `git -C /work/okx rev-parse --short HEAD` -> `8a00167`; branches only `main`; `is-shallow-repository=true`.
- `git -C /work/okx cat-file -e bd53665^{commit}` -> rc **128** (`Not a valid object name`).
- `timeout 30 git -C /work/okx ls-remote --heads origin` -> rc **128**, stdout_bytes **0**, stderr `.../stickland1101/okx.git/: The requested URL returned error: 403` (an earlier attempt returned transient 522; final recorded attempt 403). No anonymous/bypass access attempted.

Conclusion: receipt exists, but head/branch/report/diff/10-of-10 evidence cannot be verified. Verdict **UNKNOWN**, not PASS.

## 4. 7706 — audit-sample-7701-7703 re-audit (PASS)

Evidence handles:
- Control-plane done receipt: `evidence/control-plane-inbox-receipts.txt` (`3-done-20261221T191054Z.json`, commit `ca205f9e...`, marker `AUDIT-SAMPLE-7701-7703-DONE`).
- Branch/evidence raw checks: `evidence/7706-reaudit-branch-evidence.txt`.

Branch/unique/marker checks:
- `git ls-remote origin refs/heads/fix/audit-sample-7701-7703-20261222` -> `ca205f9e818bee677bfb92171d1b2e692687200f` (matches receipt).
- `git rev-list --count main..ca205f9e` = **2** (`22504a0d` checkpoint + `ca205f9e` final report); over the receipt baseline `22504a0d` = **1** (`head != baseline`, `unique > 0`).
- `git diff --stat main ca205f9e`: 16 files, all under `reports/audit-sample-7701-7703-20261222/` (report + PLAN + evidence; pure report branch).
- Marker present in REPORT line 4 / final line 156 and PLAN.

Conclusion-evidence spot checks:
- **7701 PASS conclusion:** remote report branch `fix/merge-pipeline-batch0-20261222@c1abaee1`; `git rev-list --count 47def9e9..c1abaee1` = **5**; diff vs `47def9e9` is only `reports/merge-pipeline-batch0-20261222.md` (+111); marker `MERGE-PIPELINE-BATCH0-DONE` present. `git diff --stat 47def9e9 9ac21124` = 8 files +5713/-1 (matches report). Current `origin/beta=176a35c2`; `9ac21124` and `8562fc3c` are both ancestors of `176a35c2` (rc=0 each), matching the report's beta-advance note.
- **7701/7702 rerun evidence:** `branch-verification.txt`, `rerun-summary.txt`, `7701-credtest.log` (7/7 PASS, `ok ... 9.101s`), `7701-unittest.log` (Ran 19 tests OK), `7702-coldstart.log` (`RESULT=PASS ... round1 ... lane_queue=1 lane_bindings=1`, restart lease_epoch=1), `7702-pytest.log` (11 passed + 5 subtests), `7702-gotest.log` (4 packages ok), `7702-race.log` (`SMOKE_PASS`, `restart_idempotent=PASS`), `7702-laneq.log` (`SMOKE_OK`) are all present and consistent with the report's stated rc/results. Build/vet logs are intentionally 0 bytes (empty stdout, rc=0 recorded in summary).
- **7698/7703 UNKNOWN conclusion:** `cross-repo-403.txt` contains raw rc=128/403 and local missing-object checks for both `colab-lab@d6f88f8` and `newapi@c5c4073`; UNKNOWN is correctly not promoted to PASS.
- **New issues recorded by 7706:** section 7 contains broker HTTP 400 on empty `git-receive-pack` probe POST (with `http.postBuffer` workaround), 7701 report-branch WIP history churn, beta advance during audit, and cross-repo 403. Verified present.

This audit re-checked the prior report's branch/unique/marker/evidence and key remote refs; it did not re-run 7701/7702 product smokes (that lane was itself a pure audit report, and its raw rerun logs are present and internally consistent). Verdict **PASS**.

## 5. 7695 — precursor-b silent length (D)

Evidence handle: `evidence/7695-precursor-b.txt`.

Checks:
- `git ls-remote origin refs/heads/fix/pipeline-precursor-audit-b-20261222` -> rc **0**, stdout_bytes **0** (branch absent). Full-head scan finds no `precursor` branch except unrelated `fix/pipeline-precursor-c-20261222@b55f923b`.
- Local `git branch -a` has no precursor branch; `cat-file -e refs/heads/fix/pipeline-precursor-audit-b-20261222^{commit}` rc=128.
- Control-plane inbox `/home/collin/.local/state/bridge/lane-inbox/fix-pipeline-precursor-audit-b-20261222` (read via MCP): contains only `.lock`, `.rate.json`, and `1-start-20261221T190126Z.json` (seq=1 start; summary says rebuilding isolated clone/report+PLAN/acceptance/push checkpoint). **No milestone, done, or blocked events**; no branch/commit/marker in start event.

Nuance against task shorthand “无inbox”: there is a launcher-written `1-start` event, but there is **no completion/lifecycle inbox output** and no pushed branch. Combined with silent-length status, verdict is **D** (no deliverable/head/report to verify). No re-dispatch or recovery performed (outside this lane's report-only scope).

## 6. All-phases: touched resources / absent behavior / debts into PLAN

| Resource | Audit action | If nonexistent / missing | Debt -> PLAN |
|---|---|---|---|
| Audit branch `fix/audit-sample-7704-7706-20261222` + `reports/audit-sample-7704-7706-20261222/*` | Report/evidence/checkpoints pushed to this branch only | Missing branch => recreate from `main` and reapply report; no product files touched | None; push workaround `http.postBuffer=268435456` if broker empty-probe 400 recurs |
| `/work/okx` shallow local checkout + broker remote `stickland1101/okx.git` | Read-only checks (`rev-parse`, `cat-file`, `ls-remote`) | Local lacks `bd53665`; broker returns 403 => cannot verify 7704; stays UNKNOWN | Request/provision okx repo capability or provide authoritative local/full ref incl. `bd53665`; rerun head/unique/report/diff/smoke then |
| Control-plane `lane-inbox` dirs for 7704/7706/7695 | Read-only receipt/inbox verification via MCP workspace | Missing receipt => cannot confirm lane completion; no writes made | None (audit evidence only) |
| Remote refs `beta@176a35c2`, `main@2fc3e39c`, `fix/audit-sample-7701-7703-20261222@ca205f9e`, `fix/merge-pipeline-batch0-20261222@c1abaee1` | Independent `ls-remote`/ancestry/diff checks | If missing/unreachable => UNKNOWN for dependent route | None for current state; transient broker 502/522 retried |
| Target branch `fix/pipeline-precursor-audit-b-20261222` | Verified absent remotely/local; target 7695 verdict D | Absent => no report/diff/head/completion to audit | Owner decision: re-dispatch precursor-b or explicitly abandon; keep D until pushed branch + done receipt exist |
| Carried debts from audited 7706 report | Verified disclosed, not claimed done | N/A (report-only audit) | Keep open: (1) 7701 `deploy/systemd/bridge-deploy-agent.service` absent + `PIPELINE_ENABLED` prod unverified + real Docker smoke unavailable (no docker binary); (2) 7702 `legacy_mirror` -> native `EnqueueLane` cutover, real dispatcher lease/session, prod canary UNKNOWN, `laneq` compatibility removal after native writes; (3) 7698 (colab-lab) / 7703 (newapi) need repo capability, remain UNKNOWN; (4) broker empty receive-pack probe 400 fix on broker side |
| Broker git relay (bridge/okx) | `ls-remote`/fetch/push path during audit | Transient 502/522 observed; retry succeeds for bridge; okx remains 403 | Record transient broker availability issue; keep retry/checkpoint discipline; cross-repo okx capability debt above |

## 7. New-issue section

1. **Broker cross-repo 403 for okx blocks 7704 verification.** `git -C /work/okx ls-remote --heads origin` returns HTTP 403 (one earlier attempt returned 522); local `/work/okx` is shallow `main@8a00167` without `bd53665`. Receipt claims 10/10 all C cannot be independently audited; 7704 stays UNKNOWN. Needs okx repo capability/provisioning and rerun.
2. **Bridge broker transient 502 during audit reads.** First evidence attempt for 7706/7695 `ls-remote` returned HTTP 502; immediate retries (5/5 rc=0) and refreshed evidence succeeded. Keep as broker availability noise; retry before treating refs as absent (7695 absence was confirmed by clean rc=0 empty exact-ref query and full-head scan).
3. **7695 precursor-b ended without completion artifact.** Only `1-start` inbox exists; remote branch `fix/pipeline-precursor-audit-b-20261222` is absent (only unrelated `fix/pipeline-precursor-c-20261222` exists). Treated as silent-length **D**; needs owner re-dispatch/abandon decision.
4. **Carried open issue from 7706 (still valid):** broker rejects git's empty 4-byte `0000` receive-pack auth probe with HTTP 400; workaround `http.postBuffer=268435456`; broker-side fix recommended.

## 8. Evidence index

- `evidence/gate0.txt` — Gate0 raw positive checks
- `evidence/control-plane-inbox-receipts.txt` — 7704/7706 control-plane done receipts (read-only; no secrets)
- `evidence/7704-cross-repo-403.txt` — okx local missing commit + broker 403 raw
- `evidence/7706-reaudit-branch-evidence.txt` — 7706 branch unique/marker/diff, 7701 report branch/beta ancestry, evidence sizes
- `evidence/7695-precursor-b.txt` — absent target branch + start-only inbox raw

AUDIT-SAMPLE-7704-7706-DONE
