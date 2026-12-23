# 磁盘增长归因 0803（2026-12-23）

- lane: `disk-growth-audit-0803-20261223`
- marker: `DISK-GROWTH-AUDIT-0803-DONE`
- repo/base: `bridge`, 基线 `493e724`（origin/main，grafted shallow clone）
- 性质：只读归因。未删除任何生产数据，未改生产配置，未启用 retention，未碰在飞的 8195 `disk-retention-apply`。

## 0. 结论

1. **控制面当前是 critical 水位，不是 warn。** 最新水位记录（2026-12-23T00:16:09Z）为 `df_free=4.5 GiB`；policy 的 `low_below_gib=9.5`、`critical_below_gib=8.5`，4.5 GiB 已在 critical 线下 4.0 GiB。任务书另给 07:48-08:06 的 `df` 为 2.5G/94% -> 3.1G/92%，与“长期在 5 GiB 附近”一致，不是我们的实时 statvfs。
2. **bridge.db 家族是当前最大的单一体量，也是唯一可测的持续增长源。** 00:25Z -> 00:29Z 的两次只读清单：`bridge.db*` 1.340 -> 1.341 GiB（+811,008 B / 约 4 分钟，约 11.6 MiB/h，约 0.0113 GiB/h）。其中 `bridge.db` 724,750,336 B、WAL 58,784,192 B、`bridge.db.bak-pre493e724-20261223` 656,105,472 B。
3. **ACP 转录在本次审计窗口内被回收了约 0.52 GiB。** 00:26Z 清单仍为 1,702 个文件 / 559,176,235 B（另有 1,689 个子目录）；00:32Z 同一路径已 `FileNotFoundError`。这与 8195 `disk-retention-apply` 在飞一致（相关性，不是本 lane 的直接证据）；本 lane 未触碰。
4. **/tmp 的最大可再生块是 28 个 `acp-remote-*` 部署二进制，共 389.0 MiB**，占 /tmp 顶层文件 395.3 MiB 的 98.4%。按 `tmp-build-artifact-retention.py` 的 keep-newest-2 + 24h 规则，当前约有 14 个、193.0 MiB 可先 dry-run；实际会被运行中进程/部署状态保护，以 dry-run 为准。
5. **未发现大块可自动删除的生产数据。** 可再生的只有镜像/临时构建类；`bridge.db.bak-*` 与 WAL 属于需要 owner 决策的项目，报告只标注，不执行。

## 1. 方法与数据来源

本 lane 在隔离 checkout `/work/bridge-disk0803-01a2a03c` 工作，无法在控制面执行 `statvfs`/`du`。因此控制面数据全部来自只读通道：

| 来源 | 用途 | 局限 |
|---|---|---|
| `workspace_list`（codeg MCP，只读） | 目录/文件字节、mtime、存在性 | 只返回直接子项；大小是文件字节，不是磁盘块；不递归求和 |
| `workspace_read` / `workspace_grep` | 读取小 JSON、告警记录 | 不整读大文件 |
| `lane-inbox/supply-watermark-alerts/*.json` | 历史/最新 `df_free` | 是告警器写入的字符串，不是本次实时探测 |
| 隔离 checkout 上的 `disk-growth-attribution.py` | 判据逻辑、快照比较、冒烟 | 冒烟在 disposable 路径；不代表控制面 |

所有时间均为 UTC。`workspace_list` 的顶层合计只含该目录的直接文件，不含子目录内容；因此下文的“至少”都是保守值。

## 2. 观测快照（控制面）

### 2.1 `~/.local/state/bridge` 顶层，00:25Z vs 00:29Z

| 指标 | 00:25Z | 00:29Z | 变化 |
|---|---:|---:|---:|
| 顶层直接文件合计 | 1,504,194,637 B（1.401 GiB） | 1,505,058,058 B（1.402 GiB） | +863,421 B |
| `bridge.db*` 家族合计 | 1,438,960,064 B（1.340 GiB） | 1,439,771,072 B（1.341 GiB） | +811,008 B |
| `bridge.db` | 723,939,328 B | 724,750,336 B | +811,008 B |
| `bridge.db-wal` | 58,784,192 B | 58,784,192 B | 0 |
| `bridge.db-shm` | 131,072 B | 131,072 B | 0 |
| `bridge.db.bak-pre493e724-20261223` | 656,105,472 B | 656,105,472 B | 0 |

注：两次清单间隔约 4 分钟，未精确到秒；速率是量级估计。`bridge.db*` 占顶层文件字节的 95.7% 左右；`.bak` 占该家族的 45.6%。

### 2.2 `~/.local/share/codeg/acp-transcripts`（transcripts-acp）

| 时间 | 观测 | 结果 |
|---|---|---|
| 00:26Z | 顶层清单 | 1,702 个文件，559,176,235 B（0.521 GiB）；1,689 个子目录 |
| 00:32Z | 同一路径再次 `workspace_list` | `FileNotFoundError: No such file or directory` |

子目录在 00:26Z 之后也无法再进入（多次 `workspace_list` 均 FileNotFound）。该路径的消失与 retention 在飞一致，但本 lane 没有执行或观察 retention 的内部动作，因此只记为“路径已不存在”。

### 2.3 `/tmp` 顶层，约 00:38Z

| 项 | 数值 |
|---|---:|
| 顶层文件数 | 1,179 |
| 顶层目录数 | 81 |
| 顶层文件合计 | 414,488,627 B（395.3 MiB） |
| `acp-remote-*` | 28 个，407,916,928 B（389.0 MiB），占 98.4% |
| 其中年龄 >24h 且非 newest-2 | 14 个，202,361,024 B（193.0 MiB） |

`acp-remote-*` 的 mtime 从 2026-12-19 到 2026-12-22；若 keep=2 的 apply 曾运行，不会留下 28 个。未观察到自动 apply 的痕迹（见新问题 3）。

### 2.4 `lane-inbox`

- 顶层：2,859 个 lane 目录；顶层文件总计只有 426 B（目录内容在子目录里）。
- 抽样 6 个 lane 目录（`retention-apply-prod-20261223`、`disk-retention-apply-r2-20261223`、`audit-settle-20261223-0033`、`branch-cleanup-inventory-20261223`、`okx-crawl55-20261223`、`02f552fd`）：每个 1.5-4.2 KB，多为 `.lock`、`.rate.json` 与少量 milestone/done JSON；6 个合计 10,901 B。
- 结论：lane-inbox 的字节量目前很小，增长主要体现为**目录/inode 数量**（2,859 个），不是大文件。递归精确值由 `disk-growth-attribution.py` 在宿主机上测量。

### 2.5 其它已审计类

| 类 | 观测 |
|---|---|
| `archive-index` | 00:30Z 路径下 0 个文件 |
| `session-backups` | 0 个文件 |
| `session-git` | 0 个文件 |
| `bridge-db` | 见 2.1，1.341 GiB |
| Docker 镜像 | **控制面 live 清单 UNKNOWN**：本 lane 无控制面 docker 执行通道；只做了 fixture 分类冒烟（见第 5 节），未猜字节 |

## 3. 增长归因

| 类别 | 观测增量 | 依据 | 判定 |
|---|---:|---|---|
| database（bridge.db 家族） | +811,008 B / 4 min ≈ 0.0113 GiB/h | 两次顶层清单 | 持续、可测；是当前主要稳态增长 |
| transcripts（ACP） | -0.521 GiB（路径消失） | 00:26Z 清单 vs 00:32Z FileNotFound | 已被外部回收；不作为“增长” |
| tmp（/tmp 顶层） | 389.0 MiB 存量，非增量 | 单次清单 | 可再生构建产物为主 |
| inbox | 约 KB 级抽样；2,859 目录 | 抽样 | 目录数增长，字节很小 |
| backups/session-git/archive-index | 0 | 单次清单 | 无增长证据 |
| images | UNKNOWN | 无控制面通道 | 不归因、不猜 |

按 0.0113 GiB/h 外推，bridge.db 家族 24h 约 +0.27 GiB。相对 4.5 GiB 的可用空间，单靠这一项约 16 天耗尽（4.5 / 0.0113 ≈ 398h），但这是线性外推，且未计入其它增长源；不应据此认为“还有 16 天”。

## 4. 可再生 / 低风险清单（仅建议，全部 `executed=false`）

| 项 | 体量 | 依据 | 建议命令（先 dry-run） |
|---|---:|---|---|
| /tmp `acp-remote-*` 旧构建 | 约 193.0 MiB 当前可 dry-run | `tmp-build-artifact-retention.py`：keep newest 2、min age 24h、保护运行中/部署状态 | `python3 deploy/tmp-build-artifact-retention.py --root /tmp` |
| Docker regenerable 镜像（fixture 演示） | 1,069,547,520 B（2 个） | `disk_memory_audit.py` 分类：无 running/stopped 引用、无 rollback/keep 标签 | 无 live 清单，不在本 lane 执行 |
| ACP 转录 | 已由外部回收 0.521 GiB | 路径已不存在 | 不重复处理；由 `transcript-retention.py` 的 owner 决定 |
| `bridge.db.bak-pre493e724-20261223` | 625.7 MiB | `disk-retention.py` 管 bridge.db 的 prune/WAL checkpoint，不管 `.bak` | **不是低风险自动项**；部署验证后由 owner 决定是否保留 |

本 lane 没有执行上述任何删除命令。`retention_review` 输出给的是 dry-run 命令，不是 `rm`。

## 5. 水位告警判据

### 5.1 阈值来源

| 来源 | warn | critical | 备注 |
|---|---:|---:|---|
| `deploy/disk-retention-policy.json` `watermark` | 9.5 GiB | 8.5 GiB | 磁盘保留策略的既有阈值 |
| `disk-growth-attribution.py` 默认回退 | 12 GiB | 8 GiB | 仅当 policy 没有 watermark 时使用；CLI 可覆盖 |
| `supply-watermark-alerts` 实际告警 | 5.0 GiB | — | 本地告警记录里的 `df_free` 阈值 |

脚本现在优先读 policy 的 `watermark.low_below_gib` / `critical_below_gib`；显式 `--disk-warn-gib` / `--disk-critical-gib` 仍可覆盖。

### 5.2 判据表

| 条件 | 结果 |
|---|---|
| free `<= warn` | `warn` |
| free `<= critical` | `critical` |
| 按窗口内 used 增量外推，距 critical `<= 24h` | `alert_required=true` |
| 增长率 `>= 0.5 GiB/h` | `alert_required=true` |
| 窗口 `< 60s` 或时间戳不可信 | 不投影，只报当前水位 |

`--fail-on-alert`：critical 退出 3，其它告警退出 2；否则 0。

### 5.3 用最新控制面记录演算

以 00:16Z 的 `df_free=4.5 GiB`、bridge.db 家族 0.0113 GiB/h 为例：

- 4.5 `<= 9.5` -> warn；4.5 `<= 8.5` -> **critical**（已在 critical 线下）。
- 0.0113 `< 0.5` -> 不触发“增长率”告警。
- 已在 critical 线下 -> 距 critical 的投影为 0h；`alert_required=true` 由水位本身触发。

## 6. 冒烟（模块 / 确切命令 / 结果 / rc）

测试命令（8 例）：

```bash
python3 deploy/test_disk_growth_attribution.py
# Ran 8 tests ... OK
python3 deploy/test_disk_memory_audit.py
# Ran 5 tests ... OK
python3 scripts/validate-lifecycle-registry.py
# GREEN registry=docs/lifecycle-registry.md rows=111 cap=43 dead-code=7 dual-write=15 kill-switch=23 shadow=15 workaround=8
```

### 6.1 增长归因 + 水位冒烟（disposable 路径）

```bash
GIB=$((1024*1024*1024))
SMOKE=$(mktemp -d /tmp/.pi/agent/sessions/tmp/disk-growth-smoke.XXXXXX)
mkdir -p "$SMOKE/data/acp" "$SMOKE/data/inbox/lane-disk"
printf 'base\n' > "$SMOKE/data/acp/session.jsonl"
printf 'base\n' > "$SMOKE/data/inbox/lane-disk/1-milestone.json"
printf '{"watermark":{"low_below_gib":9.5,"critical_below_gib":8.5}}\n' > "$SMOKE/policy.json"
python3 deploy/disk-growth-attribution.py --json --no-images --disk-path "$SMOKE" \
  --policy "$SMOKE/policy.json" \
  --class "transcripts-acp=$SMOKE/data/acp" --class "lane-inbox=$SMOKE/data/inbox" \
  --disk-free-bytes $((10*GIB + GIB/4)) --disk-used-bytes $((10*GIB)) \
  --now 2026-12-23T00:00:00Z --write-snapshot "$SMOKE/base.json" > "$SMOKE/base.out"
truncate -s $((1*GIB)) "$SMOKE/data/acp/growth.bin"
truncate -s $((GIB/4)) "$SMOKE/data/inbox/lane-disk/growth.bin"
python3 deploy/disk-growth-attribution.py --json --no-images --disk-path "$SMOKE" \
  --policy "$SMOKE/policy.json" \
  --class "transcripts-acp=$SMOKE/data/acp" --class "lane-inbox=$SMOKE/data/inbox" \
  --snapshot "$SMOKE/base.json" \
  --disk-free-bytes $((9*GIB)) --disk-used-bytes $((11*GIB + GIB/4)) \
  --now 2026-12-23T01:00:00Z > "$SMOKE/current.out"
echo GROWTH_RC=$?
```

结果（脱敏原文摘要）：

```text
GROWTH_RC=0
window_s=3600
categories=[('transcripts', 1.0, 0.8), ('inbox', 0.25, 0.2)]
watermark level=warn alert_required=True growth_gib_per_hour=1.25 growth_basis=disk-used projected_hours_to_critical=0.4 projected_hours_to_exhaustion=7.2 reasons=free<=9.5GiB,projected-to-critical-within-24h,growth>=0.5GiB/h
retention_review=[('inbox', 'python3 deploy/disk-retention.py', False), ('acp', 'python3 deploy/transcript-retention.py', False)]
```

说明：`truncate` 生成的是稀疏文件，`measure_class` 统计的是逻辑 `st_size`；本冒烟验证的是“测量/归因/判据”链路，不代表真实磁盘占用。

### 6.2 镜像分类冒烟（fixture）

```bash
python3 deploy/disk-growth-attribution.py --json --disk-path "$SMOKE" --policy "$SMOKE/policy.json" \
  --class "tmp-build=$SMOKE/empty" --disk-free-bytes $((20*GIB)) --disk-used-bytes $((10*GIB)) \
  --docker-ps-fixture tests/fixtures/disk-memory-audit/docker_ps.jsonl \
  --docker-images-fixture tests/fixtures/disk-memory-audit/docker_images.jsonl > "$SMOKE/images.out"
echo IMAGES_RC=$?
```

结果：

```text
IMAGES_RC=0
by_classification=[('regenerable', 2, 1069547520), ('rollback', 2, 1680867328), ('running', 2, 1805647872)]
regenerable=[('sha256:gen1111111111', 125829120, 'low', False), ('sha256:gen2222222222', 943718400, 'low', False)]
```

### 6.3 执行环境 `/` 真跑

```bash
python3 deploy/disk-growth-attribution.py --no-images --disk-path / --top-children 2
# status=partial free_gib=105.084 level=ok
```

这是**执行环境**（隔离 checkout 所在的 overlay）的根盘，不是控制面磁盘；不能拿 105 GiB 去反驳控制面 4.5 GiB 的 P0。`status=partial` 是因为 policy 的类根在执行环境里多数不存在，脚本按 UNKNOWN 列出，而不是当 0。

## 7. 登记面清单

| 面 | 内容 | 是否改生产 |
|---|---|---|
| `deploy/disk-growth-attribution.py` | 新只读判据脚本；阈值 policy-first；默认回退 12/8 GiB、24h 投影、0.5 GiB/h、60s 最小窗口 | 否 |
| `deploy/test_disk_growth_attribution.py` | 8 例（含 policy 阈值优先、显式 flag 覆盖、UNKNOWN 非 0、拒绝写入审计根） | 否 |
| `Makefile` | `test-disk-growth-attribution` 目标 | 否 |
| `docs/disk-memory-governance.md` | “增长归因（只读判据）”节与判据表 | 否 |
| `docs/lifecycle-registry.md` | cap `disk-growth-projection-24h-rate-0.5gibh`（source=estimate，Expires 2027-01-04） | 否 |
| `deploy/disk-retention-policy.json` | 只读引用；未改 | 否 |
| retention 启用/配置 | 未改；8195 在飞未触碰 | 否 |

## 8. 新问题

1. **三套水位阈值并存，最低的一套在持续告警。** policy 是 9.5/8.5 GiB，脚本回退是 12/8 GiB，`supply-watermark-alerts` 实际用 5.0 GiB；而 `disk-watermark-alerts` 未出现在 00:30Z 的 lane-inbox 顶层清单里。结果是 5.0 GiB 的 supply 告警在 OPEN/CLOSED 间反复，未观察到 9.5/8.5 governor 告警的对应 lane 记录。建议 owner 统一到 policy 的 watermark，并明确 supply 告警是否只该管 lease supply。
2. **`bridge.db.bak-pre493e724-20261223` 625.7 MiB 无归属、无过期。** `disk-retention.py` 处理 bridge.db 的 prune/WAL checkpoint，不处理 `.bak`。需要部署验证后的 owner 决策与过期规则，不能当可再生自动删。
3. **/tmp 的 `acp-remote-*` 未真正 apply。** 28 个、389.0 MiB，按 keep=2/24h 本应只剩少数；说明它没有以 keep=2 真正 apply 过（或调度未生效）。建议先 dry-run，再接入定期 apply。
4. **`bridge.db-wal` 56.0 MiB 未被 truncate。** policy 的 `wal_checkpoint_mode` 是 TRUNCATE；持续 56 MiB 说明 checkpoint 可能被跳过或 busy。只读观察，需 owner 在 retention 侧确认，勿在本 lane 手工 checkpoint。
5. **lane-inbox 的 inode/目录增长。** 2,859 个 lane 目录、每目录多为 KB 级；字节不是问题，但目录数持续增长。建议 retention owner 考虑空的/已 done 的旧 lane 目录回收。

## 9. 限制

- 控制面 `df`/`statvfs`/`du` 不可用；free 值来自告警记录（最新 00:16Z），不是本次实时探测。
- `workspace_list` 只给直接子项和文件字节，不是磁盘块；目录内容未递归求和。
- 控制面 Docker 镜像清单 UNKNOWN；镜像只在 fixture 上验证分类。
- ACP 转录的消失是存在性观测，未观察 retention 的删除动作本身。
- 所有速率都是短窗口估计，不能替代长期水位记录。
