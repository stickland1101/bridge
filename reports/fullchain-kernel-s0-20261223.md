FULLCHAIN-KERNEL-S0-20261223

# 全链路 transition kernel S0

## 落点与隔离

- Gate0：执行容器 hostname=`1ca04747aa65`，`/work` 存在；不是控制面主机 `hcss-ecs-47d5`，未触发 BLOCKED，未向控制面写入。
- 隔离 worktree：`/work/bridge-fullchain-kernel-s0-20261223-b821cd86`（唯一后缀 `20261223-b821cd86`）。
- 会话专属临时目录：`/tmp/fullchain-kernel-s0-20261223-b821cd86`。
- 任务分支：`feat/fullchain-kernel-s0-20261223`；只推任务分支，不推 `main`。

## S0 范围

新增纯库包 `internal/fullchain`，不接生产流量、不读写数据库/网络：

- 统一 transition kernel：`Kernel.Apply` 一次只推进一个子状态机，拒绝未知 stage/event、非法边、终态续跳；所有校验先于变更，失败不写 journal。
- 六个正交子状态机：Task / Attempt / Change / Train / Deployment / CanaryRun，各自声明 initial、terminal 和事件边；推进一个不影响其余五个。
- 身份不变量：`ArtifactID` 是 64 位小写 hex 的校验类型；`Identity` 的 candidate SHA、merge SHA、build digest、canary digest 必须全部相等，`Validate`/`Canonical` 返回 `ErrInvalidArtifact` 或 `ErrIdentityMismatch`；kernel 首次 transition 钉住 artifact，后续任何漂移或缺失都拒绝。

## Fail-first 验收

先落验收脚本与黑盒测试，再实现：

- `scripts/acceptance-fullchain-kernel-s0-20261223.sh`（冻结，不事后改松）
- `test/fullchain_kernel_s0/acceptance_test.go`（只用导出 API）

红灯（实现前）：

```text
$ ./scripts/acceptance-fullchain-kernel-s0-20261223.sh
RED_RC=1
test/fullchain_kernel_s0/acceptance_test.go:11:2: no required module provides package github.com/stickland1101/bridge/internal/fullchain
FAIL	github.com/stickland1101/bridge/test/fullchain_kernel_s0 [setup failed]
```

绿灯（实现后，同一脚本/测试未修改）：

```text
$ ./scripts/acceptance-fullchain-kernel-s0-20261223.sh
GREEN_RC=0
--- PASS: TestS0OrthogonalSubstateMachinesAndJournal (0.00s)
--- PASS: TestS0ChainIdentityInvariant (0.00s)
--- PASS: TestS0KernelRefusesArtifactDrift (0.00s)
PASS
ok  	github.com/stickland1101/bridge/test/fullchain_kernel_s0	0.002s
```

## 冒烟节

在隔离 worktree 中真实执行，命令与 rc：

| 命令 | rc | 结果原文 |
| --- | --- | --- |
| `./scripts/acceptance-fullchain-kernel-s0-20261223.sh` | 0 | `ok github.com/stickland1101/bridge/test/fullchain_kernel_s0 0.002s` |
| `go test ./internal/fullchain ./test/fullchain_kernel_s0 -count=1` | 0 | `ok .../internal/fullchain 0.003s`；`ok .../test/fullchain_kernel_s0 0.003s` |
| `go vet ./...` | 0 | 无输出 |
| `go build ./...` | 0 | 无输出 |
| `go test ./... -count=1` | 0 | 整树全绿（末行 `ok .../test/fullchain_kernel_s0 0.003s`） |

## Shadow / 双写

无。S0 只有纯库与测试，没有 shadow 或双写出口。

## 新问题

无。
