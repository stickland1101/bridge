# A2A conformance + golden-task harness (`test/a2a`)

This package is the acceptance harness for the A2A 1.0 bridge work described in
`reports/a2a-bridge-cross-runtime-design-20261128.md` §5 P1 and §6. It covers:

- **TCK** — run the upstream `a2a-tck` against a Go A2A server (MUST level, JSON-RPC).
- **a2a-cli** — `card get` (discover), `send`, `send --stream` against every backend.
- **Version guard** — a request without `A2A-Version` must get JSON-RPC `-32009`.
- **Golden task** — edit a file → run tests → return patch + manifest artifacts;
  the verdict re-applies the patch to a pristine tree, checks every sha256 and
  runs the tests itself.
- **Rotation/resume** — the same `contextId` continues on a new lease, the
  restored manifest is verified before being extended.
- **SSE recovery** — drop the stream, recover with `SubscribeToTask`, fall back
  to `GetTask` polling; the task must end `COMPLETED`.
- **INPUT_REQUIRED** — approval loop on the same `taskId`.

## Stub disclaimer

`stubserver/` + `stub/` are a **fake executor used only by tests**. They do not
talk to any ACP agent and must never be deployed. The harness's verdict logic
(`harness.VerifyGolden`) does **not** import the stub: it re-declares the
artifact payload types and judges only the A2A artifacts plus a pristine tree,
so it keeps working when the stub is replaced by the real `a2a-server` backend.

The stub serves JSON-RPC at `/` (the A2A convention the TCK expects) and the
card at `/.well-known/agent-card.json`. Golden workspaces must stay under
`-base-dir` (default: OS temp dir); `testCmd` is executed with `sh -c` and is
therefore trusted input for a test-only process.

## Golden-task contract (integration point with a2a-server)

Request metadata (request-level `metadata`, or message metadata):

```json
{
  "x-bridge-golden": {
    "op": "edit_and_test",
    "workspace": "/abs/path",
    "file": "calc/calc.go",
    "find": "return a - b",
    "replace": "return a + b",
    "testCmd": "go test ./...",
    "requireApproval": false
  }
}
```

`workspace` is **stub-only**: a real server derives the workspace from the ACP
session mapped to `contextId`. Everything else is the real contract.

Response artifacts (kind is in artifact metadata `x-bridge-artifact`):

| kind | content | requirement |
|---|---|---|
| `golden-result` | JSON `GoldenResult` (`ok`, `green`, `changed`, `resumed`, `priorManifestIntact`, `testOutput`) | present |
| `patch` | unified diff, `git apply -p1` compatible | present, sha256 == manifest.patchSha256 |
| `manifest` | JSON `{version, contextId, files:[{path,sha256,size}], patchSha256}` | present; every entry has a sha256 |

The manifest is also persisted by the server at `<workspace>/.a2a/manifest.json`
so a restored lease can verify it on resume.

Continuation of an `INPUT_REQUIRED` task: send a message with the same `taskId`,
`contextId` and `metadata: {"x-bridge-approval": true}`.

## Running

Prerequisites: Go 1.27+, `git`, `patch`/git-apply; for TCK/a2a-cli: `uv`
(Python 3.15 is fetched automatically) and `a2a-cli` on `PATH`
(`go install github.com/a2aproject/a2a-cli@latest`, binary name `a2a-cli`).

```sh
# Unit/integration checks (in-process stub, ~15s)
go test ./test/a2a/ -v

# Full harness against a throwaway stub (go test + version + cli + golden)
test/a2a/scripts/run_all.sh

# Add the upstream TCK (slow, clones a2a-tck; expected to report the known
# stub limitations below, so this script exits non-zero)
RUN_TCK=1 test/a2a/scripts/run_all.sh

# Individually, against any backend URL (card URL for golden/cli):
test/a2a/scripts/run-tck.sh http://127.0.0.1:19999
test/a2a/scripts/check-version-header.sh http://127.0.0.1:19999
test/a2a/scripts/run-cli.sh http://127.0.0.1:19999
test/a2a/scripts/run-golden.sh http://127.0.0.1:19999/.well-known/agent-card.json [workspace]
```

`a2a-cli` has no `discover` subcommand in v0.5.0; `a2a card get` is the
discovery command (this is what `run-cli.sh` runs).

## TCK pass criteria

The TCK is the upstream conformance kit (`a2aproject/a2a-tck`). This harness
runs `--transport jsonrpc --level must`. Pass criteria for a production backend:
all JSON-RPC MUST requirements pass. Results land in
`$TCK_DIR/reports/compatibility.json` (default `~/.cache/bridge-a2a-tck`).

On the minimal stub the score is **62.7% MUST / 52.7% overall** with
`54 passed, 15 failed, 160 skipped` at MUST level. The known stub gaps are
behavioural (not harness): fixed TCK scenario texts for artifacts/message
responses, `ListTasks` authentication, extended-card error code (-32004 vs
-32007), and `SubscribeToTask` terminal/nonexistent handling. See the report
`reports/a2a-tck-golden-20261128.md` for the full list.

## Replacing the stub with the real a2a-server

The harness only needs a card URL, so the integration is:

1. Serve the card at `/.well-known/agent-card.json` with a JSON-RPC interface
   whose URL is the JSON-RPC root, `protocolVersion "1.0"`, streaming `true`.
2. Serve JSON-RPC at `/`; `a2asrv.NewJSONRPCHandler` already enforces
   `A2A-Version` and returns `-32009` on missing/unsupported versions.
3. Implement `AgentExecutor` that honours the `x-bridge-golden` metadata above,
   maps `workspace` from the ACP session (`contextId`), persists
   `.a2a/manifest.json`, and emits the three artifacts with kind metadata.
4. Park tasks in `INPUT_REQUIRED` and resume on `x-bridge-approval`.
5. Make sure streaming continues after a client disconnects (the stub finishes
   on a context-free timer) so `SubscribeToTask`/`GetTask` can recover.
6. Point `run-golden.sh`/`run-cli.sh` at the real card URL; `run-all` should be
   run per backend × runtime. No verdict code changes are expected.

## Files

| path | purpose |
|---|---|
| `stubserver/` | fake A2A server + golden manifest/diff helpers (test-only) |
| `stub/` | `go run ./test/a2a/stub` convenience binary |
| `harness/` | client dial + golden verdict (backend-agnostic) |
| `cmd/golden/` | standalone golden task runner against any card URL |
| `scripts/` | TCK, a2a-cli, version-header, golden and all-in-one runners |
| `testdata/goldenfix/` | pristine fixture replayed by the verdict |
| `*_test.go` | golden, rotation/resume, SSE recovery, INPUT_REQUIRED, card/version |