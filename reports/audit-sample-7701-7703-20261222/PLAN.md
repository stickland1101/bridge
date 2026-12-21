# Audit PLAN — samples 7701 / 7702 / 7698 / 7703

- Branch: `fix/audit-sample-7701-7703-20261222` (report only; never merge to beta/main)
- Marker: `AUDIT-SAMPLE-7701-7703-DONE`
- Gate0: PASS (see `evidence/gate0.txt`)
- Final status: 2 PASS (7701, 7702) / 2 UNKNOWN (7698, 7703) / 0 B- / 0 退回 / 0 D; false-DONE none.

## Scope
1. 7701 bridge merge batch0: beta `9ac2112455ae60b1da8d15db8310f7d35cc045ec`, report branch `c1abaee10a38da9ba8dd9b586e7ac2b419876bbd` (5 unique over baseline `47def9e9`).
2. 7702 bridge queue-bindings: `8562fc3c6704e8993d36f97e82ac0f8c4c0e5b0a`, 2 unique over `main 2fc3e39c`; observed merged to beta `176a35c2` during audit.
3. 7698 colab-lab colab-merge-thin3b: target beta `d6f88f8` (cross-repo) -> UNKNOWN (403).
4. 7703 newapi newapi-upstream-gap: target `c5c4073` (cross-repo) -> UNKNOWN (403).

## Completed audit checks
- [x] Gate0 positive checks + evidence.
- [x] 7701 branch/tree/ancestry/diff review; independent build/vet/credbroker/deploy unittest/spec check; CLI deploy smoke with shim (refusal + escape PASS + `PIPELINE_ENABLED=0` hold).
- [x] 7702 source review; real-binary cold-start fixture, restart idempotency, owner race smoke, laneq smoke, deploy pytest, module go tests.
- [x] 7698/7703 ls-remote attempts; broker 403 recorded raw; local target commits absent; verdicts UNKNOWN, not PASS.
- [x] Shadow/debt verification: deploy systemd unit absent in `9ac21124`; `PIPELINE_ENABLED` prod unprovisioned; real Docker smoke unavailable (no docker binary); 7702 prod canary unverified; 7702 compatibility debts confirmed.
- [x] False-DONE check: none found; both DONE reports disclose their debts.
- [x] Final report written with per-route verdicts, new-issue section, all-phases touched-resource section, actual commands + rc.
- [x] Push report branch only + `ls-remote` self-check + lane_notify done.

## Debts carried into PLAN (from audited lanes)

### 7701 / merge batch0
1. Add/wire `deploy/systemd/bridge-deploy-agent.service` (referenced in `deploy/deploy_agent.py` docstring but absent from repo/deploy/systemd).
2. Provision/verify `PIPELINE_ENABLED` production config on host (only env-level behavior tested; `PIPELINE_ENABLED=0` hold verified locally).
3. Run real Docker engine smoke at keeper canary (audit host has no docker; tests use FakeDocker and CLI smoke used throwaway shim).
4. 7693 source branch had no in-branch report/marker file; only final merge report records it.
5. 7688 optional probe endpoint was cut; no 7495 promoter payload / `changes`/`trains` schema exists in repo.
6. Broker rejects empty (4-byte `0000`) git receive-pack probe POST with HTTP 400; workaround `http.postBuffer=268435456`; fix broker-side.
7. Whole-tree merge gate covers build+vet only (no gofmt/lint/full `go test`).
8. 7701 report branch history contains disposable WIP/probe commits (`31412494`, `1999c676`, `4d1137c9`, restored by `921002be`); clean net tree, not merged to beta.

### 7702 / queue-bindings realrows
1. Owner materializes queue rows as `legacy_mirror` via `UpsertLaneTicket`; later cutover producer to native `EnqueueLane` claims while keeping materializer as fallback.
2. Binding fallback lease is owner-derived `reconciler-owner:<lane>` when no lease metadata exists; real dispatcher should provide real lease/session IDs.
3. No deploy performed; production canary remains UNKNOWN until merged/deployed by merge batch and verified.
4. `laneq` still writes legacy SQLite + shadow mirror; remove compatibility bridge only after native writes verified.

### Cross-repo
5. 7698 (colab-lab `d6f88f8`) and 7703 (newapi `c5c4073`) require broker repo capability/provisioning; rerun head/report/diff/smoke only after access is granted. Keep UNKNOWN until then.

## Final notification
- `lane_notify` lane_id `audit-sample-7701-7703-20261222`, kind `done`, branch `fix/audit-sample-7701-7703-20261222`, marker `AUDIT-SAMPLE-7701-7703-DONE`.
