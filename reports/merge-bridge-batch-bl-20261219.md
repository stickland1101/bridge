# MERGE-BRIDGE-BATCH-BL-DONE

- 时间: 2026-12-19 (UTC)
- 仓库: bridge (origin `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`)
- 目标: `beta`（只推 beta，未直推 main）
- 隔离目录: `/work/merge-bl-1118`
- 会话目录: `/tmp/lane-merge-bl-1118/`
- 任务/追踪: `a7bd167a`
- Marker: `MERGE-BRIDGE-BATCH-BL-DONE`

## Gate0

- `hostname` = `60be56a0ce40`（执行容器）；workspace 控制面主机声明为 `hcss-ecs-47d5`。
- `/work` 正面核验存在: `drwxr-xr-x 15 root root 4096 Dec 19 03:22 /work`
- 磁盘: `overlay 108G 5.1G 103G 5% /`（可用 103G ≥ 20G，通过）
- 结论: PASS。

## 合入清单

| 源分支 | 源支头 | 独有提交 | 合并提交 | 结果 |
|---|---|---|---|---|
| `fix/laneq-status-shadow-evidence-20261219` | `70aed8a880a3c7e252cff007cc61003ddefce4b8` | 3 | `7fb5cfb` | 已合入 |
| `fix/bridge-beta-promote-final-20261219` | `aaa5b13c51888e7c3e2e32489a91555bdc75b6c1` | 1 | `e262221` | 已合入 |

- 无“已是祖先”的 no-op 分支（两支均非 beta 祖先），清理清单为空。
- 同期 BJ/BK 在飞：合入后 beta 由 `ce6959a` 前进到 `d117610`，推前 fetch 并同步合并。
- 同步合并: `a0b3d4c` `merge(beta): sync latest beta d117610 before BL push (MERGE-BRIDGE-BATCH-BL)`。

## 合前核验

- 逐支 `git ls-remote` 与本地 fetch 头一致（合入前）。
- 祖先检查: 两支对 beta 均为 `ANCESTOR: no`。
- 独有提交与文件: S1 3 commits / 11 files；S2 1 commit / 1 file。
- 冲突预判（`git merge-tree --write-tree --name-only`）:
  - beta + S1: `rc=0` 无冲突
  - beta + S2: `rc=0` 无冲突
  - S1 + S2 交叉: `rc=0` 无冲突
  - 推前 beta 同步: `rc=0` 无冲突

## 目标头

- 最终目标头: `a0b3d4c0e29ee9743375ac705f71052037fa6f1f`
- 推送结果原文:
  ```
  To https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
     d117610..a0b3d4c  beta -> beta
  ```
- `git ls-remote origin refs/heads/beta` 复核:
  ```
  a0b3d4c0e29ee9743375ac705f71052037fa6f1f	refs/heads/beta
  ```
- 未使用 force。

## 冒烟（目标头真构建 + dash 真调用探活）

目标头: `a0b3d4c0e29ee9743375ac705f71052037fa6f1f`

1. 真构建全部包:
   ```
   $ go build ./...
   build_rc=0
   ```
2. 变更包测试（补充，不作为冒烟唯一依据）:
   ```
   $ go test ./internal/laneqshadow ./internal/lanequeue ./internal/laneqsink ./internal/dispatch
   ok  	github.com/stickland1101/bridge/internal/laneqshadow	(cached)
   ok  	github.com/stickland1101/bridge/internal/lanequeue	(cached)
   ok  	github.com/stickland1101/bridge/internal/laneqsink	(cached)
   ok  	github.com/stickland1101/bridge/internal/dispatch	(cached)
   test_rc=0
   ```
3. `cmd/bridge` laneq 状态测试:
   ```
   $ go test ./cmd/bridge -run 'TestLaneqStatus' -v
   --- PASS: TestLaneqStatusHelpAndMissingData (2.91s)
   --- PASS: TestLaneqStatusJSONWithIsolatedShadowEvidence (3.11s)
   PASS
   ok  	github.com/stickland1101/bridge/cmd/bridge	6.038s
   test_rc=0
   ```
4. dash 二进制真构建 + 真启动 + HTTP 探活:
   ```
   $ go build -o /tmp/lane-merge-bl-1118/bridge-final ./cmd/bridge   # BUILD_OK
   $ ./bridge-final dash -listen 127.0.0.1:18767 -interval 60 \
       -config /tmp/lane-merge-bl-1118/backends.json \
       -state /tmp/lane-merge-bl-1118/dash-history-final.jsonl
   bridge dash 已启动: http://127.0.0.1:18767/  采集 60s · 历史 90 点 · 认证 关闭（仅回环）
   ...
   $ curl -s -o dash-final-index.html -w '%{http_code}' http://127.0.0.1:18767/
   HTTP_CODE=200
   <title>bridge · 后端面板</title>
   ```
   探活进程已 kill，端口已释放。

## 源支清理

- `git push origin --delete fix/laneq-status-shadow-evidence-20261219` → `- [deleted]` (`rc=0`)
- `git push origin --delete fix/bridge-beta-promote-final-20261219` → `- [deleted]` (`rc=0`)
- 未出现 403；两支已删除。

## 新问题

- 无新增问题（无写无）。
- 已知遗留（非本批新增）：`fix/bridge-beta-promote-final-20261219` 结算记录 manifest precheck `rc=2`、五件套 UNKNOWN、deploy HOLD；本次仅合入其报告，未改动部署。

MERGE-BRIDGE-BATCH-BL-DONE
