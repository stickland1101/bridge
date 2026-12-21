# pi reasoning_effort=none 补漏：缺 off 键时补 off=null（2026-12-16）

**结论：本 lane 已修复并验证，标记 `PI-REASONING-EFFORT-NONE-DONE`。**

承接 2026-12-15 的 `EMBER-REASONING-EFFORT-DONE`（commit `a69c09e`，已在 beta）：
那次只把已有的 `thinkingLevelMap.off="none"` 钳为 `null`。本 lane 复核 pi 源码后
发现缺位场景仍会发出 `reasoning_effort=none`，PLAN 里「源 models.json 仍
`off:none`」之外还有这一条漏网路径，一并补上。

## 复核 pi 的组装逻辑（pi-coding-agent dist bundle + model-config schema）

按 API 格式，thinking=off 且模型是 reasoning 模型时：

- `openai-completions`（gptload 现用）：`typeof off === "string"` 才发
  `reasoning_effort=off`——off 缺位或 null 都省略，安全；`off="none"` 则原样发出（旧 bug）。
- `openai-responses` / `azure-openai-responses` / `codex-responses` /
  `openrouter` / string-thinking：条件是 `off !== null`，且值为
  `off ?? "none"`——**off 缺位（undefined）会自行合成 `effort:"none"` 发出**；
  只有显式 `off:null` 才省略。
- `mistral` / `baseten`：off 缺位省略、`"none"` 发出。

即对所有格式都安全的唯一不变式是：**reasoning 条目的 thinkingLevelMap 里
off 键必须显式存在且为 null（或显式非 none 的低档映射）**。「没有 map」和
「map 里没有 off」在 responses 类格式下等同 `off="none"`。旧钳制只处理
「已写 none」，覆盖不了缺位——这就是本 lane 的修复点。

## 改动（internal/piauth/piauth.go）

扩展既有 `SanitizeNoneThinkingLevelMap`（`piauth.Sync` 推 models.json 前的
唯一钳制点，不动调用方）：

1. **补缺位 off=null**（新增 `ensureThinkingOffNull` / `ensureModelOffNull`）：
   按 pi 的 models.json schema 定位 `providers.*.models[]` 与
   `providers.*.modelOverrides.*`；条目 `reasoning=true` 或已带
   `thinkingLevelMap` 时，off 缺位补 `off:null`（含无 map 时新建
   `{off:null}`、map 为 null 时同理）。ember/deepseek/gpt/hy 等条目一致生效；
   off 已有显式值（null 或 `"minimal"` 等低档映射）不覆盖；max 等其它档位不改；
   非 reasoning 且无 map 的条目（如纯文本模型）原样不动，避免无谓重写整份文件。
2. **保留并扩展旧钳制**：任意层 thinkingLevelMap 的 `"none"`（大小写/空白不
   敏感）→ null；`samplingParams` 里 `reasoning_effort`、`reasoningEffort`
   （驼峰，部分格式组装时重映射为线名）、`reasoning.effort` 为 `"none"` 时删键。
3. 行为不变面：只有真有改动才重新序列化；无改动/非法 JSON 原样返回；
   控制面源文件不回写；重复 Sync 幂等不重推（沿用 Dec-15 语义，日志键不变，
   文案补「缺off补null」）。

语义与 Dec-15 一致：off=null 时 pi 隐藏 off 档、把请求钳到 minimal，且请求
参数省略。显式低档映射（如 off="minimal"）仍被尊重。

## 其它路径排查（均不需改）

- `internal/skills/configsync.go`：只登记 models.json 为 piauth 所有、不拷贝改写。
- `cmd/bridge/sync.go` 的 `bridge sync push`：通用 tar 目录推送、不解析
  models.json；若人工用它推 `.pi/agent`，远端可能被未钳制副本覆盖，但下一次
  `piauth.Sync`（会话建立时自动调用）会按内容比对重新钳制推送，自愈（见新问题）。
- `test/real_agent_test.sh` 的 fixture：`openai-completions` + 无 reasoning，
  本就安全，不改。
- `settings.json` 的 `defaultThinkingLevel`：pi 用 `clampThinkingLevel` 处理，
  `"none"` 不在档位表内会被钳到首个可用档，不产生线名 none，不改。

## 验证

- `go test ./internal/piauth/ -count=1` 全绿。新增/扩展断言：
  - ember `off:"none"`→null、deepseek 同、hy `"None"`→null、modelOverrides
    `" none "`→null，max/xhigh 不变；
  - reasoning 模型无 map（gpt-5.6-free）、有 map 缺 off（deepseek pro、
    hy-4-flash-pro)、modelOverrides reasoning 无 map：生成的输出 off 均显式
    null，max 不变；
  - 非 reasoning 无 map 条目不被注入；显式 `off:"minimal"` 不被覆盖；
  - samplingParams 的 `reasoning_effort`/`reasoningEffort`/`reasoning.effort`
    三种 none 形态均被删，temperature 保留；
  - Sync 端到端：远端 models.json 不含 `"none"`、四类模型 off 均 null、max
    不变、重复 Sync 内容一致不重推。
- `go test ./cmd/bridge/ -count=1` 全绿（含 TestEnsurePiAuthRepushesChangedContent）。
- `go test ./internal/skills/ -count=1` 全绿；`go vet ./internal/piauth/` 无输出。
- `go build ./...` 成功。

## 新问题 / 残留

1. **控制面源 models.json 仍是 `off:none` 且可能缺 off 键**（本 lane 按禁令
   不改控制面配置）：bridge 只在 Sync 下发时钳制。若有会话绕过 bridge、
   直接在控制面用源文件起 pi，仍会发 none。根治办法是控制面侧把源文件里
   reasoning 条目的 off 统一改 null（或由控制面自己同步同一钳制逻辑），
   需另行安排，不在本 lane 权限内。
2. **JSONC 注释兼容**：pi 加载 models.json 时剥注释（stripJsonComments）；
   本钳制用标准 JSON 解析，含注释的源文件会解析失败并原样放行（none 漏网）。
   当前源文件未知是否含注释；如后续发现含注释机型漏钳，再补 JSONC 剥离。
3. **`bridge sync push` 可覆盖远端已钳制副本**：靠下一次 piauth.Sync 自愈；
   若在两次推送之间正好新建会话，单次请求可能带 none。概率低、影响单次
   请求（网关 400 后重试/报错可见），记录待观察，不扩大改动面。
4. **builtin 模型目录**（pi 自带、经 provider baseUrl 覆盖而不在 models.json
   的模型）：其 thinkingLevelMap 由 pi 目录决定，bridge 无从注入 off=null；
   若某 builtin 模型走 responses 类格式且目录未写 off，仍可能合成 none。
   当前 gptload 模型均在 models.json 中显式定义，不受影响。

PI-REASONING-EFFORT-NONE-DONE
