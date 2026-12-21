# 转录归档：bridge transcript archive

`bridge transcript archive` 是二进制内建的 ACP 转录归档入口（替代/补充
`deploy/transcript-retention.py` 与 `deploy/session-archive-retention.py` 的运维侧接线）。

## 用法

```
bridge transcript archive [-root DIR] [-index PATH] [-status PATH] \
  [-archive-after 72h] [-settle 1s] [-limit N] [-apply] [-dry-run] [-json]
```

- 默认 **dry-run**：只打印 `would-archive ...` 与 `summary ...`，不压缩、不写索引；
  仍会写最近运行状态 JSON（很小的状态文件，便于监控）。
- `-apply` 显式开启压缩。`-apply` 与显式 `-dry-run` 同时给出会报错退出 2。
- `-root` 默认 `CODEG_ACP_TRANSCRIPTS`，否则 `~/.local/share/codeg/acp-transcripts`。
- `-archive-after` 默认 `72h`（3 天，按 mtime）。
- `-index` 默认 `$BRIDGE_STATE_DIR/transcript-archive-index.jsonl`（未设时
  `~/.local/state/bridge/transcript-archive-index.jsonl`）。
- `-status` 默认同目录 `transcript-archive-status.json`。
- `-limit N` 用于小批验证；`-json` 让 stdout 只输出状态 JSON。

## 判据与安全契约

只处理 `-root` 下普通文件（symlink 跳过）、后缀 `.jsonl`、且：

1. mtime 年龄 **严格大于** `-archive-after`；
2. 没有同名 `.jsonl.gz` 兄弟（有则视为已归档/会话复活，两边都不动）；
3. 尾部窗口（128 KiB）最后一条可解析非空记录的 `kind`/`k` 必须是
   `turn_end`。尾行半截、不可解析、最后记录不是 `turn_end` 一律视为在飞并跳过；
4. apply 前对所有候选做一次 settle 双判（默认 1s）：inode/size/mtime_ns
   任一变化即跳过；压缩前后、unlink 前再各判一次。

压缩是原子的：同目录临时文件 → gzip → 解压回读校验 **size + sha256**
（与刚读到的明文一致）→ `link` 到 `<id>.jsonl.gz`（绝不覆盖已有归档）→
回填原 mtime → 写索引并 fsync → 最后才 unlink 明文。任何一步失败都保留明文。

归档布局保持同目录 `<id>.jsonl.gz`，因此 `internal/dispatch` 的透明读取、
收据复用和 keeper 的“`.jsonl.gz` = 已结算归档，永不判活”契约不变。
索引按 mtime UTC 日期分天记录（`day` 字段），每行含原始/归档路径、
bytes in/out、sha256、mtime、age、agent/id、last_kind。

## 控制面 cron

`deploy/cron/bridge-transcript-archive.cron` 交付了一行（默认不安装）：

```
23 4 * * * collin /usr/local/bin/bridge transcript archive -root /home/collin/.local/share/codeg/acp-transcripts -apply >> /home/collin/.local/state/bridge/transcript-archive.log 2>&1
```

首次启用前先手工 dry-run 审清单；运行用户须与写转录的 codeg 用户一致。

## 小批验证 codeg 旧会话

UNKNOWN 不允许报 PASS：无法解压、索引缺失、命令没跑成功都只能记 FAIL/UNKNOWN。

1. 记录磁盘与状态基线：
   `df -h /`；`cat ~/.local/state/bridge/transcript-archive-status.json`（无则 UNKNOWN）。
2. 只选 5 个候选 dry-run：
   `bridge transcript archive -limit 5`
   核对 5 行 `would-archive` 的 `last_kind=turn_end`，以及状态 JSON 的
   `mode=dry-run`、`candidates=5`（少于 5 说明候选不足，不是 PASS）。
3. 同 5 个真跑：
   `bridge transcript archive -limit 5 -apply`
   要求 rc=0 且 5 行 `archived ... ratio=... sha256=...`。
4. 逐一校验索引里的归档：
   `tail -n 5 ~/.local/state/bridge/transcript-archive-index.jsonl`
   对每行取 `archive_path`/`sha256`/`bytes_in`：
   `gzip -dc <archive_path> | sha256sum`
   与索引 sha256 相等才算 PASS；不等记 FAIL；归档不存在/无法解压记 UNKNOWN。
5. 复跑 dry-run，确认这 5 个不再出现在 `would-archive`；`df -h /` 记录回收量。
