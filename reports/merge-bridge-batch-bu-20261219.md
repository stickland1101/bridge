# MERGE-BRIDGE-BATCH-BU-DONE

- 日期：2026-12-19（UTC）
- lane：`fix/merge-bridge-batch-bu-20261219`
- 目标：把 6553 `fix/merge-bridge-batch-bt-20261219` 与 6552 `fix/disk-rootcause-20261219b` 合入 beta，只合 beta、不部署。
- 保护：6542 `fix/bridge-beta-promote-integrate5-20261219` 未动未删；6482 在飞分支未动。

## 合前头核对（ls-remote + fetch 后 rev-parse 一致）

| ref | head |
|---|---|
| `beta` | `e2e808c8badb0ab56d7e6fa2767ea824d221df8c` |
| `main` | `b4596fcd935e416636e3f4930126cec51765e151` |
| `fix/merge-bridge-batch-bt-20261219`（6553） | `3c1f4ef8e74e4d4e8e4c31d7492e47514e40b3ad` |
| `fix/disk-rootcause-20261219b`（6552） | `23c49653d89de75b294dd9b671bdced7d0797257` |
| `fix/bridge-beta-promote-integrate5-20261219`（6542，只读核对） | `8ab81f4d563899ded3d6798a25dee61bc095719b` |

## 祖先 / 独有 / 冲突

- 6553：`origin/beta` 是 `origin/fix/merge-bridge-batch-bt-20261219` 的祖先（behind=0 / ahead=6），可快进；本 lane 按批处理惯例用 `--no-ff` 保留合并记录。
- 6552：behind=6 / ahead=4（含 main 的 PR #42 合并线），与 beta 分叉。
- 试合并（隔离 clone）：两源依次合入 beta 无冲突；正式合并 `--no-ff` 亦无冲突。
- 合并提交：`8438482`（6553）→ `9018310`（6552，合并结果头）。

## 冒烟（隔离 clone `/tmp/bridge-batch-bu-400a60d6/repo`）

模块：合并结果树 `9018310`。

1. 构建：`CGO_ENABLED=0 go build ./...` → rc=0；`go build -trimpath -o bridge ./cmd/bridge` → 二进制生成。
2. dash 真启动：`./bridge dash -listen 127.0.0.1:18766 -interval 10 -history 5 -procs 0 -state "" -queue-state= -events-file ""`（HOME 指向会话临时目录），`curl -fsS http://127.0.0.1:18766/healthz` → `{"ok":true}` rc=0；进程随后停止。
3. 磁盘治理单测：`python3 deploy/test_disk_watermark_governor.py` → `Ran 8 tests ... OK` rc=0。
4. 新保留脚本单测：`python3 deploy/test_tmp_build_artifact_retention.py` → `Ran 3 tests ... OK` rc=0。
5. 保留脚本接口实跑：临时 root 造 6 个文件（3 个 `bridge-<hex>`、1 个 `acp-remote-<hex>`、1 个非哈希名、1 个普通文件）。dry-run → `candidates=1 deleted=0`，6 个文件原样；`--apply` → `deleted=1`，仅删最旧候选，每族最新 2 个受保护，非匹配名未动，rc=0。
6. governor 接口实跑：`--dry-run --disk-free-gib 5 ...`（state/archive/inbox/transcripts 均指向会话临时目录）→ `level=critical`，retention/tmp-artifacts/alert 均 triggered 但 `skipped=dry-run`，状态目录 0 文件写入，rc=0。

判定：**PASS**（构建、dash 启动/healthz、磁盘模块单测与接口实跑均通过）。

## 源支删除尝试复核

- `git push --dry-run origin --delete <源支>`：6553、6552 均为 rc=0（broker 侧未拒绝，真删会生效）。
- 实际删除：**未执行**。理由：beta 未被更新（403），源合并提交尚非远端 beta 祖先；两源支是合并证据且在飞 20261219 窗口内，按分支清理策略应保留。祖先条件满足后再清理。
- 6553/6552 源支头未变：`3c1f4ef` / `23c4965`。

## 新问题

1. beta 直推仍为 403（6553 报告 `3c1f4ef` 已记录）：lanej 无 beta 写权限，本 lane 只推自有 fix 分支，beta 由控制面合并；未重复尝试以免无谓重试。
2. Gate0：hostname 为 12 位容器 ID `a206e6cdafc6`（非 `hcss-ecs-47d5`）；已正面核验 `/work/bridge` 为 git 仓（`git rev-parse --show-toplevel` = `/work/bridge`），`/work` 存在，磁盘可用 107G，故继续。

## 状态

已结算待合：合并结果在 `fix/merge-bridge-batch-bu-20261219`，未部署、未改 main。
