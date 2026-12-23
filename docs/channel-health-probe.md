# channel-health probe 调度接线

单一真相源：`deploy/channel-health-probe/run-probe.sh`。systemd user timer 与
`/etc/cron.d/bridge-channel-health-probe` 两种部署形态都只调用它，探针参数、
逃生开关和 env 文件加载不会在两边漂移。

## 部署形态（二选一，禁止双跑）

| 形态 | 文件 | 节奏 |
|---|---|---|
| systemd user timer（优先） | `deploy/systemd/bridge-channel-health-probe.{service,timer}` | `OnUnitActiveSec=5min` |
| cron 兜底 | `deploy/cron/bridge-channel-health-probe.cron` | `*/5 * * * *` |

安装器只管理一个目标，`--check` 会拒绝 timer 与 cron 文件同时存在：

```bash
# 生产入口：有 user systemd 就装 timer，否则装 cron；失败即非零。
bash deploy/channel-health-probe/deploy-ensure.sh

# 只读核对（内容漂移 / 双调度 / 节奏不一致都会失败）。
bash deploy/channel-health-probe/deploy-ensure.sh --check
bash deploy/channel-health-probe/deploy-ensure.sh --status

# 显式单形态（tests/staging 可换目录）。
sudo bash deploy/channel-health-probe/install.sh --ensure
bash deploy/channel-health-probe/install.sh --ensure \
  --systemd-dir "$HOME/.config/systemd/user"
```

`--ensure` 对已一致目标是静默 rc=0，缺失才创建，内容不一致是冲突（只报告，
绝不覆盖）；审计后用 `--enable` 显式采纳，或先 `--disable`。

## 逃生开关

- 部署时：`BRIDGE_CHANNEL_HEALTH_PROBE_DISABLED=1|true|yes|on`
  让 `--ensure/--enable` 移除受管目标且不再创建。
- 运行时：同一个变量（进程环境或 probe env 文件）让
  `run-probe.sh` 零请求退出 0；已安装的调度可暂停而不用卸载。

## 配置与状态

`run-probe.sh` 在存在时加载
`${BRIDGE_CHANNEL_HEALTH_ENV_FILE:-$HOME/.config/bridge/channel-health.env}`
（只放环境引用，不放明文密钥）。常用项：

```bash
BRIDGE_CHANNEL_HEALTH_CONFIG=$HOME/.config/bridge/channel-health.json
BRIDGE_CHANNEL_STABLE_MODEL_API_KEY=...   # 由密钥注入，不落仓
```

状态/事件沿用 `bridge channel-health` 默认值：
`${BRIDGE_STATE_DIR:-$HOME/.local/state/bridge}/channel-health.json` 与
lane-inbox 里程碑事件。日志：`$HOME/.local/state/bridge/channel-health-probe.log`。

## Shadow / 切流条件（≤24h 出口）

本接线不使用 shadow-only 形态：timer/cron 安装后就是唯一探活写者，直接写真实
state。若某环境要先用观察模式，必须同时写明并执行以下出口，最长 24h：

1. 入口：`journalctl --user -u bridge-channel-health-probe` 或 probe 日志里
   至少一轮真实 `channel-health probe` 输出（非空 results，state 文件更新）。
2. 切流条件：连续 3 轮探针 rc=0 且 `bridge channel-health status` 无 errors，
   `state_missing=false`；出现 errors / 锁超时则保持观察并修复，不切流。
3. 出口：满足条件后 24h 内改为正式调度（本文件的 timer/cron），并删除观察用的
   临时 crontab/unit；未满足则 24h 内回滚观察入口并记录原因，不允许无限期 shadow。

## 验证

- 安装器与运行入口回归：
  `python3 deploy/test_channel_health_probe_install.py`（`make test-channel-health-probe`）。
- 探针语义与真实本地假上游冒烟：`bash test/channel_health_smoke.sh <bridge-binary>`。
- 冷启证据：从已安装 unit 取出 ExecStart，把 `%h` 展开到隔离 HOME 后真跑一轮，
  检查日志/state 落盘（见结算报告）。
