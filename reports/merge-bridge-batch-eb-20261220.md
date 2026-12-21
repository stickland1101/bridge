# Bridge merge lane EB 结算（7147 merge-EA 报告附带；7137/7141 逐支祖先核实 -> beta）

MERGE-BRIDGE-EB-DONE

- Lane：`fix/merge-bridge-batch-eb-20261220`；Marker：`MERGE-BRIDGE-EB-DONE`
- Repo：`bridge`；隔离目录：`/work/bridge-merge-eb-2233`（唯一后缀）；会话临时目录：`/tmp/merge-eb-2233`
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（经 `insteadOf` 指向 broker；凭据由 capability broker 提供，凭据值未入日志/报告）
- 任务：核 beta 头；7147 merge-EA 已结算（7137 水位接线应已合 beta，逐支祖先核实，未合则合）；7147/7141 报告附带；冲突跳过；只 push beta 一次；合后真构建/关键包测试/受影响模块冒烟三态；源支删除尝试并记录 403。

## 1. Gate0

- 主机名 `2624993c68cf` 为 12 位 hex，未单独作为沙箱证明；结合 `/work` 存在、隔离 clone、会话专属 `/tmp/merge-eb-2233` 作业。
- `/work/bridge` 是 git 仓（`git rev-parse --is-inside-work-tree` -> `true`）。
- `/work/bridge` remote：`origin https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（fetch/push 同）；`git config --get-regexp insteadOf` 确认 `https://github.com/`、`git@github.com:`、`https://cnb.cool/`、`git@cnb.cool:` 均 rewrite 到 broker。未匿名直连 GitHub 私仓。
- `df -h /work`：overlay `108G`，avail `107G`（>= 20G）。
- 隔离 clone：`git clone https://github.com/stickland1101/bridge.git /work/bridge-merge-eb-2233` -> rc=0；未使用/修改共享 checkout。

## 2. 源支核对（合并前）

派发时 `git ls-remote --heads origin beta`：`8a948fa0ead5579601248f5f30c79dda17262246  refs/heads/beta`。

| 源支 / 对象 | 头或提交 | 祖先核对（相对 beta `8a948fa`） | 独有内容 | 处置 |
|---|---|---|---|---|
| 7137 `fix/lease-supply-watermark-wiring-20261220` | `b75415cae0e83fc2dce764d919db6b0dae25b544`（远端分支已在此前结算后删除） | `merge-base --is-ancestor b75415c origin/beta` rc=0 | 无（已在 beta 历史） | 已合，no-op |
| 7141 `fix/merge-bridge-batch-dz-20261220` | `ce8b122236dc691a920becae78b34feadb5a2383`（远端分支已在此前结算后删除） | `merge-base --is-ancestor ce8b122 origin/beta` rc=0 | 无（报告已在 beta） | 已合，no-op |
| 7147 `fix/merge-bridge-batch-ea-20261220` | `c3a3ff859677e7976fde4a00bf2a03e76e245be5` | rc=1（非祖先） | 1 提交，仅 `reports/merge-bridge-batch-ea-20261220.md`（+138，纯报告） | **合入**（无冲突） |

- 另核 `fix/lease-supply-watermark-20261220`（`c4e8ec1`）：相对 beta 无独有提交，已含于 beta。
- 冲突跳过：无。

## 3. 合并与推送（beta 只 push 一次）

合前 beta 头：`8a948fa0ead5579601248f5f30c79dda17262246`。

```bash
git checkout -B beta origin/beta
git merge --no-ff -m "merge(beta): batch EB 7147 fix/merge-bridge-batch-ea-20261220 report (MERGE-BRIDGE-EB)" origin/fix/merge-bridge-batch-ea-20261220
# Merge made by the 'ort' strategy.
#  reports/merge-bridge-batch-ea-20261220.md | 138 ++++++++++++++++++++++++++++++
#  1 file changed, 138 insertions(+)
# MERGE_RC=0
git push origin HEAD:beta
# To https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
#    8a948fa..4ac4ec7  HEAD -> beta
# PUSH_RC=0
git ls-remote --heads origin beta
# 4ac4ec7bcb476edab768b8ad571af33a31c6d1c4	refs/heads/beta
```

- 合并提交 / 合后 beta 头：`4ac4ec7bcb476edab768b8ad571af33a31c6d1c4`（ls-remote 自核一致）。
- 合后逐支祖先核：`b75415c` rc=0；`ce8b122` rc=0；`c3a3ff8` rc=0。

## 4. 合后验证（目标头 `4ac4ec7`，真实执行）

| 模块 | 确切命令 | 结果原文（脱敏） | 判定 |
|---|---|---|---|
| 全仓构建 | `env TMPDIR=/tmp/merge-eb-2233 go build ./...` | 无错误输出；`BUILD_RC=0` | PASS |
| Go 关键包 | `env -u BRIDGE_SESSION_TMP TMPDIR=/tmp/merge-eb-2233 go test -count=1 ./internal/bridgedb ./internal/dashcollect ./internal/supplyread ./internal/keepersnap ./internal/laneinbox ./internal/stateowner ./cmd/bridge` | `ok .../internal/bridgedb 3.410s`；`ok .../internal/dashcollect 1.854s`；`ok .../internal/supplyread 0.037s`；`ok .../internal/keepersnap 0.193s`；`ok .../internal/laneinbox 0.019s`；`ok .../internal/stateowner 0.446s`；`ok .../cmd/bridge 44.232s`；`GO_TEST_RC=0` | PASS |

三态判定：**PASS**（构建 PASS、关键包测试 PASS、冒烟 PASS；无 DEGRADED/FAIL 项）。

## 5. 冒烟（受影响模块，真实 CLI）

本次合并为纯报告（仅新增 markdown），无代码受影响模块；按要求真跑相关 CLI 启动路径，而非仅 unit/build。`BRIDGE_STATE_DIR=/tmp/merge-eb-2233/smoke/state`（会话专属），命令无凭据。

```text
go build -o /tmp/merge-eb-2233/smoke/bridge ./cmd/bridge     # BUILD_BIN_RC=0
/tmp/merge-eb-2233/smoke/bridge --help                       # HELP_RC=0（真实二进制启动）
/tmp/merge-eb-2233/smoke/bridge db --help                    # DB_HELP_RC=0（子命令真实加载）
```

## 6. 源支删除尝试 / 403 清单

- `git push origin --delete fix/merge-bridge-batch-ea-20261220` -> `- [deleted] fix/merge-bridge-batch-ea-20261220`，`DELETE_RC=0`（未被 403 拒绝）。
- 7137 / 7141 源支在此前结算后已不存在于远端，无可删除对象。
- 403 清单：**无**（本次删除尝试成功；未出现 403）。

## 7. 新问题

无。
