# PLAN — audit sample 7603 / 7610 / 7618

- [x] Gate0 positive checks (hostname != hcss-ecs-47d5, /work git repo, broker insteadOf, df sufficient)
- [ ] Live ls-remote heads/pins and unique counts for 7603/7610/7618
- [ ] 7603: verify merge-train-next11 report, beta 402346e..7bb058b, 11 merges + source refs deleted, rerun build/vet/gate
- [ ] 7610: verify audit-sample-7594-7599 @5e481ed unique=2, marker/sections/evidence, recheck cross-repo 403 boundary
- [ ] 7618: verify pool-collapse-colabh @a03f6ba report and rerun acceptance fail-first + expect-pass raw rc
- [ ] Check departure manifest + every UNKNOWN item; write report/new issues/full-process/self-check/marker
- [ ] Push audit branch only; no merge beta/main; no deploy
