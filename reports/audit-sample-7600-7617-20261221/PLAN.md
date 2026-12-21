# PLAN — audit sample 7600 / 7605 / 7617

- [x] Gate0 positive checks and isolated clone `/tmp/lane-audit2203/bridge`
- [x] Verify bridge remote heads/unique counts/markers/sections for 7605 and 7600 audit branches
- [x] Reproduce settlement gate + entrypoint smokes for 7600's PASS route (7590)
- [x] Reproduce cross-repo 403 and local object absence for 7617/7587/7592/7578/7593/7595
- [x] Finalize per-route verdicts, new issues, full-process section, marker
- [ ] Debt: obtain colab-lab-bound capability and independently verify 7617 `fix/colab-audit-scope2-20261221` @ `23f988f` vs `main 9af8612` (head, unique=1, marker, smoke, 7496 beta 1a6b887)
- [ ] Debt: obtain newapi/okx/one-agent read capability (or patches) and re-audit 7587/7592/7578/7593/7595 exact heads
- [ ] Debt: retain audit-target branches until review closes or record full immutable commit + patch; 7571 branch `fix/owner-entrypoint-verify2-20261221` is deleted remotely (commit 8c9cd79 still fetchable)
- [ ] Debt: update audit-lane final self-check to cite final pushed head, not only checkpoint (observed in 7605/7600 reports)
- [ ] Push audit branch checkpoint/final only; no merge beta/main; no deploy
