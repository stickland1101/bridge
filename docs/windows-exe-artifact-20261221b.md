# Windows exe artifact: version output must include commit (20261221b)

Lane: `fix/windows-exe-artifact-20261221b`
Marker: `WINDOWS-EXE-ARTIFACT-B-DONE`
Base: `f3d96344f2c4` (main at lane start)

## BEFORE (already verified in the prior lane; re-used, not re-investigated)

- `bash scripts/build-windows.sh` rc=0; produced `bridge-windows-amd64.exe`
  (~20M, `PE32+ console x86-64`), `SHA256SUMS`, `VERSION`,
  `install-bridge.ps1` / `uninstall-bridge.ps1`.
- ldflags only injected `main.Version`: running the binary reported
  `bridge deadbee` rc=0 while `HEAD=f3d96344f2c4`.
- Go already embeds `vcs.revision=f3d96344f2c4161f9efa5454f066d4bbc948657c`
  (visible via `go version -m`), but it is not shown by `bridge version`.
- `cmd/bridge/main.go:39` and `:118` both print `bridge %s` with `Version`.
- `deploy/docker/Dockerfile` injects `-X main.Version=${VERSION}` only.
- `.github/workflows/windows-build.yml:37` resolves main version to the
  7-char short SHA.

## Failing assertion (must fail before the fix, pass after)

`bridge version -full` output does not contain the build commit: today the
`version` subcommand ignores extra args and prints only `bridge <Version>`.

## Compatibility constraint

`internal/credgate/gate.go:probeBridgeVersion` runs `<bridge> --version` and
takes the **last whitespace field** as the version for an exact match against
`BRIDGE_CRED_LANE_VERSION`. Therefore the legacy outputs
(`--version`, `-v`, `version`) must keep the exact shape `bridge <Version>`.
Full information is added as an opt-in (`version -full`) plus a help line;
`deploy/docker/run-control-docker.sh` also consumes `bridge version` verbatim.

## Plan

1. `cmd/bridge/main.go`: add `Commit` ldflags variable; resolve commit from
   `Commit`, else `runtime/debug` `vcs.revision`; `version -full` prints
   Version + commit; help shows the commit. Legacy outputs unchanged.
2. `scripts/build-windows.sh`: inject `-X main.Commit=$COMMIT`
   (`COMMIT` env or `git rev-parse HEAD`), keep `main.Version` behavior.
3. `.cnb.yml` windows-exe job(s): pass `COMMIT` from the CI checkout.
4. Acceptance script: legacy shape + `version -full` contains commit
   (ldflags path and vcs fallback), cross-compile Windows amd64.

## AFTER (branch head at settlement)

- Commit: `0f7efe278c8c` on `fix/windows-exe-artifact-20261221b`.
- `cmd/bridge/main.go`: `Commit` ldflags var; resolve order
  `Commit` -> `runtime/debug` `vcs.revision`; `version -full` prints
  `bridge <Version> commit <Commit>`; `--help` adds a `commit:` line.
  Legacy `--version` / `-v` / `version` stay exactly `bridge <Version>`.
- `scripts/build-windows.sh`: `COMMIT` env or `git rev-parse HEAD`, injected
  as `-X main.Commit`; `.cnb.yml` passes `COMMIT="${CNB_COMMIT:-$(git rev-parse HEAD)}"`
  at all 5 windows-exe call sites.

Acceptance (`scripts/acceptance-windows-exe-version-20261221b.sh`):

```
BEFORE rc=1: FAIL: version -full missing injected commit: [bridge deadbee]
AFTER  rc=0: PASS: ldflags Version+Commit: legacy=[bridge deadbee] full=[bridge deadbee commit abc1234def5678]
             PASS: vcs fallback: [bridge deadbee commit 408daf5a0511...]
             PASS: no-vcs degrades: [bridge deadbee]
             PASS: windows exe: PE32+ executable (console) x86-64, for MS Windows, 8 sections
             ACCEPTANCE PASS windows-exe-version-20261221b
```

Smoke:

| Module | Exact command | Result |
| --- | --- | --- |
| cmd/bridge binary | `bridge --version` / `version` / `version -full` / `--help` / vcs-only build `version -full` | rc=0; `bridge deadbee`; `bridge deadbee commit abc1234def5678`; help shows commit; fallback shows real HEAD |
| scripts/build-windows.sh | `VERSION=0f7efe2 COMMIT=<head> ARCHES=amd64 OUT=/tmp/... bash scripts/build-windows.sh` | rc=0; 20M `PE32+ executable (console) x86-64`; `sha256sum -c SHA256SUMS` OK; `go version -m` has `vcs.revision=<head>`; exe contains commit+version strings |
| .cnb.yml | `python3 -c 'yaml.safe_load(...)'`; call-site count | YAML parses; 5 windows-exe call sites carry COMMIT. CNB pipeline itself cannot run locally (alternative evidence only; verified on next CNB build) |

`go test ./cmd/bridge ./internal/credgate ./internal/credtools ./internal/server`:
two final full runs rc=0. One earlier run had transient `internal/server`
flakes (`TestLegacySessionInLifecycleTable`, then `TestDestroyEscapedTruncates`);
both pass in isolation and no `internal/server` file is touched by this lane.

Release credentials: not written. Publishing the exe to the public
`bridge-release` still needs the main session / `BRIDGE_RELEASE_PAT`.

New problems: none introduced by this change. Observed pre-existing
`internal/server` test flakiness under load (see above); suggestion is to
investigate the process-table timing assumptions separately.
