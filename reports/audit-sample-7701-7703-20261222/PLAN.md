# Audit PLAN — samples 7701 / 7702 / 7698 / 7703

- Branch: `fix/audit-sample-7701-7703-20261222` (report only; do not merge beta/main)
- Marker: `AUDIT-SAMPLE-7701-7703-DONE`
- Gate0: PASS (see `evidence/gate0.txt`)

## Scope
1. 7701 bridge merge batch0: beta `9ac2112455ae60b1da8d15db8310f7d35cc045ec`, report branch `c1abaee10a38da9ba8dd9b586e7ac2b419876bbd` (unique 5 over beta baseline `47def9e9`).
2. 7702 bridge queue-bindings: `8562fc3c6704e8993d36f97e82ac0f8c4c0e5b0a`, unique 2 over `main 2fc3e39c`.
3. 7698 colab-lab colab-merge-thin3b: target beta `d6f88f8` (cross-repo).
4. 7703 newapi newapi-upstream-gap: target `c5c4073` (cross-repo).

## Debts / open checks
- [ ] 7701 independent diff review + real entrypoint/tests/smoke rerun.
- [ ] 7702 independent diff review + real cold-start smoke rerun + owner entrypoint.
- [ ] 7698 ls-remote/report/diff/smoke (broker 403 currently -> UNKNOWN, not PASS).
- [ ] 7703 ls-remote/report/diff/smoke (broker 403 currently -> UNKNOWN, not PASS).
- [ ] Verify shadow/debt registrations: deploy systemd unit, PIPELINE_ENABLED prod, Docker real smoke.
- [ ] Final per-route verdict PASS/B-/reject/D; push report + marker; ls-remote self-check; done notify.
