# MERGE-BRIDGE-EW-DONE

- Lane: `fix/merge-bridge-batch-ew-20261221`
- Marker: `MERGE-BRIDGE-EW-DONE`
- Date: 2026-12-20 (UTC)
- Repo: `bridge` (`stickland1101/bridge.git`)

## 1. Gate 0 / 环境

| Item | Evidence | Result |
|---|---|---|
| hostname | `5856dab1ef64`（12 位 hex；不是 `hcss-ecs-47d5`，12hex 本身不作为沙箱证据） | 继续核对 /work |
| `/work` | 存在；目标仓 checkout `/work/bridge` 存在（`git rev-parse --show-toplevel` = `/work/bridge`） | PASS |
| disk | `df -h /work` → `108G size / 107G avail` | PASS (>20G) |
| 隔离 worktree | `git worktree add /tmp/merge-bridge-batch-ew-20261220-234121-15310/bridge`（唯一后缀，从 origin/beta 起） | PASS |
| 会话临时目录 | `/tmp/merge-bridge-batch-ew-20261220-234121-15310` | PASS |
| broker rewrite | `url.https://code.stickland.top/.../github/.insteadOf https://github.com/` 已存在（global + local 均核对）；origin 即 broker URL；未匿名克隆私仓，未打印凭据 | PASS |

## 2. Pre-merge 核对（ls-remote + ancestry + head/smoke/conflict）

合并前 `git ls-remote origin`（head 与任务给定一致）：

| 分支 | 远端 head | 任务给定 | beta ancestor? | 动作 |
|---|---|---|---|---|
| `beta` | `3a39c92ff774` | - | - | 合并基线 |
| `fix/contains-watermark-verify-20261221` | `44fef2fbb41a` | `44fef2f`（lane7357 settled） | 是（可 ff） | 合并 |
| `fix/merge-bridge-batch-ev-20261221` | `55aff18709c6` | report branch attached | 是（纯报告 +135） | 合并 |
| `fix/spawn-probe-transient-main-20261221` | `1bd5bd4ecdcb` | 禁止合并（lane7361，main-target） | - | **未合并** |
| 7352 dash-relay in flight | - | 禁止合并 | - | **未合并** |

- ancestry：`git merge-base --is-ancestor origin/beta <source>` rc=0（beta 是两者祖先）。
- conflict dry-run：`git merge-tree --write-tree --name-only origin/beta origin/fix/contains-watermark-verify-20261221` → tree `d958725a`, rc=0，无冲突。
- pre-merge smoke check：`fix/contains-watermark-verify-20261221` 报告含真实进程冒烟节
  （5.1 in-process dash collect：colab=3 kaggle=1 resident=2 PASS；5.2 official dash acceptance ALL PASS），
  无 missing smoke。EV 为纯报告分支（仅 `reports/merge-bridge-batch-ev-20261221.md`），无代码修改故无冒烟。
- `ModelScopeAILeasePath` 遗漏 + dash wiring 无单测守卫：按任务要求仅记录，不修。

## 3. 合并（隔离 worktree 内，`--no-ff`）

基线 `beta` = `3a39c92`：

```text
9f52908 Merge remote-tracking branch 'origin/fix/merge-bridge-batch-ev-20261221' into beta-merge-ew-...
b9643e2 Merge remote-tracking branch 'origin/fix/contains-watermark-verify-20261221' into beta-merge-ew-...
```

`git diff --stat origin/beta HEAD`：3 files, +329

```text
cmd/bridge/dash.go                            |   1 +
reports/contains-watermark-verify-20261221.md | 193 +++++
reports/merge-bridge-batch-ev-20261221.md      | 135 +++++
```

## 4. Push beta（一次）

推前 `ls-remote` beta 仍为 `3a39c92ff774`：

```text
$ git push origin HEAD:beta
   3a39c92..b9643e2  HEAD -> beta
push_rc=0
```

推后 `ls-remote` beta = `b9643e27af090166e73b1302015201529f1220dc`。未推 `main`。

## 5. Post-merge smoke（真实运行 `cmd/bridge`，rc）

- **修改模块**：`cmd/bridge`（`dash.go` 进程内 collect-dash 的 `RelayStatusPath` 接线）。
- **性质**：真实进程/真实接口：`go build ./cmd/bridge` 后启动真实 `bridge dash -collect-interval 1s`
  （真实 HTTP 监听 + 进程内采集器，真实 relay-status 文件、真实统一 DB），再用真实 `bridge db supply` 读回水位。
  不是 unit/build-only。

确切命令：

```bash
TMPDIR=/tmp/merge-bridge-batch-ew-20261220-234121-15310 \
  bash /tmp/merge-bridge-batch-ew-20261220-234121-15310/smoke-dash-inprocess-relay.sh \
  /tmp/merge-bridge-batch-ew-20261220-234121-15310/bridge \
  /tmp/merge-bridge-batch-ew-20261220-234121-15310/smoke-postmerge
```

结果原文（关键行）：

```text
$ go build -o .../bridge ./cmd/bridge
build_rc=0
$ .../bridge db import-relay -db .../bridge.db -relay-status .../relay-status.json -json
{"dry_run": false, "groups": 3, "imported_groups": 3, "ok": true, ...}
$ .../bridge dash -listen 127.0.0.1:<port> ... -collect-interval 1s -collect-timeout 10s -bridge-db .../bridge.db -relay-status .../relay-status.json
  内置采集: 每 1s · 单轮超时 10s
$ .../bridge db supply -db .../bridge.db
supply ts=2026-12-20T23:46:52Z colab=3 kaggle=1 resident=2 open=1 [pool_agents_low:kaggle]
PASS: in-process collect sampled real relay agents colab=3 kaggle=1 resident=2
smoke_rc=0
```

- **结果**：`colab=3 kaggle=1 resident=2`（与 source lane 观测一致），`smoke_rc=0`。

## 6. 删除 merged sources（列 403）

```text
git push origin --delete fix/contains-watermark-verify-20261221  -> - [deleted]  delete_rc=0
git push origin --delete fix/merge-bridge-batch-ev-20261221      -> - [deleted]  delete_rc=0
```

无 403；删后 `ls-remote` 已无这两个 ref。

## 7. 新问题 / 观察（record only）

1. `cmd/bridge/dash.go` 的进程内 `collectOpts` 仍遗漏 `ModelScopeAILeasePath`（以及 `LockTimeout`）；
   属既有问题，本批为保持最小改动未修，仅记录。
2. dash 进程内 option 接线没有单测守卫；本批依赖上述真实进程冒烟，未新增单测，仅记录。
3. 沿用 source 报告：dispatch 数字不在 git metadata 中；5800/6162 仍 UNKNOWN by identity（需原始 slug/head）。

## 8. Settlement

- branch@head：`fix/merge-bridge-batch-ew-20261221@` 本报告提交（见推送输出）。
- beta head：`b9643e27af090166e73b1302015201529f1220dc`（已推送一次）。
- 未触碰 `fix/spawn-probe-transient-main-20261221`（lane7361）与 7352 dash-relay in flight。

`MERGE-BRIDGE-EW-DONE`
