# PLAN — audit sample 7624 (audit-sample-7600-7617 @ 56b8219d)

- [x] Gate0 positive checks (host, /work, git repo, insteadOf broker, df)
- [x] Fetch read-only targets: 7605 `d806e50a`, 7600 `637966a7`, 7590 `993ff885`, 7573 `60f5be5a`, 7571 `8c9cd79c`, sample `56b8219d`
- [ ] Machine gate on sample head: head != baseline, unique > 0, head-only marker
- [ ] Verify 7605 report facts (remote head, unique, marker/sections, self-check head claim)
- [ ] Verify 7600 report facts (remote head, unique, marker/sections, self-check head claim)
- [ ] Verify 7617 D-UNKNOWN: cross-repo 403 and local object absence (no whitewash)
- [ ] Verify 7571 deleted branch ref + fetchable commit 8c9cd79 and diffstats
- [ ] Reproduce settlement-gate smokes (self-test, make, strict PASS, equal-head RED)
- [ ] Reproduce entrypoint coldstart smoke (7571) and manual fixture (7590)
- [ ] Final per-item verdicts PASS/B-/return/D, new issues, full-process section, marker
- [ ] Push audit branch checkpoint/final only; no merge beta/main; no deploy

Debts:
- [ ] colab-lab read capability to verify 7617 `23f988f` vs `9af8612` (currently HTTP 403 -> UNKNOWN)
- [ ] newapi/okx/one-agent read capability to re-audit 7587/7592/7578/7593/7595 heads
- [ ] lane-inbox done receipts are not readable from this executor; receipt claims stay UNKNOWN unless原文 provided
