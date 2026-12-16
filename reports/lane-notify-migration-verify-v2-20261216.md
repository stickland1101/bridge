# lane_notify 迁移后可用性核验 v2（2026-12-16）

分支：`fix/lane-notify-migration-verify-v2-20261216`
marker：`LANE-NOTIFY-MIGRATION-V2-0932-DONE`
lane：`lane-lanenotify0932`
基线：`beta` `f8607c239a766ecbda765b0547366aa4c2efb828`

## 背景与结论

旧分支 `fix/lane-notify-migration-verify-20261216`（`20ebd06`，含
`4d1bc93`）基于 `ad49480`，在 5447 merge 批 4 与 `beta` 合并时在
`deploy/docker/README.control-compose.md`、
`deploy/docker/compose.control.yml`、`docs/lane-notify-inbox.md` 三文件冲突，
按策略 abort 跳过。旧分支把根因定位为 mcp-relay 同时挂仓库目录和
`deploy/codeg-mcp-workspace.py` 单文件（单文件 bind 固定旧 inode，遮住目录
挂载，`git checkout` 后容器继续跑缺 `_strip_lane_feature` 的旧聚合器，导致
`lane_notify` 消失）。

最新 beta 已由 `5c3ba99`（MCP-RELAY-OVERRIDE-PERSIST-20261216）用更彻底的
方案修掉同一根因：control 镜像烘入 `deploy/codeg-mcp-workspace.py` 到
`/usr/local/bin/codeg-mcp-workspace`，compose 的 `CODEG_MCP_BIN` 指向镜像内
路径并固化 `CODEG_MCP_RELAY_BLOCKED_TOOLS`，删除宿主 wrapper/单文件/
`deploy-overrides` 挂载，并带静态/`--live` 校验脚本与回归测试。因此 v2
不重放旧分支的挂载改法（那会与 beta 现行方案冲突并回退），而是以 beta 为
基线保留现行 compose/README/校验逻辑，补回旧分支仍有价值的防回退警告与
迁移回归测试，并重做结算报告。

## Gate0 / 隔离

- 执行器 hostname：`8543936a6ff8`（12 位 hex 不能单独证明沙箱）；正面确认
  `/work` 存在、目标仓可经 capability broker 凭据 URL 访问（`ls-remote`
  成功），且可用磁盘约 107 GiB（>= 20 GiB）。
- 目标仓 checkout 缺失：用 capability 凭据
  `git clone --filter=tree:0 --single-branch --branch beta` 到隔离目录
  `/work/lane-lanenotify0932`；旧分支以单分支显式 refspec `--filter=tree:0`
  fetch。未匿名克隆私仓，未读/未写真实密钥值。
- 未使用 `--no-filter` / `--unshallow` / `--find-object` / 批量 blob 比对。
- 临时文件只写 `/tmp/lane-lanenotify0932/`。

## 冲突解法与逐文件对照

旧分支 `ad49480..20ebd06` 共 5 个文件；逐文件核对无遗漏：

| 旧分支文件 | 旧分支意图 | v2 处理 |
|---|---|---|
| `deploy/docker/README.control-compose.md` | 记录单文件挂载风险与 runpy 启动器/目录挂载说明 | 保留 beta 现行版本不变；beta `5c3ba99` 已改为镜像烘入并禁止宿主 wrapper/单文件/`deploy-overrides` 挂载，且已含重建与 `--live` 校验步骤，旧挂载方案被取代。 |
| `deploy/docker/compose.control.yml` | 删除 `deploy/codeg-mcp-workspace.py` 嵌套单文件 bind | 保留 beta 现行版本不变；beta 已删除该单文件挂载及宿主 wrapper 挂载，`CODEG_MCP_BIN=/usr/local/bin/codeg-mcp-workspace`、`CODEG_MCP_RELAY_BLOCKED_TOOLS` 已固化，避免回退。 |
| `docs/lane-notify-inbox.md` | 说明单文件 bind 固定旧 inode 的风险与部署验证顺序 | 双方意图合并：保留 beta 现行烘入镜像部署/重建/`check_mcp_relay_override.py --live` 文档；补回旧分支“不要单文件挂回聚合器/宿主 launcher 保持 runpy 启动器、不要用仓库脚本覆盖”的防回退警告。 |
| `deploy/test_compose_mcp_relay_workspace.py` | 静态回归 + mutation 防单文件挂载回退（旧断言面向目录挂载+launcher） | 按 beta 烘入模型重做，5 例：仓库目录 rw 挂载保留、`/home/collin/bridge` 下无嵌套单文件挂载、无宿主 wrapper/`deploy-overrides` 挂载、`CODEG_MCP_BIN` 指向烘入路径；mutation 覆盖回加旧单文件挂载/宿主 wrapper 挂载/删目录挂载/改回宿主 launcher。 |
| `reports/lane-notify-migration-verify-20261216.md` | 迁移核验结算报告（旧分支/旧挂载结论） | 由本 v2 报告取代；根因、验证范围、部署后验证项均按 beta 烘入镜像方案更新，避免保留已过时的挂载改法。 |

三冲突文件中 `README.control-compose.md` 与 `compose.control.yml` 采用 beta
现行内容（未改），`docs/lane-notify-inbox.md` 在 beta 现行内容上仅追加防
单文件挂载回退说明；未改生产 Go/Python 代码，无删除文件/删除工件。

## 测试结果（本沙箱）

```
python3 deploy/test_compose_mcp_relay_workspace.py
# Ran 5 tests ... OK

python3 deploy/test_mcp_relay_override_persist.py
# Ran 17 tests ... OK

python3 deploy/check_mcp_relay_override.py
# PASS static: Dockerfile/compose/aggregator/relay/docs
# MCP-RELAY-OVERRIDE-CHECK-OK

python3 deploy/test_lane_notify_inbox.py
# Ran 14 tests ... OK

python3 deploy/test_codeg_mcp_workspace_socket.py
# Ran 22 tests ... OK

python3 -c 'import yaml; d=yaml.safe_load(open("deploy/docker/compose.control.yml")); print("yaml services:", len(d["services"]))'
# yaml services: 11

git diff --check
# 干净

GOCACHE=/tmp/.cache/go-build GOPATH=/tmp/go GOMODCACHE=/tmp/go/pkg/mod \
  go test -count=1 ./cmd/acp-remote
# ok github.com/stickland1101/bridge/cmd/acp-remote 92.157s
```

Go 侧 `cmd/acp-remote` 相关迁移/接管、`lane` feature 剥离、MCP 隧道
fail-closed 等测试全通过；本分支未改 Go 代码。

## 回测范围与部署后验证项

- 已覆盖（本沙箱、配置/脚本/Go 测试级）：compose 烘入配置静态回归与
  mutation；聚合器 `lane_notify` 工具表/`_strip_lane_feature`/inbox 单测；
  relay 过滤与 override 校验；YAML 可解析；`cmd/acp-remote` Go 测试。
- 未覆盖（无 Docker daemon/控制面宿主/活跃 lease）：真实镜像重建后容器内
  哈希、真实 MCP `tools/list`、真实迁移/接管与 inbox `done` 落盘。上线后
  按 beta 现行文档执行：重建 control 镜像并 `up -d --force-recreate
  mcp-relay`，运行 `python3 deploy/check_mcp_relay_override.py --live`，再
  做真实 MCP 握手与迁移复测。

## 新问题

无。本分支只推自己的分支，不合并 beta、不推 main、不部署/重启/改生产配置；
可直接进入下一 merge 批。
