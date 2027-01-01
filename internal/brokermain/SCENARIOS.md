# trunk-gate-6 Broker main permission model
S1 happy: broker+allowlisted repo+main+green+FF+expected==current -> would-land/ok, audit line
S2 boundary: sha 39/40/41 hex, uppercase, candidate==current noop, feat/ empty, refs/heads/main exact
S3 error: session direct main denied (probe), non-allowlist, not-green, non-FF, stale-base, force, bad ref/actor
S4 wiring: credbroker.JudgeBrokerMainLand caller smoke
S5 regression: session feat push still allowed without green/FF; priority order stable
true_row_keywords: broker_main state=allowed, broker_main state=denied reason=session-main-forbidden, broker_main state=would-land
S4b wiring: GitRelay.handleReceivePack -> auditBrokerMainPush shadow audit row per non-delete command (feat/fix allowed, session main denied, delete skipped); enforcement stays AuthorizePush/checkAncestry
