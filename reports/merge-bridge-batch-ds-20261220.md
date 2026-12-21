# MERGE-BRIDGE-DS-DONE

- lane: `merge-bridge-batch-ds-20261220`
- repo: bridge
- isolated clone: `/work/bridge-merge-ds-1733`（唯一后缀，未用共享 checkout）
- session tmp: `/tmp/bridge-ds-1733`
- marker: `MERGE-BRIDGE-DS-DONE`
- date: 2026-12-20 UTC（分支名窗口 20261220）

## 1. Gate0

| 检查 | 结果 |
|---|---|
| hostname | `9eb9af12bf0f`：12 位 hex，**不单独作为沙箱证据** |
| /work + checkout | PASS：`/work` 存在；`/work/bridge` 是 git 仓（remote/insteadOf 已核） |
| isolation | PASS：独立 `git clone` 到 `/work/bridge-merge-ds-1733`，唯一后缀 |
| remote | PASS：broker `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` |
| insteadOf | PASS：github/cnb 两组 rewrite 存在（凭据值未打印） |
| disk | PASS：overlay 108G，可用 103G（>= 20G） |

结论：Gate0 PASS。

## 2. 源支核验（合并前 ls-remote + fetch）

- `fix/merge-bridge-batch-dr-20261220`：**在 origin**，head `9e9a6a4bdc199c748c68bbb482884f8dc64420ea`（与派发头一致）。
  - 独有提交：`9e9a6a4 merge-bridge-batch-dr: MERGE-BRIDGE-DR-DONE report ...`
  - 基线 `426434b`（main tip）；`main` 是 `beta fa41069` 祖先（beta 领先 main 80 提交），无分叉冲突风险。
  - diff：仅 `reports/merge-bridge-batch-dr-20261220.md`（+69），无代码改动。
  - 7060 报告冒烟节（第 5 节）：build + `--help` 真调用 + `go test ./internal/branchcleanup`，判定 PASS；marker `MERGE-BRIDGE-DR-DONE` → 查收通过。
- `fix/branch-cleanup34-20261220`：**已不在 origin**（此前 head `00dc541`）；`00dc541` 已是 `beta fa41069` 祖先（`git merge-base --is-ancestor` = YES）→ **已合，no-op**。
- `fix/merge-bridge-batch-dp-20261220` / `fix/merge-bridge-batch-dq-20261220`：在飞，未触碰其支。

## 3. 合并与 beta 推送（一次）

- beta 合并前：`fa41069b79380cf59fc2ae9d87878e17da172d46`
- 合并 `fix/merge-bridge-batch-dr-20261220`：`ort` 策略，无冲突，merge commit `cb463fd31e5742400f0f02100393c9f319853a10`
- push 前再次 fetch：`origin/beta` 未移动，fast-forward = YES
- **只 push beta 一次**：`fa41069..cb463fd  beta -> beta`，rc=0
- push 后 `ls-remote` 自核：`cb463fd...  refs/heads/beta`（一致）
- 未直推 `main`，未触碰 dp/dq 分支。

## 4. 源支删除尝试与结果

| 源支 | 结果 |
|---|---|
| `fix/merge-bridge-batch-dr-20261220` | `git push origin --delete ...` → rc=0，`- [deleted]`；事后 `ls-remote` 为空 |
| `fix/branch-cleanup34-20261220` | 已不在 origin（此前已合入 beta），无可删，未发起请求 |

403 清单：无（无 403 发生）。

## 5. 冒烟（合并后树，真实命令）

受影响 Go 包：无（合并内容仅为报告文件），仍执行真实检查：

| 模块 | 确切命令 | 结果（脱敏原文） |
|---|---|---|
| cmd/bridge | `CGO_ENABLED=0 go build -trimpath -o /tmp/bridge-ds-1733 ./cmd/bridge` | rc=0 |
| cmd/bridge（关键路径真调用） | `/tmp/bridge-ds-1733 --help` | rc=0；首行 `bridge dev — 通用执行端 / 分流代理`，用法清单正常输出 |
| internal/branchcleanup | `go test ./internal/branchcleanup` | `ok  github.com/stickland1101/bridge/internal/branchcleanup  3.595s`，rc=0 |

判定：**PASS**（build 单独不算冒烟；上表含真测试 + 关键路径真调用）。

## 6. 新问题

无。

## 7. 结算

- 远端写入：beta 一次 push（`fa41069..cb463fd`）、dr 源支删除、本报告分支 push。
- checkpoint：`lane_notify start` 09:44Z；`done` 仅在报告分支 push + marker 之后。
