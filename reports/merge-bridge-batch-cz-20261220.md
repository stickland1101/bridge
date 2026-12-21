# Bridge merge lane CZ 结算（merge-batch-CY / laneq-shadow / transcript-archive -> beta）

- Lane：`fix/merge-bridge-batch-cz-20261220`；Marker：`MERGE-BRIDGE-CZ-DONE`
- 任务：合已结算 `fix/merge-bridge-batch-cy-20261220`（lane6895 报告）、`fix/laneq-shadow-wiring-20261220`（lane6894 代码）、`fix/transcript-archive-wiring-20261220`（lane6889 代码）入 beta；逐支核头/祖先/独有/冒烟节；合后测试与真 CLI 冒烟；源支删除尝试。
- 隔离目录：`/work/bridge-merge-cz-2cd5aa66/repo`（唯一后缀 `bridge-merge-cz-2cd5aa66`；未用共享 `/work/bridge` 工作树）
- 会话临时目录：`/tmp/merge-cz-2cd5aa66`（Go 缓存放 `/work/bridge-merge-cz-2cd5aa66/.{gocache,gomodcache}`）
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（经 insteadOf 指向 broker；未匿名直连、未读真实密钥）
- 日期：2026-12-20（UTC）

## 1. Gate0

| 项 | 证据 | 判定 |
|---|---|---|
| 落点 | `hostname`=`2c012fb58140`（12 位 hex，不单独作为沙箱证明） | INFO |
| `/work` 与目标仓 | `/work` 存在；`git -C /work/bridge rev-parse --show-toplevel` -> `/work/bridge`（正面核为 git 仓） | PASS |
| 非控制面 | 主机名不是 `hcss-ecs-47d5` | PASS |
| insteadOf | `git config --global --get-regexp 'url\..*\.insteadof'` 含 github/cnb 的 `https://` 与 `git@` -> `code.stickland.top` | PASS |
| credential.helper | `!cred-git-helper` | PASS |
| 磁盘 | `df -h /work`：overlay 108G，可用 98–107G（>=20G） | PASS |

Gate0 PASS；无 BLOCKED。

## 2. 合前核验（ls-remote 快照 = 本地 fetch 头）

| 源支 | 头 | 与 beta 关系 | 独有提交 | 冒烟节/内容 | 结论 |
|---|---|---|---|---|---|
| `fix/merge-bridge-batch-cy-20261220`（6895） | `98ce05bba62c78fc400ee810a78ca1f8e6fd97b3` | 非祖先（beta `f9a0d1b` 为其父线） | 1：`docs(report): settle MERGE-BRIDGE-CY-DONE` | 纯报告支：diff 仅 `reports/merge-bridge-batch-cy-20261220.md`（+105），报告内已注明本批只合报告；无代码冒烟 | **合入（仅报告文件）** |
| `fix/laneq-shadow-wiring-20261220`（6894） | `5c49eb2d5a0df6f51d6e4b028065327365522585` | 非祖先 | 1：`laneq: wire isolated shadow owner seed and smoke`（10 文件，+953/-2） | 支上无结算报告文件（`reports/` diff 为空）；README 仅列验证命令，无“模块+命令+结果原文”的冒烟结果节 | **不合（缺冒烟节）**；源支保留 |
| `fix/transcript-archive-wiring-20261220`（6889） | `2c70ee6177a079c3080b4bff7861e31d7c24c4b2` | 非祖先 | 2：`feat(bridge): add transcript archive subcommand` + `docs(reports): settle ...` | diff：`cmd/bridge/{main,transcript,transcript_test}.go`、cron、docs、报告；报告含「冒烟（真 CLI，非 unit/build）」节（dry-run/apply rc=0、sha256 校验、在飞/新鲜未动） | **合入** |

冲突预判：三支均无冲突；实际合并 `transcript`、`cy` 均 rc=0（`Merge made by the 'ort' strategy`）。`laneq` 未合。

## 3. 合入（beta）

基线 beta：`f9a0d1beb7bc69cf8faf29d4d7d7d1978faeecc2`。

```text
$ git merge --no-edit origin/fix/transcript-archive-wiring-20261220   # rc=0
$ git merge --no-edit origin/fix/merge-bridge-batch-cy-20261220       # rc=0
```

作业期间远端 beta 被其他 lane 推进到 `776ce0750035fddd703834b7868d1dc5d8e011d0`（新增 relay-detach 报告与 relay 多流测试）。按不快进不推原则，先合最新 beta：

```text
$ git fetch origin beta
$ git merge --no-edit origin/beta                                      # rc=0，无冲突
```

最终本地/远端 beta：`98c33fe38c5e25f095914ad45fd54d9344fc2d67`。

## 4. 合后测试与冒烟（目标头 `98c33fe`，真构建/真启动/真调用）

| 模块 | 确切命令 | 结果原文（脱敏） | 判定 |
|---|---|---|---|
| 构建 | `CGO_ENABLED=0 go build -trimpath -o .../bin-bridge ./cmd/bridge` | `BUILD_RC=0`（28,586,413 bytes） | PASS |
| 关键包 | `go test ./cmd/bridge ./internal/dispatch ./internal/relay -count=1` | `ok .../cmd/bridge 87.469s` / `ok .../internal/dispatch 0.126s` / `ok .../internal/relay 4.525s`；`TEST_RC=0` | PASS |
| vet | `go vet ./cmd/bridge` | 无输出，`VET_RC=0` | PASS |
| CLI 启动 | `bin-bridge --help` | `HELP_RC=0` | PASS |
| CLI 接口 | `bin-bridge version` | `bridge dev`，`VERSION_RC=0` | PASS |
| transcript 接口 | `bin-bridge transcript archive -root <tmp fixture> -settle 0`（dry-run） | `summary mode=dry-run scanned=3 candidates=1 archived=0 ... errors=0`，`DRY_RC=0` | PASS |
| transcript 接口 | 同命令加 `-apply` | `summary mode=apply scanned=3 candidates=1 archived=1 bytes_in=7417 bytes_out=107 saved=7310 ratio=0.0144 errors=0`，`APPLY_RC=0`；`gzip -dc` sha256 与索引一致=`YES`；`inflight`/`fresh` 保留=`YES` | PASS |

冒烟综判：**PASS**。

## 5. push 与源支删除

beta 只 push 一次：

```text
$ git push origin beta
   776ce07..98c33fe  beta -> beta
PUSH_BETA_RC=0

$ git ls-remote origin refs/heads/beta
98c33fe38c5e25f095914ad45fd54d9344fc2d67	refs/heads/beta
```

源支删除尝试（合入后逐支一次，不重试）：

| 源支 | 命令 | rc | 结果原文 | 事后 ls-remote |
|---|---|---|---|---|
| `fix/merge-bridge-batch-cy-20261220` | `git push origin --delete fix/merge-bridge-batch-cy-20261220` | 0 | ` - [deleted]         fix/merge-bridge-batch-cy-20261220` | 0 行 |
| `fix/transcript-archive-wiring-20261220` | `git push origin --delete fix/transcript-archive-wiring-20261220` | 0 | ` - [deleted]         fix/transcript-archive-wiring-20261220` | 0 行 |

无 403；清理清单为空（两支已删）。`fix/laneq-shadow-wiring-20261220` 未合，**未删**，仍为 `5c49eb2d`。

## 6. 新问题

- `fix/laneq-shadow-wiring-20261220`（lane6894）缺结算报告/冒烟结果节，本批不合；需源 lane 补报告（模块+命令+结果原文 rc）后再合。
- 环境：本次作业期间发生两次会话迁移（网关错误，`/tmp` 丢失），最终在 `/work/bridge-merge-cz-2cd5aa66` 以磁盘现状重建并完成；非代码问题。进程内其他在飞分支（spawn-fatal/unicom-auto/relay-detach/collect-solidify）未触碰。

`MERGE-BRIDGE-CZ-DONE`
