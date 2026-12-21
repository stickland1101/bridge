# Bridge beta 合批 53

- Lane：`fix/merge-bridge-batch53-20261217`
- Marker：`MERGE-BRIDGE53-0049-DONE`（下方是推送前记录；以独立远端复核和最终回执确认结算）
- Trace：`f08c5526`

## Gate0 与基线

- `hostname; pwd; ls /work`：`451e50232b5a`、`/work/bridge`、`/work` 存在。`/.dockerenv`、PID 1 `docker-init`、`/work/.executor` 与 overlay 挂载证实为执行端，并非控制面 `hcss-ecs-47d5`。`df -hP /work /tmp`：106 GiB 可用。
- `/work/bridge` 无 `.git`。复用 `cred-git-helper`，只在本 lane `HOME` 手动设置 GitHub→`code.stickland.top` broker rewrite。`git ls-remote --get-url`、`ls-remote --symref`、隔离 clone 都通过。`capability/self` 200，绑定 `stickland1101/bridge.git`，集成授权为 `refs/heads/beta`。
- Broker `ls-remote`：`main=7f20da88e3a464d7844797afa1e0182325c73a38`；`beta=96719f0daa5506d85925507338d0c88a9681f55c`。`git merge-base beta origin/main` = `96719f0`；`git rev-list --left-right --count beta...origin/main` = `0 7`；`git merge-base --is-ancestor beta origin/main` 通过；`git merge --ff-only origin/main` 后本地 beta 为 `7f20da8`。没有先单独推一个过渡头。
- `fix/capability-refallow-blocker-20261216` 已由 PR #14 (`a83bd0d`) 进入 main；未确认有另一个同时已推且明确归为 P0、尚未进入 main 的紧急修复，本 lane 不推 main。

## 合批（按优先顺序）

`git ls-remote --heads origin` 与本地 origin 追踪头相符。只选重派前已有 `done` 回执、推送头与回执一致的 `fix/*` / `feat/*`；排除受保护 ref、1217 在飞分支和未确认结算的候选。总共尝试 5 支，所有冲突都 `git merge --abort` 并保留源支，未强解或挑拣。

| Push 前独立确认的源支 | 源 SHA | 结果 |
|---|---|---|
| `fix/capability-binding-live-20261216` | `eba7d64ec776f9c16eff25f841e46e0a33a46613` | 跳过：`cmd/acp-remote/{cred_dispatch.go,cred_repo_binding.go,main.go}`、`deploy/acp-remote.env.example` 冲突 |
| `fix/migration-exhausted-cooldown-20261216` | `cdb6e6a74377b6596d8e903f68896ccdf1c2dad6` | 跳过：`cmd/acp-remote/migrate.go` 冲突 |
| `fix/relay-backends-hotreload-20261216` | `8b25d2fefe7b5aa9dc7019d82efc0a34d7b20c0a` | 跳过：`cmd/bridge/relaygroups.go` 冲突 |
| `fix/pi-reasoning-effort-none-20261216` | `4cf3d658c77fbefad1ba563143f77699a97add41` | 合入成功：`c984ebcfbc27e488a47d2116291abbaabda13a40`；修复 Pi 模型关闭推理时错误发送 `effort=none` 的场景 |
| `feat/epoch-fencing-gpt62sol-20261216` | `86fdfce34380e9726292a2d6b7deb12ab4e16bd5` | 跳过：`internal/bridgedb/{schema.go,store.go}` 冲突 |

## 实跑验证

隔离克隆：`/tmp/lane-MERGE-BRIDGE53-0049-DONE/bridge`；Go `1.27.5 linux/amd64`；测试时代码头 `c984ebcfbc27e488a47d2116291abbaabda13a40`。本报告提交只加 Markdown，不改测试过的代码。

| 命令 | 结果 |
|---|---|
| `git diff --check 7f20da8..HEAD` | PASS |
| `go test -count=1 ./internal/piauth ./internal/skills ./cmd/bridge` | 3/3 PASS（0.199s / 0.103s / 30.929s） |
| `go test -count=1 ./internal/bridgedb ./internal/dash ./internal/stateowner ./internal/lanequeue ./internal/sessionlog ./internal/taskqueue ./internal/relayctl ./internal/branchcleanup ./cmd/acp-remote` | 9/9 PASS（含 ACP remote 89.777s） |
| `go build ./...` | PASS，exit 0 |

## 推送与合入后删源分支

- 本记录与合入代码在同一次普通快进 push 中发布到 `beta` 和本 lane 的 `fix/merge-bridge-batch53-20261217`；发布前、后都用 broker `ls-remote` 核头。最终 SHA 由推送后证据提供。
- 唯一源分支清理候选：`refs/heads/fix/pi-reasoning-effort-none-20261216`。独立核对远端 beta 和源头 SHA，再检查 `git merge-base --is-ancestor <source-tip> <live-beta>`；仅在证据一致时进行独立的删 ref 操作，之后再用 `ls-remote --heads` 核对不存在。结果另见最终结算回执；此处不预称已删。
- main/beta/备份、跳过的源支和本 lane 报告分支均不删。不改控制面文件/配置、不重启、不部署。

## 新问题

1. 此执行端可读回执里没有在飞 #5724、#5727、#5728 的数字 ID→完整 ref 映射。已通过只选重派前结算且 SHA 一致的旧候选、排除当日新分支，避免触碰并发在飞工作；建议派单同时给出排除 ref。已上报 `MERGE-BRIDGE53-0049-BASELINE-VERIFIED`。
2. 本基线上有四个合并冲突（详见上表），已逐个发 milestone；交源 lane 基于当前 main 重整并复跑各自回测，不在合批中代解。
