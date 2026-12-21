# merge bridge batch BM -> beta（MERGE-BRIDGE-BATCH-BM-DONE）

- Lane: `fix/merge-bridge-batch-bm-20261219`
- 目标: `beta`（只合 beta，未部署、未整提 main）
- 隔离 clone: `/work/bridge-merge-bm-20261219-d23591fc`（唯一后缀 `20261219-d23591fc`）
- 会话临时目录: `/tmp/merge-bm-20261219-d23591fc/`
- 性质: 本批候选均为**纯报告支**（只新增 `reports/*.md`），无生产代码改动；仍按要求做了 build + dash 真启动冒烟。

## 0. Gate0

| 条件 | 实测 |
|---|---|
| 落租约宿主 / `/work` | 宿主名 `7dc80b524015`（12 位 hex，**不单独用主机名证明沙箱**）；`/work` 存在，`/work/bridge` 为 git 仓（`git rev-parse --show-toplevel` → `/work/bridge`）。 |
| 目标仓为 git 仓 | `origin` = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；`git config --get-regexp 'url\..*\.insteadof'` 含 `https://github.com/`、`git@github.com:` → broker rewrite；credential helper `!cred-git-helper`。未匿名 clone 私仓，未读取真实密钥。 |
| 磁盘 | `/work`/`/tmp` overlay 可用约 105G（`df -h`），≥20G，满足。 |

## 1. 候选逐支核对（ls-remote 头 / 祖先 / 独有）

合并前 beta 头：`a0b3d4c0e29ee9743375ac705f71052037fa6f1f`（`git ls-remote` 自核）。

| 候选 | 支 | ls-remote 头 | 与 beta 关系 | 独有提交 | 结果 |
|---|---|---|---|---|---|
| 6458 cleanup 批4 | `fix/branch-cleanup-batch4-20261219` | `70ca48267c51b3fa0a88b18239feb7907ea729ac` | 非祖先，ahead 2 / behind 43 | 2（checkpoint + BRANCH-CLEANUP-BATCH4-DONE） | 合并 |
| 6459 merge-BK | `fix/merge-bridge-batch-bk-20261219` | `8caa281aec3339f91d9897b60b2dbf7e787cd905` | 非祖先，ahead 1 / behind 41 | 1（MERGE-BRIDGE-BATCH-BK-DONE 报告） | 合并 |
| 6462 merge-BL | `fix/merge-bridge-batch-bl-20261219` | `515f80fc642290b87baccb7a2bc5b69aadea11de` | 非祖先，ahead 1 / behind 0 | 1（MERGE-BRIDGE-BATCH-BL-DONE 报告） | 合并 |
| 6453 merge-BJ | `fix/merge-bridge-batch-bj-20261219` | `d1176101b2cae6f3d7b6e690512bb4a188bae46d` | **已是祖先** | 0 | no-op → 清理清单 |
| 6442 dash-envelope-verify | `fix/dash-envelope-beta-verify-20261219` | **远端无此支**（ls-remote 空） | 内容已合入：`reports/dash-envelope-beta-verify-20261219.md` 已在 beta | 0 | no-op → 清理清单 |

- 说明：6442 按 “dash-envelope-verify” 解析为 `fix/dash-envelope-beta-verify-20261219`（DASH-ENVELOPE-BETA-VERIFY）。另一报告支 `fix/dash-envelope-missing-pool-20261218` 仍在远端且未合入 beta，但不属于本批候选，本 lane 未动它。
- 清理清单不凑数：BJ、dash-envelope-beta-verify 均未计入合入数（本批实际合入 3 支，≤5）。

## 2. 合并前核验（冒烟节 / 冲突预判）

- 三支报告均含冒烟节：cleanup 批4 `## Smoke`（纯清理，无模块冒烟 + `bridge branch cleanup` 证据）、BK `## 3. 合后冒烟`、BL `## 冒烟`；无缺冒烟被跳过的报告。
- 三支 diff 均为单一新增报告文件，互不重叠；`git merge-tree --write-tree --name-only beta <支>` 三支均 `rc=0` 无冲突。

合并提交（隔离 clone 内，基于 beta）：
- `becc3f0` `merge(beta): batch BM fix/branch-cleanup-batch4-20261219 (MERGE-BRIDGE-BATCH-BM)`
- `fbb2cc8` `merge(beta): batch BM fix/merge-bridge-batch-bk-20261219 (MERGE-BRIDGE-BATCH-BM)`
- `348f7e5` `merge(beta): batch BM fix/merge-bridge-batch-bl-20261219 (MERGE-BRIDGE-BATCH-BM)`

推前复核 beta 仍为 `a0b3d4c`，单次推送：

```
$ git push origin beta-work:beta
   a0b3d4c..348f7e5  beta-work -> beta
push_rc=0
```

**beta 新头：`348f7e557f2931a72166959622d8254ad35eb319`**（`git ls-remote` 复核一致）。

## 3. 合后冒烟（目标头真构建 + dash 真启动 / 真接口调用）

在合并后的树 `348f7e5` 执行。

1. 构建：

```
$ GOPROXY=off go build -o /tmp/merge-bm-20261219-d23591fc/bin/bridge ./cmd/bridge
build_rc=0   (real 1m36s)
```

2. dash 真启动 + `GET /api/state?full=1`（隔离 HOME/状态目录，仅回环 `127.0.0.1:18771`；fixture：`provider-status/kaggle.json` 存在、故意缺 `colab.json`）：

```
$ /tmp/merge-bm-20261219-d23591fc/smoke.sh
state_http=200
provider_status_aggregate: no_data detail=providers=kaggle backends=1 missing=colab
provider_status.colab: no_data observed=false expected=true age_s=null
provider_status.kaggle: ok observed=true expected=true age_s=60
overview_data_source_missing_pools: ["colab"]
SMOKE_RC=0 PASS
```

判定：**PASS**（真启动成功、HTTP 200；缺池聚合 `no_data` 且 `missing=colab`，缺池明细 `observed=false/expected=true/age_s=null`，已观测 kaggle 保留真实 `age_s=60`，概览缺池 `["colab"]`）。

## 4. 源支删除

一次性删除已合/已祖先源支：

```
$ git push origin --delete fix/branch-cleanup-batch4-20261219 fix/merge-bridge-batch-bk-20261219 \
    fix/merge-bridge-batch-bl-20261219 fix/merge-bridge-batch-bj-20261219
 - [deleted]  fix/branch-cleanup-batch4-20261219
 - [deleted]  fix/merge-bridge-batch-bj-20261219
 - [deleted]  fix/merge-bridge-batch-bk-20261219
 - [deleted]  fix/merge-bridge-batch-bl-20261219
delete_push_rc=0
```

无 403；`ls-remote` 复核：四支均已不存在，`dash-envelope-beta-verify-20261219` 原本已不存在，仅剩 `beta=348f7e5`。

## 5. 新问题

无新增阻塞或新发现问题。本批未改生产代码，构建与 dash 关键路径冒烟均通过。

`MERGE-BRIDGE-BATCH-BM-DONE`
