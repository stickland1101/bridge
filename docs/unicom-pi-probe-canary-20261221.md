# pi-unicom-probe 定点 canary（UNICOM-6892-CANARY-ENTRY）

状态：模板已入库，**未注册、未改生产 routing/backends**。本 lane 只落
`deploy/canary/pi-unicom-probe.json` 与消费者测试。

## 1. 入口形状（canary-only）

codeg custom agent `pi-unicom-probe` 的 acp-remote args：

```text
-backend unicom-win
-cwd C:\work
-adapter C:\work\pi-acp-pkg.cjs
-set HOME=C:\work\.home
-log
```

- 目标执行端是**原生 Windows**（unicom-win，Win10 19045）。不要装 WSL2，
  不要用 `/mnt/c/...`，不要把 Linux `/work`、`/tmp` 发给 Windows 端。
- **没有 `-fallback`**：unicom-win 不可用就失败退出，绝不换到 colab/kaggle。
- `unicom-win` 只是 canary 的 backend 别名，写在 canary 的
  `BRIDGE_CONFIG`（模板里的 `backendAlias`），**不写进**生产
  `backends.json`，也**不写进** `sched.json` 的 `routing.order`。
- `allowed_roots` 用执行端真实根：`C:\work`、`C:\Windows\Temp`。

## 2. 注册/启用

1. 在控制面建 canary backends 文件（0600），把模板的 `backendAlias` 放进
   `backends[]`，`allowed_roots` 一并写；确认 `127.0.0.1:19024` 是这条
   unicom relay 的实际监听端口。
2. 用 codeg API `acp_save_custom_agent` 注册模板里的 `codegAgent`
   （`registryId=pi-unicom-probe`），流程同
   `docs/acp-remote-control-image-20261214.md` 第 5 节；只新增这一条，
   不改 `pi-remote` 的 args。
3. 用 `codeg-cli run -a custom:pi-unicom-probe` 起会话，不走生产
   `pi-remote` 的 `-backend colab -fallback`。

## 3. canary 判据（全部满足才算 PASS）

1. **spawn external**：unicom `serve.log` 有本次 trace 的 adapter 外部进程
   启动记录，进程在 Windows 侧，路径为 `C:\work\...`；控制面没有本地
   adapter 进程，没有 403 `path outside allowed roots`。
2. **转录增长**：会话进行中两次采样
   `~/.local/share/codeg/acp-transcripts/pi-unicom-probe/<external_id>.jsonl`
   字节数（或行数）严格增长，不是只建文件不写内容。
3. **clone**：在 lane 的 `C:\work\...` 里 `git clone` 一个小仓成功，
   `git rev-parse HEAD` 有输出；凭据由 broker 注入，日志/回报不出现 token。
4. **push 测试支**：建 `canary/pi-unicom-probe-<UTC>` 测试支并 push，
   `git ls-remote origin refs/heads/canary/pi-unicom-probe-<UTC>` 回读头一致；
   不推 main/beta。
5. **lane_notify**：clone/push 通过后先发 `milestone`，全部通过且分支已推
   后发 `done`（带 branch、commit、marker
   `UNICOM-6892-CANARY-ENTRY-DONE`）；任何判据失败发 `blocked`，附现象/
   证据/影响/建议。

附加观察：`DISPATCH-DECISION ... backend=unicom-win`（或 pin 日志）、
命令 rc、exe/acp-remote sha256。记录脱敏后的原文。

## 4. 逃生 / 关闭

- 任一步 403、选中别的后端、adapter 不在 Windows、转录不增长：立即停会话，
  保留日志，**不要**重试写配置。
- 关闭顺序：codeg API `acp_delete_custom_agent(pi-unicom-probe)`（或
  `codeg-cli` 的删除入口）→ 从 canary backends 文件删 `unicom-win` →
  确认生产 `pi-remote` args 与 `routing.order` 未变。
- 生产 `routing.order` 始终不动；不要为了“恢复”把 unicom 裸加回生产
  routing（2026-12-20 fallback 选中 403 fatal 的教训）。
- codeg 侧的 `pi-remote` spec 保持原样，直到本 canary 全部判据通过并另行
  批准。

## 5. 代码侧探活范围修复（同 lane）

`cmd/bridge/shim.go` 的 `pinCandidates` 过去先对全部后端跑
`Candidates`/`QueuedCandidates` 再按名字过滤；失败后端一次判定是
`health_debounce`（默认 3）次请求，等待循环每秒一轮，会把单后端 pin 放大成
全后端探活。现在 `router.Request.Only` 在探测前收窄候选，pin 只探被钉住的
后端。`internal/router/router_probe_scope_test.go` 用计数后端锁定
“Only 之外 0 次探活”。19024 上 88/5min RST 的**唯一**来源仍需现场日志，
代码侧证据见本 lane 结算报告。
