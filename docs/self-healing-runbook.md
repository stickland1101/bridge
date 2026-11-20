# stickland 基础设施自愈体系运维手册（2026-11-20）

> 目标：把「坏了等人发现」改成「坏了自己好、人改错了自动纠回、运维不再是最后一个知道」。
> 本手册覆盖断链事故复盘之后的**第二层（自愈）、第三层（变更流程）、第四层（可观测）**。
> 第一层（消除根因：relay 走 wss+443、移除 ecs-idle、ACP idle 300s→43200s）已完成，不再赘述。

## 架构分层

| 层 | 状态 | 手段 | 恢复目标 |
|---|---|---|---|
| 一、消除根因 | ✅ 已完成 | wss/443 + 绑回环、移除 ecs-idle、ACP 阈值 43200s | 已知三个雷已拆除 |
| 二、自愈 | ✅ 本手册部署 | 三个看门狗（codeg / 隧道 / 配置漂移） | 服务被停 ≤30s、配置漂移 ≤10min 自愈 |
| 三、变更流程 | ✅ 本手册部署 | 统一变更脚本 + 维护 flag | 杜绝「stop 完忘了 start」 |
| 四、可观测 | ✅ 本手册部署 | 健康探针 + webhook 告警 | 异常 30s 内推送，不再最后一个知道 |

## 三个看门狗

### ① codeg-watchdog（控制面，每 30s）
- 探测 `http://127.0.0.1:3080/hello`，非 200 且无维护 flag → `systemctl restart codeg.service`。
- **为什么 systemd `Restart=always` 不够**：它救不了 `systemctl stop`——人为 stop 后不会自动起来。只有外部看门狗能兜住。
- 单元：`codeg-watchdog.service` + `codeg-watchdog.timer`（`OnUnitActiveSec=30s`）。

### ② tunnel-watchdog（执行端，每 30s）
- 查 `https://code.stickland.top/v1/agents` 是否含 `name=agent`；连续 2 次（约 60s）查不到 → `systemctl restart bridge-runner.service`。
- **为什么 bridge 自身重连不够**：它的重连只管网络抖动，管不了配置被改错（如 `BRIDGE_RELAY_URL` 被写回错误的 `wss://IP:18880`）——那种情况进程活着但永远连不上。
- 连续失败阈值避免单次网络抖动误重启。单元：`tunnel-watchdog.{service,timer}`。

### ③ config-guard（控制面，每 10min）
- 校验两项「正确值」：
  1. `/etc/bridge/relay.env` 含 `RELAY_LISTEN=127.0.0.1:18880`（绝不外网监听）
  2. `/etc/nginx/sites-available/code.stickland.top` 含 `listen 443 ssl` 和 `/v1/tunnel/register`
- 漂移则从 `/opt/canonical/` 黄金副本恢复；nginx 变更先 `nginx -t` 校验再 reload。
- **直接堵住「用旧快照回滚冲掉 443 入口」的风险**。单元：`config-guard.{service,timer}`。

## 黄金副本与密钥边界

- `/opt/canonical/relay.env`：**含真实 RELAY_TOKEN，权限 600，由安装脚本在本机从当前正确配置生成，绝不进 git**。
- `/opt/canonical/code.stickland.top`：nginx 配置的黄金副本，无密钥，版本化管理在 `deploy/watchdog/canonical/`。
- 仓库里的 `relay.env.example` 只是模板，不是实际恢复源。

## 安装

在仓库根目录，按角色执行（脚本只写系统路径，不碰 `~/bridge` git 仓库里的未提交 WIP / 未推送提交）：

```bash
# 控制面（188.239.22.114）
sudo bash deploy/watchdog/install.sh --role control

# 执行端（8.219.203.228）
sudo bash deploy/watchdog/install.sh --role agent
```

安装器会：装脚本到 `/usr/local/bin/`、装单元到 `/etc/systemd/system/`、生成 `/opt/canonical/`、`daemon-reload`、`enable --now` 各 timer。

## 验证（部署后立即做）

```bash
systemctl list-timers | grep -E 'watchdog|config-guard'     # 三个 timer 都在
systemctl status codeg-watchdog.timer config-guard.timer    # 控制面
systemctl status tunnel-watchdog.timer                      # 执行端
# 手动触发一次，看日志（健康时应「无动作」）
sudo systemctl start codeg-watchdog.service && journalctl -t codeg-watchdog -n 5
# 探针输出
bash deploy/probe/health-probe.sh --json
```

## 日常铁律（第三层）

1. **禁止裸调 `systemctl stop codeg`** 做升级/回滚；一律走：
   ```bash
   sudo bash deploy/safe-change.sh -- <你的变更命令>
   ```
   它会在变更前 `touch /run/codeg-maintenance`（看门狗跳过），退出时必 start codeg、清 flag、健康检查。
2. **回滚必须用当时快照** `pre-restore-current/`，不要用 06:09 的旧 nginx 快照（会冲掉 443 隧道块）。
3. 真要停服时，维护 flag 让 UI 显示「升级中」而非 `Connection lost`。

## 可观测（第四层）

`deploy/probe/health-probe.sh` 输出：relay agent 在线、3080 健康、ACP 最近断连线索、nginx 配置哈希、上次断连原因。
- `--json` 供面板消费；
- 设置 `FEISHU_WEBHOOK` 或 `TELEGRAM_TOKEN`+`TELEGRAM_CHAT` 后，非 OK 状态自动推送告警。
- 建议把这几个指标加到 `load.stickland.top` 面板，超过 30s 异常即告警。

## 恢复时间对比

| 故障 | 改造前 | 改造后 |
|---|---|---|
| 服务被 stop | 人工介入 | ≤30s 自动拉起 |
| 隧道配置被改错 | 人工排查 20min | ≤60s 重启自愈 |
| nginx 443 被旧快照冲掉 | 人工排查 | ≤10min 自动纠回 |
| ACP 误杀长任务 | 任务丢失 | 不会发生（12h 阈值） |
| 机器被 idle 关 | 人工开机 | 不会再发生（ecs-idle 已移除） |

## 排障分层

`curl` 首页 → 502 查应用层；200 但 lost 查会话层（ACP idle sweep / `session end code=137`）；只有页面能开且 relay 异常才查隧道。
