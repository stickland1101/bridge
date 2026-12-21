# Remote agent 热装载 / 热卸载设计

日期：2026-11-26
背景：用户定 pi-remote 与 claude-remote 常驻，其余（opencode-remote、qoder-remote 等）非常用，按需加载/卸载。

## 一、现状（全部实测，不是推测）

- 注册表在 codeg.db `custom_agent`（字段：registry_id、name、version、distribution_kind、spec_json、source 等，**无 enabled/deleted 字段**）。当前 3 行：claude-remote、pi-remote、opencode-remote。
- spec 文件在控制面 `~/.local/state/bridge/custom-agent-<id>.json`，是持久的事实来源。
- **热装载已存在**：`POST /api/acp_save_custom_agent`（params 包裹的完整 spec body）→ `acp_list_custom_agents` 立即可见，新会话直接用。pi-remote 多次改 spec（加 -fallback、加 IS_SANDBOX、改 sha）都是这样生效的，**无需重启 codeg-server、bridge 或容器**。
- **热卸载端点已验证存在**：`POST /api/acp_delete_custom_agent`，body `{"registryId": "<id>"}`（camelCase，`registry_id` 会 422）。2026-11-26 用不存在的 id 探针返回 `500 custom agent not found: does-not-exist-probe-20261126`，路由通，无任何副作用。codeg-server 二进制符号表另有 `custom_registry::CustomAgentDef/Spec` 与 `commands::custom_agents::SaveCustomAgentParams` 佐证。
- 本地缓存：`~/.local/share/codeg/acp-binaries/<id>/0.1.0/linux-x86_64/acp-remote`，删了可重下（archive 是本地 `http://127.0.0.1:18766/acp-remote.tar.gz`，成本极低）。
- 远端产物（执行端/Colab 的 `/work/<adapter>`，如 `/work/opencode`）与注册解耦：卸载不需要动远端；Colab 轮转自动清，本来就不用管。

## 二、设计：两层 + 一张清单

### 1. 两层分离

| 层 | 内容 | 卸载时 |
|---|---|---|
| 控制面注册层 | codeg.db `custom_agent` 行 | 注销（delete），新会话建不出来 |
| 远端产物层 | `/work/<adapter>` 二进制 + 远端配置/credential | **默认不动**，下次重装秒级；`--purge` 才清 |

卸载分两档：`unload`（只注销注册）与 `purge`（再清本地缓存，可选清远端产物）。日常用 unload 就够了。

### 2. 清单 manifest（新增唯一事实来源）

`~/.config/bridge/remote-agents.yaml`，每 agent 一条：

```yaml
agents:
  - registryId: pi-remote
    resident: true          # 常驻：永不自动卸载，缺失自动补注册
    adapter: /work/pi-acp-pkg.cjs
  - registryId: claude-remote
    resident: true
    adapter: /work/acp-bun/claude-agent-acp
  - registryId: opencode-remote
    resident: false
    adapter: /work/opencode
    autoUnloadAfterDays: 14
  - registryId: qoder-remote
    resident: false
    adapter: /work/qoder
    autoUnloadAfterDays: 14
```

### 3. 常驻保障：reconcile

- 一个 reconcile 任务（cron 每天一次 + 手动）：逐项核对 resident agent 的 spec 文件 vs `acp_list_custom_agents`，缺失或 sha/args 不一致就自动 re-save；on-demand 的不管。
- DB 是运行态，spec 文件是持久态；codeg-server 重启不丢 DB 行，reconcile 只是兜底。

### 4. 热装载 `load <id>`

1. 校验 spec 文件存在且 JSON 合法。
2. 远端产物检查：执行端与 Colab 的 `/work/<adapter>` 在不在、版本对不对；缺了就补（bridge sync push / artifacts 清单 / 直下 release，缺哪补哪）。
3. `POST acp_save_custom_agent`。
4. `acp_list_custom_agents` 核对 sha256/args 一致。
5. 冒烟：派一个只读小任务，transcript 见正常 `turn_end` 即断开。失败则回滚（delete 刚注册的）。

### 5. 热卸载 `unload <id>`（默认拒绝杀活会话）

1. **守卫**：查 `acp_list_connections`（它会漏报，再补 transcript 检查）有无该 agent 的活会话。有 → 拒绝并报出会话 id；`--drain` 则标记禁新建，等活会话自然结束/断开后再卸。
2. `POST acp_delete_custom_agent`。
3. `acp_list_custom_agents` 核对已消失。
4. spec 文件移入 `~/.local/state/bridge/disabled/` 归档，**不删除**（重装 = 移回 + save）。
5. 本地缓存默认保留（重装快）；`--purge` 才删 `acp-binaries/<id>/`；远端产物默认保留，`--purge-remote` 才删（执行端省磁盘时用）。

### 6. 闲置自动卸载（只针对 on-demand）

- cron 每天扫 manifest 的 `lastUsed`（transcript mtime 或 connection 记录）：超阈值且无活会话 → 自动 unload + 通知用户；resident 豁免；有活会话时跳过不卸。
- 阈值默认 14 天，可按 agent 调。

### 7. 操作入口：Go 子命令（不用 Python）

- bridge 本身就是 Go 单二进制，管理工具的归宿是 `bridge agent` 子命令，不是 `~/workspace` 下的 Python 脚本（那些只是临时操作脚本）。
- 落点：`cmd/bridge/agent.go`（+ `agent_test.go`），在 `cmd/bridge/main.go` 的 subcommand dispatch 里加 `case "agent":`，与 `sched`/`sync`/`status` 同 pattern。
- 复用现有包：codeg HTTP 调用走 `internal/sched/codegapi.go`（已封装 3080 + token），后端检查走 `internal/sched`，远端产物补齐走现有 `sync push` / artifacts 流程；manifest 解析用标准库 yaml 或复用仓库已有配置解析。
- 命令面：`bridge agent list | load <id> | unload [--drain] [--purge] <id> | status <id> | reconcile`；reconcile 由 cron 调 `bridge agent reconcile`。
- 交付：随 bridge 正常发版（重新构建单二进制、分发替换），不用重建容器、不用重启 codeg-server。

## 三、边界与注意事项

- unload 不影响已断开会话的 transcript；**恢复旧会话前须先 load 对应 agent**，否则恢复建的是空会话。
- 版本升级 = 改 spec version + save（热更新，正在跑的会话不受影响，新会话用新版）。
- `acp_save_custom_agent` 只在 `:3080` + systemd 服务 token 下可用，`:44313` 会 404（2026-11-24 实测）；delete 探针同样走 3080。
- 正在进行的 qoder-remote 落地按此设计归为 on-demand，不常驻。
