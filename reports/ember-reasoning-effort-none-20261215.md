# fix: pi reasoning_effort=none 被网关 400 致 lane 早死（2026-12-15）

Marker: `EMBER-REASONING-EFFORT-DONE`
Branch: `fix/ember-reasoning-effort-none-20261215`（基于 beta，合入走 beta，不直推 main/beta）
Gate0: hostname=`bbcf50af6e84`（非 hcss-ecs-47d5），`/work` 可写；隔离目录 `/work/ember-reasoning-1906`，会话目录 `/tmp/lane-ember-reasoning-1906/`。
执行后端/hostname/model（呈现面）：pi-remote executor，`PI_PROVIDER=gptload`，`PI_MODEL=muse-ember-1.1-free`。

## 现象（任务书证据）

lane 5177 转录尾：`Pi auto-retry exhausted (attempts 8/8)`，`Last error 400 invalid_request_error: reasoning_effort 'none' is not supported for model 'muse-ember-1.1-free'. Supported values: [minimal, low, medium, high, xhigh, max]`。12h 内 25 份转录含该错误、8 路 auto-retry exhausted。归因：模型/网关参数映射，非租约问题。

## 定仓（逐一排查，以证据为准）

| 候选产生点 | 排查结果 |
|---|---|
| pi settings thinkingLevel 映射 | settings 只有 `defaultThinkingLevel`（值域 off/minimal/…/max，无 `none`）；pi 内部 `clampThinkingLevel` 从不产出 `none`。请求 `off` 本身合法，错在下游映射值。 |
| **models.json compat（`thinkingLevelMap`）** | **真凶。** 执行端 `/tmp/.pi/agent/models.json`（脱敏后）gptload 各 reasoning 模型均配 `"thinkingLevelMap": {"off": "none", ...}`，含 `muse-ember-1.1-free`、`deepseek-v4.1-flash`、`mistralai/mistral-large-4-1t-a52b`。pi-ai `openai-completions` 在 `reasoningEffort` 为空（thinking=off）且 `supportsReasoningEffort` 时，把 `thinkingLevelMap.off` 原样发成 `reasoning_effort`——即 `"none"` 直达网关。 |
| bridge acp-remote env/参数注入 | acp-remote 的 env 白名单不含 thinking/reasoning 参数，不注入该值；但 acp-remote 建会话前经 `internal/piauth.SyncAll` 把控制面 `~/.pi/agent/{auth,models,settings}.json` 推到执行端（shim 路径 `cmd/bridge/shim.go` 同走 `piauth.Sync`）。即 bridge 是 models.json 的**分发点**，且已有「下发前补丁」先例（settings.json 缺 retry 块时补 L4 重试预算，`WithGatewayRetrySettings`）。 |
| colab-lab bootstrap 写的 pi 配置 | 无。colab-lab（kaggle/bootstrap.py、harness/colab_templates.py）只 `mkdir` agent_dir（`/tmp/.pi/agent`），全仓 grep 无 `thinkingLevelMap`/`reasoning_effort`/`models.json` 写入。 |
| pi-acp adapter（`deploy/docker/pi-acp-mcp-patched-dist.js`） | 只透传 pi RPC 的 `get/set_thinking_level`；pi 侧 `setThinkingLevel` 对不在可用列表的档位自动 clamp。adapter 不产出 `none`，无需改。 |

结论：仓在 **bridge 的 `internal/piauth`**（models.json 下发前补丁点），与已有 settings retry 补丁同机制、同位置，最小改动。

## 修复

`internal/piauth/piauth.go`：

1. 新增 `SanitizeNoneThinkingLevelMap(raw)`：递归查找任意层级的 `thinkingLevelMap`，值为空白不敏感、大小写不敏感的 `"none"` 时改成 `null`；`samplingParams` 等处的 `reasoning_effort: none` 一并删除（省略参数）。只在真有改动时重新序列化（`SetEscapeHTML(false)` + 两空格缩进），无改动/解析失败原样返回。
2. `Sync` 在推 `models.json` 前应用该钳制并记日志 `AUTH-PUSH-MODELS-NONE-CLAMP`；控制面原文件不回写，每次 Sync 现场计算，内容幂等、不重复推送（与 retry 补丁一致）。

为什么是 `null` 而不是直译 `"minimal"`：按 pi compat 语义，`thinkingLevelMap` 值为 `null` 表示「隐藏该档」。`getSupportedThinkingLevels` 不再向 ACP/UI 提供 `off`，`clampThinkingLevel` 把显式请求的 `off` 钳制到下一档最小支持值 **minimal**（网关支持列表含 minimal）；若模型无任何可用档位，buildParams 又因 off 值为 null 而完全不发 `reasoning_effort`。两条路都保证不支持 `none` 的模型永不收到 `none`。

钳制范围说明：当前对所有模型统一钳制（不只 muse-ember 一个 id），理由是 (a) 新模型随时可能以同样的 `off:"none"` 模板加入，逐 id 黑名单会漏；(b) 同一 gptload 网关后模型的支持列表未知，只有「不发 none」是可证明安全的。代价是：原本支持 `none` 的模型（若存在）在 thinking=off 时改为 minimal 档（极小推理量）而非零推理——换取永不 400，取舍明确可接受（见「新问题」）。

`internal/piauth/piauth_test.go`：新增 `TestSanitizeNoneThinkingLevelMap`（ember 真实结构形态：off→null、max 不动、contextWindow 不坏、`None`/带空格变体、modelOverrides 嵌套、samplingParams 删除、无关 `"none"`（cacheRetention）不误伤、幂等、无 none 原样返回、非 JSON 原样返回）与 `TestSyncSanitizesNoneThinkingLevelMap`（Sync 下发已钳制 + 重复 Sync 不重复推送）。

## 回测证据

单测（Go 1.27.5，executor 本地 toolchain）：

```
go test ./internal/piauth/ -count=1            PASS (含新增 2 个用例 + 原有 L4 retry/Sync 用例)
go test ./internal/skills/ -count=1            PASS
go test ./cmd/bridge/ -run TestPrepareSessionPushesAndPullBack -count=1   PASS
go vet ./internal/piauth/                      无输出
```

真实 probe（隔离 agent dir，`--thinking off`，重试关；凭据只经临时 agent dir 复制，未打印/未入报告）：

- 修复前（原 models.json，`off:"none"`）： exit=1，网关原文复现
  `400: {"message":"Upstream request failed: [invalid_request_error] reasoning_effort 'none' is not supported for model 'muse-ember-1.1-free'. Supported values: [minimal, low, medium, high, xhigh, max]"...}`
- 修复后（经 `SanitizeNoneThinkingLevelMap` 钳制后的 models.json，`off:null`）：请求「用 bash 工具执行 echo，再回显」→ 工具真实执行 `tool-ok-ember-probe-1906`，回复含 `PROBE-AFTER-OK`，exit=0，输出无 `reasoning_effort`、无 400。
- 同环境 `--thinking minimal` 附加探针：回复 `PROBE-MINIMAL-OK`，exit=0。

合 beta 后由 keeper 回测：新 lane 转录 12h 内不再出现 `reasoning_effort` 400（任务书验收口径）；存量已起 pi 进程内存里仍是旧 map，需新会话/重启 pi 才生效（Sync 内容变化会自动重推 models.json，但运行中进程不重载）。

## 新问题

1. **控制面本地 `~/.pi/agent/models.json` 未改**（本 lane 禁写控制面）：控制面自己直跑 pi 时仍是 `off:"none"`，若在控制面以 thinking=off 跑 ember 同样会 400。执行端由 Sync 钳制已覆盖 lane 主路径；建议 keeper 顺手把控制面源文件一并改正式，或接受「Sync 永久现场钳制」为既定机制（本修复按后者设计，幂等无副作用）。
2. **统一钳制的语义代价**：所有模型的 `off` 请求现统一钳到 minimal（而非省略参数用网关默认）。推理量极小，但不是严格零。若某个上游真的支持 `none` 且用户依赖「完全关推理」省钱/提速，需要按模型支持列表做白名单——目前无此类证据（网关对 ember 明确拒绝 none），暂不做。
3. **存量运行中会话不自动生效**：需新会话。keeper 回测时请以新 lane 为准，不要拿老转录判定失败。
4. 未发现其它 `reasoning_effort=none` 来源：pi settings、acp-remote env 白名单、colab-lab bootstrap、pi-acp adapter 均已逐一排除（见定仓表）。
