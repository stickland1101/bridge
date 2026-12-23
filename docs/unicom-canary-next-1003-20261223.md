# unicom 单 lane canary 接线与执行方案（2026-12-23）

- 任务支：`fix/unicom-canary-next-1003-20261223`
- 基线：`beta` = `4bfd38679382410fbf41a620e327ec831c2db6ae`（`ls-remote` 实测）
- 目标：unicom 常驻执行端（`relay_agents` resident 池 1 台）首次真跑 lane 前的
  最小接线。默认关闭，只允许一个 lane，shadow 最长 24h。
- 本 lane **不派发 canary lane**、不改生产 `backends.json` / `sched.json`、
  不摘 `-backend colab` 钉子。真派由 keeper 下一轮执行。

## 1. 开关与单 lane 条件

`sched.json` 的 `routing.unicom_canary`：

```json
{
  "routing": {
    "mode": "priority",
    "unicom_canary": {
      "enabled": true,
      "mode": "shadow",
      "cutover_at_ms": 0,
      "lane_id": "<唯一 canary lane>",
      "backend": "unicom"
    }
  }
}
```

- `enabled` 缺省/`false`：门完全不生效，行为与改动前一致。
- `lane_id` 必须是非空、精确匹配的唯一 lane；不支持通配。为空时
  enforce 直接拒绝 unicom（fail closed），不会退化成“谁都能用”。
- `backend` 缺省 `unicom`；`unicom-win` / `agent` 按既有别名等价。
- `mode=shadow`：只记账，不改变候选；`cutover_at_ms` 缺省、<=0 或超过
  24h 都钳到 `now+24h`，到点自动转 enforce。
- `mode` 为空或其它值：按 enforce。
- 逃生：`BRIDGE_UNICOM_CANARY=0`（或 off/false/no）立即关闭；
  `=1` 可在未改配置时灰度打开。未设置时看配置。

## 2. 开工前只读核对

在控制面按实际部署路径执行，值不可达就记 UNKNOWN，不要当 PASS：

```bash
# 配置是否存在、是否仍隔离
bridge sched policy
bridge db supply            # relay_agents / 池水位（按实际部署命令）
ls -l ~/.config/bridge/backends.json ~/.config/bridge/sched.json

# codeg 侧：agent spec 的 -backend 与 installed_version
#   spec: custom-agent-<id>.json / acp_save_custom_agent body
#   installed_version: acp_list_agents / acp_list_custom_agents
#   UI 预检绕过：nginx # codeg-ui-sdk-preflight-patch 或走 acp_connect API
```

判定：

- `backends.json` 里 unicom 条目必须是 `kind=resident`、loopback URL、
  `allowed_roots` 在**顶层**按后端名键控，且 sched `routing.order` 不引用它
  （隔离期）或只在 canary 门打开时引用。
- codeg agent spec 里应只有一处 `-backend colab`；canary 入口用单独的
  probe spec（`-backend unicom-win`，无 `-fallback`），不改生产 spec。
- `installed_version` 为 `None` 且无 nginx 补丁时，UI 预检会报 SDK 未安装；
  只能用 `acp_connect` API 或补丁绕过，不能写库/重启硬刷。
- 凭据只核对**键名与文件权限**（`ACP_REMOTE_ENV_FILE` 0600、
  `BRIDGE_CRED_*`、`BRIDGE_CONFIG`），不打印值。

## 3. 影子期（最长 24h）

1. 写入上面的 shadow 配置（`lane_id` 填唯一 canary lane）。
2. 在 canary lane 的进程环境里带同一个 lane 身份，跑真实预检：
   ```bash
   BRIDGE_LANE_ID=<唯一 canary lane> \
     acp-remote -backend auto -cwd <cwd> -adapter <adapter> -config <backends.json>
   ```
3. 观测：
   - 日志出现 `UNICOM-CANARY mode=shadow ... would_deny=<n> enforced=false`；
   - 同一时段非 canary lane 的 `would_deny` 增加，但实际落点不变；
   - shadow 到期后同一行变成 `enforced=true`，非 canary lane 不再进 unicom。
4. 24h 内必须二选一：转 enforce，或设 `enabled=false` /
   `BRIDGE_UNICOM_CANARY=0` 退出。不能无限 shadow。

## 4. 单 lane enforce

1. `mode` 改为 `enforce`（或等 shadow 到点）。
2. keeper 派发唯一 canary lane，验收：
   - 只有该 lane 的 `bridge sched why` / 日志出现 `remote order: [unicom-win]`；
   - 其它 lane 的 unicom 候选带 `code=unicom_canary` 被拒；
   - 有 `turn_end`、有主机名/OS 证据、槽位不超 `max_sessions`；
   - 不出现 `-fallback`，不落 colab。
3. 失败立即回滚：`BRIDGE_UNICOM_CANARY=0`，再删 `unicom_canary` 段。

## 5. 不做/待办

- 不摘 codeg 的 `-backend colab`：需 installed_version 预检解决、probe PASS、
  shadow 证据齐全后才做。
- 不恢复生产 `backends.json` 的 unicom 条目；不在本 lane 跑真 canary。
- 本接线只覆盖候选/预检路径；pin/affinity 直取的既有路径不变。
