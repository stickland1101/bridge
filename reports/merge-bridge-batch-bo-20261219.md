# Merge bridge batch BO → beta（MERGE-BRIDGE-BATCH-BO-DONE）

- 结算 marker：`MERGE-BRIDGE-BATCH-BO-DONE`
- 日期：2026-12-19（UTC）
- 仓库：`stickland1101/bridge`
- 隔离目录：`/work/bridge-merge-bo-20261219T051539Z-27378`（唯一后缀）
- 会话临时目录：`/tmp/merge-bo-20261219T051539Z-27378`
- 报告分支：`fix/merge-bridge-batch-bo-20261219`

## 0. Gate0 / 前置检查

| 条件 | 实测 |
|---|---|
| 落点 / `/work` | hostname `6664fedd80f4`（12 位 hex，**不单独用主机名证明沙箱**）；`/work` 存在，`/work/bridge` 是 git 工作树（`git rev-parse --show-toplevel` → `/work/bridge`）。 |
| 目标仓为 git 仓 | `origin` = broker URL `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；`git config --get-regexp 'url\..*\.insteadof'` 含 `https://github.com/`、`git@github.com:` → broker rewrite；`credential.helper=!cred-git-helper`。未匿名 clone 私仓，未读取/打印任何凭据值。 |
| 磁盘 | `df -h /work`：overlay 108G，可用约 104G（≥20G）。 |

结论：Gate0 通过，开工。

## 1. 候选逐支核验（ls-remote 头 / 祖先 / 独有 / 冒烟节 / 冲突预判）

合并前 beta 头（`git ls-remote` 自核）：`0bafc646be15c2d71c5f30d0c3506b64da45344a`。

| 候选 | 支 | ls-remote 头 | 是否 beta 祖先 | 独有提交 | 报告冒烟节 | merge-tree 预判 | 结果 |
|---|---|---|---|---|---|---|---|
| 6485 merge-BN | `fix/merge-bridge-batch-bn-20261219` | `073b67cc296c0ddfaff0124d8d3e7a356f79d51d` | 否（beta 是源支祖先，ahead 2 / behind 0） | 2 | 有（`## 2. 冒烟`） | rc=0 无冲突 | 合入 `caaec1c` |
| 6487 cleanup 批6 | `fix/branch-cleanup-batch6-20261219` | `73182c2227789cf97b5266a14fc422e8dd7db114` | 否（ahead 2 / behind 91） | 2 | 有（`## 7. 冒烟`，纯报告 + 0 删支核验） | rc=0 无冲突 | 合入 `f89fa5d` |
| 6479 merge-BM | `fix/merge-bridge-batch-bm-20261219` | `011fbd332e1a25d763475a0f25f9a0ebe7169a78` | 否（ahead 1 / behind 12） | 1 | 有（`## 3. 合后冒烟`） | rc=0 无冲突 | 合入 `b81e69d` |
| 6470 deploy-manifest-fivepiece | `fix/deploy-manifest-fivepiece-20261219` | **远端无此支**（ls-remote 空） | 是：tip `3ba9143` 已是 beta 祖先 | 0 | 已有 | n/a | no-op → 清理清单 |
| 6466 cleanup 批5 | `fix/branch-cleanup-batch5-20261219` | **远端无此支**（ls-remote 空） | 是：tip `603970f` 已是 beta 祖先 | 0 | 已有 | n/a | no-op → 清理清单 |

- 6485/6487/6479 的 diff（`git diff --name-status beta...<支>`）均只新增 `reports/*` 文件，无生产代码改动。
- 6470 内容在 beta：`reports/deploy-manifest-fivepiece-20261219.md` PRESENT，合入提交 `91f518c`；6466 内容在 beta：`reports/branch-cleanup-batch5-20261219.md` PRESENT，合入提交 `0bafc64`。
- 实际合入 **3** 支（≤5）；no-op **2** 支进清理清单，不凑数。无缺冒烟被跳过的报告，无冲突跳过。

## 2. 合并与 beta 推送

在隔离 worktree 内基于 beta 逐支 `git merge --no-ff`：

```text
caaec1c merge(beta): batch BO fix/merge-bridge-batch-bn-20261219 (MERGE-BRIDGE-BATCH-BO)
f89fa5d merge(beta): batch BO fix/branch-cleanup-batch6-20261219 (MERGE-BRIDGE-BATCH-BO)
b81e69d merge(beta): batch BO fix/merge-bridge-batch-bm-20261219 (MERGE-BRIDGE-BATCH-BO)
```

推前复核 beta 仍为 `0bafc64`，单次推送：

```text
$ git push origin beta-bo-work:beta
   0bafc64..b81e69d  beta-bo-work -> beta
PUSH_RC=0
```

**beta 新头：`b81e69d6c38cf38ce187c5fbec00e981e6e879f1`**（`git ls-remote origin refs/heads/beta` 复核一致）。

未直推 `main`；本 lane 从未 push `main`（期间远端 `main=ea5115e09b2ee8792a777b5d189e8d25200c766b`，为外部既有状态，非本 lane 所为）。只合 beta，未部署、未整提。

## 3. 合后冒烟（目标头真构建 + dash 真启动 / 真接口调用）

在合并后的树 `b81e69d` 执行；`GOCACHE=/tmp/merge-bo-20261219T051539Z-27378/gocache`。

### 3.1 Go build

```text
$ GOPROXY=off go build ./...
BUILD_RC=0

$ GOPROXY=off go build -o /tmp/merge-bo-.../bin/bridge ./cmd/bridge
BIN_BUILD_RC=0
```

### 3.2 dash 真启动 + HTTP 接口调用

模块：`cmd/bridge` + `internal/dash`。命令（隔离 HOME/状态目录，仅回环）：

```text
$ HOME=<session>/smoke/home ./bin/bridge dash -listen 127.0.0.1:55431 \
    -interval 1 -history 5 -config <session>/smoke/backends.json \
    -state <session>/smoke/dashstate/history.jsonl \
    -queue-state <session>/smoke/dashstate/no-queue.json -agents=false
HEALTHZ_HTTP=200   body: {"ok":true}
ROOT_HTTP=200
日志关键行: bridge dash 已启动: http://127.0.0.1:55431/  采集 1s · 历史 5 点 · 认证 关闭（仅回环）
SMOKE_RC=0
```

### 3.3 判定

冒烟：**PASS**（build rc=0；dash 真启动、`/healthz`=200 `{"ok":true}`、`/`=200）。本批合入支均为纯报告增量，无模块改动；仍按要求做了目标头 build + dash 真启动。no-op 两支未重复合入、未重复冒烟。

## 4. 源支删除尝试与复核

beta 推送并自核后，一次性尝试删除已合入的 3 个源支（不重试）：

```text
$ git push origin --delete fix/merge-bridge-batch-bn-20261219 \
    fix/merge-bridge-batch-bm-20261219 fix/branch-cleanup-batch6-20261219
 - [deleted]         fix/branch-cleanup-batch6-20261219
 - [deleted]         fix/merge-bridge-batch-bm-20261219
 - [deleted]         fix/merge-bridge-batch-bn-20261219
DELETE_RC=0
```

- 403 清单：**无**（删除 push rc=0）。
- 删后 `ls-remote --heads` 复核：上述 3 支均 0 条；no-op 的 `fix/deploy-manifest-fivepiece-20261219`、`fix/branch-cleanup-batch5-20261219` 原本已不存在，复核仍 0 条。5 个候选源支全部不在远端。

## 5. 判定

- 候选核验与合并：**PASS**（3 支合入，无冲突；2 支已祖先/已合入 no-op 进清理清单）。
- 冒烟：**PASS**（build + dash 真启动/接口调用）。
- beta 推送与自核：**PASS**（单次 push，`b81e69d`）。
- 源支清理：**PASS**（3 支删除成功，无 403；另 2 支原本已不存在）。

总体：**PASS**。

## 6. 新问题

无新增阻塞或新发现问题。

`MERGE-BRIDGE-BATCH-BO-DONE`
