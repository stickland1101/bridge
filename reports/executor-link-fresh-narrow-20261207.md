# executor-link fresh-narrow 20261207：收尾核验（三段均已完成）

- 分支：`feat/generic-executor-link-20261206`（branch-only；不合 main、不部署、不重启控制面服务、不本地打包镜像）
- 显式远端：`https://github.com/stickland1101/bridge.git`（不从租约文件推断）
- 本刀范围：narrow 一段。到刀时 SegA/SegB/SegC 均已完成（SegC 由并行 lane 在本刀执行期间推上），
  故本刀只做收尾核验：定向测试重跑 + 基线对称差 + 报告补终态 + marker。**未扩范围、未合入 main。**

## Gate0 证据

| 项 | 结果 |
|---|---|
| `mkdir -p ~/.config/git` | ok（HOME=/tmp） |
| 凭据 | `/work/credstage/.git-credentials` → `~/.config/git/credentials`（0600，`credential.helper=store`）；未打印任何密钥/token 明文 |
| `git ls-remote https://github.com/stickland1101/bridge.git` | **rc=0** |
| 远端分支头 | `9b0b58fd256de300b5d75663019ce0ba396365bc`（`refs/heads/feat/generic-executor-link-20261206`） |
| 基线 main | `c063c1146364ed04a368efcddcfcaa2f25e9ed0a`（`refs/heads/main`） |
| 克隆 | `/work/bridge-narrow-20261207`（新目录），检出该分支，`git rev-parse HEAD` = `9b0b58f…`（与远端一致） |

**远端在本刀执行期间前进**：首次 push 被拒（non-fast-forward），回读远端实头为
`c761ab7056dd2564f0a888b65f9ac3d133ab1ce6`（并行 lane 的 SegC 两个提交
`964b516` + `c761ab7`，作者 SRW3951/SRW3976 同族 agent）。按任务约定「以远端实头为准」，
本地 `git reset --hard FETCH_HEAD` 到 `c761ab7`，本刀自建的等价 SegC 提交 `446d27b` 已丢弃
（内容被远端 `964b516`/`c761ab7` 覆盖，无代码丢失）。

## 三段状态表（分支头 c761ab7）

| 段 | 状态 | 证据（提交 / 文件 / 测试） |
|---|---|---|
| SegA 盘点 | **已完成** | `20bb998`；`reports/generic-executor-link-20261206.md` 的「SegA 盘点」表：compose `path-mirror` 服务、`entrypoint-path-mirror.sh` 写死主机、`offload-keepalive.sh` 的 `ssh -N -R 18991/18996`、Dockerfile autossh/COPY、`control.env.example`、文档行，逐条 file:line |
| SegB 实施 | **已完成** | `879cc2c`（`internal/executorlink/executorlink.go` 580 行 + `_test.go` 272 行：配置模型/校验/空目标/逐目标隔离/退避/ssh 参数纯函数）、`5b23984`（`cmd/bridge/executorlink.go` check/print/run + `main.go` 分派 + CI）、`9b0b58f`（CI gate 收窄为 `go build ./...` + `go test ./internal/executorlink/...`）；`go test ./internal/executorlink/...` ok |
| SegC compose/Dockerfile | **已完成**（并行 lane） | `964b516`：compose 删 `path-mirror`、加配置驱动 `executor-link` service；Dockerfile 去 autossh 与 `entrypoint-path-mirror.sh` COPY/chmod、加 `entrypoint-executor-link.sh`；删 `deploy/docker/entrypoint-path-mirror.sh`。`c761ab7`：`offload-keepalive.sh` 去 SSH -R 隧道与 path-mirror 调用块、新增 `deploy/executor-link.example.yaml`、README/compose.executor.yml 注释同步 |
| SegD 双侧对账 | **本刀完成（收尾）** | 见下节；失败集对称差 0 |

## 本段（收尾核验）改动文件清单

**无代码改动。** 仅新增本报告 `reports/executor-link-fresh-narrow-20261207.md`。
（本刀曾本地实现一版 SegC，因远端已推等价实现而丢弃，未进入分支。）

## 测试数字与对称差

口径：分支头 `c761ab7` 与基线 `main c063c11` 同命令 `go test ./...`（Go 1.27.0，2 vCPU，模块缓存离线复用）。

| 项 | 基线 main c063c11 | 分支 c761ab7 |
|---|---|---|
| `go build ./...` | rc=0 | rc=0 |
| `go test ./internal/executorlink/...` | 包不存在 | ok（0.115s） |
| `go test ./cmd/bridge/...` | ok | ok |
| `go test ./...` 全量 | **47 ok / 0 FAIL**，rc=0 | 首轮 47 ok / **1 FAIL**（`internal/sessionclient` `TestTurnRetrierCancelAborts`：`cancel 应放行扣住的原响应，got ""`），rc=1 |
| 失败集 | `{}` | 首轮 `{internal/sessionclient}` → 同侧隔离重跑后 `{}` |

flake 同侧隔离证明（不跨侧掩盖）：

- 分支头 `go test ./internal/sessionclient/`（整包）→ ok 11.242s；
- 分支头 `go test ./internal/sessionclient/ -run TestTurnRetrierCancelAborts -count=20` → ok 6.069s；
- 基线 `go test ./internal/sessionclient/ -run TestTurnRetrierCancelAborts -count=5` → ok 1.537s；
- SegC 两个提交只动 `deploy/` 与文档，未改任何 Go 源码，该 flake 与本段无因果关系。

**失败集对称差 = 0**（基线 `{}` vs 分支 `{}`）。

配置面核验（不连真实主机、不起服务）：

- `bridge executor-link check -config deploy/executor-link.example.yaml` → 合法（1 个目标，forwards=2 mirrors=1）；
- `bridge executor-link print` → 参数化 ssh argv（`-R127.0.0.1:18991:… -R127.0.0.1:18996:…`），无写死主机；
- 空配置 `run` → 打印「无目标，空转（健康）」，`timeout 2` rc=124（存活不退出）；
- `sh -n deploy/docker/entrypoint-executor-link.sh` ok；`bash -n deploy/offload-keepalive.sh` ok；
- `compose.control.yml` YAML 解析 ok，9 个 service：`a2a-server, dash, dash-tasks, executor-link, mcp-bridge, mcp-relay, relay, transcript-sync, ui-proxy`（`path-mirror` 已消失）。

## 遗留观察（本刀不动，属相邻面/范围外）

- `transcript-sync` 的执行端地址仍默认写死 `8.219.203.228`：`deploy/claude-transcript-sync.py:37`、
  `deploy/codeg-mcp-relay.py:156`、`compose.control.yml:292`、`control.env.example:13-14`。属 transcript-sync 相邻面，非 tunnel/path-mirror，本刀不改。
- `deploy/offload-keepalive.sh` 仍保留 `pin_host_key 8.219.203.228`：transcript-sync 的 ssh 仍需要它；写死的 **隧道/path-mirror 块已删**，cron 不会再复活旧隧道。
- `deploy/executor-link.example.yaml` 的示例 target 用文档占位 `203.0.113.10`；配置缺失时 `entrypoint-executor-link.sh` 建空配置 → 无目标空转健康。
- 未合入 main（合入由监督串行排期）；未构建/推送镜像；未启动任何服务；未改 sched/probe/spec/启用门。

## 远端头回读（报告推送后）

- 推送前远端实头：`0beead503daa0bde39f73a193da5e2e71ebd0e7f`（并行 lane 的 SegD 结论提交），
  本报告已 rebase 到其之上。
- 首次推送：`0beead5..27c7429  feat/generic-executor-link-20261206 -> feat/generic-executor-link-20261206`，
  回读分支头 = `27c7429353b1d667a9ebe2965f2252ea19e19644`。
- 最终提交：本节文字修订后另起一个提交推送，回读分支头 == 本刀最终提交（哈希以 `git log -1` 为准；
  报告不自指哈希，避免 amend 后失真）。若并行 lane 此后再次前进，以远端实头为准。
EXECUTOR-LINK-NARROW-DONE
