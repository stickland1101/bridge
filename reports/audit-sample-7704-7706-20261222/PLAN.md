# Audit PLAN — samples 7704 / 7706 / 7695

- Branch: `fix/audit-sample-7704-7706-20261222` (report only; never merge to beta/main)
- Marker: `AUDIT-SAMPLE-7704-7706-DONE`
- Gate0: PASS (see `evidence/gate0.txt`)
- Final status: 1 PASS (7706) / 1 UNKNOWN (7704) / 1 D (7695) / 0 B- / 0 退回; pure report, no module smoke.
- Repo: `bridge`; cross-repo: `okx` (7704).

## Scope
1. 7704 okx-validate-co: done receipt branch `fix/okx-validate-co-20261222` @ `bd53665` (`OKX-VALIDATE-CO-DONE`, claimed 10/10 all C) -> **UNKNOWN** (cross-repo 403; local okx lacks commit).
2. 7706 audit-sample-7701-7703: branch `fix/audit-sample-7701-7703-20261222` @ `ca205f9e` -> **PASS** (unique >0, marker, conclusions evidence-backed).
3. 7695 precursor-b: remote branch `fix/pipeline-precursor-audit-b-20261222` -> **D** (branch absent, start-only inbox, no completion output).

## Completed audit checks
- [x] Gate0 positive checks + evidence.
- [x] 7704 control-plane done receipt read; local `/work/okx` shallow head/object checks; cross-repo `ls-remote` 403 recorded; verdict UNKNOWN, not PASS.
- [x] 7706 remote head vs receipt; unique count over `main`=2 and over baseline `22504a0d`=1; marker in REPORT/PLAN; report-only tree; evidence logs present and consistent; spot-checked 7701 report branch (`c1abaee1` 5 unique over `47def9e9`, only report +111), beta ancestry (`9ac21124`/`8562fc3c` ancestors of `176a35c2`), 7698/7703 403 evidence, and 7706 new-issue section.
- [x] 7695 exact remote branch absent (`ls-remote` rc=0 empty), full scan only unrelated precursor-c; control-plane inbox start-only (no milestone/done/blocked); verdict D.
- [x] False-DONE check: none found; 7706's UNKNOWN verdicts remain UNKNOWN and debts disclosed.
- [x] Final report with per-route verdicts/evidence handles, all-phases resource section, new-issue section, pure-report/no-smoke note.
- [x] Push this branch only + `ls-remote` self-check + done `lane_notify`.

## Debts carried into PLAN
### Our audit findings
1. **7704 okx capability:** broker 403 on `stickland1101/okx.git` and local shallow okx missing `bd53665`. Provision/request okx repo access (or authoritative checkout including `bd53665`), then rerun head/unique/report/diff/smoke; keep UNKNOWN until then.
2. **7695 precursor-b:** target branch `fix/pipeline-precursor-audit-b-20261222` absent and inbox has only `1-start`; owner decision to re-dispatch the precursor audit lane or abandon it; keep D until branch + done receipt exist.
3. **Broker availability:** transient 502/522 observed on `ls-remote` reads; retry before concluding absence. Broker empty receive-pack probe 400 remains an open broker-side issue (workaround `http.postBuffer=268435456`).

### Carried from audited 7706 report (not re-opened as done)
4. 7701: add/wire `deploy/systemd/bridge-deploy-agent.service`; provision/verify prod `PIPELINE_ENABLED`; run real Docker engine smoke at canary (audit host lacks docker).
5. 7702: cut over `legacy_mirror` materialization to native `EnqueueLane`; replace owner-derived fallback lease with real dispatcher lease/session; verify prod canary; remove `laneq` compatibility bridge after native writes verified.
6. 7698 (colab-lab `d6f88f8`) and 7703 (newapi `c5c4073`): need broker repo capability; remain UNKNOWN until rerun.

## Final notification
- `lane_notify` lane_id `audit-sample-7704-7706-20261222`, kind `done`, branch `fix/audit-sample-7704-7706-20261222`, marker `AUDIT-SAMPLE-7704-7706-DONE`, commit = pushed head after `ls-remote` self-check.
