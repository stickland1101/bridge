# transcript-sync 面硬编码旧执行端 IP 泛化（分支-only，未合入/未部署）

- 分支：`fix/transcript-sync-genericize-20261207`
- 基线 main：`d1508f9ccda3bf7cbddbb1de77a3d056f79c0b97`（派发时 `git ls-remote` 回读一致，无漂移）
- 远端：https://github.com/stickland1101/bridge.git（显式 URL，未从租约文件推断）
- 工作目录：`/home/collin/bridge/lane-ts-20261207`（自建克隆，未动他人 lane 目录）
- 范围：只改 transcript-sync 目标来源面；executor-link 已合入代码零重构；未写 main、未部署、未动启用门、未本地打包镜像。

## Gate0 证据

1. 凭据：`~/.config/git/credentials` 与 `~/.git-credentials` 均由 `/work/credstage/.git-credentials` 复制，权限 `600`（仅 stat，未打印内容）；`git config --global credential.helper store` 已设。
   ```
   /tmp/.config/git/credentials 600 397 bytes
   /tmp/.git-credentials 600 397 bytes
   helper: store
   ```
2. `GIT_TERMINAL_PROMPT=0 git ls-remote ... refs/heads/main` → rc=0，main 头：
   ```
   d1508f9ccda3bf7cbddbb1de77a3d056f79c0b97	refs/heads/main
   ```
3. Go：`go version go1.27.4 linux/amd64`，满足 go.mod `go 1.27`（GOTOOLCHAIN=local）。
4. 骨架空提交 `257c662` 已推分支成功（`git push -u origin` rc=0）。

## grep 全表与处置（8.219.203.228 + transcript-sync 目标引用）

### A. 旧执行端 IP `8.219.203.228`（代码/配置面）

| 文件:行 | 用途 | 处置 |
|---|---|---|
| `deploy/claude-transcript-sync.py:37` | `HOST` 默认写死旧 IP | **改**：目标改走 executor-link 配置（`BRIDGE_EXECUTOR_LINK`/`~/.config/bridge/executor-link.yaml`），`BRIDGE_EXECUTOR` 仅作显式覆盖（无写死默认） |
| `deploy/codeg-mcp-relay.py:156` | 传给 codeg-mcp 子进程的 `BRIDGE_EXECUTOR` 写死旧 IP | **改**：由配置解析（单执行端语义），非法配置 fail-closed 拒绝 spawn |
| `deploy/docker/compose.control.yml:292` | transcript-sync `BRIDGE_EXECUTOR` 默认写死旧 IP | **改**：默认留空 + 挂载 executor-link 配置 + 传 `BRIDGE_EXECUTOR_LINK` |
| `deploy/docker/control.env.example:13-14` | `BRIDGE_EXECUTOR=root@8.219.203.228` | **改**：默认留空，注释说明走配置 |
| `deploy/executor-link.example.yaml:3` | 注释（历史说明） | 保留（注释，非默认值） |
| `deploy/docker/compose.control.yml:39` | 注释（退役 path-mirror 说明） | 保留（注释） |
| `internal/executorlink/executorlink.go:5-6` | 包 doc 注释（历史） | 保留（executor-link 文档，非 transcript-sync） |
| `internal/executorlink/executorlink_test.go:304` | 断言脚本**不含**旧 IP 的守卫测试 | 保留（守护断言，正是我们要的） |

### B. transcript-sync 相关目标/入口引用（非 IP）

| 文件:行 | 用途 | 处置 |
|---|---|---|
| `cmd/acp-remote/main.go:1174,1183` / `cmd/bridge/agentwrap.go:617,670` | `BRIDGE_CLAUDE_TRANSCRIPT_SYNC` 指向 sync **二进制路径**（非 IP） | 保留（与目标来源无关） |
| `deploy/offload-keepalive.sh:49-52` | 常驻拉起 `claude-transcript-sync`（无 IP） | 保留（无写死目标，无需改） |
| `deploy/docker/run-control-compose.sh:43,49` | 进程管理（pkill/pidfile，无 IP） | 保留 |

### C. 其它 `BRIDGE_EXECUTOR_*` 消费者（不同变量，非本面）

`internal/execstate`、`internal/sched`、`internal/executor`、`internal/config` 使用的是 `BRIDGE_EXECUTOR_EVENTS/_DEAD/_STATE`、`BRIDGE_EXECUTORS` 等**不同**环境变量，与 transcript-sync 目标无关 → 全部保留。

### D. 文档/历史报告中的旧 IP

`docs/*`、`reports/*`（含 `reports/executor-link-merge-20261207.md` 的合入后跟进项）为历史记录 → 保留，不改。

### pin_host_key 说明

任务描述提到「offload-keepalive 的 pin_host_key 保留给 transcript-sync」。实测当前 main（D2 `e6a4980` 已删死 pin 本体）中 `deploy/offload-keepalive.sh` **已无 `pin_host_key`/host-key pinning 脚手架**；host-key 机制现落在 `deploy/ssh-known-hosts.sh` 的 `ensure_known_hosts`（供 executor-link 入口用），本刀**未触碰**。transcript-sync 自带 `StrictHostKeyChecking=accept-new`（TOFU），与目标来源解耦，泛化不影响其机制。

## 设计：采用 / 不采用理由

**采用（复用 executor-link 配置面）**：
- 目标清单、目标 ssh 目的地（`user@host` + 可选 `port`）全部来自 `executor-link.yaml`（同一份文件、同一 schema、同一路径解析 `BRIDGE_EXECUTOR_LINK` 或 `~/.config/bridge/executor-link.yaml`，与 `cmd/bridge/executorlink.go` 对齐）。
- **无目标空转健康**：配置文件缺失或 `targets` 为空 → 目标列表为空 → transcript-sync 主循环进入 idle（不连任何主机、不刷错日志、进程保活）；`--check/--once/--discover` 无目标时 `discover_target()` 返回 None → 退出码 1（与现行「找不到 serve 进程」语义一致）。
- **单目标失败隔离**：主循环逐目标遍历，每目标独立 rediscover/cycle 状态与退避，异常在 `_sync_step`/循环内被隔离，单目标失败不拖垮其它目标或进程。
- **fail-closed**：未知字段/非法值 → `ConfigError` → 拒绝启动（transcript-sync 退出 1；relay 拒绝 spawn），绝不静默忽略、绝不回落写死主机。语义与 `executorlink.Load` 的 `KnownFields(true)` 一致（见下「fail-closed 对账」实证）。

**不采用 / 语义差异说明**：
- transcript-sync 的 ssh 目标是**单执行端 1:1**（控制面 transcript ↔ 一台执行端 HOME），而 executorlink `Target` 还带 `forwards`/`path_mirrors`（隧道/镜像，由 executor-link daemon 消费）。transcript-sync **只取** `user/host/port`（`sshDest` 等价），**不使用** forwards/path_mirrors——这些字段仍参与 fail-closed 校验以保持同一份配置一致，但不影响 transcript-sync 行为。
- **多目标**：executorlink 面向多执行端；transcript-sync 逐目标同步（等价配置化方案：每个 target 各跑一套同步，互不干扰）。codeg-mcp-relay 是**单执行端**语义（一个 codeg 对应一台执行端），多目标时取第一个并告警，无目标时不设置 `BRIDGE_EXECUTOR`（不写死）。
- 未把 Go `executorlink.Load` 直接塞进 Python 进程（跨语言、需带运行时）；改为在 Python 侧**复刻**同一 schema + KnownFields 白名单 + 默认值（port 22/user root）+ 校验规则，并用真实 `bridge executor-link check` 对同一批配置做**双侧一致性实证**（下）。

## 测试与双侧对账

### 新增定向测试 `deploy/test_executor_target.py`（unittest，18 例，全过）
```
Ran 18 tests in 5.150s
OK
```
覆盖：(a) 无目标 → `--check` 退出 1 且不含旧 IP、daemon idle 保活不含旧 IP；(b) 配置目标（不可达 127.0.0.1:1）→ 目标取自配置、daemon 存活（失败隔离）、日志含 127.0.0.1 不含旧 IP；(c) 未知字段/非法值/版本不符/缺 name/端口越界 → `ConfigError` fail-closed。

### fail-closed 对账（Python 复刻 vs Go executorlink.Load KnownFields）
同一批配置：
```
GO  valid  -> 配置合法（1 个目标）               rc=0
GO  unknown-> field bogus_field not found ...    rc=1
PY  valid  -> [{... dest: root@127.0.0.1 ...}]
PY  unknown-> ConfigError: targets[0] 含未知字段 ['bogus_field']（fail-closed）
```
两侧对「合法接受 / 未知字段拒绝」判定一致。

### 双侧 go test / go vet（基线 main vs 候选分支）
- 基线 main `d1508f9`（worktree `/tmp/ts-baseline`）：`go test ./...` rc=0，无 FAIL；`go vet ./...` rc=0。
- 候选分支 `8bab2b8`：`go test ./...` rc=0，无 FAIL；`go vet ./...` rc=0。
- 失败集对称差 = ∅（两侧均空）。无 flake、无 sleep/retry/Skip/放宽断言。

### Python 双侧
- 基线：`test_codeg_mcp_workspace_socket.py` 10 例 OK。
- 候选：`test_codeg_mcp_workspace_socket.py` 10 例 OK + `test_executor_target.py` 18 例 OK。
- 失败集对称差 = ∅（两侧均空；候选新增用例全过）。

## 真跑证据（候选代码，`HOME=/tmp/ts-home-test`）

无目标配置：
```
$ claude-transcript-sync --check   -> stdout: null ; exit=1
daemon: ALIVE ; log: "start pid=... targets=0" / "no executor target configured; idle (not connecting)"
```
配置不可达目标（127.0.0.1:1）：
```
$ claude-transcript-sync --check   -> null ; exit=1
daemon: ALIVE（失败隔离）; log: "no bridge serve process found on root@127.0.0.1"
       "serve target not available on root@127.0.0.1; retry in 5s" / "resetting stale ssh control master"
```
未知字段（fail-closed）：
```
$ claude-transcript-sync --check
stderr: claude-transcript-sync: 执行端配置非法（fail-closed）：targets[0] 含未知字段 ['bogus_field']...
exit=1
```

## 边界

- 未合入 main、未部署、未动任何启用门；未本地打包 Docker 镜像；未打印任何密钥/token/nonce。
- compose 改动仅为分支候选：transcript-sync 现额外只读挂载 `/home/collin/.config/bridge` 并传 `BRIDGE_EXECUTOR_LINK`；mcp-relay 传 `BRIDGE_EXECUTOR`(默认空)+`BRIDGE_EXECUTOR_LINK`（配置已挂 `/home/collin/.config/bridge`）。
- 部署侧注意（非本刀范围）：transcript-sync 现按需 `import yaml`（仅当配置文件存在时）；若目标镜像无 PyYAML 且存在配置文件，将 fail-closed（无法安全解析即拒绝启动），需在镜像内提供 PyYAML——建议合入前确认。
- executor-link 已合入 Go 代码零改动；`internal/executorlink` 守卫测试（断言脚本不含旧 IP）保留并通过。