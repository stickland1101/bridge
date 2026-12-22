# CRED-DIRECT-S1-MINT-20261222

Branch: `fix/cred-direct-s1-mint-20261222` (base `5460d01597a45ef05fc1549963508db2740d33d9`)

## Scope
- GitHub App `git_app` credential kind: keystore-only RSA private key, no static secret fallback.
- Opt-in `direct_git` broker flag, default off; requires `keystore=true` and config entry validation.
- `/v1/direct/git/mint`: capability-authorized, fetch/read lane mint only, push/write mint broker-internal, RS256 App JWT, explicit `repository_ids:[id]`, 1h installation token cache with expiry skew, `DELETE` revocation, audit rows with SHA-256 token fingerprints only (fail-closed audit).
- Memory-only direct credential helper mode (`BRIDGE_CRED_DIRECT_GIT`, `BRIDGE_CRED_DIRECT_ENTRY`): `get` validates `https` + `github.com` + exact `owner/repo`, rejects write tokens/capability tokens, `store`/`erase` no-ops, no disk writes.
- Broker git relay uses direct mint for `git_app` entries; fetch/read and push/write tokens are separate.

## Modified surface manifest
| Path | Surface |
| --- | --- |
| `internal/credbroker/capability.go` | `KindGitApp = "git_app"` |
| `internal/credbroker/config.go` | `git_app` coordinate fields, `DirectGit` flag default off, validation and API base handling, `AppPrivateKey()` keystore-only |
| `internal/credbroker/keystore.go` | `git_app` kind policy/put/rotate/read support, RSA PEM validation, `ReadKeySecretFromKind` |
| `internal/credbroker/directgit.go` | Direct mint plane: RS256 JWT, explicit single-repo id resolution, cache/revoke, fingerprint audit, fail-closed denials |
| `internal/credbroker/directgit_test.go` | Mock GitHub API + ephemeral RSA key tests: default-off, config/PEM binding, mint/cache/push-denial/revoke/audit, fail-closed audit/upstream |
| `internal/credbroker/server.go` | Optional `DirectGit` field/route wiring (`EnableDirectGit`) |
| `internal/credbroker/gitrelay.go` | Relay credential route for `git_app` via direct mint (fetch/read or push/write) |
| `internal/credtools/githelper.go` | Direct mode helper `get` validation and broker mint exchange; in-memory only; store/erase no-op |
| `internal/credtools/direct_helper_test.go` | Helper direct mode tests: valid get, store/erase no-op, flag off, protocol/host/path denial, unsafe response denial |
| `cmd/cred-broker/main.go` | Opt-in startup wiring for direct mint plane |
| `cmd/cred-key/main.go` | `git_app` import/rotate kind handling and help |
| `internal/dash/creds.go` | Keystore UI kind list includes `git_app` |
| `reports/cred-direct-s1-mint-20261222.md` | This report/manifest |

## Verification
- `go build ./...` — rc=0
- `go vet ./...` — rc=0
- `go test ./...` — rc=0 (first run observed an unrelated flaky `internal/server` `TestDestroyDryRunSparesEscaped` failure; targeted rerun and subsequent full run passed)
- Targeted direct suite: `go test ./internal/credbroker -run TestDirectGit -count=1` — rc=0 (3 tests)
- Helper suite: `go test ./internal/credtools -run TestGitHelperDirectMode -count=1` — rc=0

## Smoke (real broker + mock GitHub API + helper invocation)
Module: `cmd/cred-broker` direct mint endpoint `/v1/direct/git/mint` and built `cmd/cred-git-helper get` against a local mock GitHub API (JWT RS256 verified by mock; explicit `repository_ids` and `permissions.contents` enforced; ephemeral RSA key only, no live GitHub access).

Exact commands (run in session temp dir `$DIR`, credentials redacted):
```
go build -o $DIR/bin/cred-broker ./cmd/cred-broker
go build -o $DIR/bin/cred-key ./cmd/cred-key
go build -o $DIR/bin/cred-git-helper ./cmd/cred-git-helper
openssl genrsa -out $DIR/app.pem 2048
$DIR/bin/cred-key init-key -key-file $DIR/master.key
cat $DIR/app.pem | $DIR/bin/cred-key import -store $DIR/state -key-file $DIR/master.key -name git/app -kind git_app -username x-access-token -upstream https://github.com -ops fetch,push -repos acme/demo -refs 'refs/heads/fix/*'
$DIR/bin/mock-mint $DIR/app.pem   # 127.0.0.1:18881
$DIR/bin/cred-broker -config $DIR/config.json -keystore-source keys_json   # 127.0.0.1:18882, direct_git=true
curl --unix-socket $DIR/admin.sock -X POST http://localhost/v1/capability -H 'Content-Type: application/json' -d '{"repo":"acme/demo","ttl_s":300,"grants":[{"entry":"git/app","ops":["fetch"],"ref_allow":["refs/heads/fix/*"]}]}'
curl -sS -w '\nHTTP_STATUS:%{http_code}' -X POST http://127.0.0.1:18882/v1/direct/git/mint -H "Authorization: Bearer $CAP" -H 'Content-Type: application/json' -d '{"entry":"git/app","repo":"acme/demo","op":"fetch"}'
printf 'protocol=https\nhost=github.com\npath=acme/demo.git\n\n' | env BRIDGE_CRED_DIRECT_GIT=1 BRIDGE_CRED_URL=http://127.0.0.1:18882 BRIDGE_CRED_TOKEN=$CAP BRIDGE_CRED_DIRECT_ENTRY=git/app $DIR/bin/cred-git-helper get
curl -sS -X DELETE http://127.0.0.1:18882/v1/direct/git/mint -H "Authorization: Bearer $CAP" -H 'Content-Type: application/json' -d '{"entry":"git/app","repo":"acme/demo","op":"fetch"}'
```
Result (redacted; `rc=0` for smoke harness):
```
capability issued (redacted) prefix=cbt_... length=47
{"access": "read", "cached": false, "entry": "git/app", "expires_at": "2026-12-22T16:53:55Z", "op": "fetch", "repo": "acme/demo", "token": "<redacted len=42>", "token_fingerprint": "sha256:09580885d2d551bb4400f8c1ade4986a7b3ea9a8d7226aec4bf7b8d3bba59e00"}
mint_http_status=200
mint_push_http_status=403 body={"code":"op-not-authorized","entry":"git/app","hint":"operation is not granted for this entry","op":"push","scope":""}
username=x-access-token
password=<redacted>
helper_rc=0
DISK_LEAK=no
delete_http_status=200 body={"entry":"git/app","op":"fetch","repo":"acme/demo","revoked":true,"token_fingerprint":"sha256:09580885d2d551bb4400f8c1ade4986a7b3ea9a8d7226aec4bf7b8d3bba59e00"}
mock_log:
mock: ready on 127.0.0.1:18881
mock: mint access=read repository_ids=[778899]
audit_fp_rows:
      1 "event":"direct_git.deny"
      2 "event":"direct_git.mint"
      1 "event":"direct_git.revoke"
AUDIT_LEAK=no
smoke completion rc=0
```
- Verified helper `get` returned a memory-only read credential from the mock-minted token; `ghs_smoke_` token values were absent from broker state/config/audit/helper output log and no secret material was printed.

## New issues
None in the S1 implementation. Real GitHub App private key and live GitHub canary were intentionally out of scope (key not available); this delivery uses an ephemeral fixture key and local mock GitHub API as required.
