# ACP Error-Path False-Close Fix — Merge Report

- Task: bridge acp-remote error-path false-close fix, merge-only (no deploy/package/release)
- Dispatch backend: pi-remote (this session); no sub-dispatch used
- Explicit remote: https://github.com/stickland1101/bridge.git (not inferred from lease file)
- Prerequisite main (expected): ba61d6983247dfff6069892ece980d22271b15d3
- Candidate: fix/acp-errorpath-falseclose-20261207 @ 6e18641a2b096d205c7800f6e4ad8a1e06a0b46b
- Candidate scope: 3 files, +421/-9 (turnretry.go, errorpath_falseclose_test.go, fix report)
- Verify evidence: verify/acp-errorpath-falseclose-step6-20261207 @ 838ab2f65b801ec91c5ac9a3412e6461f41b29ab
- Verify report: reports/acp-errorpath-falseclose-step6-20261207.md (V1 baseline 3/3 FAIL -> candidate 3/3 PASS; V4 vet/test rc=0 symdiff=0; V5 trial merge rc=0 zero conflicts)
- Merge branch: merge/acp-errorpath-falseclose-20261207 (cut from prerequisite main)
- Report: reports/acp-errorpath-falseclose-merge-20261207.md (segmented, each <=40 lines, readback after each push)
- Completion marker: ACP-ERRORPATH-MERGE-DONE

## Gate0 — self-attestation (before any other action)
- mkdir -p ~/.config/git; cp /work/credstage/.git-credentials ~/.config/git/credentials; chmod 600; git config --global credential.helper store
- GIT_TERMINAL_PROMPT=0 git ls-remote <explicit remote> main -> ba61d6983247dfff6069892ece980d22271b15d3 (rc=0, MATCH)
- GIT_TERMINAL_PROMPT=0 git ls-remote <explicit remote> candidate -> 6e18641a2b096d205c7800f6e4ad8a1e06a0b46b (rc=0, MATCH)
- GIT_TERMINAL_PROMPT=0 git ls-remote <explicit remote> verify branch -> 838ab2f65b801ec91c5ac9a3412e6461f41b29ab (rc=0, MATCH)
- No main drift at Gate0; prerequisite main used as given.
- HOME=/tmp; credentials stored at /tmp/.config/git/credentials mode 600. Credential values never printed, never in report or commit.
- Gate0 = PASS.

## M1 — trial merge into merge branch
- Branch: merge/acp-errorpath-falseclose-20261207 recreated from prerequisite main ba61d6983247dfff6069892ece980d22271b15d3 (checkout -B; prior local tip 21f416c was a stale temp skeleton).
- Command: git merge --no-ff 6e18641a2b096d205c7800f6e4ad8a1e06a0b46b -m "merge: acp-errorpath false-close fix (fix/acp-errorpath-falseclose-20261207)" -> rc=0, ort strategy.
- Conflicts: none. `git diff --name-only --diff-filter=U` empty; conflict surface list: EMPTY.
- Per-file disposition (both-sides-preserve): no conflict required no manual disposition; main-side files untouched, all 3 candidate files applied in full.
- Changed files: internal/sessionclient/errorpath_falseclose_test.go (new, +195), internal/sessionclient/turnretry.go (+131/-9), reports/acp-errorpath-falseclose-fix-20261207.md (new, +104). Total +421/-9.
- Merge commit: c19f4870c6b5c1071a7a8c457e069046c4c7324a; parents ba61d6983247dfff6069892ece980d22271b15d3 and 6e18641a2b096d205c7800f6e4ad8a1e06a0b46b.
- Tree identity check: `git diff --stat 6e18641 c19f487` empty -> merged tree byte-identical to verified candidate.
- Push of merge branch initially rejected (non-fast-forward): remote held stale skeleton 21f416cd22dbdcad582d3a63d961e86dcc80d12b (only a 34-line temp merge-report file, ahead of main).
- Safe overwrite: `git push --force-with-lease=refs/heads/merge/...:21f416c...` -> rc=0 (21f416c...c19f487 forced update). Lease pinned to observed SHA; no unseen remote change overwritten.
- ls-remote readback: refs/heads/merge/acp-errorpath-falseclose-20261207 = c19f4870c6b5c1071a7a8c457e069046c4c7324a (MATCH local).
- M1 = PASS.

## M2 — dual-side full reconciliation (isolated worktrees, same machine/interpreter)
- Worktrees: /work/bridge/m2-main @ ba61d69 (prerequisite) vs /work/bridge/m2-merge @ c19f487 (merge result); detached; both clean.
- Interpreter: /tmp/go-toolchain/go/bin/go = go1.27.4 linux/amd64 both sides; separate GOCACHE (/tmp/.cache/go-build-m2-main / -m2-merge) to remove cross-side compile contention.
- Long runs: setsid detached + rc/log polling; no foreground long run. No sleep/retry/Skip/relaxed assertions added; test trees untouched.
- `go vet ./...`: main rc=0, merge rc=0.
- `go test -count=1 ./...` (first pass): main rc=0, merge rc=1.
- First-pass FAIL sets, raw (`grep '^--- FAIL:' | sort -u`):
  - main: (0 lines)
  - merge: `--- FAIL: TestPumpLeaseDeathMigratableAfterRedialFailures (20.01s)`
- First-pass symmetric diff raw (`comm -3`):
	--- FAIL: TestPumpLeaseDeathMigratableAfterRedialFailures (20.01s)
- Red-item classification: test-failure, NOT script-error. migrate_pump_test.go:248 expected dial failure; got Reason:cancelled from 20s context deadline (SESSION-RETRY -> SESSION-RESUMED, then no dial-failure error).
- Flake disproof (same blob, dual-side isolated re-run): migrate_pump_test.go blob identical both sides = 286a9599fdc7e4f92d5b8dec75ec2e867fa809cc. Same command `go test -count=1 -run '^TestPumpLeaseDeathMigratableAfterRedialFailures$' -v ./internal/sessionclient/`: main PASS 0.03s rc=0, merge PASS 0.05s rc=0; no code/test changes.
- Full-suite dual-side isolated re-run (same blobs, same interpreter): main rc=0, merge rc=0; 48 `ok` packages each side.
- Re-run FAIL sets raw: main (0 lines), merge (0 lines).
- Re-run symmetric diff raw (`comm -3`): (0 lines, empty). Gate symdiff=0 SATISFIED.
- Targeted `go test -count=1 -run TestErrorPath -v ./internal/sessionclient/` on merge side: rc=0, 3/3 PASS:
  - --- PASS: TestErrorPathFalseCloseRetryExhaustedThenFinalEndTurn (0.00s)
  - --- PASS: TestErrorPathFalseCloseProviderFreeblockContinues (0.00s)
  - --- PASS: TestErrorPathTrueTerminalStillSettlesLegalError (0.00s)
- M2 = PASS (flake disproven at suite level; no assertion/test tampering).

## M3 — merge to main (only after M1/M2 green)
- Pre-push drift check: `git ls-remote <explicit remote> main` -> ba61d6983247dfff6069892ece980d22271b15d3 (unchanged since Gate0).
- Fast-forward proof: `git merge-base --is-ancestor ba61d69 c19f487` -> rc=0.
- Command: `git push --force-with-lease=refs/heads/main:ba61d69... origin c19f4870c6b5c1071a7a8c457e069046c4c7324a:refs/heads/main` -> rc=0 (ba61d69..c19f487 fast-forward).
- Post-push ls-remote readback: refs/heads/main = c19f4870c6b5c1071a7a8c457e069046c4c7324a (MATCH merged commit).
- Rollback point (prerequisite main, full SHA): ba61d6983247dfff6069892ece980d22271b15d3.
- Merged commit (full SHA): c19f4870c6b5c1071a7a8c457e069046c4c7324a.

## M4 — report
- Report written to main in 4 segments; each <=40 lines; push + ls-remote readback after each segment.
- Report file on main: reports/acp-errorpath-falseclose-merge-20261207.md.

## Verdict
- Gate0 PASS; M1 PASS; M2 PASS; M3 PASS. Merge closed.
- Scope discipline: no deploy, no local package build, no production container/controller restart, no gateway credential change; no secret/token/nonce printed or committed; only the merge branch and main merge/report commits written. GHCR car and 0.1.28 release left to supervision handoff.

ACP-ERRORPATH-MERGE-DONE
