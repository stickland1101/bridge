# 控制面磁盘 / 内存贴线治理（告警与低风险清理触发线）

## 背景与边界

控制面主机（`hcss-ecs-47d5`）磁盘多次贴线：`df` 余量约 9.77 GiB，
仍在 12 GiB 告警线下；`MemAvailable` 曾低至 306–445 MiB，会直接卡住
`internal/dispatch` 的派发门。既有 `deploy/transcript-retention.py`
已覆盖“已结算转录 gzip、未结算不碰、归档删除单独开关”；本分支补齐：

1. 磁盘 / 内存统一阈值判定与告警（`deploy/disk-memory-governance.py`）；
2. 低风险清理触发线：只有磁盘到 warn/critical 才调用固定两个保留
   工具，内存压力只告警，不启动 gzip/CPU 工作；
3. provider-status 历史条目保留期清理
   （`deploy/provider-status-retention.py`），解决 `kaggle.json` 等
   `events` / 重复 `backends` 长时间累积。

不改线上配置、不装 cron/systemd、不执行真实清理；工具默认 dry-run。

## 触发线（默认值，均含等号）

| 指标 | warn | critical | 触发动作 |
|---|---|---|---|
| 磁盘可用空间（`statvfs` / `df` 可用） | `<= 12 GiB` | `<= 8 GiB` | warn/critical 均进入**低风险清理候选**；`--apply` 才执行 |
| `MemAvailable`（`/proc/meminfo`） | `<= 512 MiB` | `<= 256 MiB` | **只告警**，不启动压缩/清理 |
| 探针失败 / `MemAvailable` 缺失 | `unknown` | `unknown` | 不触发任何动作；退出码 0，stderr 记 warning |

总体 `level` 取磁盘与内存中更严重者（`critical > warn > unknown > ok`）。
低风险清理是否触发只看磁盘：`cleanup_triggered = disk.level in (warn, critical)`。

阈值可用环境变量覆盖（非法/越界/`critical >= warn` 回退默认并告警）：

- `BRIDGE_GOVERNANCE_DISK_WARN_GIB=12`
- `BRIDGE_GOVERNANCE_DISK_CRITICAL_GIB=8`
- `BRIDGE_GOVERNANCE_MEM_WARN_MIB=512`
- `BRIDGE_GOVERNANCE_MEM_CRITICAL_MIB=256`
- `BRIDGE_GOVERNANCE_DISK_PATH=/`（探测路径）

CLI 对应 `--disk-warn-gib` / `--disk-critical-gib` / `--mem-warn-mib` /
`--mem-critical-mib` / `--disk-path` / `--meminfo`，CLI 优先于环境变量。

## 触发后只做什么

磁盘到线且显式传 `--apply` 时，按固定顺序运行两个**本仓已知脚本**：

1. `deploy/transcript-retention.py --apply`
   - 仅 gzip ≥7 天、已结算（尾部 `turn_end` / 双判稳定）的 `.jsonl`；
   - **不传 `--apply-delete`**：30 天归档删除仍须人工单独开启；
   - 活跃、增长中、未结算明文一律不碰。
2. `deploy/provider-status-retention.py --apply`
   - 仅剪 `events` 中超过 14 天的历史条目（默认上限保留 500 条）；
   - 同一 `name` 的重复 `backends` 行合为最佳一行（沿用 dash
     `dedupeProviderBackends` 的评分口径：`health_ok`、在线 state、
     `sessions.active/max`）；
   - 保留全部其它字段与当前 backends/state；原子写（同目录临时文件 +
     fsync + `os.replace`），跳过符号链接、非法 JSON、不缩小或写前已
     变化的文件。

`--apply` 不执行 `rm`、`rm -rf`、`find -delete`，不碰
`~/.local/.codeg`、回滚镜像、配置或二进制；只调用上述两个固定脚本。
任一动作失败（缺脚本 / 子进程 rc 非 0）返回退出码 3。

## 用法

```bash
# 默认 dry-run（只打印状态与候选，不写文件）
python3 deploy/disk-memory-governance.py

# 机器可读（仍只读）
python3 deploy/disk-memory-governance.py --json

# 磁盘到线时执行低风险清理（当前磁盘 ok 时不会执行动作）
python3 deploy/disk-memory-governance.py --apply
```

输出稳定可 grep：

```text
disk path=/ free_gib=... total_gib=... warn_gib=12.0 critical_gib=8.0 level=ok|warn|critical|unknown
mem available_mib=... warn_mib=512 critical_mib=256 level=...
governance level=... cleanup_triggered=true|false triggers=...|none
```

### provider-status 工具单独使用

```bash
# 默认 root 发现：BRIDGE_PROVIDER_STATUS_DIR / COLAB_LAB_PROVIDER_STATUS_DIR
# > ~/.config/bridge/provider-status >
#   $COLAB_LAB_STATE/provider-status 或 ~/.local/state/colab-lab/provider-status >
#   ~/.config/bridge/provider-status.d
python3 deploy/provider-status-retention.py                 # dry-run
python3 deploy/provider-status-retention.py --apply         # 写回
python3 deploy/provider-status-retention.py --root /path --json
```

保留期 / 事件上限：`--retention-days`（默认 14）、`--max-events`
（默认 500，0 表示只按时间不设上限），环境变量
`BRIDGE_PROVIDER_STATUS_RETENTION_DAYS` / `BRIDGE_PROVIDER_STATUS_MAX_EVENTS`；
非法/越界回退默认并在 stderr 告警。缺 `ts` 或 `ts` 非法的历史条目按
保守口径保留（不因无法解析而丢）。`--no-dedupe-backends` 可只剪 events。

## 接线示例（仓库不实际安装）

`deploy/systemd/bridge-disk-memory-governance.{service,timer}` 与
`deploy/cron/bridge-disk-memory-governance.cron` 均默认 **dry-run**；
先跑一周核对状态线 / 候选，再给 `ExecStart` 或 cron 命令尾加
`--apply`。示例 timer 每 15 分钟检查一次（`Persistent=true`）。
现有 `bridge-transcript-retention` 定时器可保留作为独立兜底，也可
在确认本触发器后停用，避免同一天重复跑同一保留工具（工具幂等）。

## 增长归因（只读判据）

`deploy/disk-growth-attribution.py` 只回答“哪类数据在涨、当前水位加增长率是否该告警”，
不删除、不压缩、不 prune、不改配置。类的根路径来自本仓
`deploy/disk-retention-policy.json`（单一真相源），镜像分类复用
`deploy/disk_memory_audit.py`，不另造第二套判定。

```bash
# 第一次：显式写一份快照（快照路径不得落在被审计根内）
python3 deploy/disk-growth-attribution.py --write-snapshot /var/tmp/disk-snap-1.json

# 之后：与基线比较；默认只打印，不写任何文件
python3 deploy/disk-growth-attribution.py --snapshot /var/tmp/disk-snap-1.json --json
```

覆盖类：ACP/pi 转录、归档索引、lane-inbox（含各 lane 子目录）、session-backups、
session-git、bridge.db 及 `-wal`/`-shm`、Docker 镜像（可选）。缺失/不可读一律
`UNKNOWN`，新出现或消失的类不按 0 基线计算增量。

判据（默认值，均可 CLI 覆盖）：

| 条件 | 结果 |
|---|---|
| 可用空间 `<= 12 GiB` / `<= 8 GiB`（若 policy 有 `watermark.low_below_gib`/`critical_below_gib` 则以 policy 为准） | `warn` / `critical` |
| 按窗口内 used 增量外推，距 critical 水位 `<= 24h` | `alert_required=true` |
| 增长率 `>= 0.5 GiB/h` | `alert_required=true` |
| 窗口 `< 60s` 或时间戳不可信 | 不投影，只报当前水位 |

输出同时给 `regenerable`（仅镜像/临时构建类的低风险人工复核项，`executed=false`）
与 `retention_review`（已有保留工具的 dry-run 命令，绝不建议手工 `rm`）。
`--fail-on-alert` 时：`critical` 退出 3，其它告警退出 2。

## 回测清单

1. 临时目录/临时文件运行单测（不碰真实状态）：
   ```bash
   python3 deploy/test_provider_status_retention.py   # 12 例
   python3 deploy/test_disk_memory_governance.py      # 18 例
   python3 deploy/test_disk_memory_audit.py           # 5 例
   python3 deploy/test_disk_growth_attribution.py     # 8 例
   python3 deploy/test_transcript_retention.py        # 16 例
   ```
2. 线上只读 dry-run：
   `python3 deploy/disk-memory-governance.py --json`；
   核对 `disk.free_gib` 与 `df -BG`、`mem.available_mib` 与
   `/proc/meminfo` 一致，`cleanup_triggered` 在磁盘 >12 GiB 时为 false。
3. 单独 dry-run provider-status：先看 `would-prune` 行数与
   `summary ... bytes_saved=...`，确认候选来自历史 events/重复 backends；
   抽查当前 `backends` 与 `generated_at` 不变。
4. 人工把某测试 root 的 `--disk-warn-gib` 调到高于当前余量并加
   `--apply`（或直接把脚本路径指到测试副本），确认只调用两个固定
   脚本且不带 `--apply-delete`，再复跑候选为 0。

## 回滚与风险

- 本分支只交付仓库文件，未部署/未装定时器；回滚即不采用该分支或
  `git revert`。
- provider-status 清理不可逆（无备份）：上线前可先复制
  `~/.config/bridge/provider-status` 到会话临时目录；清理只删旧
  `events` 与重复 `backends`，当前状态字段保留。若 publisher 随后
  重写文件，磁盘状态以 publisher 为准。
- transcript gzip 可逆：`gzip -dk <id>.jsonl.gz`；本触发器绝不传
  `--apply-delete`，不会删归档。
- 并发：provider-status 写前比较 `(inode,size,mtime_ns)`，失败/变化
  就跳过，仍不排除与 publisher 的极短竞态；治理后若发现状态文件
  被回写成旧形状，属 publisher 行为，不在本工具修改范围。
- 阈值基于 2026-12-15 事故快照（8 GiB / 12 GiB、256 / 512 MiB）；
  若宿主规格或派发储备变化，用环境变量调参，不要改代码默认。

---

DISK-MEMORY-GOVERNANCE-0148-DONE
