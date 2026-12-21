# MERGE-BRIDGE-BATCH-BV-DONE

- 日期：2026-12-19（UTC）
- lane：`fix/merge-bridge-batch-bv-20261219`
- 目标：把 6558 `fix/merge-bridge-batch-bu-20261219` 合入 beta，只合 beta、不部署。
- 保护：6542 供 PR 分支未动；6482/6564 在飞分支未动。

## 合前头核对（ls-remote + fetch 后 rev-parse 一致）

| ref | head |
|---|---|
| `beta` | `e2e808c8badb0ab56d7e6fa2767ea824d221df8c` |
| `main` | `789062b8c4bab20326b2780af2f9f9cbf5a97ffd` |
| `fix/merge-bridge-batch-bu-20261219`（6558） | `a4033dcd0d07b2fd13003cb109de9f24fc970312` |

## 祖先 / 独有 / 冲突

- `origin/beta` 是 6558 的祖先（behind=0 / ahead=10），可快进；本 lane 按批处理惯例用 `--no-ff` 保留合并记录。
- 独有内容：10 个提交，含 `deploy/` 磁盘水位治理与 /tmp 可再生产物保留脚本（含单测）及批量报告。
- 试合并（`git merge-tree`）无冲突；正式合并在隔离 clone 完成：合并提交 `7a41025be4f94a176f7de0815f73d7bdff39cb75`（父 `e2e808c` + `a4033dc`），无冲突。

## 冒烟

模块：合并结果树 `7a41025`。

1. 构建：`go build ./...` → rc=0。
2. 关键包测试：`go test ./internal/dispatch ./internal/dash ./internal/bridgedb` → `ok .../internal/dispatch 0.105s`、`ok .../internal/dash 15.071s`、`ok .../internal/bridgedb 4.205s`，rc=0。
3. 磁盘治理单测：`python3 deploy/test_disk_watermark_governor.py` → `Ran 8 tests ... OK` rc=0。
4. 新保留脚本单测：`python3 deploy/test_tmp_build_artifact_retention.py` → `Ran 3 tests ... OK` rc=0。
5. 保留脚本接口实跑：临时 root 造 6 个文件（3 个 `bridge-<hex>`、1 个 `acp-remote-<hex>`、1 个非哈希名、1 个普通文件）。dry-run → `scanned=6 matched=4 families=acp-remote:1,bridge-bin:3 protected=4 candidates=1 deleted=0`，6 个文件原样，rc=0；`--apply` → `deleted=1`，仅删最旧候选，每族最新 2 个受保护，非匹配名未动，rc=0。
6. governor 接口实跑：`--dry-run --disk-free-gib 5`（state/inbox/transcripts/pi/tmp 均指向会话临时目录）→ `level=critical`，retention/tmp-artifacts/alert 均 triggered 但 `skipped=dry-run`，状态目录与 inbox 均 0 文件写入，rc=0。
7. dash 真启动：`./bridge dash -listen 127.0.0.1:18768 -interval 10 -history 5 -procs 0 -state "" -queue-state= -events-file ""`（HOME 指向会话临时目录，最小 backends.json），`curl -fsS http://127.0.0.1:18768/healthz` → `{"ok":true}` curl_rc=0；进程随后停止。

判定：**PASS**（构建、关键包测试、磁盘/保留模块单测与接口实跑、dash 启动/healthz 均通过）。

## beta 推送（只 push 一次）

- `git push origin HEAD:beta`：`e2e808c..7a41025  HEAD -> beta`，rc=0。
- 合后远端头：`beta=7a41025`，`main=789062b`（未动，未部署）。

## 源支删除尝试复核

- `git push origin --delete fix/merge-bridge-batch-bu-20261219` → `- [deleted] ...` rc=0（无 403 拒绝）。
- 复核：远端已无该支；beta 仍为 `7a41025`。

## 新问题

1. Gate0：hostname 为 12 位容器 ID `9087d0d07a55`（非 `hcss-ecs-47d5`）；已正面核验 `/work` 存在且 `/work/bridge` 为 git 仓（`git rev-parse --show-toplevel` = `/work/bridge`），磁盘可用 104G，故继续。
2. 会话两次迁移（网关错误 / 旧租约传输中断）：迁移恢复未能 apply 工作区快照（`target workspace has no .git`），隔离 clone 被清空。已按磁盘现状重建并在持久目录续做；Go 缓存默认在 `/tmp`（HOME=/tmp）随迁移丢失，已改到持久 `/work/.bv-merge-f2d467f8`。未重复已完成工作。
3. 无其它阻塞。

## 状态

已合入 beta 并推送（`7a41025`），未部署、未改 main。
