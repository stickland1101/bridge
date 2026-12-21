# Bridge beta 合批 BG

- Lane：`fix/merge-bridge-batch-bg-20261219`
- Marker：`MERGE-BRIDGE-BATCH-BG-DONE`
- Trace / 外部身份：`ef593221`
- 目标：以 fresh `beta`（合前实际 `99614b0`；任务所写“约 `45db7a2`”为其祖先）为基，逐个合入 3 支指定分支；合后真构建、dash 真启动冒烟与源支脚本真跑；`beta` 只推一次；源支删除仅尝试一次并如实记录。未部署、未重启生产，未直推 `main`。

## Gate0 与隔离环境

- 控制面主机：`hcss-ecs-47d5`（workspace_info 的 `control_host`），执行面根 `/work/bridge`。本机 hostname `618299bb79fc` 是 12 位 hex，仅作线索，不单独作为沙箱证明；判定依据是 workspace_info 的 control/executor 路径映射与独立克隆。
- `/work/bridge` 是 git 仓；`origin` 为 broker 映射地址，`/tmp/.gitconfig` 已有 `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadOf` 同时覆盖 `https://github.com/` 与 `git@github.com:`（另有 cnb 映射），无需手工补 rewrite；未匿名直连 github.com。
- `df -h /work`：`overlay 108G 4.8G 103G 5% /`（可用 >=20G，Gate0 PASS）。
- 租约：`BRIDGE_CRED_LEASE=lease-cred-prod-20261214`，lane `BRIDGE_CRED_LANE=ef593221`；token 未读取、未回显。
- 隔离目录：`/work/bridge-merge-bg-0948`（独立 clone，`git rev-parse --show-toplevel` 指向该目录）；未修改共享 checkout `/work/bridge`。会话临时目录：`/tmp/bridge-merge-bg-0948-86232`。

## 合前逐支核验

- `ls-remote` 先核：beta 现头 `99614b0f509f229a07d150352b40ef663360b34f`。任务写“约 `45db7a2`”；`45db7a2` 是当前 beta 祖先，说明任务快照后 beta 被外部推进了一个提交（`99614b0 fix(dispatch): retry transient repo probe failures on another lease`），不阻塞，按现头合。
- 三支远端头与任务 SHA 一致，且均非 `beta` 祖先（无“已祖先 no-op”）：

| # | 源分支 | 合前远端头 | 祖先判定 | 独有提交数 | 报告 | 合并提交 | 处置 |
|---|---|---|---|---|---|---|---|
| 1 | `fix/cred-delete-grant-verify-20261219` | `6588f8c2afeac60c8fed5edb67ad1fabfd797d32` | 非祖先 | 1 | `reports/cred-delete-grant-verify-20261219.md` | `e0a846f7951b9c437515aac198c9b725569e8954` | 干净合入 |
| 2 | `fix/bridge-beta-promote-manifest2-20261219` | `340204a67360dfe0c343c0d97142d8fb78211e6f` | 非祖先 | 2 | `reports/bridge-beta-promote-manifest2-20261219.md` | `da1fe7594ddda89dc426a89f89c3cbf59ff43fbd` | 干净合入 |
| 3 | `fix/merge-bridge-batch-bf-20261219` | `6947bca58a52a6a20bf9e277801849b37405e59b` | 非祖先 | 1 | `reports/merge-bridge-batch-bf-20261219.md` | `d5fdd31dd389fb63f231ddb4956f15bf7f985bce` | 干净合入 |

- 合入顺序即上表；全部由 `ort` 策略干净合并，无冲突、无强解、未跳过任何支。

## 相关测试与构建（合入树实跑）

- 真实构建：`go build ./...` → `BUILD_RC=0`。
- 合入内容为 3 份报告 + 1 个验收脚本，无 Go 代码改动；没有新增模块单测可跑，改用真实二进制启动与脚本真跑验证（见下）。

## 冒烟（模块 + 确切命令 + 结果原文脱敏）

隔离 `HOME=/tmp/bridge-merge-bg-0948-86232/home`，`backends.json` 为 `{"backends":[]}`；二进制 `go build -o /tmp/bridge-merge-bg-0948-86232/bridge ./cmd/bridge` → `BUILD_RC=0`。

| 模块 | 确切命令 | 结果原文（脱敏） |
|---|---|---|
| `cmd/bridge` + `internal/dash`（dash 真启动 + 真 HTTP） | `/tmp/bridge-merge-bg-0948-86232/bridge dash -listen 127.0.0.1:35371 -interval 1 -state /tmp/bridge-merge-bg-0948-86232/dash-history.jsonl -tasks '' -queue-state ''`；随后 `curl -s -o state.json -w '%{http_code}' 'http://127.0.0.1:35371/api/state?full=1'`；最后 `kill` | 启动日志：`bridge dash 已启动: http://127.0.0.1:35371/  采集 1s · 历史 90 点 · 认证 关闭（仅回环）`；`http_code=200`，`state.json` 23890 bytes，合法 JSON（24 个顶层键、20 条 data_sources），进程存活；`kill` 后 `dash_exit=0`。`SMOKE_RC=0`。 |
| `scripts/acceptance-cred-delete-grant-verify-20261219.sh`（6205 删除门真跑，非破坏） | `bash scripts/acceptance-cred-delete-grant-verify-20261219.sh --mode static --dir /work/bridge-merge-bg-0948 --remote origin` | `grant entry=git/github ops=['fetch', 'push'] delete=False ...`；探针 ref 不存在：`HTTP=403`、`body={"code":"delete-denied",...,"hint":"source branch is not present upstream; cannot prove it is merged into beta",...}`；`PASS (post-6205): delete-less lane capability passed the static gate; ancestry refused the missing tip`；`SMOKE_RC=0`。 |

- 三态汇总：**PASS=2，FAIL=0，UNKNOWN=0**；总判定 **PASS**。

## 推送与源支删除

- `beta` 仅推一次（推送前复核远端仍为 `99614b0`）：`git push origin beta` → `99614b0..d5fdd31  beta -> beta`、`PUSH_RC=0`。推送后 `ls-remote`：`beta=d5fdd31dd389fb63f231ddb4956f15bf7f985bce`。
- 未直推 `main`；远端 `main` 现头 `9351369`，与本批无关。
- 源支删除（三支均已合入后，一次性仅尝试一次）：`git push origin --delete fix/cred-delete-grant-verify-20261219 fix/bridge-beta-promote-manifest2-20261219 fix/merge-bridge-batch-bf-20261219` → 三行 `- [deleted]`、`DELETE_RC=0`；本次无 403（403 清单为空）。`ls-remote` 复核三支均不存在。
- 本结算报告仅推送到 lane 支 `fix/merge-bridge-batch-bg-20261219`（保持 `beta` 单次推送）。

## 新问题

- 无。仅记录观察：任务快照 beta 头“约 `45db7a2`”落后于实际 `99614b0`（外部 `DISPATCH-PROBE-FAILED-RETRY` 已合入），本次已基于最新头合并，无影响。

`MERGE-BRIDGE-BATCH-BG-DONE`
