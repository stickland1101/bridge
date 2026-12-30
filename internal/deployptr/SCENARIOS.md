# trunk-gate-2 scenarios (frozen Then, 2026-12-29)
change_kind=infra; required=integration,acceptance,regression
S1 Given pointer train A sha=old digest=sha256:00, When flip candidate sha=abc digest=sha256:deadbeef ci/traffic/disk ok via cmd/deploy-pointer, Then rc=0 result=flipped pointer=abc/sha256:deadbeef/B (build never moves pointer; only gated flip does)
S2 Given train B, When flip ok candidate, Then train=A (manual trains alternate A<->B; unknown/empty train starts A)
S3 Given any gate bad (missing sha, unpinned digest, ci_not_ok, traffic_budget, disk_budget, noop same sha+digest), When flip, Then rc=1 result=<gate reason> pointer unchanged
S4 Given cur=new/sha256:11/B prev=old/sha256:00/A, When rollback, Then rc=0 result=rolled_back pointer=prev
S5 Given prev unpinned or same sha as cur, When rollback, Then rc=1 pointer unchanged
S6 Given invalid mode or bad flag, When run, Then rc=2 no pointer output
S7 Given bool gates omitted (default false), When flip, Then rc=1 ci_not_ok (no implicit green)
