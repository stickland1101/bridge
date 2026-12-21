# Capability grant self-check endpoint (lane 0428)

- Lane: `lane-capgrant0428` (worktree `/work/lane0428-03`, temp `/tmp/lane0428-03`)
- Branch: `fix/capability-grant-self-20261215`
- Base: `beta` `0037a6836293e1ce7ee80c4c5752295c625deb59`
- Marker: `CAPABILITY-GRANT-SELF-0428-DONE`

## Gate0 / isolation

- Current sandbox hostname `c9eac8140162` (not control-plane `hcss-ecs-47d5`).
- `/work` exists and is writable; `df` available space `107G` (>= 20G threshold).
- Work is isolated in `/work/lane0428-03`; session temporary files and Go toolchain
  live under `/tmp/lane0428-03/`. No shared `/tmp` writes.
- Credentials were used only through the capability broker/git credential helper;
  no credential value was read or echoed.

## Endpoint status and contract

`GET /v1/capability/self` (also reachable through the data-plane prefix
`/v1/cred/v1/capability/self`) is already present in `beta` via commit
`6788d9698b768f0aa5a6a1c5b45f4a4d4062319f` (merged in
`5400be8418536b34422085e75f477dfaec7ae7fe`, marker
`CAPABILITY-GRANT-SELF-2048`). This branch keeps that implementation and adds
regression coverage rather than duplicating the endpoint.

Self-check contract verified by tests:

- Only `GET` is accepted; other methods return 405.
- Authentication accepts `Authorization: Bearer <token>`,
  `Authorization: Basic base64("x-access-token:<token>")`, or `X-Api-Key: <token>`.
- Missing, unknown, expired, and revoked tokens return 401 with
  `token-missing` / `token-invalid` / `token-expired` / `token-revoked`.
- Active tokens receive only their own coordinates: capability ID (SHA-256
  12-hex prefix), kind, repo, lane/lease/trace/session/backend, issued/expires/
  max-expires, renew count, status, grants (`entry`, `ops`, `ref_allow`,
  `ref_deny`, `force`, `delete`, `merge_ref`, `allow_integration`, `grant_type`,
  AI `models`/`quota_tokens`/`hosts`), and top-level `merge_refs`.
- The response never contains the plaintext token, `token_sha256`, or upstream
  credential/secret values; responses are `Cache-Control: no-store`.

## Change on this branch

Added `TestCapabilitySelfAIKeyViaXAPIKeyNoStoreNoSecrets` in
`internal/credbroker/capability_self_test.go`:

- Exercises an AI capability key via `X-Api-Key` and via Basic auth (`cbk_`).
- Verifies `200`, `Cache-Control: no-store`, `Content-Type: application/json`,
  and that only grant coordinates are returned.
- Asserts the body contains neither the plaintext key, the capability hash,
  `token_sha256`, nor the configured upstream secret sentinel / env name.

Existing self-check tests cover git grant `ref_allow`/`ref_deny`,
`allow_integration` and explicit `merge_ref` visibility, expiry/missing/invalid/
revoked denials, and no token/hash/secret echo in responses.

## Backtest results

Toolchain: Go `1.27.5` downloaded into `/tmp/lane0428-03/toolchain`; module cache,
build cache, GOPATH, and TMPDIR all under `/tmp/lane0428-03`.

Targeted endpoint tests:

```text
$ go test -p 2 -timeout=180s ./internal/credbroker -run 'TestCapabilitySelf' -count=1 -v
=== RUN   TestCapabilitySelfReturnsOwnGrantsWithoutSecrets
--- PASS: TestCapabilitySelfReturnsOwnGrantsWithoutSecrets (0.01s)
=== RUN   TestCapabilitySelfRejectsMissingUnknownExpiredRevoked
--- PASS: TestCapabilitySelfRejectsMissingUnknownExpiredRevoked (0.01s)
=== RUN   TestCapabilitySelfMergeGrantCoordinatesVisible
=== RUN   TestCapabilitySelfMergeGrantCoordinatesVisible/explicit_merge_ref
=== RUN   TestCapabilitySelfMergeGrantCoordinatesVisible/legacy_allow_integration
--- PASS: TestCapabilitySelfMergeGrantCoordinatesVisible (0.01s)
    --- PASS: TestCapabilitySelfMergeGrantCoordinatesVisible/explicit_merge_ref (0.00s)
    --- PASS: TestCapabilitySelfMergeGrantCoordinatesVisible/legacy_allow_integration (0.01s)
=== RUN   TestCapabilitySelfAIKeyViaXAPIKeyNoStoreNoSecrets
--- PASS: TestCapabilitySelfAIKeyViaXAPIKeyNoStoreNoSecrets (0.00s)
PASS
ok  	github.com/stickland1101/bridge/internal/credbroker	0.053s
```

Full related package regression:

```text
$ go test -p 2 -timeout=180s ./internal/credbroker -count=1
ok  	github.com/stickland1101/bridge/internal/credbroker	88.112s
```

Secret-echo check: PASS — all endpoint success/denial tests assert the response
body contains no plaintext capability token, no `token_sha256`/hash, and no
upstream secret sentinel or env name.

## 新问题

- 目标分支 `fix/capability-grant-self-20261215` 在 origin 上原本不存在，但端点实现已由
  `6788d96` / merge `5400be8` 合入 `beta`，且历史 marker 为
  `CAPABILITY-GRANT-SELF-2048`，与本次任务 marker `CAPABILITY-GRANT-SELF-0428-DONE`
  不一致；前任 5270 未留下可查分支或提交记录。建议后续统一 lane/marker 与分支追踪，
  避免重复实现同一端点。
- 会话迁移使本沙箱的 `/work` 与 `/tmp` 被重建，先前 worktree 与 Go 工具链丢失；已从
  本地完整仓库重建隔离 worktree 并重跑全部测试。建议迁移时保留或显式恢复工作目录。
- 迁移后的会话未暴露 `lane_notify` MCP 工具（调用返回 tool not found），无法补发本轮
  milestone/done 通知；迁移前 seq 1–3 已成功发送。建议恢复控制面 MCP 连接后补发
  `done`（lane_id `lane-capgrant0428`，branch 与 commit 见本报告）。
