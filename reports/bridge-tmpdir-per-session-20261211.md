# bridge 起 pi 时按会话隔离 TMPDIR（2026-12-11）

## 结论

bridge 起 pi 的两条远端路径现在都会把 `TMPDIR` 指向该会话自己的 sessions 根下的 `tmp` 子目录（`<sessionsDir>/tmp`）。会话/子进程写临时文件时不再落到租约共享的 `/tmp`，从根上消除同租约多 lane 的日志/缓存碰撞。

目标分支：`fix/bridge-tmpdir-per-session-20261211`（基底 `main` = `2459f33ac8cf3040de6a6db44898075e24ae41ec`）。

## Gate0 / 环境

- hostname `8da3101a1f3b`（非控制面 `hcss-ecs-47d5`）。
- `/work` 存在；`/work/gitcred-stage/.git-credentials` 存在；凭据可用（目标仓库可新建）。
- 隔离目录 `/work/bridge-lane-tmpdir`；未触碰 `/work/bridge` 或其他 lane 工作区。
- `df -h /work`：overlay 95G 可用（13%），远高于 2G 停止线。
- 远端 `main` 实测为 `2459f33`，目标分支在推送前不存在。
- Go 1.27.5 租约上原本未缓存；下载到 `/tmp/lane-tmpdir-70252a08/goroot`，GOMODCACHE/GOCACHE 均放在 lane 专属目录。

## 代码复核（4455 结论复验，成立）

1. `internal/server/exec.go` 的 `buildEnvHome` 把 `TMPDIR=/tmp` 写进基础环境；`exec` 路径可用 `req.Env` 覆盖。
2. `internal/server/session.go:811` 用 `buildEnvHome(s.cfg.ChildHome, nil, ...)` 起会话，没有 extra env 注入点，所以 session 路径无法从请求侧覆盖 `TMPDIR`。
3. `cmd/bridge/shim.go` 的 `remoteEnvArgv` 是 session 路径唯一的可行注入点：它构造远端 `/bin/sh -c` wrapper，export 后 exec 原始 argv；wrapper 的 `TMPDIR` 会覆盖基础环境的 `/tmp`。resume 重连复用同一个 `dialArgv`，因此整条会话（含重连）的 `TMPDIR` 保持不变。
4. `SyncPiAuth` 调用点确认不与 shim 共用 helper：`cmd/acp-remote/main.go` 与 `cmd/acp-remote/migrate.go` 各自经 `buildArgv`/`envPairs` 下发环境，必须单独覆盖。

## 实现

新包 `internal/sessiontmp`：

- `Root(h)`：与 shim 原有 `remoteSessionsDir` 同规则（`BRIDGE_REMOTE_SESSION_DIR` > health.PiSessionDir > child_home 推导），shim 原函数改为委托它，避免两处规则漂移。
- `Dir(root)`：返回 `<sessions root>/tmp`；根为空时不注入。
- `Ensure(ctx, c, dir, logf)`：执行一次远端 `mkdir -p`，失败只记 `SESSION-TMP-MKDIR-FAIL` 并返回 false，绝不阻塞建会话。
- `MergeEnv(envPairs, dir)`：返回副本并覆盖已有 `TMPDIR`，不修改入参（换后端时不残留上一条租约的值）。

覆盖点：

1. shim（`cmd/bridge/shim.go`）
   - `prepareBackend` 用 fs API 预建会话 tmp 目录并记失败日志。
   - `remoteEnvArgv(argv, sessionsDir)` 在 wrapper 里 `mkdir -p && export TMPDIR=...`；路径经 `shSingleQuote` 转义。mkdir 失败只向 stderr 记一行，继续 exec（保持执行端默认 `/tmp`），不阻塞会话。
   - `sessionsDir` 由 `tryBackend` 透传到 `runRemoteSession` → `remoteEnvArgv`。
2. acp-remote（`cmd/acp-remote/main.go`、`cmd/acp-remote/migrate.go`）
   - 新增 `(*acpRunner).envPairsForSessionTmp(ctx, c, h)`；在 `runTargets` 和 `prepareMigrationLease` 的 `buildArgv` 调用前把 `TMPDIR=<sessionsDir>/tmp` 合入 envPairs（目录创建失败则回退原环境）。
   - 因此普通派发、延迟绑定、跨租约迁移三条 ACP 路径都覆盖到；每条落点独立计算，不串味。

## 测试

- 新增/更新：`internal/sessiontmp/sessiontmp_test.go`、`cmd/bridge/shim_ca_test.go`、`cmd/acp-remote/sessiontmp_test.go`。
  - 覆盖 sessions 根推导、tmp 目录拼接、env 覆盖与入参不变、创建失败只记日志且不阻塞、wrapper 中 TMPDIR 注入与含单引号路径的 shell 转义、ACP 回退路径。
- `go test -count=1 ./internal/sessiontmp/... ./cmd/bridge/... ./cmd/acp-remote/...`：全绿。
- `go test -count=1 ./...`：全绿（全部包 ok，无 FAIL）。

## 仍需保留的任务书约束

本次只改 bridge 的注入逻辑，不改工具自身。仍有硬编码 `/tmp`、不认 `TMPDIR` 的工具（例如 `/tmp/okx-merge-branch.log`、`gocache-*`、`/tmp/.acp-env` 等），任务书里要求写入会话专属子目录的约束必须继续保留；本改动不能替代那条约束。

## 范围外

未合 main、未部署、未重启 harness、未改生产配置/凭据、未碰其他 lane 工作区或 Prized/ModelScope 相关内容。

BRIDGE-TMPDIR-PER-SESSION-DONE
