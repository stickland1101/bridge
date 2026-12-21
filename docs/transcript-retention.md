# ACP 转录保留治理（gzip 压缩 + 过期归档删除候选）

## 背景

控制面磁盘贴触发线（余 ~9.5G）时，转录是主要增长源：实测约 3.3GB，
12h 新增 359MB/185 份，单份最大 23.7MB。转录位于控制面
`~/.local/share/codeg/acp-transcripts/pi-remote/<external_id>.jsonl`。
keeper 靠转录增长判活、结算报告靠转录尾读收尾状态——所以治理必须
保证：**活跃/增长中转录绝不触碰；压缩后判活/结算读尾仍可用**。

工具：`deploy/transcript-retention.py`（纯标准库，无第三方依赖）。
兼容代码在 bridge 二进制侧：

- `internal/dispatch.InspectTranscript`：明文缺失时透明读 `<id>.jsonl.gz`
  （或 path 本身是 .gz），Lines/Turns/尾部 SHA256 与明文逐字节一致，
  收据复用校验不失效；结果带 `Compressed=true`。
- `cmd/acp-remote.findTranscript`：明文 glob 不到时回退 `.jsonl.gz`。
- `cmd/bridge.liveFromTranscripts`：`.jsonl.gz` 永不判活。

## 判活兼容契约（keeper / 结算报告照此读）

文件系统层契约，不依赖工具是否在运行：

- `<id>.jsonl.gz` 存在（无论同名明文在否）= **已结算归档**，不得判活、
  不得按“增长”计量。
- 明文 `<id>.jsonl` 存在且无 .gz = 常规转录，按增长判活、按尾判结算。
- 两者都不存在 = 无转录。

工具提供 `--check <path|.jsonl|.jsonl.gz|裸id>` 输出
`archived|plain|missing`（存在退出 0，missing 退出 1），供外部 keeper
脚本直接调用；Go 侧等价物是 `InspectTranscript(...).Compressed`。

## 规则

只处理 `--root`（默认 `~/.local/share/codeg/acp-transcripts`，
可用 `CODEG_ACP_TRANSCRIPTS` 环境变量覆盖）下一层 `<agent>/*.jsonl*`，
只碰普通文件（symlink 跳过），根必须是已有目录且不能是 `/`/symlink。

| 文件 | 条件 | 动作 |
|---|---|---|
| 明文，mtime 年龄 < 7d | —— | 跳过（`skip-active-recent`） |
| 明文，年龄 ≥7d，尾部最后记录非 `turn_end` 且尾窗（128KiB）无任何 `turn_end` | —— | 跳过（`skip-unsettled`，从未完成一轮） |
| 明文，年龄 ≥7d，尾 `turn_end`；或年龄 ≥30d 且尾窗有 `turn_end`（已完成过轮、静默弃置） | 双判稳定（见下） | **gzip**（需 `--apply`；默认 dry-run 只报 `would-compress`） |
| 明文，同名 `.jsonl.gz` 已存在 | —— | 跳过（`skip-archived-sibling`，疑似会话复活，两边都不动） |
| `.jsonl.gz`，年龄 ≥30d 且无明文兄弟 | 双判稳定 | 删除候选（默认只报 `delete-candidate`；需单独 `--apply-delete` 才真删） |
| `.jsonl.gz`，年龄 <30d | —— | 保留（`keep-archived`） |
| `.jsonl.gz`，明文兄弟存在 | —— | 跳过（复活中，绝不删归档） |

年龄以 **mtime** 计（最后写入时间），不是创建时间。归档 `.gz` 的
mtime 在压缩时被回填为原明文 mtime，所以 30d 删除窗按“转录最后活跃”
（而非压缩日期）计时——刚被压缩的 40d 老明文，下一轮运行即成为
删除候选；这是刻意的，跑题时先看 dry-run 候选清单确认。

**活跃双判**：候选在 settle 窗（默认 1s）前后两次 stat，`size`、
`mtime_ns`、`inode` 任一变化即跳过（`skip-changed-during-settle`），
且复检时年龄仍须达标（mtime 被推后的文件自动落选）。

**压缩原子性**：同目录写 `<id>.jsonl.gz.tmp-<pid>` → 再 stat 源文件
（变了就中止）→ 解压回读校验 size+SHA256 → 拒绝覆盖已存在的 .gz →
`os.replace` 落位并回填 mtime → 再 stat 一次源文件（期间有追加则删
刚生成的归档、保留明文）→ 最后才 unlink 明文。明文从不被直接删除；
30d 以上的明文也是先压缩、下轮才可能作为 .gz 候选删除。

**为什么尾用 `turn_end` 判已结算**：与既有代码一致——收据写入条件
（`internal/dispatch.TryWriteReceipt`）与判活（`liveFromTranscripts`）
都以最后记录 `k/kind == turn_end` 为收尾信号。30d 静默兜底层处理
“完成过轮次、尾部停在 trailing update、此后不再增长”的弃置会话：
30 天零增长不可能仍活跃，但从未完成过任何 turn 的文件（疑似冻结/迁移
中）任何年龄都不碰。

## 模式与配置

- 默认 **dry-run**：只输出逐文件结论与 `summary ...` 行，零写入
  （连临时文件都不建）。
- `--apply`：只做 gzip 压缩（可逆）。删除候选仍只报不删。
- `--apply-delete`：额外真删 ≥30d 的 .gz 候选（不可逆）。压缩与删除
  是两个独立开关，刻意不合并为一个 `--apply` 全自动。
- 保留期：`--compress-after-days` / `--delete-after-days` >
  环境变量 `BRIDGE_TRANSCRIPT_COMPRESS_DAYS` /
  `BRIDGE_TRANSCRIPT_DELETE_DAYS` > 默认 **7 / 30** 天。
- `--settle-seconds`（环境变量 `BRIDGE_TRANSCRIPT_SETTLE_SECONDS`，
  默认 1.0，0 允许）为双判窗口。
- **配置非法不退出、回退默认**：非整数、compress <1、delete≤compress、
  超过 3650 天、settle 负数/超限 → stderr 写
  `config-warning: ... falling back to ...` 并回退该项（compress/delete
  关系非法时成对回退 7/30）。定时器里打错参数的后果是按安全默认跑，
  不是把全量转录压掉或停摆。

输出行前缀稳定可 grep：`would-compress` / `compressed` /
`delete-candidate` / `deleted` / `skip-*` / `keep-archived` /
`summary mode=... reclaimed_estimate=<bytes> ...`。

## 接线（示例，仓库不实际安装）

推荐两阶段：先以 dry-run 跑满一周看候选量与回收估算，再逐个打开
`--apply`（压缩）、最后才考虑 `--apply-delete`。

### systemd timer（用户级，与现有 dash/relay unit 同风格）

`deploy/systemd/bridge-transcript-retention.service` +
`bridge-transcript-retention.timer`（每日 04:20±随机延迟）：
`systemctl --user link deploy/systemd/bridge-transcript-retention.{service,timer} && systemctl --user enable --now bridge-transcript-retention.timer`。
默认 unit 里是 dry-run；确认候选清单无误后给 service 的 `ExecStart`
加 `--apply`，再过一段观察期后加 `--apply-delete`。改参走
`systemctl --user edit bridge-transcript-retention.service` 的
`Environment=` 覆盖（`BRIDGE_TRANSCRIPT_COMPRESS_DAYS` 等）。

### cron（替代方案）

`deploy/cron/bridge-transcript-retention.cron`：每日 04:23 以运行
codeg 的同一用户跑 dry-run 并追加日志。启用方式见文件头注释
（`install` 到 `/etc/cron.d/`），默认不装。

### 部署后回测（keeper 磁盘口径）

1. 部署含本工具的 bridge 版本后先手动跑一次
   `python3 deploy/transcript-retention.py`（dry-run），核对
   `reclaimed_estimate` 与 `df` 悬殊程度。
2. `--apply` 后复跑 dry-run，应见目标文件变 `keep-archived` 或
   `delete-candidate`，且可用 `--check` 抽查
   `archived` 状态；keeper 判活应把这些会话记为已结算而非活跃。
3. `df` 可用量回升量 ≈ 总结的 `reclaimed_estimate`；不符排查
   .gz 兄弟跳过（会话复活）占比。
4. 30d 候选出现后，人工审 `delete-candidate` 清单再开
   `--apply-delete`。

## 回滚与风险

- 压缩可逆：`gzip -dk <id>.jsonl.gz` 恢复明文（`-k` 保留 .gz）。
  Go 侧收据校验在压缩前后等价（透明解压）。
- 真实风险是 **7d 后被复活的会话**：codeg UI 若直接读明文 `<id>.jsonl`
  可能看不到 `.gz` 历史。bridge 自己的读路径已兼容，但 codeg 本体
  不在本仓控制内——因此压缩只在 `--apply` 显式打开后发生，且同名
  .gz 已存在时工具双向停手。若观察到复活率非零，调大
  `BRIDGE_TRANSCRIPT_COMPRESS_DAYS` 即可（非法/过小会被回退保护）。
- 删除不可逆且只作用于 .gz：开 `--apply-delete` 前必须先留存一次
  dry-run 候选清单。
- 本工具不删任何现存明文转录，不碰 `--root` 之外文件；单测全程在
  临时目录。

## 单测

```
python3 deploy/test_transcript_retention.py     # 16 例：活跃不碰/增长双判/
                                                 # 过期压缩/dry-run 零写/
                                                 # 删除双开关/配置回退/check
go test ./internal/dispatch/ ./cmd/acp-remote/ ./cmd/bridge/
```

亦可走 `make test-transcript-retention`。
