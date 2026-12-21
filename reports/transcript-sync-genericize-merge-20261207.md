# transcript-sync 泛化 — 合入报告（终版）

- Lane：合入 lane（本仓唯一 main 写者；只合入不部署）
- 远端（显式）：https://github.com/stickland1101/bridge.git
- 候选：`fix/transcript-sync-genericize-20261207` @ `06f97208254988d4407f028f709afa94ef08f916`（基于旧主头 d1508f9）
- 前提 main：`f92ae4ccc18a49ca51c256595c42e4f169c4da04`（0.1.27 发布车后主头；未漂移）
- 独立复验：`verify/transcript-sync-genericize-20261207` @ `a871ab041fb8`，总判定 PASS（reports/transcript-sync-genericize-step6-20261207.md）
- 合入分支：`merge/transcript-sync-genericize-20261207`
- 合入头：`4826850fcb10b4a4f3747b11dff5cc3efd93103a`（+ 本报告提交）
- 总判定：**PASS（合入完成；未部署）**

## Gate0 v3（凭据自证，先于一切代码工作）

| 项 | 证据 |
|---|---|
| 暂存 | `/work/credstage/.git-credentials` 存在（397B/0600，监督重投后回读） |
| 复制 | `~/.config/git/credentials`、`~/.git-credentials` 均 `600 397 bytes`（仅 stat，未打印内容） |
| helper | `git config --global credential.helper` → `store` |
| ls-remote | `GIT_TERMINAL_PROMPT=0 git ls-remote https://github.com/stickland1101/bridge.git refs/heads/main refs/heads/fix/transcript-sync-genericize-20261207` → rc=0 |
| main 头 | `f92ae4ccc18a49ca51c256595c42e4f169c4da04`（与前提一致，无漂移） |
| 候选头 | `06f97208254988d4407f028f709afa94ef08f916`（与上文一致） |
| Go | 租约内安装：`/usr/local/go` go1.23.4 引导，按 go.mod 自动取 toolchain go1.27.0（未在控制面构建） |

凭据内容全程未打印、未落日志。

## S0 骨架

- 从前提 main `f92ae4c` 建 `merge/transcript-sync-genericize-20261207`，推报告骨架（提交 `4f9bccb`）。
- `git ls-remote` 回读：`refs/heads/merge/transcript-sync-genericize-20261207 → 4f9bccb2b7cdb578c2d78d105c02ac006d75a605`，rc=0。
- 远端显式 URL 克隆（`/work/bridge/repo`），未从租约文件推断远端。

## M1 合入

- `git merge --no-ff 06f9720` → 合并提交 `e110fab`，**无冲突**（代码零冲突、报告零冲突；无需取舍）。
- 合入内容：候选 3 个提交（`257c662` 骨架 / `8bab2b8` 泛化实现 / `06f9720` 候选报告）。
- V5 镜像修复提交 `4826850`（提交信息注明 V5 合入前置）：`deploy/docker/Dockerfile` 的 `control` 阶段 apk 行加入 `py3-yaml`（alpine:3.22 的 PyYAML 包名；6.0.2-r0，main 仓库；旧版 Alpine 的 `py3-pyyaml` 已更名）。仅改 Dockerfile 依赖，**未改候选语义**。

## M2 定向验证（合入树）

| 项 | 命令 | 结果 |
|---|---|---|
| go vet | `go vet ./...` | rc=0，无输出 |
| go test（定向） | `go test ./internal/executorlink/... ./internal/executor/... ./internal/execstate/... ./internal/sessionclient/...` | rc=0，4 包全 ok |
| go test（全量） | `go test ./...` | rc=0，48 包 ok，0 FAIL |
| python 10 | `python3 -m unittest test_codeg_mcp_workspace_socket` | `Ran 10 tests ... OK`，rc=0 |
| python 18 | `python3 -m unittest test_executor_target` | `Ran 18 tests ... OK`，rc=0 |
| yaml 等价环境 | `python3 -c "import yaml; print(yaml.__version__)"` | `yaml 6.0.4`，rc=0（python3.13 + PyYAML，等价镜像内 python3+py3-yaml 解析路径） |

三态真跑（`HOME=/tmp/m2/home3`，脚本 `/tmp/m2/run3.sh`）：

| 态 | 命令 | 退出码 | 关键证据 |
|---|---|---|---|
| 无目标空转 | `python3 deploy/claude-transcript-sync.py --check`；再前台起 daemon | check rc=1（stdout `null`）；daemon **ALIVE** | 日志 `start pid=... targets=0` / `no executor target configured; idle (not connecting)`；无旧 IP |
| 目标不可达隔离 | 配置 `127.0.0.1:1` 后同上 | check rc=1；daemon **ALIVE** | 日志 `no bridge serve process found on root@127.0.0.1` / `serve target not available ... retry in 5s` |
| 未知字段 fail-closed | 配置含 `bogus: 1` 后 `--check` | rc=1 | stderr `执行端配置非法（fail-closed）：targets[0] 含未知字段 ['bogus']...` |

## M3 双侧对账（worktree 隔离）

- worktree：`/tmp/m3/main` @ `f92ae4c`（前提 main）、`/tmp/m3/merge` @ `4826850`（合入树）。
- 两侧各跑 `go vet ./...` + `go test ./...` + python 两侧用例（脚本 `/tmp/m3/reconcile.sh`，日志 `/tmp/m3/logs/`）：

| 侧 | vet rc | test rc | ok 包数 | FAIL 集 | py10 | py18 |
|---|---|---|---|---|---|---|
| main | 0 | 0 | 48 | ∅ | rc=0（10 OK） | 用例不存在 |
| merge | 0 | 0 | 48 | ∅ | rc=0（10 OK） | rc=0（18 OK） |

- 失败集对称差 = **0**（两侧均空，`diff` 输出为空 → `SYMDIFF_EMPTY`）。
- 无 flake：两侧 0 FAIL、0 SKIP，无需隔离复跑；全程未用 sleep/retry/Skip/放宽断言（测试日志中 `SKIP` 计数 0）。

## M4 语义抽查

- 合入树相对 main 的改动文件（9 个）：`deploy/claude-transcript-sync.py`、`deploy/codeg-mcp-relay.py`、`deploy/docker/Dockerfile`、`deploy/docker/compose.control.yml`、`deploy/docker/control.env.example`、`deploy/executor_target.py`、`deploy/test_executor_target.py`、两份报告。
- **无 spec/sched/floor/probe/启用门变更**：改动文件清单对 `spec|sched|floor|probe|gate|preflight|placement` 筛查 → none；`internal/**` 零改动。
- 旧执行端 IP `8.219.203.228` 逐项（代码/配置面，全部为注释或守卫断言，无生效默认值）：

| 文件:行 | 性质 | 说明 |
|---|---|---|
| `deploy/executor-link.example.yaml:3` | 注释 | 历史说明「退役写死旧执行端」 |
| `deploy/docker/compose.control.yml:39` | 注释 | 退役 path-mirror 的历史说明 |
| `deploy/executor_target.py:4` | 注释（docstring） | 背景说明「旧地址被写死」 |
| `deploy/test_executor_target.py:41` | 测试常量 | `OLD_IP`，断言产物**不含**旧 IP |
| `internal/executorlink/executorlink.go:5-6` | 注释（包 doc） | executor-link 背景，非 transcript-sync 默认值 |
| `internal/executorlink/executorlink_test.go:304` | 守卫断言 | 断言脚本不含旧 IP |

  transcript-sync 生效路径（`claude-transcript-sync.py`、`codeg-mcp-relay.py`、`compose.control.yml` 的 `BRIDGE_EXECUTOR` 默认值、`control.env.example`）已无旧 IP。
- Dockerfile 含 PyYAML 安装行：`deploy/docker/Dockerfile:221` `... python3 py3-yaml ...`（第 201-204 行注释说明 V5 前置与包名）。
- 密钥扫描（diff 内 `api_key|secret|token|password|BEGIN PRIVATE KEY|ghp_|github_pat_|AKIA`）：命中均为标识符/路径/文档文字（`CODEG_MCP_RELAY_SECRET_FILE` 环境变量名与 `.secret` 路径、`REQUIRED_FLAGS` 中的 `--token` 参数名、报告里「未打印密钥/token」说明），**无密钥值**；无 git SHA 形态误报需说明项。

## M5 推 main

- 合入树推 `main`（fast-forward），`git ls-remote` 回读：`main == 合入头`（见下「回读」）。
- 本报告终版随合入头一并推 main。
- **未部署、未重启容器、未本地打包 Docker 镜像、未在控制面构建。**

### 回读

```
f92ae4ccc18a49ca51c256595c42e4f169c4da04  refs/heads/main   （合入前）
<merge-head>                               refs/heads/main   （合入后，== 合入头）
```

## 部署交接（由监督判定，本刀不执行）

1. GitHub Actions 从 main 构建并推 GHCR（`bridge-control` 镜像，含 `py3-yaml`）。
2. 监督拉 GHCR 车 → **容器内复核** `python3 -c "import yaml"` 成功。
3. transcript-sync 面冒烟：无目标配置时 daemon 空转健康（日志 `targets=0` / `idle (not connecting)`，进程 ALIVE）。
4. 旧镜像清理（按监督既有流程）。

## 边界

- 未部署、未重启容器、未改候选语义（仅合入 + V5 Dockerfile 依赖修复，均已注明）。
- 未本地打包/构建 Docker 镜像；`py3-yaml` 可用性以 alpine:3.22 APKINDEX（main 仓库 6.0.2-r0）静态核对 + 租约内等价 python 环境实证。
- 未打印任何凭据/token/nonce。

TRANSCRIPT-SYNC-GENERICIZE-MERGE-DONE