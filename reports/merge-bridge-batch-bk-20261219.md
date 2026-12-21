# MERGE-BRIDGE-BATCH-BK 结算报告

- 标记：`MERGE-BRIDGE-BATCH-BK-DONE`
- 分支：`fix/merge-bridge-batch-bk-20261219`
- 仓库：`bridge`
- 隔离目录：`/tmp/lane-merge-bk-1118/bridge`
- 目标：`beta`（仅推 beta，未直推 main）
- 性质：批量合并（报告支 + 已结算批次支）

## 0. Gate0

| 条件 | 实测 |
|---|---|
| 落点宿主 | `hostname` = `60be56a0ce40`（12 位 hex）。**不单独用主机名证明沙箱**：正面核 `/work` 存在且可写（`test -w /work` → `writable`），仓库在 `/work` 工作区内。 |
| 磁盘 | `df -h /work`：overlay `108G` 容量、`4G` 已用、`105G` 可用（`4%`），≥ 20G。 |
| broker rewrite | `git config --get-regexp 'url\..*\.insteadof'` 已含 `https://github.com/`、`git@github.com:` → `https://code.stickland.top/v1/cred/v1/git/git/github/`（另有 cnb 两条），直接复用克隆。 |
| 凭据 | 只经 capability broker 的 URL 注入，未读取/未记录 token。 |

会话临时目录：`/tmp/lane-merge-bk-1118/`。

## 1. 合并前核验（逐支 ls-remote 核头 + 祖先 + 独有）

| 支 | ls-remote 头 | 与 beta 关系 | 独有提交 |
|---|---|---|---|
| `fix/dash-envelope-beta-verify-20261219` | `f5855f1a2e84f3a52d3e847435344e0c4ade7474` | 非祖先，需合并 | 1 个：`f5855f1 docs(report): verify dash envelope on beta d5fdd31 (DASH-ENVELOPE-BETA-VERIFY-DONE)` |
| `fix/merge-bridge-batch-bi-20261219` | **远端已无此支**（ls-remote 空） | 已合入：beta 头 `be16c1d` 即 `merge(beta): batch BI … (MERGE-BRIDGE-BATCH-BI)` | 0（无待合内容） |

- 合并前 beta 头：`be16c1d2f7cc2d7681a24d00024dac6116f22d2c`。
- dash 支性质：**纯报告 + 验收脚本**，未改生产代码。`git diff --name-status origin/beta...f5855f1` 仅：
  - `A reports/dash-envelope-beta-verify-20261219.md`
  - `A scripts/acceptance-dash-envelope-beta-verify-20261219.sh`
- 冲突预判：`git merge --no-commit --no-ff` → `Automatic merge went well; stopped before committing as requested`（rc=0，无冲突），随后 abort。
- BI 支：无分支头可核，按“已合入 no-op”入清理清单，不凑入合入数。

## 2. 合入

- 合入清单：`fix/dash-envelope-beta-verify-20261219`（1 支）。
- 合并提交：`ce6959ad8c9197d0223d270515d69c22ee3a2c44`
  `merge(beta): batch BK fix/dash-envelope-beta-verify-20261219 (MERGE-BRIDGE-BATCH-BK)`
- 跳过：无（无冲突支）。
- 清理清单：`fix/dash-envelope-beta-verify-20261219`（合后删除）、`fix/merge-bridge-batch-bi-20261219`（此前已合入且远端已删）。
- 推送（单次）：`git push origin beta-work:beta` → `be16c1d..ce6959a  beta-work -> beta`（rc=0）。

## 3. 合后冒烟（目标头真构建 + dash 关键路径真调用）

在合并后的 beta 树（`ce6959a`）执行。

### 3.1 关键包真构建

```text
$ cd /tmp/lane-merge-bk-1118/bridge
$ GOPROXY=off go build -o /tmp/lane-merge-bk-1118/bridge-bin ./cmd/bridge
rc=0
```

说明：首次不带 `GOPROXY=off` 的 `go build` 因外网 `proxy.golang.org` 探测在 180s 超时（rc=124），改用本机模块缓存（`GOPROXY=off`）后 rc=0；非代码问题。

### 3.2 dash 真启动 + 真实 GET /api/state

```text
$ GOPROXY=off ./scripts/acceptance-dash-envelope-beta-verify-20261219.sh
...
GET /api/state name=missing curl_rc=0 http_status=200
smoke A assertions rc=0 (missing pools flagged no_data/data_source_missing)
GET /api/state name=live curl_rc=0 http_status=200
smoke B assertions rc=0 (live=3 colab=1 local=2; transcript +1 overlap=1; reconcile event-only=2)
ACCEPTANCE OK root=/tmp/.pi/agent/sessions/tmp/dash-envelope-beta-verify.CtNw8i
acceptance rc=0
```

启动行原文：

```text
bridge dash 已启动: http://127.0.0.1:38531/  采集 1s · 历史 90 点 · 认证 关闭（仅回环）
bridge dash 已启动: http://127.0.0.1:35407/  采集 1s · 历史 90 点 · 认证 关闭（仅回环）
```

`/api/state` 实测摘录：

- missing：`sessions_status=no_data`（缺池不报可信 0）。
- live：`overview.sessions=3, sessions_status=ok`；`pools: colab=1, kaggle=0, local=2, device=0`（均 `ok`）。

## 4. 合后源支删除尝试（各一次，不重试不扩权）

```text
$ git push origin --delete fix/dash-envelope-beta-verify-20261219
 - [deleted]         fix/dash-envelope-beta-verify-20261219
rc=0
```

`fix/merge-bridge-batch-bi-20261219`：合前远端已不存在，无删除动作（已列清理清单）。

## 5. ls-remote 复核

```text
$ git ls-remote origin refs/heads/beta refs/heads/fix/dash-envelope-beta-verify-20261219 refs/heads/fix/merge-bridge-batch-bi-20261219
ce6959ad8c9197d0223d270515d69c22ee3a2c44	refs/heads/beta
rc=0
```

- beta 新头：`ce6959a`（与本地合并提交一致）。
- 两支均已不存在。

## 6. 新问题

无。
