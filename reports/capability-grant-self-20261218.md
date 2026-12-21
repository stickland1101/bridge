# Capability grant self-check 契约回归（20261218）

- Lane: `fix-capability-grant-self-20261218`
- Branch: `fix/capability-grant-self-20261218`
- Base: `origin/main` `4c29f40`
- Marker: `CAPABILITY-GRANT-SELF-DONE`

## Gate0 与环境

- hostname `676c7cdd4b62`，不是控制面 `hcss-ecs-47d5`；`/work` 存在且可用。
- `df -h /work /tmp` 可用空间 106G，满足 >=20G。
- `/work/bridge` 无 `.git`；使用现有 remote URL（broker rewrite 后）clone 到隔离目录
  `/tmp/lane-17242-capability-grant-self-20-22e0cf9f`，未读取或输出任何真实密钥值。

## 旧支核查

- 旧支 `fix/capability-grant-self-20261215` 已不在 `origin`，但提交 `9afd6b3`
  已是 `origin/main` 祖先（`git merge-base --is-ancestor 9afd6b3 origin/main` 退出码 0）。
- 端点实现在 main：`internal/credbroker/capability_self.go`
  （`GET /v1/capability/self`，并支持 `/v1/cred/v1/capability/self`），路由见
  `internal/credbroker/server.go` 的 DataHandler/AdminHandler。
- 结论：能力自查端点已包含，不重复实现；本分支补充契约回归并修复回归中发现的
  405 响应缓存头缺口。

## 改动

1. `internal/credbroker/capability_self_test.go` 新增
   `TestCapabilitySelfContractRepoRefAllowDeleteNoSecrets`：
   - 断言响应暴露绑定 `repo`、grant `ref_allow` 与 `delete=true`。
   - 断言原始 JSON 不含 `token` / `token_sha256` 键，响应体不含明文 token、
     `TokenSHA256`、上游密钥哨兵或密钥环境变量名。
   - 覆盖裸路径与 `/v1/cred` 前缀路径。
   - 断言 `POST /v1/capability/self` 的 405 响应带 `Cache-Control: no-store`。
2. `internal/credbroker/capability_self.go`：405 分支补
   `Cache-Control: no-store`，与成功/拒绝响应保持一致。

## FAIL_TO_PASS（现行 main 先失败）

在未改生产代码前，仅先加入上述回归测试并运行：

```text
$ go test -count=1 -run 'TestCapabilitySelfContractRepoRefAllowDeleteNoSecrets' -v ./internal/credbroker
=== RUN   TestCapabilitySelfContractRepoRefAllowDeleteNoSecrets
    capability_self_test.go:404: 405 Cache-Control = "", want no-store
--- FAIL: TestCapabilitySelfContractRepoRefAllowDeleteNoSecrets (0.01s)
FAIL
FAIL	github.com/stickland1101/bridge/internal/credbroker	0.013s
```

修复 405 响应头后同测试通过（见下）。端点本身的 repo/ref_allow/delete 与无密钥
断言在 main 上原本已通过，旧支已合入是原因；红测捕获的是 405 缓存头契约缺口。

## PASS_TO_PASS 与验证

目标端点回归：

```text
$ go test -count=1 -run 'TestCapabilitySelf' -v ./internal/credbroker
=== RUN   TestCapabilitySelfReturnsOwnGrantsWithoutSecrets
--- PASS
=== RUN   TestCapabilitySelfRejectsMissingUnknownExpiredRevoked
--- PASS
=== RUN   TestCapabilitySelfMergeGrantCoordinatesVisible
--- PASS
=== RUN   TestCapabilitySelfAIKeyViaXAPIKeyNoStoreNoSecrets
--- PASS
=== RUN   TestCapabilitySelfContractRepoRefAllowDeleteNoSecrets
--- PASS
PASS
ok  	github.com/stickland1101/bridge/internal/credbroker	0.021s
```

相关包全量回归：

```text
$ go test -p 2 -timeout=240s -count=1 ./internal/credbroker
ok  	github.com/stickland1101/bridge/internal/credbroker	41.554s

$ go test -timeout=180s -count=1 ./internal/credtools
ok  	github.com/stickland1101/bridge/internal/credtools
```

## 新问题

无。
