# Bridge beta 合批 AE

- Lane：`fix/merge-bridge-batch-ae-20261218`
- Marker：`MERGE-BRIDGE-BATCH-AE-DONE`
- Trace：`c9ada364`
- 工作目录：`/work/bridge-merge-ae-2148`（隔离 full clone）；会话目录 `/tmp/merge-ae-2148/`

## Gate0 与基线

- 会话中途发生网关错误/会话迁移（旧租约不可达）。迁移后旧隔离目录无法确认保留，未假设其存在；以磁盘现状为准，在新主机重新正面核 Gate0 后重建隔离 clone。
- `hostname`：`0ac3541184c9`（12 位 hex 本身不作沙箱证明）。
- 正面核对：`/work/bridge` 是完整 git 仓（`git rev-parse --show-toplevel` = `/work/bridge`）；`origin` = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；`git config --get-regexp 'url\..*\.insteadof'` 已有 GitHub/cnb → `code.stickland.top` broker rewrite。
- `df -h /work`：overlay 108G，107G 可用（2% used），≥20G。
- 基线：`git ls-remote origin refs/heads/beta` = `65208da21688f136c16b04a421bf3e0fc0005288`，与派单基线一致；push 前再次核对仍为该头。

## 合前目标支核对（ls-remote 头 + 祖先）

| 目标支 | 远端头（与派单一致） | 合前祖先判定 | merge-tree | 处理 |
|---|---|---|---|---|
| `fix/dash-envelope-missing-pool2-20261218` | `791400b194014ea3003ee20607441244912bd20b` | 非祖先 | 冲突（9 文件） | **跳过，不强行解冲突** |
| `fix/path-selfcheck-timer-20261218` | `c93ab6b9c511d987e4531dad44cdf590ecc75da2` | 非祖先 | 干净 | 合入 |
| `fix/cred-delete-stale-rebase2-20261218` | `c5e4b36d84236733e410045a6ec83fe80005044c` | 非祖先 | 干净（纯报告支） | 合入 |

- 无“已祖先 no-op”支。
- dash 支冲突文件：`cmd/acp-remote/fatal.go`、`cmd/acp-remote/main.go`、`cmd/acp-remote/migrate.go`、`cmd/acp-remote/migrate_inbox.go`（add/add）、`internal/dash/data_envelope.go`、`internal/dash/page.go`、`internal/sched/checkout.go`、`internal/sched/colab.go`、`internal/sched/decide.go`。按规则跳过并上报，未 `--force`、未手工改写冲突。

## 合批结果

| 源支 | 合并提交 | 结果 |
|---|---|---|
| `fix/path-selfcheck-timer-20261218` | `21fb9d4` | 干净合入 |
| `fix/cred-delete-stale-rebase2-20261218` | `0a1b5a2` | 干净合入 |
| `fix/dash-envelope-missing-pool2-20261218` | — | 跳过（冲突） |

合后本地 `beta` = `0a1b5a2`；已合两支均为本地 beta 祖先，dash 支仍非祖先（符合跳过预期）。

## 测试

| 命令 | 结果 |
|---|---|
| `python3 deploy/test_path_selfcheck.py` | rc=0，`Ran 20 tests in 4.754s` / `OK` |
| `go test ./internal/dash/ ./internal/sched/ ./cmd/bridge/ -count=1` | rc=0：`ok internal/dash 18.010s`、`ok internal/sched 3.380s`、`ok cmd/bridge 39.031s` |

## 冒烟（真启动）

| 模块 | 确切命令 | 结果原文（脱敏） |
|---|---|---|
| dash 真启动 + `/api/state` | `go build -o $T/bridge ./cmd/bridge && HOME=$T/home $T/bridge dash -listen 127.0.0.1:<free> -auth-file $T/auth -config $T/backends.json -provider-status-dir $T/provider-status -state '' -interval 60` 后 `curl -u smoke:*** http://127.0.0.1:<free>/api/state` | HTTP **200**（22308 bytes）。`provider_status.colab`：`status=no_data, expected=true, observed=false`，detail 含 `provider-status/colab.json 不存在（缺失=No Data，不按 0）`；聚合 `provider_status`：`status=no_data, expected=true, observed=false`，detail `missing=colab,kaggle`；概览 colab 池 `data_source_missing=true, sessions_status=no_data`。缺池口径未回退为 ok/0。 |
| path selfcheck 计时器脚本 | 同上 Python 测试内含 `bash -n`、`--help`、`install --dry-run`、`--sandbox` acceptance 真调用 | 20/20 OK，acceptance 输出 `"accept_verdict":"PASS"` |

- `fix/cred-delete-stale-rebase2-20261218` 为纯报告支（仅 `reports/cred-delete-stale-rebase2-20261218.md`），无代码冒烟，已在上表以外注明。

## 推送

- 只推 `beta` 一次：`git push origin beta:beta`；不推 `main`，不推其他支。推送前 `ls-remote` 核 beta 仍为 `65208da`。
- 未删除任何源支（本 lane 禁止删支），因此无 403 事件需要记录；未重试、未放宽权限。

## 新问题

1. `fix/dash-envelope-missing-pool2-20261218` 与当前 beta 在 9 个文件冲突（含 `internal/dash/data_envelope.go`、`internal/sched/colab.go` 等），本批按规则跳过。影响：dash 缺池 no_data 修复未进入 beta（当前 beta 行为经测试/冒烟仍为 no_data，未回退）。建议 executor 让该支 owner rebase 到最新 beta 后重走验收。
2. 会话迁移导致旧隔离目录丢失，属基础设施事件；已重新 clone 并按磁盘现状续做，未发现产品缺陷。
