# ROOTFIX-A2AFIX：a2a-server 部署缺 bearer token 与 ACP adapter 接线

日期：2026-12-02
分支：`rootfix-a2afix-20261202`
基线：`main` @ `0507e82`（GHCR `bridge-control:0507e82` 已部署到控制面）

## 根因

`cmd/a2a-server` 在本轮硬化后启动时强制要求两样东西，但仓库部署路径（compose +
entrypoint）一个都没传：

1. `auth.go` 的 `newBearerGuard` 在没有 token 时直接返回错误
   （`no bearer token configured (set -bearer-token-file)`），`main.go` 里
   `resolveBearerTokens` 也要求至少一个 token。
2. `main.go` 在没有 `-acp-command` 时报
   `a2a-server: -acp-command is required to serve real ACP turns`。

`deploy/docker/compose.control.yml` 的 a2a-server command 与
`deploy/docker/entrypoint-a2a-server.sh` 都只传了 addr/backend/store/signing-key，
于是**任何按仓库 compose 的新部署都会崩溃循环**（旧镜像 e9071dc 没有这两个强制，
所以此前健康）。这是仓库级缺陷，不只是本机配置问题。

控制镜像本身也缺 adapter：Dockerfile 的 control 阶段是 Alpine，只装了 node/npm，
没有 `claude-agent-acp`（只有 executor 阶段把发布包烘进 `/opt/bridge/acp-bun`）。

## 改动

| 文件 | 改动 |
|---|---|
| `deploy/docker/compose.control.yml` | a2a-server command 增加 `-bearer-token-file`（state volume 的 `a2a/bearer-token`）、`-acp-command /opt/bridge/acp-bun/claude-agent-acp`、`-acp-env-file`（state volume 的 `a2a/acp.env`）、`-cwd`（state volume 里的可写 scratch workspace）；挂宿主 `/lib64`、`/lib/x86_64-linux-gnu`、`/etc/ld.so.cache`（glibc 运行时）；`HOME` 指到 state volume 的 `a2a/home`（rootfs read_only，adapter/claude 要写配置）；`CLAUDE_CODE_EXECUTABLE` 指向镜像内 `claude`。 |
| `deploy/docker/entrypoint-a2a-server.sh` | 校验 token 文件（存在/可读/含有效行），缺失时打印**可操作**报错与生成命令+重启命令后退出，不再无声崩溃循环；补齐 `-acp-command`/`-acp-env-file` 默认值并校验 adapter 可执行；acp env 文件缺失时创建空 0600 文件并告警（service 仍 healthy，turn 待补凭据）；签名 key 逻辑保留，命令行已给时不再告警；从不打印 token/key/凭据值。 |
| `deploy/docker/Dockerfile` | control 阶段 `COPY --from=executor /opt/bridge/acp-bun /opt/bridge/acp-bun`，并在构建期断言 adapter/claude 可执行。 |
| `deploy/docker/README.control-compose.md` | a2a-server 行 + 专节：两个必传参数、token/acp.env 生成方式、adapter 与 glibc 挂载理由、三条验证 curl。 |
| `cmd/a2a-server/deploy_test.go` | 回归守卫：compose 必传三参数/glibc 挂载/state volume、compose 不得内联密钥、Dockerfile control 阶段必须带 adapter、entrypoint `sh -n`、缺 token/空 token/缺 adapter 的可操作报错、无 command 时默认参数、token 值不进 argv/日志、缺 acp.env 时创建 0600 空文件。 |

不改 bearer 强制语义。

## adapter 方案与理由

**镜像内路径**（`COPY --from=executor`），不挂宿主 `~/.codeg/npm-global`。

- 仓库级可复现：control 镜像自带 adapter，新机器照仓库 compose 就能起，不依赖某台
  宿主上的 npm 全局安装布局。
- 版本确定：复用 executor 阶段已经 sha256 校验的 claude-agent-acp v0.109.1 发布包
  （含 `claude` CLI），与执行端完全同版本，不重复下载。
- 运行时依赖：该二进制是 bun 编译、glibc 动态链接（`/lib64/ld-linux-x86-64.so.2`），
  Alpine/musl 自身跑不起来。compose 挂宿主 `/lib64`、`/lib/x86_64-linux-gnu`、
  `/etc/ld.so.cache`，与 mcp-relay 跑 glibc 版 `codeg-mcp` 的既有做法一致，已在线上验证。
- 宿主 npm 路径方案需要同时挂 `~/.codeg/npm-global`、其 node_modules 与 `claude` CLI，
  路径/布局随宿主变化，不符合“仓库级修复”。

## 验证（执行器，非控制面，未做 docker build）

干净 worktree（`0507e82` + 本分支改动）：

```
$ go build ./...                                              # OK
$ go vet ./cmd/a2a-server/...                                 # OK
$ go test -count=1 ./...                                      # exit 0, 47 个包 ok, 0 FAIL
$ bash test/a2a/scripts/smoke-a2a-server.sh                   # exit 0
  UNAUTHORIZED=PASS (HTTP 401)
  CARD=PASS
  REAL_TURN=PASS          # 真实 ACP turn（adapter=claude-agent-acp, claude CLI）
  FILE_STORE=PASS         # 未签名 401/403, 签名 200
  SESSION_RESTART=PASS
  SMOKE=PASS
```

entrypoint 等价本地运行（用本仓库 entrypoint 脚本 + 构造的 token/acp.env/签名 key，
端口 18997，token 值不打印）：

```
healthz=200
card_without_token=401
rpc_without_token=401
card_with_token=200
card_schemes=bridge-bearer
```

缺 token 文件时的输出（节选，含生成命令）：

```
ERROR: bearer token 文件不存在：...
  ... python3 -c 'import secrets; print(secrets.token_urlsafe(32))' > ~/.local/state/bridge/a2a/bearer-token
  然后重启：docker compose -f deploy/docker/compose.control.yml up -d a2a-server
```

## 部署注意（交给监督）

1. 镜像由 GitHub Actions 构建，**没有本地 docker build**；拉取新 `bridge-control:<sha>`。
2. 控制面宿主已有 `~/.local/state/bridge/a2a/bearer-token`（0600），无需重新生成。
3. 宿主 `~/.local/state/bridge/a2a/acp.env`（0600）需要写 adapter 凭据
   （`ANTHROPIC_AUTH_TOKEN` / `ANTHROPIC_BASE_URL` / `ANTHROPIC_DEFAULT_SONNET_MODEL`
   等）；缺失时 service 仍 healthy，但真实 turn 会失败，entrypoint 会告警。
4. `compose.override.yml` 里的临时 `-bearer-token-file` 可以撤掉，仓库 compose 已自带；
   override 若还传旧的 a2a-server command，会与仓库 command 合并/覆盖，部署前确认。
5. 新镜像的 control target 比之前大（多了 ~500MB adapter+claude），属预期。
