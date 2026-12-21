# dash 概览 Colab 数据源修复（2026-12-15）

分支：`fix/dash-overview-colab-source-20261215`  
标记：`DASH-OVERVIEW-COLAB-DONE`

## 现象

控制端面板实际显示 5 台 Colab 机器在线，但 `/dash/` 概览显示 Colab 池 `0/8`、会话 `0`。

## 根因

1. **Colab 租约卡只有槽位元数据，没有在线/会话事实**：`collectColabCards` 展开
   `colab-lease.json` 时，在线状态依赖 dash 本机对 relay/执行端 `/v1/health` 的探活。
   dash 与 relay 不在同一网络命名空间（或端口不可达）时整批租约卡变成 `no_port`，
   `OK=false`，概览自然算成 `0/8` 且会话为 0。
2. **Colab lane 的 provider status 没有被消费**：发布器把 `health_ok` 和
   `sessions:{active,max}` 写在 `provider-status/<provider>.json`。dash 只按
   `~/.config/bridge/provider-status.d` / `BRIDGE_PROVIDER_STATUS_DIR` 发现，
   而 Colab lane 实际落在：
   - `~/.config/bridge/provider-status/`（租约文件同级）
   - `~/.local/state/colab-lab/provider-status/`
   - `COLAB_LAB_PROVIDER_STATUS_DIR` / 显式 `-provider-status-dir`
3. **同名抑制逻辑让租约卡压掉 discovery 卡后没有任何兜底**：即使 discovery
   状态读到，`colabNames` 中同名 backend 也会把 provider 卡抑制掉，而租约卡本身
   又没有合并 provider 的在线/会话字段。
4. **`sessions.max: null` 被 typed decode 成 0**：冻结契约规定容量未知时
   `max` 为 `null`（不得用 0 冒充）。旧 `ProviderSessions.Max int` 直接把 null
   解成 0，概览既不标记 `Incomplete`，又给出一个假的 0 上限。

## 修复

- `internal/dash/provider_status.go`
  - 默认发现目录同时覆盖 bridge 旧路径与 Colab lane 实际发布目录（显式目录 >
    环境变量 > 配置状态文件同级 `provider-status/` > 默认目录）。
  - 多目录同名 provider 以 `updated_at` 新者为准。
  - `ProviderSessions` 增加容忍 `max: null`/缺失/字符串数字的 UnmarshalJSON，
    保持 `Max int` 兼容旧发布方；用 `MaxKnown()` 区分“已知正整数容量”与未知，
    MarshalJSON 保留 `max: null`。
- `internal/dash/colab_provider_merge.go`（新增）与 `executors.go`
  - 租约卡合并同名 Colab provider status：本轮探活成功优先；探活失败/无端口时
    用 provider 的 `health_ok`/`state` 还原在线与排空/降级状态，并带入
    `sessions.active`、`sessions.max`、负载与容量元数据。
  - 未知 `sessions.max` 记到 `MaxSessionsUnknown`，绝不伪装成可信的 0。
  - 身份不匹配（端口应答另一设备）的卡片不参与兜底，避免粉饰。
- `internal/dash/overview.go`、`dash.go`、`probe_tier.go`、`page.go`
  - 概览传播 `max_sessions_unknown`，未知上限使所属池 `Incomplete=true` 并给出
    “会话上限未知（provider sessions.max 为空，未按 0 计）”说明。
  - discovery 卡抑制改用本轮真正生成的租约卡名（terminated 租约不再压掉同名
    provider 卡）。
  - `carryPrevCard` 保留未知上限标记；前端未知上限显示 `—` 而不是 `/ 0`。

## 验证

- 新增测试（`internal/dash/overview_test.go`）：
  - `TestOverviewColabUsesProviderStatusWhenProbeFails`：8 个租约槽、5 台在线、
    dash 探不到端口 → 概览 Colab `5/8`、`sessions=10/max=20`，且租约卡与
    provider 卡不双算。
  - `TestOverviewColabProviderStatusNullMaxNotZero`：`sessions.max=null` 保留
    active 并标记未知/不完整，转发 JSON 仍为 null。
  - `TestProviderStatusDiscoveryCoversColabLaneDirs`：覆盖新/旧默认目录与
    `COLAB_LAB_PROVIDER_STATUS_DIR` 覆盖优先级。
- `go test ./internal/dash ./internal/sched -count=1` 全绿。
- 未修改 provider-status JSON 契约；旧发布方（max 缺失/0/字符串数字）仍可解码。
