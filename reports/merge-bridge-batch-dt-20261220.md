# MERGE-BRIDGE-DT-DONE

- lane: `merge-bridge-batch-dt-20261220`（lane id `5c8ea34e`）
- repo: bridge
- isolated clone: `/work/bridge-merge-dt-1748`（唯一后缀，未用共享 checkout）
- session tmp: `/tmp/lane-merge-bridge-dt`
- marker: `MERGE-BRIDGE-DT-DONE`
- date: 2026-12-20 UTC（分支名窗口 20261220）

## 1. Gate0

| 检查 | 结果 |
|---|---|
| hostname | `39f07d766136`：12 位 hex，**不单独作为沙箱证据** |
| /work | PASS：`/work` 存在且可写（正面核验，非仅凭主机名） |
| isolation | PASS：独立 `git clone` 到 `/work/bridge-merge-dt-1748`，唯一后缀 |
| remote | PASS：broker capability 通路（`code.stickland.top`，github 组 insteadOf rewrite） |
| insteadOf | PASS：github/cnb 两组 rewrite 存在（凭据值未打印） |
| disk | PASS：overlay 108G，可用 106G（>= 20G） |

会话迁移说明：上一 turn 网关错误后按控制面快照 `5c8ea34e` 恢复；按磁盘现状重建隔离 clone，原 preserve 包（`work.patch`/`untracked.txt` 均为空）移至 `/work/bridge-merge-dt-1748-preserve-5c8ea34e`。

结论：Gate0 PASS。

## 2. 源支核验（合并前 ls-remote + fetch）

- `fix/merge-bridge-batch-ds-20261220`：**在 origin**，head `1a5550d0a945930d3db7be43723316d33e37e368`（ls-remote 与派发头一致）。
  - 独有提交：`1a5550d merge-bridge-batch-ds: MERGE-BRIDGE-DS-DONE report ...`（仅 1 个）。
  - 基线 `cb463fd`（DS 结算时的 beta）；`cb463fd` 是当前 beta `85afde4` 的祖先（`git merge-base --is-ancestor` = YES）。
  - beta 自 DS 报告后已前进：`cb463fd` → `85afde4`（其他 feature 合并），与 DS 的 diff 无重叠。
  - diff（merge-base..源支）：仅 `reports/merge-bridge-batch-ds-20261220.md`（+70），无代码改动。
  - 冒烟节查收：报告第 5 节存在，含 build + `--help` 真调用 + `go test ./internal/branchcleanup`，判定 PASS；marker `MERGE-BRIDGE-DS-DONE` 存在 → 查收通过。
  - 冲突预判：`git merge-tree --write-tree` rc=0（tree `16f3fc0`）；实际 `ort` 合并无冲突。
- `fix/merge-bridge-batch-dq-20261220`（head `749d654`）/ `fix/merge-bridge-batch-dp-20261220`（head `c1eee9a`）：**在飞未结算，不纳入**，未合并、未触碰其支。

## 3. 合并与 beta 推送（一次）

- beta 合并前：`85afde470c1b03370da26d46c702261eb87c197e`
- 合并 `fix/merge-bridge-batch-ds-20261220`：`ort` 策略，无冲突，merge commit `a560ccf5c390724e9f40a2e642711389aedfffec`
- push 前再次 fetch：`origin/beta` 未移动，fast-forward = YES
- **只 push beta 一次**：`85afde4..a560ccf  beta -> beta`，rc=0
- push 后 `ls-remote` 自核：`a560ccf...  refs/heads/beta`（一致）
- 未直推 `main`，未触碰 dp/dq 分支。

## 4. 源支删除尝试与结果

| 源支 | 结果 |
|---|---|
| `fix/merge-bridge-batch-ds-20261220` | `git push origin --delete ...` → rc=0，`- [deleted]`；事后 `ls-remote` 为空 |

403 清单：无（无 403 发生）。

## 5. 冒烟（合并后树，真实命令）

受影响 Go 包：无（合并内容仅为报告文件），仍执行真实检查：

| 模块 | 确切命令 | 结果（脱敏原文） |
|---|---|---|
| cmd/bridge（build） | `CGO_ENABLED=0 go build -trimpath -o /tmp/lane-merge-bridge-dt/bridge-dt ./cmd/bridge` | rc=0（产物 28,628,141 bytes，无报错输出） |
| cmd/bridge（关键路径真调用） | `/tmp/lane-merge-bridge-dt/bridge-dt --help` | rc=0；首行 `bridge dev — 通用执行端 / 分流代理`，用法清单 45 行正常输出 |
| cmd/bridge（版本接口真调用） | `/tmp/lane-merge-bridge-dt/bridge-dt version` | rc=0；输出 `bridge dev` |
| internal/branchcleanup | `go test ./internal/branchcleanup` | `ok  github.com/stickland1101/bridge/internal/branchcleanup  6.612s`，rc=0 |

判定：**PASS**（build 单独不算冒烟；上表含真测试 + 关键路径/接口真调用）。合并内容为纯报告，无代码模块被修改。

## 6. 新问题

无。

## 7. 结算

- 远端写入：beta 一次 push（`85afde4..a560ccf`）、ds 源支删除、本报告分支 push。
- checkpoint：`done` 仅在报告分支 push + marker 之后 lane_notify。
