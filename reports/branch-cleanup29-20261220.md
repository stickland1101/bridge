# Bridge branch cleanup 29 结算（20261220）

- Lane：`fix/branch-cleanup29-20261220`；Marker：`CLEANUP29-DONE`
- 任务：cleanup28 spawn cancelled 的换形续批。`ls-remote` 全列，逐支 `merge-base` 核
  `main`/`beta` 现头祖先，只删已证祖先的 `fix/*` 分支（上限 60）；保护
  `main`/`beta`/`live`/在飞/供 PR/`investigate`/备份；删后 `ls-remote` 复核并报告清单与剩余计数。
- 隔离目录：`/work/bridge-cleanup29-1133`（唯一后缀，未使用共享 checkout）
- 会话临时目录：`/tmp/cleanup29-1133`
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
  （经 `insteadOf` 指向 broker；未匿名直连 GitHub，凭据未入日志/报告）
- 状态：**已结算待合**（本 lane 为纯报告 + 远端分支清理，无源码改动）

## 0. Gate0

| 条件 | 实测 | 结论 |
|---|---|---|
| 租约宿主 | executor `de3778cb8c04`；`/work` 可写；workspace `remote_root=/work/bridge` | OK |
| `/work/bridge` 是 git 仓 | `git rev-parse --show-toplevel` -> `/work/bridge` | OK |
| remote 经 insteadOf 指向 broker | `origin` 已为 `code.stickland.top`；`url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof https://github.com/`（及 `git@github.com:`） | OK |
| `df >= 20G` | overlay 108G，Avail 106G（/ 与 /tmp 同挂载） | OK |

12 位 hex 主机名未单独作为沙箱证明；以上租约/工作区映射/远端配置共同作为正面条件。

## 1. 方法与保护

1. `git ls-remote --heads origin` 全列：清理前 **121** 个 head。
2. 隔离 clone：`git clone --filter=blob:none --no-checkout <origin-url> /work/bridge-cleanup29-1133`
   （未使用 `--no-filter`/`--unshallow`/`--find-object`）。
3. 现头：`main=426434bc2fdb547e970fec41e57c817d85afdb2d`，
   `beta=e85d07e360487c1444aae5983e87e86f90e0c1f3`。
4. 对全部 106 个 `fix/*` 逐支执行
   `git merge-base --is-ancestor <ref> origin/main` 与 `... origin/beta`；
   仅 **2** 支为已证祖先（未达上限 60）。
5. 保护：`main`/`beta`/`investigate/*` 不在候选；`live*`/`backup*`/PR/在飞模式通过
   `-keep 'investigate/*,pr/*,wip/*,inflight/*,in-flight/*'` 与默认保护传入。
   另查 `bridge laneq list -json`：`total=0`、`tickets=[]`；`refs/pull/*` 无候选 tip 匹配。
   两个候选的 lane 结算报告均已有 DONE marker（CP2、RELAY-DETACH-INTEGRATE），非在飞。

## 2. 已删分支（支推清单）

| 分支 | 删除前 tip | 祖先证明 | 结果 |
|---|---|---|---|
| `fix/merge-bridge-batch-cp2-20261220` | `ff96102c033f633c031746949ae31f695aba20eb` | `main` 与 `beta` 均含 | deleted + verified absent |
| `fix/relay-detach-integrate-20261220` | `998020e274d95195f07f279ef41ad72e33736ffd` | `beta` 含（`main` 不含） | deleted + verified absent |

未删除任何未证祖先分支；未删除 `main`/`beta`/`investigate`/`feat`/`live`/备份分支。

## 3. 删后 ls-remote 复核

```text
LS_REMOTE_AFTER_RC=0   heads=119
removed: refs/heads/fix/merge-bridge-batch-cp2-20261220
         refs/heads/fix/relay-detach-integrate-20261220
added:   （无）
```

剩余计数：

| 命名空间 | 剩余 |
|---|---:|
| `fix/*` | 104 |
| `feat/*` | 7 |
| `investigate/*` | 6 |
| `main` | 1 |
| `beta` | 1 |
| **合计** | **119** |

`main`/`beta` 头在删前后未变：`426434b...` / `e85d07e...`。剩余 104 个 `fix/*` 均非
`main`/`beta` 现头祖先（清理前唯一 2 个已证祖先已删）。

## 4. 冒烟

- 模块/关键路径：`internal/branchcleanup`，真实 CLI `bridge branch cleanup`
  （真实 `ls-remote` 预检、真实 `merge-base --is-ancestor`、真实 `git push --delete`、
  真实删后 `ls-remote` 复核）。
- 确切命令与结果原文（脱敏，无凭据）：

```text
$ bridge branch cleanup -dir /work/bridge-cleanup29-1133 -remote origin \
    -source fix/merge-bridge-batch-cp2-20261220 -merged-into origin/beta \
    -keep 'investigate/*,pr/*,wip/*,inflight/*,in-flight/*' -json
DELETE_CP2_RC=0
{"status":"deleted","ok":true,"source_ref":"refs/heads/fix/merge-bridge-batch-cp2-20261220",
 "integration_ref":"refs/remotes/origin/beta","merged":true,
 "pre_delete_tip":"ff96102c033f633c031746949ae31f695aba20eb",
 "deleted":true,"verified_absent":true,
 "report_marker":"BRANCH-DELETE-VERIFIED refs/heads/fix/merge-bridge-batch-cp2-20261220"}

$ bridge branch cleanup -dir /work/bridge-cleanup29-1133 -remote origin \
    -source fix/relay-detach-integrate-20261220 -merged-into origin/beta \
    -keep 'investigate/*,pr/*,wip/*,inflight/*,in-flight/*' -json
DELETE_RELAY_RC=0
{"status":"deleted","ok":true,"source_ref":"refs/heads/fix/relay-detach-integrate-20261220",
 "integration_ref":"refs/remotes/origin/beta","merged":true,
 "pre_delete_tip":"998020e274d95195f07f279ef41ad72e33736ffd",
 "deleted":true,"verified_absent":true,
 "report_marker":"BRANCH-DELETE-VERIFIED refs/heads/fix/relay-detach-integrate-20261220"}
```

## 5. 新问题

**executor 上 `bridge` 二进制落后于仓库 HEAD（非阻塞，已绕行）。**

- 现象：`bridge branch cleanup ... -merged-into refs/heads/beta` 返回 rc=1：
  `{"error":"git merge-base --is-ancestor failed: fatal: Not a valid object name refs/heads/beta","ok":false,"status":"error"}`
- 证据：`bridge --version` 为 `4c29f40`；`/work/bridge` HEAD 为 `b2ae06c`；
  `strings /usr/local/bin/bridge` 无 `integration-ls-remote-failed` / `integration_tip`，
  即不含 live integration tip 解析。
- 影响：文档默认的 `-merged-into refs/heads/beta` 在无本地 `beta` ref 的克隆中不可用；
  改传 `origin/beta` 后正常（见冒烟）。
- 建议：executor 侧从 HEAD（`b2ae06c`）重建/升级 `bridge` 二进制。

## 6. 推送

仅推送本 lane 的分支 `fix/branch-cleanup29-20261220`（报告提交）；未推 `main`/`beta`。
远端分支删除仅针对上表 2 个已证祖先 `fix/*`。

`CLEANUP29-DONE`
