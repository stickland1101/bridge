# acp-remote 恢复缺陷修复

Gate0 通过。显式远端 HEAD 为 `9098aa2de21c6ad499f53810de236e96637261ec`。预算、偏移恢复、ACK 和回归测试分段推送至 `fix/resume-stdin-offset-20261204`。

- 接管的 ACP 控制报文单独计入执行端 stdin 偏移。恢复时先换算到本地 Input 坐标，再按偏移和输出序号续传。偏移越界进入 `session/load`，要求可用的会话副本，跳过空会话降级，并沿用 transcript 末尾判定是否需要继续被中断的回合。
- 协商实时 stdin ACK 后，Input 下界推进到对端已接收的偏移。`acp-remote` 的 Input 容量为 8 MiB，读入达到容量时对上游施加背压，直到收到 ACK。内部注入的控制报文沿用小量追加机制。未协商 ACK 的执行端沿用旧保留策略。
- 每次接管成功后，下一次传输中断重新计算截止时间和租约尝试次数。接管读超时由 `session/load` 预算控制。

Go 1.27.4 定向回归已通过 ACK、偏移越界和三租约二次断线短跑。全量基线、修复后全量测试和 11 分钟故障注入正在验证。

合入后重建 `acp-remote`，再按缓存重分发流程更新 9 个 agent 缓存。本任务仅推送修复分支。

RESUME-FIX-PARTIAL
