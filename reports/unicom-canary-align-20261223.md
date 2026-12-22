# unicom canary alignment report (2026-12-23)

- Branch: `fix/unicom-canary-align-20261223`
- Base: `origin/main` (`3bd5903`) + cherry-picked `ab3f183` (true-canary package)
- Marker: `UNICOM-CANARY-ALIGN-DONE`
- Repo: `stickland1101/bridge` (isolated clone `/work/colab-unicom`)
- Status: settled awaiting merge; only the fix branch is pushed. Production
  `~/.config/bridge/backends.json` and `sched.json` were NOT modified; no
  `-backend colab` unpin was performed; `unicom` was NOT added to `routing.order`.

## What was aligned

1. **backends schema**: `allowed_roots` is a TOP-LEVEL map keyed by backend
   name (`internal/router/router.go` `Config.AllowedRoots`). An entry-level
   `allowed_roots` is ignored by `CwdFits` and now fails closed as
   `allowed-roots-misplaced-entry`.
   - New shared `deploy/canary/unicom-canary/backends-validate.mjs`.
   - `preflight-backends.mjs` validates real schema (top-level roots, exact
     `C:\work` + `C:\Windows\Temp`, single unicom alias, sched routing clean,
     token file `lstat` mode/size only, never contents).
   - `deploy/canary/pi-unicom-probe.json` `backendAlias` is now a complete
     canary config body (`backends[]` + top-level `allowed_roots`); Go consumer
     test `TestUnicomProbeCanaryEntry` updated and passing.
2. **installed_version**: new shared `deploy/canary/unicom-canary/codeg-api.mjs`
   reads codeg token without logging it, calls `acp_list_agents` /
   `acp_list_custom_agents`, checks cache versioned binary and nginx patch.
   `true-canary.mjs` PASS requires non-empty API `installed_version` OR the
   documented nginx `# codeg-ui-sdk-preflight-patch` custom-agent bypass; `null`
   with no patch is `installed-version` BLOCKED.
3. **unpin preflight**: new read-only `preflight-unpin.mjs` requires recorded
   real `TRUE-CANARY-PASS` evidence (rejects `fixture=1` / preflight-only
   evidence), explicit approval, clean backends/sched, safe token file stat,
   local pi-remote spec with exactly one `-backend colab`, API/local spec
   equality (args + binary sha256), enabled codeg agent, and installed_version
   gate. It never writes or flips.
4. **fixtures/runbooks**: updated prep/true-canary acceptance fixtures and docs
   (`docs/unicom-true-canary-20261222.md`,
   `docs/unicom-backends-restore-preflight-20261221.md`,
   `docs/unicom-pi-probe-canary-20261221.md`).

## First failing fixtures (before alignment)

- Old `preflight-backends.mjs --fixture` against the real-schema fixture
  (`test/fixtures/unicom-canary-align/backends-valid.json`, top-level
  `allowed_roots`, no entry-level roots):
  exact command:
  `HOME=/tmp/old-fixture-home node /tmp/old-unicom-canary/preflight-backends.mjs --fixture`
  raw `rc=2`, output:
  `PREFLIGHT-BLOCKED reasons=allowed-roots-mismatch ...`
  New module on the same fixture: raw `rc=0`,
  `PREFLIGHT-OK ... allowed_roots_scope=top-level ... fixture=1`.
- Old template/fixture shape put `allowed_roots` inside the backend entry; old
  preflight accepted it even though the real Go router ignores it. New
  `test/fixtures/unicom-canary-align/backends-nested.json` is rejected raw
  `rc=2` with `allowed-roots-misplaced-entry,allowed-roots-missing-top-level`.
- `preflight-unpin.mjs` did not exist at base (`git show
  HEAD:deploy/canary/unicom-canary/preflight-unpin.mjs` raw `rc=128`).

## Tests and raw rc (desensitized)

| Command | Raw rc | Result |
| --- | --- | --- |
| `go test ./internal/backendname ./internal/router ./internal/preflight ./internal/sched ./internal/agents ./cmd/acp-remote` | 0 | all packages ok |
| `node --check` on all 6 modified/new unicom-canary `.mjs` files | 0 | syntax OK |
| `bash -n` on 3 acceptance/test scripts | 0 | syntax OK |
| `bash test/unicom_canary_align_test.sh` | 0 | 19 pass / 0 fail |
| `bash scripts/acceptance-unicom-true-canary-20261222.sh` | 0 | 16 pass / 0 fail |
| `bash scripts/acceptance-unicom-canary-prep-20261221.sh` | 0 | 63 pass / 0 fail |

## Smoke section (real subprocess / HTTP / filesystem, fixture-backed)

| Module | Exact command | Desensitized raw rc / output |
| --- | --- | --- |
| `preflight-backends.mjs` | `HOME=/tmp/old-fixture-home node deploy/canary/unicom-canary/preflight-backends.mjs --fixture` (valid top-level fixture) | raw `rc=0`: `PREFLIGHT-OK ... allowed_roots=2 allowed_roots_scope=top-level ... token_mode=600 token_size=26` |
| `preflight-backends.mjs` | `HOME=/tmp/unicom-smoke-empty-home node deploy/canary/unicom-canary/preflight-backends.mjs` | raw `rc=2`: `PREFLIGHT-BLOCKED reasons=backends-unreadable ...` (missing prod file, no writes) |
| `preflight-unpin.mjs` | `bash test/unicom_canary_align_test.sh` (real node subprocess, real loopback HTTP codeg API server, real fs stat/hash, temp fixtures) | raw `rc=0`, 19/19 pass; includes `UNPIN-PREFLIGHT-OK ... installed_version=null installed_version_source=nginx-patch ...` and `installed_version=0.1.0 installed_version_source=api`; no token contents in output |
| `preflight-unpin.mjs` | `HOME=/tmp/unicom-smoke-empty-home node deploy/canary/unicom-canary/preflight-unpin.mjs` | raw `rc=2`: `UNPIN-PREFLIGHT-BLOCKED reasons=evidence-missing,approval-missing,...` |
| `true-canary.mjs` | `bash scripts/acceptance-unicom-true-canary-20261222.sh` (real node subprocess, real loopback health + codeg API HTTP servers, fake codeg-cli, real transcript/serve growth) | raw `rc=0`, 16/16 pass; fixture PASS lines include `installed_version=0.1.0 installed_version_source=api ... fixture=1` and `installed_version=null installed_version_source=nginx-patch ... fixture=1`; blocked cases rc=2 include nested roots, `-fallback`, unauthorized API, no `turn_end`, forbidden log, `os=linux`, missing codeg CLI |
| `true-canary.mjs` | `node deploy/canary/unicom-canary/true-canary.mjs --print-flip-plan` | raw `rc=0`; printed read-only unpin plan including `preflight-unpin.mjs` requirement |
| `cmd/acp-remote` canary template consumer | `go test ./cmd/acp-remote` | raw `rc=0` (`TestUnicomProbeCanaryEntry` passes) |

**No real unicom PASS claimed**: the real Windows unicom machine/codeg/nginx
state is not reachable in this sandbox (`UNKNOWN`), so the real lane remains
BLOCKED until run on the control plane with the runbook; no production config
or pin was changed.

## New issues

无新增阻断。已知限制（非新问题）：真实 unicom 机器与 codeg/nginx 状态不在本沙箱，
`true-canary.mjs --fixture` 的 PASS 仅为夹具验证（`fixture=1`），不可作为解除
`-backend colab` 钉子的证据；`preflight-unpin.mjs` 会拒绝夹具证据。
