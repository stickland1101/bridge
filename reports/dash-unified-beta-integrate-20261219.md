# DASH-UNIFIED-BETA-INTEGRATE-DONE — dash unified recheck 三修语义合入 beta

- 任务分支：`fix/dash-unified-beta-integrate-20261219`
- Marker：`DASH-UNIFIED-BETA-INTEGRATE-DONE`
- 源分支：`fix/dash-unified-recheck-20261219` @ `a1f680e60eeec75d11493859f832aaa40cd22661`
- 目标：`beta` @ `10e13dc45aada5a1ec64e3e854b7bfae65d623bb`（任务开始后查得，已含凭据/keystore 集成）
- 合并提交：`fb6c64bbff189249f712e5758fa60feb94550e3c`
- 结论：源支 4 个提交无文本冲突合入 beta；3 个修复语义（metadata 8 KiB 上限、event kind 大小写、registry 缺失 no_data）全部保留并通过真跑测试/真启动冒烟。另复核并实测确认 `db serve` owner 排他写锁阻塞 `collect-dash` 部署（根因/建议见“新问题”节）。

## 1. Gate0 与隔离环境

- `hostname` = `553cc7e3d152`，不是控制面 `hcss-ecs-47d5`；未在无 `/work` 环境执行。
- 正面核验：`/work` 存在；`/work/bridge` 为 git checkout（`git rev-parse --show-toplevel` = `/work/bridge`），磁盘可用约 106G。
- `git config --list --show-origin`：4 条 `insteadOf` 均指向 `https://code.stickland.top/...`（GitHub/CNB rewrite 齐全），`credential.helper=!cred-git-helper`；未匿名直连 GitHub，未把凭据写入任务书/报告。
- 隔离工作区：`/tmp/lane-dash-unified-beta-integrate-20261219-56657`（独立 worktree，唯一后缀）；未改动共享 `/work/bridge` checkout，未触碰 `main`/crawl 目标。
- 冒烟目录：`/tmp/lane-dash-unified-beta-integrate-20261219-smoke-56657`（独立临时 DB/fixture/二进制）。

## 2. ls-remote、祖先与独有提交核验

合前 `git ls-remote origin`（聚焦 refs）：

```text
10e13dc45aada5a1ec64e3e854b7bfae65d623bb	refs/heads/beta
a1f680e60eeec75d11493859f832aaa40cd22661	refs/heads/fix/dash-unified-recheck-20261219
7d80b3e09d0cbaac732ce4af0a2f5d51ea41911a	refs/heads/main
```

- `merge-base(origin/beta, origin/fix/dash-unified-recheck-20261219)` = `02131b5ae31a7be631fc058308fc516b7fe23599`。
- `git merge-base --is-ancestor a1f680e origin/beta` → `rc=1`（尚未合入）；`02131b5` 同时为两支祖先（`rc=0`）。
- 源支独有 4 提交：
  - `f276624` fix(dashcollect): bound embedded session metadata to the importer cap
  - `5613346` fix(dash): keep canonical session event kind for the live registry
  - `cbfc6b4` fix(dash): report no_data when the session registry is unavailable
  - `a1f680e` docs(report): settle DASH-UNIFIED-RECHECK-DONE
- beta 独有 29 提交（期间由 `81c4031/7c64fde` 前进到 `10e13dc`，含 cred-secrets 与 laneq 集成）；按任务要求针对最新 `10e13dc` 合入。
- 源支改动路径与 beta 独有改动路径交集为空（`comm -12` 输出为空），`git merge --no-ff` 自动合并成功，无冲突、无需强覆盖。

## 3. 合并语义与 3 个 bug 保留

合并后保留源支完整 4 提交历史，代码 diff 相对 `10e13dc` 为 7 文件 +337/-3：

1. `internal/dashcollect/collect.go`：`sessionMetadataJSON` 将嵌入 `sessions.metadata_json` 的事件按 8 KiB 预算截取最新可容纳事件，并有二次裁剪/有界摘要兜底，避免长会话导致整轮采集失败。
2. `internal/dash/unified_sources.go`：`sessionEventFromRow` 对规范 kind 做 `strings.ToUpper(kind)`，`END` 等终态被 `sessionlog` 状态机识别，不再把已结束会话算 live。
3. `internal/dash/overview.go`：registry 不可用且无在线卡片时，即使 provider-status 新鲜也把该池标为 `no_data` 并带原因、不伪造年龄，不把 0 当可信观测值。
4. 新增对应回归用例与源支复核报告 `reports/dash-unified-recheck-20261219.md`。

## 4. 合并前核验与合并后测试

合并前在 `origin/beta@10e13dc` 实跑受影响包基线，全 PASS：

```text
$ go test ./internal/dash ./internal/dashcollect ./internal/bridgedb -count=1
ok  github.com/stickland1101/bridge/internal/dash          12.878s
ok  github.com/stickland1101/bridge/internal/dashcollect    0.529s
ok  github.com/stickland1101/bridge/internal/bridgedb       3.082s
pretest_rc=0
```

合并后在最终合并树实跑构建与相关包测试（`go build ./...` + `-count=1`），全 PASS：

```text
$ go build ./...
build_rc=0

$ go test ./internal/dash ./internal/dashcollect ./internal/bridgedb ./internal/providerstatus ./internal/sessionlog ./internal/fslock ./internal/stateowner ./cmd/bridge -count=1
ok  github.com/stickland1101/bridge/internal/dash          16.679s
ok  github.com/stickland1101/bridge/internal/dashcollect    0.448s
ok  github.com/stickland1101/bridge/internal/bridgedb       2.589s
ok  github.com/stickland1101/bridge/internal/providerstatus 0.496s
ok  github.com/stickland1101/bridge/internal/sessionlog     0.117s
ok  github.com/stickland1101/bridge/internal/fslock         0.046s
ok  github.com/stickland1101/bridge/internal/stateowner     0.367s
ok  github.com/stickland1101/bridge/cmd/bridge             39.163s
test_rc=0
```

## 5. 真启动冒烟（命令 + 结果原文脱敏）

模块：`dashcollect` 采集 CLI、`bridgedb` 落库、`dash` 真进程 + `GET /api/state`、`db serve` 写锁冲突复现。全部使用临时目录/临时 DB/回环端口。

### 5.1 fixture 与 collect-dash 真跑

fixture：3 backend、3 lease（`leases.json` 2 + colab 租约 1）、2 session（`s-long` START+300 HEARTBEAT 共 301 事件；`s-short` START+END 共 2 事件，已结束）、合计 303 events；另写 colab/kaggle provider-status 各 1 份。

```text
$ /tmp/lane-dash-unified-beta-integrate-20261219-smoke-56657/bridge db collect-dash -once -json \
  -db /tmp/lane-dash-unified-beta-integrate-20261219-smoke-56657/fixture/run.db \
  -backends .../fixture/backends.json -leases .../fixture/leases.json \
  -colab-lease .../fixture/colab-lease.json -kaggle-lease .../fixture/kaggle-lease.json \
  -modelscope-lease .../fixture/modelscope-lease.json -sessions .../fixture/sessions.jsonl
collect_rc=0
```

结果原文（节选关键字段；完整 JSON 在临时目录 `fixture/collect.json`）：

```json
{
  "ok": true,
  "target": "/tmp/lane-dash-unified-beta-integrate-20261219-smoke-56657/fixture/run.db",
  "observed_at_ms": 1797624900848,
  "components": {"present": true, "rows": 3, "observation": {"source": "components", "revision": 1, "row_count": 3}},
  "leases": {"present": true, "rows": 3, "observation": {"source": "leases", "revision": 1, "row_count": 3}},
  "sessions": {"present": true, "rows": 2, "observation": {"source": "sessions", "revision": 1, "row_count": 2}},
  "events": {"present": true, "rows": 303, "observation": {"source": "events", "revision": 1, "row_count": 303}},
  "skipped": []
}
```

落库核对原文：

```text
counts {'backends': 3, 'leases': 3, 'sessions': 2, 'events': 303, 'source_observations': 4}
long_metadata_bytes 7888 has_events True
sessions_rows [('s-long', 'active', 7888), ('s-short', 'ended', 449)]
```

证明 #1：300 HEARTBEAT 长会话 metadata 被压到 7888 B（<8192 B）且保留事件摘要，collect 返回 `ok=true`，事件/会话行数完整。

### 5.2 dash 真启动 + `/api/state` 探活

脚本 `/tmp/lane-dash-unified-beta-integrate-20261219-smoke-56657/run_dash_smoke.sh` 使用真实二进制 `bridge dash -listen 127.0.0.1:<port> -interval 1 ... -provider-status-dir .../fixture/provider-status -legacy-sqlite-reads`，环境 `HOME=<隔离目录> BRIDGE_DB=.../fixture/run.db BRIDGE_DB_READ=components,leases,sessions,events`，随后真实 `curl GET /api/state`：

```text
$ /tmp/lane-dash-unified-beta-integrate-20261219-smoke-56657/run_dash_smoke.sh
case=normal http=200 state_bytes=33293
rev 1 overview_sessions 1 overview_status ok overview_incomplete False overview_error None
colab {'sessions': 1, 'sessions_status': 'ok', 'sessions_age_s': 111, 'sessions_error': None, 'incomplete': False, 'incomplete_note': None, 'online': 1, 'active': 0}
kaggle {'sessions': 0, 'sessions_status': 'ok', 'sessions_age_s': 111, 'sessions_error': None, 'incomplete': False, 'incomplete_note': None, 'online': 1, 'active': 0}
data_sources {'components': {'status': 'ok', 'observed': True, 'age_s': 111, 'detail': 'rows=3'}, 'leases': {'status': 'ok', 'observed': True, 'age_s': 111, 'detail': 'rows=3'}, 'sessions': {'status': 'ok', 'observed': True, 'age_s': 111, 'detail': 'rows=2'}, 'events': {'status': 'ok', 'observed': True, 'age_s': 111, 'detail': 'rows=303'}}
session_registry {'known': True, 'live': 1, 'live_by_pool': {'colab': 1, 'device': 0, 'kaggle': 0, 'local': 0}, 'age_s': 111}
case=missing http=200 state_bytes=21388
rev 1 overview_sessions 0 overview_status no_data overview_incomplete True overview_error live session registry 不可用且 Colab 无在线卡片，会话数未知
colab {'sessions': 0, 'sessions_status': 'no_data', 'sessions_age_s': None, 'sessions_error': 'live session registry 不可用且 Colab 无在线卡片，会话数未知', 'incomplete': True, 'incomplete_note': '会话数据源不可用（session data source unavailable）：live session registry 不可用且 Colab 无在线卡片，会话数未知', 'online': 0, 'active': 0}
kaggle {'sessions': 0, 'sessions_status': 'no_data', 'sessions_age_s': None, 'sessions_error': 'live session registry 不可用且 Kaggle 无在线卡片，会话数未知', 'incomplete': True, 'incomplete_note': '会话数据源不可用（session data source unavailable）：live session registry 不可用且 Kaggle 无在线卡片，会话数未知', 'online': 0, 'active': 0}
data_sources {'components': {'status': 'no_data', 'observed': False, 'detail': '未观测'}, 'leases': {'status': 'no_data', 'observed': False, 'detail': '未观测'}, 'sessions': {'status': 'no_data', 'observed': False, 'detail': '未观测'}, 'events': {'status': 'no_data', 'observed': False, 'detail': '未观测'}}
session_registry {}
```

证明 #2/#3：正常态 `s-long`（colab）计 live=1，`s-short`（kaggle 已 END）计 0，未把已结束会话算活；provider-status 的 active（colab=2/kaggle=1）没有混加进会话数；缺 DB 的 `missing` case 返回 HTTP 200 且 `overview_status=no_data`、`incomplete=true`、各池带明确 error，不再呈现可信 0/ok；两次 `events_err` 均为空。

### 5.3 owner 写锁阻塞实测复现

```text
$ bridge db serve -db /tmp/lane-dash-unified-beta-integrate-20261219-smoke-56657/lock.db \
  -socket /tmp/lane-dash-unified-beta-integrate-20261219-smoke-56657/owner-sock/owner.sock &
$ ls -l .../owner-sock/owner.sock .../lock.db.writer.lock
-rw------- 1 root root 0 .../lock.db.writer.lock
srw------- 1 root root 0 .../owner-sock/owner.sock
$ bridge db collect-dash -once -json -db .../lock.db ...（同一 fixture）
collect_under_owner_rc=1
{"error": "collect-dash/open: bridgedb: /tmp/lane-dash-unified-beta-integrate-20261219-smoke-56657/lock.db: sqlite writer ownership conflict", "ok": false}
```

## 6. 新问题（部署阻塞，未在本合入中改动）

**[阻塞] `db serve` owner 排他写锁与 `collect-dash` 共享写锁冲突，统一 DB 采集无法与 owner 同时运行。**

- 根因（代码定位）：
  - `internal/stateowner/owner.go` `Serve` 强制 `opts.ExclusiveWriter = true`；`bridgedb.Open` 调 `fslock.SQLiteWriter(abs, true)`，在 `<canonical-db>.writer.lock` 上取 `flock(LOCK_EX)`。
  - `internal/dashcollect/collect.go` `CollectOnce` 直接 `bridgedb.Open(ctx, Options{Path: opts.DBPath, Role: opts.Role})`，未设 `ExclusiveWriter`，故 `SQLiteWriter` 取 `flock(LOCK_SH)`；owner 存活时 `LOCK_SH` 被 `LOCK_EX` 阻塞，返回 `fslock.ErrSQLiteWriterBusy`（`sqlite writer ownership conflict`）。
  - `cmd/bridge/db_dash_collect.go` 还在 `BRIDGE_DB_MODE=service` 下直接退出（phase 1 未实现 service 写路径），因此不能靠切 service 模式绕过。
- 影响：按当前代码，先启动 `bridge db serve` 后 `bridge db collect-dash -once` 必失败（本次实测 rc=1 原文见 5.3）；两者不能同时部署为“owner 单写者 + 采集器直写”。这是部署模型缺口，不是本次 3 个修复的回归。
- 建议：
  1. 由 owner 进程内调度/执行采集写入（把 `dashcollect.CollectOnce` 的落库段纳入 owner 的串行写事务），保持唯一写者。
  2. 或在 owner Unix socket 上提供受控的 typed 采集写入接口（仅允许 components/leases/sessions/events 快照输入），`collect-dash` 通过 socket 提交，禁止直开 SQLite 写连接。
  3. 不要以删除 `.writer.lock`、放宽共享锁或 force 并发直写规避；未修好写锁模型前不应在生产启用 `collect-dash` 与 `db serve` 并行部署。
- 另：统一 DB 读侧仍需 `-legacy-sqlite-reads` 或 socket/owner 读路径才被动安全（源支报告已列），属于同一单写者/被动读部署收口项。

## 7. 推送与源支删除

- 合并代码提交 `fb6c64b` 已推送自己的分支与 `beta`（均为普通 fast-forward，未 force、未推 `main`/crawl）：
  - `fix/dash-unified-beta-integrate-20261219` → `fb6c64bbff189249f712e5758fa60feb94550e3c`
  - `beta` → `fb6c64bbff189249f712e5758fa60feb94550e3c`
  - 推送后 `ls-remote` 复核两者一致。
- 源支删除尝试（单次，不重试）：
  - 命令：`git push origin --delete fix/dash-unified-recheck-20261219`
  - 结果：`delete_rc=0`，输出 `- [deleted] fix/dash-unified-recheck-20261219`（**未出现 403**）。
  - 复核：`git ls-remote origin refs/heads/fix/dash-unified-recheck-20261219` 无返回；`beta` 仍指向 `fb6c64b`。
- 本报告作为 docs-only 追加提交再次 fast-forward 推送到集成分支与 `beta`；最终 tip 以末次 `ls-remote`/lane_notify done 摘要为准。

DASH-UNIFIED-BETA-INTEGRATE-DONE
