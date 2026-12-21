# A2A TCK + golden-task harness — implementation report

- Date: 2026-11-28
- Branch: `a2a-tck-golden-20261128`
- Base: remote `main` @ `ef8296d693da2e34d76a1189874f014960b4ee38`
- Actual landing: **Colab remote executor (`qoder-cn-remote`)**, clean worktree
  `/work/tck-golden-work` cloned from the remote branch point. Not run on the
  local control plane.
- Checkpoint commit: `4b9567b` (harness); this report is a follow-up commit.

## Environment installed this session

| tool | version / source |
|---|---|
| Go | 1.27.4 (installed to `/usr/local/go` this session; repo `go 1.27`) |
| a2a-go | `github.com/a2aproject/a2a-go/v2 v2.9.0` |
| a2a-cli | v0.5.0 (`go install github.com/a2aproject/a2a-cli@latest`, binary `a2a-cli`) |
| a2a-tck | `github.com/a2aproject/a2a-tck` @ `5e6f37c`, venv CPython 3.15.1 via `uv` |

All three upstream tools downloaded and ran; nothing in this report is
fabricated. The Go stub uses the real a2a-go SDK (not a hand-written JSON-RPC
stub), so the fallback path described in the brief was not needed.

## What was built (`test/a2a/`, new files only)

| path | purpose |
|---|---|
| `stubserver/` | A2A 1.0 stub server: a2a-go `AgentExecutor`, card, golden manifest + unified-diff helpers |
| `stub/main.go` | `go run ./test/a2a/stub` runner |
| `harness/` | backend-agnostic client dial + golden verdict (does not import the stub) |
| `cmd/golden/main.go` | standalone golden runner against any card URL |
| `scripts/run-tck.sh` | upstream TCK runner (clone/install/run, JSON-RPC, MUST level) |
| `scripts/run-cli.sh` | a2a-cli `card get` (discover), `send`, `send --stream` |
| `scripts/check-version-header.sh` | missing/unsupported `A2A-Version` ⇒ `-32009` |
| `scripts/run-golden.sh` | golden task + verdict against a card URL |
| `scripts/run_all.sh` | end-to-end harness (TCK opt-in via `RUN_TCK=1`) |
| `testdata/goldenfix/` | pristine fixture replayed by the verdict |
| `README.md` | contract, commands, pass criteria, integration points |
| `*_test.go` | 6 integration tests (below) |

`go.mod`/`go.sum` changed only to add `a2a-go/v2 v2.9.0`; as an indirect
requirement `golang.org/x/net` moved `v0.26.0 → v0.60.0`. No existing business
file was touched. The stub and its scripts are test-only; `stubserver` confines
golden workspaces to `-base-dir` and validates every relative path.

## Verification (actual commands/results)

```
$ go build ./...                 # OK
$ go vet ./...                   # OK
$ go test ./test/a2a/ -v -count=1
--- PASS: TestGoldenTask (1.26s)
--- PASS: TestInputRequiredApproval (1.12s)
--- PASS: TestAgentCardReadable (0.00s)
--- PASS: TestVersionHeaderEnforced (0.00s)
--- PASS: TestRotationResume (1.93s)
--- PASS: TestSSEDisconnectRecovery (1.50s)
PASS  github.com/stickland1101/bridge/test/a2a  5.830s
```

`test/a2a/scripts/run_all.sh` (stub + version + a2a-cli + golden) prints
`ALL CHECKS PASSED` and exits 0. `RUN_TCK=1 …` runs the TCK too and exits 1
because of the known stub gaps listed below.

### Golden verdict (the judgment rules)

Computed only from A2A artifacts + the pristine fixture, never from stub
internals. All checks passed for the golden, approval and CLI runs:

```
PASS result.present                 PASS manifest.hasExpectedFile  calc/calc.go
PASS result.reportsChanged          PASS manifest.entriesHashed   1 entries
PASS result.green                   PASS patch.applies
PASS artifact.patch.present         PASS manifest.hashesMatch     mismatched=[]
PASS artifact.manifest.present      PASS tests.green               ok goldenfix/calc
PASS manifest.patchHash             (patch sha256 == manifest.patchSha256)
```

### Version guard (`A2A-Version`)

`check-version-header.sh` against the stub:

- no header → `"error":{"code":-32009,…requested "0.3", served "1.0"}`
- `A2A-Version: 99.0` → `-32009`
- `A2A-Version: 1.0` → result returned, no error

The same is asserted as a Go test (`TestVersionHeaderEnforced`), including the
raw JSON-RPC `SendMessage` path.

### Rotation / resume

`TestRotationResume`: turn 1 edits `calc/calc.go` on lease 1; the workspace
(including `.a2a/manifest.json`) is copied to lease 2; turn 2 reuses the **same
`contextId`** on a new server, edits `docs/notes.md`, reports
`resumed=true, priorManifestPresent=true, priorManifestIntact=true`, keeps the
turn-1 hash, and the merged manifest has both files. Both patches are replayed
onto a pristine tree: hashes match the restored manifest and `go test ./...`
passes.

### SSE disconnect recovery

`TestSSEDisconnectRecovery` drops the stream after `WORKING`, then recovers with
`SubscribeToTask` (observed: `recovered task … via SubscribeToTask`) and falls
back to `GetTask` polling if subscription fails. The task ends `COMPLETED`, not
`FAILED`.

### INPUT_REQUIRED approval

`TestInputRequiredApproval`: task parks in `INPUT_REQUIRED`; a follow-up message
on the same `taskId`/`contextId` with `{"x-bridge-approval": true}` resumes the
same task, which completes with a valid patch/manifest.

### a2a-cli (v0.5.0)

```
$ a2a-cli card get -a http://127.0.0.1:19999
Name: bridge-golden-stub … Interfaces: JSONRPC (A2A v1.0) … Streaming: true
$ a2a-cli send -a … "hello from cli"
Status: completed; Artifacts: [..] hello from cli
$ a2a-cli send -a … --stream "streaming hello"
[status] working / [artifact] streaming hello / [status] completed
```

A golden task also ran through the CLI with `--metadata` and returned the three
artifacts. Note: v0.5.0 has **no `discover` subcommand**; `a2a card get` is the
discovery command and is what the harness runs (design §6 wording maps to it).

### Upstream TCK

Command: `scripts/run-tck.sh http://127.0.0.1:19999` (`--transport jsonrpc
--level must`). Result: **54 passed, 15 failed, 160 skipped**;
`compatibility.json` reports **62.7% MUST / 52.7% overall**.

Passing MUST areas include card discovery/structure/protocol, data-model
serialization, version handling (`VER-SERVER-002/003`), JSON-RPC envelope and
service params, send/stream/get/cancel lifecycle, multi-turn context, and
stream event ordering.

The 15 failures are **stub behavioural gaps, not harness failures** (the verdict
and scripts behave correctly):
fixed TCK scenario texts for artifacts/message responses (SUT is an echo stub),
`ListTasks` authentication, extended-card error code (`-32004` expected, SDK
returns `-32007`), `SubscribeToTask` terminal/nonexistent handling
(SDK yields instead of erroring), and unsupported-content-type rejection.

## Integration point: replacing the stub with the real a2a-server

The harness needs only a card URL; no verdict changes are expected.

1. Card at `/.well-known/agent-card.json`; JSON-RPC interface at the root URL,
   `protocolVersion "1.0"`, streaming `true`.
2. JSON-RPC at `/` via `a2asrv.NewJSONRPCHandler` (already enforces
   `A2A-Version` → `-32009`).
3. `AgentExecutor` honours `x-bridge-golden` (`op`, `file`, `find`, `replace`,
   `testCmd`, `requireApproval`), maps `workspace` from the ACP session
   (`contextId`), persists `.a2a/manifest.json`, emits `golden-result`, `patch`
   and `manifest` artifacts with `x-bridge-artifact` kind metadata.
4. `INPUT_REQUIRED` parks the task; `x-bridge-approval: true` resumes it.
5. Execution must survive client disconnect so `SubscribeToTask`/`GetTask` can
   recover.
6. Run `run-golden.sh` / `run-cli.sh` / `run-tck.sh` per backend × runtime
   against the real card URL.

## Unfinished / not verified (honest list)

- **Real a2a-server not exercised**: that package is being built on a parallel
  branch and is not on `main`; this work validates the stub only. The scripts
  are ready to point at it.
- **TCK is not fully green on the stub** (15 MUST failures above). A production
  backend must pass the JSON-RPC MUST level; the stub cannot without implementing
  TCK-specific scenario behaviour, which is out of scope for a fake executor.
- **Only the JSON-RPC transport is declared/tested.** gRPC and HTTP+JSON are not
  advertised by the stub; TCK requirements for them appear as not-run/failed in
  the aggregate report.
- **"Every backend × every runtime" was exercised on one stub backend only.**
  The harness is backend-agnostic by construction.
- TCK/a2a-cli require network access at install time (`uv` fetches CPython
  3.15; `go install` fetches modules); both succeeded here but are not vendored.
- `golang.org/x/net` indirect bump `v0.26.0 → v0.60.0` follows a2a-go's
  requirement; production bridge binaries do not import a2a-go.

## Notes for the next agent

- The stub serves JSON-RPC at `/`, not `/invoke` (TCK and a2a-cli expect root).
- a2a-go's in-memory TaskStore gob-encodes tasks; data-part payload structs must
  be `gob.Register`ed (done in `stubserver`).
- Unified diffs must emit `\ No newline at end of file` when the source file
  lacks a trailing newline, or `git apply` rejects the patch.