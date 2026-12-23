# STORAGE-SNAPSHOT-ZSTD-R2-DONE

- lane: `lane-storage-snapshot-zstd-r2-20261223`
- 分支: `fix/storage-snapshot-zstd-r2-20261223`
- marker: `STORAGE-SNAPSHOT-ZSTD-R2-DONE`
- 基线: `origin/beta` @ `b77c10c901bb472b61c5e870a2e4dfaee8ce73c5`
- 隔离 worktree（会话迁移后重建）:
  `/tmp/lane-storage-snapshot-zstd-r2-20261223-ac8b6fc5/repo`
- 约束: 只推本分支；未合/未直推 `main`/`beta`；未部署生产。

## Gate0 / 绑定

- `/work` 存在且 `workdir=/work/bridge` 绑定 bridge；`/work/bridge` 为 shallow 仓库，
  因此按任务书改用会话专属 `/tmp` 子目录做双 URL 隔离 clone，不 BLOCKED。
- hostname 为沙箱容器名 `09a68f0adb5b`，不是控制面 `hcss-ecs-47d5`；沿用仓内既有报告
  （`reports/session-backups-retention-20261218.md`）的修正版 Gate0：`/work` 绑定存在即
  继续，不据此早退，也未写生产。
- `.git/config`：`remote.origin.url=https://github.com/stickland1101/bridge.git`（fetch 直连），
  `pushurl=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
  （broker 保 ref_allow）。本容器全局 `insteadOf` 只改写 `git@github.com:` / cnb，
  不改写 `https://github.com/...`；未把 broker 写成 origin fetch URL。
- 首步 `git ls-remote --heads origin beta` 曾返回 `8fb8562f...`，随后 fetch 到
  `b77c10c9...`（beta 期间被并发合并推进），本分支以 `b77c10c9` 为基线。
- 分支头自核（clone 时）：
  `0181f9f97eea3e82f501f4b74680683e01d27f31 refs/heads/fix/storage-snapshot-zstd-r2-20261223`。

## 变更

| 文件 | 行数 | 内容 |
| --- | --- | --- |
| `deploy/session-backups-archive.py` | +1173 | 新增：zstd 内容寻址增量归档、restore/verify、gc retention 出口、flock |
| `deploy/test_session_backups_archive.py` | +394 | 新增：17 例 fail-first/边界/并发/接线测试 |
| `deploy/session-backups-retention.py` | +96/-6 | 归档后再删、失败保留、`--archive-*`、汇总字段 |
| `scripts/verify-session-backups-zstd.sh` | +90 | 新增：fail-first 验收 + 真备份/恢复校验轮 |
| `docs/session-backups-archive.md` | +105 | 新增：布局/增量/恢复/retention 出口/退出码 |
| `docs/session-backups-retention.md` | +5 | 交叉引用 |
| `docs/lifecycle-registry.md` | +1 | 新增 retention cap 行 |
| `Makefile` | +7/-1 | `test-session-backups-archive` |

设计要点：每个普通文件按 sha256 存一个 zstd blob（跨快照复用，即增量）；每快照一个
manifest（相对路径/类型/mode/mtime/size/sha256/blob）；restore 逐 blob 校验 size+sha256；
gc 先按 count/age/bytes 过期 manifest，再删无引用 blob，最新 manifest 永保护；archive 与
gc apply 用 `<archive-root>/.lock` 排它 flock。

## 验收（先红后绿）

FAIL-FIRST 红（实现前，同一测试脚本）：

```
$ python3 deploy/test_session_backups_archive.py
ERROR: setUpClass (...)
FileNotFoundError: module missing: .../deploy/session-backups-archive.py
Ran 0 tests ... FAILED (errors=1)
rc=1
```

转绿（zstd 帧/无 gzip/体积小于 gzip-6/增量复用/恢复/gc/坏包/穿越/逃生/接线）：

```
$ python3 deploy/test_session_backups_archive.py
Ran 17 tests ... OK
$ python3 -S deploy/test_session_backups_archive.py      # 无 site-packages => ctypes libzstd 后端
Ran 17 tests ... OK
$ make test-session-backups-archive
Ran 17 tests ... OK
```

PASS_TO_PASS（未弄断）：

```
$ python3 deploy/test_session_backups_retention.py      -> Ran 12 tests OK
$ python3 deploy/test_session_archive_retention.py      -> Ran 5 tests OK
$ python3 deploy/test_transcript_retention.py           -> rc=0
$ python3 deploy/test_disk_watermark_governor.py        -> rc=0
$ python3 deploy/test_disk_retention.py                 -> Ran 23 tests OK
$ python3 deploy/test_disk_retention_apply_gate.py      -> OK
$ python3 deploy/test_disk_retention_apply_r2.py        -> OK
$ python3 deploy/test_disk_retention_enable_r2.py       -> OK
$ python3 deploy/test_disk_retention_wiring.py          -> OK
$ python3 deploy/test_retention_apply_prod.py           -> OK
$ python3 deploy/test_session_git_prune_acceptance.py   -> OK
$ python3 scripts/validate-lifecycle-registry.py
GREEN registry=docs/lifecycle-registry.md rows=118 cap=45 ...
```

整树 build/vet/test：

```
$ go build ./...        -> rc=0
$ go vet ./...          -> rc=0
$ go test -p 1 ./...    -> rc=0（96 个包 ok，无 FAIL）
```

注：默认并行度下 `go test ./...` 曾在 `cmd/acp-remote` 的
`TestDispatchWaitsForSessionCwdBeforeRepoBinding/folder91-colab` 一次失败
（`gate did not capture session cwd` + `spawn_budget_exhausted`）。该包与本分支改动无关
（本分支只改 Python/docs/Makefile）；单测隔离复跑 0.7s 通过，`-p 1` 全树复跑全绿，
判定为容器资源/并行度 flake，非本分支回归。

## 冒烟（真调用，不是单测/编译）

`bash scripts/verify-session-backups-zstd.sh`：真起 CLI `archive`，再删源快照，真起
`restore`，最后逐文件 sha256 对比；不是 mock。

```
PASS: archive command rc=0
PASS: zstd frames=3 zstd_bytes=8031 gzip6_bytes=14580
PASS: backup/restore checksum round rc=0
PASS: gc dry-run zero-write rc=0
ALL PASS (verify-session-backups-zstd)
rc=0
```

本机没有生产 `~/.local/state/colab-lab/session-backups` 根，所以"真跑一轮"用真实 CLI +
真实文件树在临时目录完成，未触碰生产数据。

## 登记面清单

- registry：`docs/lifecycle-registry.md` 新增
  `retention-session-backups-archive-30-90d-10gib | cap | retention | ... |
  deploy/session-backups-archive.py:62-64 source=estimate |
  archive gc summary blobs_deleted/blob_bytes_deleted/blob_bytes_remaining`；
  `scripts/validate-lifecycle-registry.py` GREEN rows=118。
- env（新增 3 个，均有默认/逃生语义）：
  - `BRIDGE_SESSION_BACKUPS_ARCHIVE_ROOT`（archive 根；CLI `--archive-root` 覆盖）
  - `BRIDGE_SESSION_BACKUPS_ARCHIVE_LEVEL`（zstd 1-19，默认 10）
  - `BRIDGE_SESSION_BACKUPS_ARCHIVE_DISABLED`（`1/true/yes/on` 零写逃生）
  集成侧复用既有 `BRIDGE_SESSION_BACKUPS_*` 与 CLI `--archive-max-*`，未新增其他 env。
- schema（新增 3 个，均带版本）：
  - `bridge-session-backups-archive/v1`（store id，写入 manifest/index 的 `store_schema`）
  - `bridge-session-backups-archive-manifest/v1`（每快照 manifest）
  - `bridge-session-backups-archive-index/v1`（`index.jsonl` 追加审计行）
  未改任何既有 schema；未改 Go DB schema。

## 冲突面（在飞支文件重叠）

- `docs/lifecycle-registry.md` 与 `feat/branch-delete-gate-r2-20261223` 重叠：双方都只追加
  表格行。合并时按 union 保留双方行，并重跑 `validate-lifecycle-registry.py`。
- 其余在飞支（`feat/dynamic-routing-cutover`、`fix/tunnel-tool-truncate-r2`、
  `fix/token-missing-helper-r2`）不碰本分支文件；`fix/storage-dockerfile-layers-20261223`
  相对 beta 已为空 diff（已合入），无冲突。
- `Makefile` / `deploy/session-backups-retention.py`：检查过的在飞支均未改，无重叠。

## 资源清单与生命周期

| 资源 | 生命周期 |
| --- | --- |
| `<root>/YYYYMMDD-HHMMSS/` 快照 | writer 创建 → retention 选中 → archive 成功 → 删除原目录 |
| `blobs/<sha[:2]>/<sha>.zst` | 首次内容写入并解压校验 → 被多个 manifest 引用 → gc 无引用后删除 |
| `snapshots/<name>.json` | 原子写入 → restore/verify 读取 → gc count/age/bytes 过期 |
| `index.jsonl` | archive/gc 追加审计行（fsync），不参与删除 |
| `.lock` | archive/gc apply 排它 flock；restore/verify 在存在时共享 |

## 边界逐项

| 场景 | 覆盖 | 证据/理由 |
| --- | --- | --- |
| 不存在 | 覆盖 | 缺失 archive 根：gc dry-run/apply 均 no-op 且不创建根；缺失 manifest：restore 明确报错 rc3 |
| 空 | 覆盖 | 空 archive 根冷启 no-op rc0；空快照目录可归档为 0 文件 manifest |
| 旧版 | 覆盖（拒绝） | 只认 `.../v1` schema；旧 gzip/未知 manifest 不被猜测读取，restore/verify 明确失败；无自动迁移（避免误读） |
| 半完成 | 覆盖 | blob 先原子落盘、manifest 最后原子写；manifest 缺失时快照保留，孤儿 blob 由 gc 回收 |
| 坏 | 覆盖 | 坏 blob：restore 抛错、verify rc3；坏 manifest：gc apply 拒绝且不删任何东西；篡改 manifest 路径穿越被拒 |
| 权限错 | 覆盖/受限 | 以文件冒充 archive 根、不可写根等 OSError 均 fail-closed，快照保留；容器内是 root，chmod 式权限故障不具代表性，故用路径类型/注入错误覆盖 |
| 盘满 | 覆盖（注入） | patch `zstd_compress` 抛 `OSError(ENOSPC)`：无 manifest、无 blob 残留、源快照完整；`_atomic_write` 异常时清 tmp |
| 并发启动 | 覆盖 | 3 进程同快照并发 archive（flock 串行）全部 rc0，verify 0 error，restore 与源树一致；archive 与 gc apply 互斥，避免删掉刚引用的 blob |

## 冷启 canary

适用：空目录真起。`test_cold_start_empty_or_missing_root_is_noop` 先对不存在的根跑
`gc --apply`（断言根仍不存在，零写），再建空根跑 `gc --apply`（manifests=0 deleted=0），
并 `ls` rc0。

## 磁盘守卫

`df -h /work /tmp`：overlay 108G，已用 2.5G，可用 106G。临时 fixture 均在
`/tmp/...` 并在测试/脚本结束清理；无 deleted_open 大文件，未新增常驻数据。

## 新问题

- 非阻塞 flake（既有测试，非本分支引入）：默认并行度下
  `cmd/acp-remote TestDispatchWaitsForSessionCwdBeforeRepoBinding/folder91-colab` 偶发
  `spawn_budget_exhausted`；隔离复跑与 `-p 1` 全树复跑均通过。已在验收节如实记录。
- 会话迁移导致上一轮 `/tmp` worktree 丢失；已从已推送分支 `0181f9f9` 重新隔离 clone 续跑，
  未重做已完成工作。本报告为迁移后补写的最终结算。
