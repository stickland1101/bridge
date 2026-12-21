# check_user_feedback broker os error 2 — OS2 verification

Lane: `feedback-os2` / `fix/check-user-feedback-os2-20261218`
Marker: `CHECK-USER-FEEDBACK-OS2-DONE`
Date: 2026-12-18
Repo: `stickland1101/bridge` only.

## Gate0

- hostname: `a8e0504e8c9e` (not `hcss-ecs-47d5`)
- `/work`: exists
- Result: PASS, continue.

## Old heads: already merged

Both heads named by the task are ancestors of `main` (`4c29f40`):

| head | subject | in main |
|---|---|---|
| `70a7cc9` | fix(mcp-workspace): preserve errno on check_user_feedback broker gate | yes |
| `b672308` | fix(acp-remote): fail closed when takeover loses lane_notify MCP provider | yes |

`70a7cc9` reached main through merge `1a751f1` (beta). `b672308` is
likewise contained in main. Nothing was rewritten or re-fixed.

## Current main behaviour (verified, not assumed)

`deploy/codeg-mcp-workspace.py` has `_broker_socket_state()` +
`broker_unavailable()`:

- ENOENT / ENOTDIR -> explicit "broker socket unavailable ... does not
  exist" result instead of forwarding and bubbling `os error 2`;
- EACCES / EPERM -> permission error with the original detail, never
  reported as "does not exist";
- any other OSError -> original detail preserved;
- path present -> `None` (call proceeds), re-checked on every call so a
  recovered broker is picked up without restart;
- the checked path is the `--socket-path` value from argv (both
  `--socket-path X` and `--socket-path=X`), so it stays configurable.

This is the intended fail-soft contract documented in `docs/mcp-tunnel.md`
(§5.1): broker tools return a clear local error when the socket is
unavailable; lane/workspace tools are unaffected. The fix is already in
main, so no production code was changed.

## FAIL_TO_PASS (new regression, pre-fix failure)

New test:
`test_broker_gate_enotdir_and_eperm_classification`.

Run against the pre-fix module (`70a7cc9^:deploy/codeg-mcp-workspace.py`)
with the same test file:

```
FAIL: test_broker_gate_enotdir_and_eperm_classification
AssertionError: 'permission denied' not found in 'check_user_feedback
unavailable: broker socket unavailable: .../codeg-delegation-8.sock does
not exist (broker round-trip would fail with os error 2). ...'
```

Root cause of the failure: the old code used `os.path.exists()`, which
swallows every OSError (including EPERM) as "missing". Assertions were not
weakened: the test requires EPERM to keep "permission denied" and the
original detail and to *not* say "does not exist".

Second added test
`test_broker_gate_rearms_when_configured_socket_disappears` pins the
configured-path + re-check behaviour (appears -> allowed, disappears ->
gated again). It is a characterisation guard, green before and after.

## PASS_TO_PASS

On main + this branch:

```
python3 deploy/test_codeg_mcp_workspace_socket.py
Ran 30 tests in 0.192s
OK

python3 deploy/test_codeg_mcp_workspace_degraded.py
Ran 2 tests in 1.186s
OK
```

## Changed files

- `deploy/test_codeg_mcp_workspace_socket.py` (2 regression tests)
- `reports/check-user-feedback-os2-20261218.md` (this report)

## New problems

None.
