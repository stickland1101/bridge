# Capability placement v2（2026-12-17）

目标：同一任务的首次放置、重试和迁移都使用目标仓的 exact-repo capability；每次签发仍绑定所选放置租约。此 lane 不部署、不重启、不修改 insteadOf/refresh 注入。

## 起点证据

- 执行端 `1027dd293406`，`/.dockerenv` 和 `/work` overlay 均存在；约 106 GiB 可用。`/work/bridge/.git` 与 GitHub `insteadOf` 均缺失。使用仅此会话的 broker rewrite 和隔离 partial clone，基线 `a25c80792c9c1c192459c2d7d9f36fec0c833e28`。
- 修复前，同一已派发 capability 经 broker 查询 `refs/heads/main`：`bridge` 返回 `a25c807`，`colab-lab`、`one-agent`、`newapi` 均返回 HTTP 403（Git rc=128）。没有在这三个仓执行写入。

## 新问题

- 基线共享默认 ref policy 含 `investigate/*`，lease 的空 grants 会继承父权限；该路径不能作为这次 dispatch 的安全默认值。
- 正常远端启动先放置并签发，再收到 ACP `session/new`；若进程 `-cwd` 只是占位，启动时不能依赖稍后才到的 `params.cwd` 作目标仓证明。
