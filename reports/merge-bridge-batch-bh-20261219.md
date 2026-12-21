# Bridge beta 合批 BH

- Lane：`fix/merge-bridge-batch-bh-20261219`
- Marker：`MERGE-BRIDGE-BATCH-BH-DONE`
- Trace / 外部身份：`04f893c5`
- 目标：以 fresh `beta`（合前实际 `d5fdd31`）为基，逐个合入 3 支指定分支；合后真构建、dash 真启动冒烟；`beta` 只推一次；源支删除尝试并如实记录 rc。未部署、未重启生产，未直推 `main`。

## Gate0 与隔离环境

- 控制面主机：`hcss-ecs-47d5`（workspace_info 的 `control_host`），执行面根 `/work/bridge`。本机 hostname `d487938ae0ea` 是 12 位 hex，仅作线索，不单独作为沙箱证明；判定依据是 workspace_info 的 control/executor 路径映射（`/home/collin/bridge` ↔ `/work/bridge`）与独立克隆。
- `/work/bridge` 是 git 仓；`origin` 为 broker 映射地址 `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；全局 `insteadOf` 已覆盖 `https://github.com/`、`git@github.com:`（另有 cnb 映射），无需手工补 rewrite；未匿名直连 github.com。
- `df -h /work`：`overlay 108G 11G 97G 11% /`（可用 >=20G，Gate0 PASS）。
- 租约：`BRIDGE_CRED_LEASE=lease-cred-prod-20261214`，lane `BRIDGE_CRED_LANE=04f893c5`；token 未读取、未回显。
- 隔离目录：`/work/bridge-merge-bh1018`（独立 clone，`git rev-parse --show-toplevel` 指向该目录）；未修改共享 checkout `/work/bridge`。会话临时目录：`/tmp/bridge-merge-bh1018-session`。

## 合前逐支核验

- `ls-remote` 先核：beta 现头 `d5fdd31dd389fb63f231ddb4956f15bf7f985bce`（与任务所写“约 `d5fdd31`”一致）；`main` 现头 `9351369`，本批不碰。
- 三支远端头与任务 SHA 一致，且均非 `beta` 祖先（无“已祖先 no-op”）：

| # | 源分支 | 合前远端头 | 祖先判定 | 报告 | 合并提交 | 处置 |
|---|---|---|---|---|---|---|
| 1 | `fix/bridge-beta45-recheck-20261219` | `a8e2d8d8d790dd72b105cada68170c5e94061ba6` | 非祖先 | `reports/bridge-beta45-recheck-20261219.md`（+95） | `07501782f9e532b84bf06f27cdeba2f76b196190` | 干净合入 |
| 2 | `fix/branch-cleanup-batch1-20261219` | `609232502619c486f8f639d7b653a4c70b04be6f` | 非祖先 | 大批清理（1843 文件、-440680 行） | 无（merge abort） | **冲突跳过** |
| 3 | `fix/merge-bridge-batch-bg-20261219` | `490efc6baa2006c2053c4639d53e0724b67e8107` | 非祖先 | `reports/merge-bridge-batch-bg-20261219.md`（+56） | `eada12180309dcffb31ccab2d55549208551a33c` | 干净合入 |

- 合入顺序即上表。第 2 支 `git merge` 返回 rc=1：9 个 `modify/delete` 冲突（`cmd/acp-remote/cred_repo_probe.go`、`cmd/acp-remote/main.go`、`cmd/acp-remote/migrate.go`、`deploy/docker/README.control-compose.md`、`deploy/docker/control.env.example`、`deploy/docker/laneq.env.example`、`deploy/systemd/laneq.env.example`、`deploy/test_laneq_deploy_owner.py`、`internal/sessionclient/pump.go`），按规则 `git merge --abort` 跳过；未强解、未手工改冲突。该支基线较旧（merge-base `65737f2`），删除面又大，beta 后续修改过的文件必然 modify/delete。

## 相关测试与构建（合入树实跑）

- 真实构建：`go build ./...` → `BUILD_RC=0`。
- 合入内容为 2 份报告（第 2 支未合），无 Go 代码改动；仍跑相关模块测试：`go test ./internal/dash/ -count=1 -timeout 240s` → `ok github.com/stickland1101/bridge/internal/dash 22.847s`（`TEST_RC=0`）。

## 冒烟（模块 + 确切命令 + 结果原文脱敏）

隔离 `HOME=/tmp/bridge-merge-bh1018-session/dash/home`；`backends.json` 为 `{"backends":[]}`；二进制 `go build -o /tmp/bridge-merge-bh1018-session/dash/bridge ./cmd/bridge` → `BUILD_RC=0`。

| 模块 | 确切命令 | 结果原文（脱敏） |
|---|---|---|
| `cmd/bridge` + `internal/dash`（dash 真启动 + 真 HTTP） | `HOME=… /tmp/bridge-merge-bh1018-session/dash/bridge dash -listen 127.0.0.1:49511 -interval 1 -auth-file …/auth -config …/backends.json -state …/history.jsonl -tasks '' -queue-state '' -events-file '' -executors '' -executor-dead '' -placement '' -sched '' -leases '' -colab-lease '' -kaggle-lease '' -modelscope-lease '' -provider-status-dir '' -lane-queue '' -exec-queue '' -bridge-db ''`；随后 `curl -fsS -u admin:pw http://127.0.0.1:49511/healthz` 与 `curl -fsS -u admin:pw 'http://127.0.0.1:49511/api/state?full=1'`；最后 `kill` | `listen_port=49511`；`healthz={"ok":true}`；`api_state_rc=0 bytes=17307`；`api_state_json_ok rev=1 keys=18`；`PASS: dash real startup + /healthz + /api/state`。进程存活至主动 `kill`。 |

- 三态汇总：**PASS=2，FAIL=0，UNKNOWN=0**；总判定 **PASS**。

## 推送与源支删除

- `beta` 仅推一次（推送前复核远端仍为 `d5fdd31`）：`git push origin beta` → `d5fdd31..eada121  beta -> beta`、`PUSH_RC=0`。推送后 `ls-remote`：`beta=eada12180309dcffb31ccab2d55549208551a33c`（本地 `beta` 同 SHA）。
- 未直推 `main`；远端 `main` 现头 `9351369`，与本批无关。
- 源支删除（对已合入的两支逐支尝试，各一次）：`fix/bridge-beta45-recheck-20261219` → `- [deleted]`、`rc=0`；`fix/merge-bridge-batch-bg-20261219` → `- [deleted]`、`rc=0`。本次无 403（403 清单为空）。
- `fix/branch-cleanup-batch1-20261219` 未删除：合并因冲突跳过，删掉会丢内容；`ls-remote` 复核仍在 `6092325`。
- 本结算报告仅推送到 lane 支 `fix/merge-bridge-batch-bh-20261219`（保持 `beta` 单次推送）。

## 新问题

- **`fix/branch-cleanup-batch1-20261219` 无法干净合入 beta（本批跳过）**。
  - 现象：`git merge` rc=1，9 个 modify/delete 冲突，merge 已 abort；该支未合、未删。
  - 证据：冲突文件清单见上；该支 merge-base 为 `65737f2`，而 beta 已到 `d5fdd31`，1843 文件的大删除面与 beta 后续修改重叠。
  - 影响：batch1 的清理内容尚未进入 beta；无其他分支受影响，beta 已正常推进。
  - 建议 executor：把该支 rebase 到当前 `beta`（或拆分小批），逐个解决 modify/delete 并重新评审后再合。

`MERGE-BRIDGE-BATCH-BH-DONE`
