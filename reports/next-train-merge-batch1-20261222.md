# NEXT-TRAIN-MERGE-BATCH1 结算（20261222）

- lane: `fix/next-train-merge-batch1-20261222`
- repo: bridge，remote 经 insteadOf → `code.stickland.top` capability broker
- beta 基线: `176a35c2306f5471f85a649a5bd854db14a2e241`
- beta 新头: `ea2d3d7a0d556e9bfc79392f667b5f140f3518d0`（本支 checkpoint，24 个独有提交）
- 本批: 7714 / 7720 / 7723 / 7724 / 7725；7719 / 7741 / 7746 / 7761 不在本批

## Gate0

| 检查 | 结果 |
|---|---|
| hostname 非控制面 `hcss-ecs-47d5` | `2c881c5e19ce`（12 位 hex 不单独当沙箱证明）PASS |
| `/work` 存在 | `drwxr-xr-x 14 root root` PASS |
| 目标仓是 git 仓 | `/work/bridge`（main `d45605a`）PASS |
| remote 经 insteadOf 指向 broker | `url.https://code.stickland.top/...insteadof https://github.com/` PASS |
| df 充足 | overlay 108G，可用 100G+ PASS |

checkout 未缺失，无需补 rewrite / 重新 clone。凭据只走 capability broker，未进入日志、报告或提交。

## 逐支远端核验（ls-remote）

| 支 | 远端头 | 基线 | 相对 beta 独有 | 结论 |
|---|---|---|---|---|
| 7714 fix/pipeline-batch0-wiring-20261222 | `299c58769796` | `176a35c2306f` | 2 | 非祖先，合入 |
| 7720 fix/disk-retention-prod-wire-20261222 | `651737f92458` | `176a35c2306f` | 3 | 非祖先，合入 |
| 7723 fix/mem-admit-cgroup-psi-d-20261222 | `5e28a08bac48` | `176a35c2306f` | 5 | 非祖先，合入 |
| 7724 fix/disk-watermark-alert-consumer-20261222 | `9d76a0fbfee8` | `176a35c2306f` | 6（含 7720 的 3 个） | 非祖先，合入 |
| 7725 fix/pool-watermark-stale-20261222 | `83607f943533` | `176a35c2306f` | 6 | 非祖先，合入 |

两两祖先矩阵只有一条：`7720 IS-ANCESTOR-OF 7724`。已祖先 no-op 支：无（7720 不是相对 beta 的 no-op，只是被 7724 包含）。按任务书序 7714 → 7720 → 7723 → 7724 → 7725 合入。

## 合并

隔离 worktree，逐支 `git merge --no-ff`：

```
426ad638 merge(beta): fix/pipeline-batch0-wiring-20261222        rc=0
93b65d06 merge(beta): fix/disk-retention-prod-wire-20261222     rc=0
541806db merge(beta): fix/mem-admit-cgroup-psi-d-20261222       rc=0
e2f0a00c merge(beta): fix/disk-watermark-alert-consumer-20261222 rc=0
ea2d3d7a merge(beta): fix/pool-watermark-stale-20261222         rc=0
```

冲突：无。跳过：无。未硬解任何冲突。

## 整树门与关键包 test

```
$ go build ./...
build_rc=0
$ go vet ./...
vet_rc=0
```

受影响 Go 包（17 个）`go test -count=1`：全部 rc=0。

```
cmd/bridge rc=0            internal/bridgedb rc=0      internal/client rc=0
internal/dash rc=0         internal/dashcollect rc=0   internal/diskalert rc=0
internal/keepersnap rc=0   internal/laneinbox rc=0     internal/lanequeue rc=0
internal/preflight rc=0    internal/proto rc=0         internal/sched rc=0
internal/server rc=0       internal/sessionclient rc=0 internal/supplyread rc=0
internal/sysprobe rc=0     internal/telemetry rc=0
```

## 受影响模块冒烟（模块 + 确切命令 + rc 原文）

| 模块 | 确切命令 | rc 原文 | 判定 |
|---|---|---|---|
| 7723 mem-admit | `bash scripts/acceptance/mem-admit-cgroup-psi-20261221/smoke.sh` | `mem_admit_smoke_rc=0`；尾部 `SMOKE_RC=0`、`CLI_POLICY_RC=0`、`CLI_WHY_RC=0` | PASS |
| 7725 pool watermark | `bash scripts/acceptance/pool-watermark-stale-20261222/smoke.sh` | `pool_watermark_smoke_rc=0`；`build_rc=0`、`cold_start_supply_rc=0`、`stale_unknown_rc=0`、`supply_max_age_rc=1`（预期拒绝）、`stale_alert_rc=0`、`SMOKE_RC=0` | PASS |
| 7724 disk-alert consumer | `go build -o $S/bridge ./cmd/bridge`；`python3 deploy/disk-watermark-governor.py --disk-free-gib 8.0 --state $S/governor.json --lane-inbox-root $S/lane-inbox --transcripts-root $S/transcripts --pi-root $S/pi --archive-index $S/archive-index.json`；`$S/bridge snapshot -inbox $S/lane-inbox -state-dir $S -disk-path / -meminfo /proc/meminfo -transcripts $S/transcripts -bridge-db $S/no-such.db`；python assert | `build_rc=0`、`governor_rc=0`、`alert ... written=true`、`snapshot_rc=0`、`ASSERT=PASS`、`assert_rc=0`（state=critical freshness=fresh free_gib=8） | PASS |
| 7720 disk-retention | `python3 deploy/test_disk_retention_wiring.py`；`python3 deploy/test_disk_retention_cron_install.py` | `rc=0`（`Ran 3 tests ... OK`）；`rc=0`（`Ran 12 tests ... OK`）；wiring 用例真装 apply owner 并在隔离 state 起进程、回收合成树、记录 watermark | PASS |
| 7714 deploy-agent wiring | `python3 deploy/test_deploy_agent_wiring.py` | `rc=0`（`Ran 3 tests ... OK`）；按用例真跑 unit `ExecStart` + 真 SQLite 读写 | PASS（接线） |
| 7714 deploy-agent 真 Docker | `bash deploy/docker/smoke-test-deploy-agent.sh` | `docker_smoke_rc=2`；`DEPLOY-AGENT-DOCKER-SMOKE=UNKNOWN reason=docker-binary-absent docker_bin=docker` | UNKNOWN（不冒充 PASS） |

纯报告模块：7724 的报告本身无运行时；其代码冒烟见上表。UNKNOWN ≠ PASS。

## beta 推送（只推一次）

```
$ git push origin ea2d3d7a...:refs/heads/beta
   176a35c2..ea2d3d7a  ea2d3d7a... -> beta
push_rc=0
$ git ls-remote origin refs/heads/beta
ea2d3d7a0d556e9bfc79392f667b5f140f3518d0	refs/heads/beta
```

自核：新头 `ea2d3d7a` ≠ 基线 `176a35c2`，独有 24 > 0。未合 main，未部署。

## 源支删除（如实清单）

| 支 | 结果 |
|---|---|
| fix/disk-retention-prod-wire-20261222 | 删除成功 rc=0 |
| fix/mem-admit-cgroup-psi-d-20261222 | 删除成功 rc=0 |
| fix/disk-watermark-alert-consumer-20261222 | 删除成功 rc=0 |
| fix/pool-watermark-stale-20261222 | 删除成功 rc=0 |
| fix/pipeline-batch0-wiring-20261222 | 首次 `error: RPC failed; HTTP 502`、`delete_rc=1`；重试 rc=0 删除成功 |

没有出现 403。ls-remote 复核 5 支均已不存在。

## 全流程

**碰的资源**

- 远端 `refs/heads/beta`：只推一次，`176a35c2..ea2d3d7a`。
- 远端 5 个源支：逐一删除（7714 首次 502，重试成功）。
- 远端本支 `fix/next-train-merge-batch1-20261222`：checkpoint 推送。
- 本地：`/work/bridge` 主仓；隔离 worktree `/work/merge-batch1-20261222`（会话迁移后只剩 `.bridge-preserve/95250dce`，空 patch）；重建 worktree `/work/merge-batch1-r2-20261222`。
- 临时目录：`/tmp/disk-alert-smoke-batch1`、`/tmp/mem-admit-smoke.log`、`/tmp/pool-watermark-smoke.log`、`/tmp/*.log`。

**不存在怎么办**

- 首个 worktree 因网关/会话迁移丢失：不从头重做；checkpoint `ea2d3d7a` 已在远端，从它重建 worktree 继续。
- `.bridge-preserve/95250dce/work.patch` 为空、`untracked.txt` 为空：无内容丢失，无需重建。
- docker 不存在：真 Docker 冒烟如实 UNKNOWN rc=2，不伪造 PASS。
- `checkpoint/*` 分支推送被 403：broker 只允许本 lane 分支，改推 `fix/next-train-merge-batch1-20261222` 成功。

**欠账 → PLAN**

1. 7714 真 Docker 冒烟仍为 UNKNOWN：需在有 docker binary/daemon/镜像的主机执行 `bash deploy/docker/smoke-test-deploy-agent.sh`，拿到 PASS 输出与 rc 后再关闭。
2. 源支删除的 502 是 broker/GitHub 瞬时错误；本批已重试成功，无需欠账，仅记录。
3. 本报告在本 lane 分支，不再推 beta（遵守“只 push beta 一次”）。

## 新问题

1. 会话迁移导致 `/work/merge-batch1-20261222` worktree 的 `.git` 丢失，恢复器只留下 `.bridge-preserve/95250dce`（空 patch）。已用已推 checkpoint 重建并续跑；无内容丢失。
2. 推 `checkpoint/next-train-merge-batch1-20261222` 被 broker HTTP 403；本 lane 可写分支只有 `fix/next-train-merge-batch1-20261222`。checkpoint 已改推本支。
3. 源支删除首次 502（非 403），重试成功。
4. 主机无 docker，7714 真 Docker 运行时验证保持 UNKNOWN。
