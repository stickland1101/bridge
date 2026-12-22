# Dash DB cutover canary 三项证据路径复核（DASH-CUTOVER-VERIFY-DONE）

- Date (UTC): 2026-12-22
- Branch: `fix/dash-cutover-verify-20261223`
- Isolated clone: `/work/bridge-dashverify-5870c1a4`
- Base: `3bd590391c915aeb1c5c6e8e619f94ed0a4bae83` (`main`, `Merge pull request #66 from stickland1101/beta`)
- Marker: `DASH-CUTOVER-VERIFY-DONE`
- Evidence base (session `/tmp`): `/tmp/dash-cutover-verify-5870c1a4`
- Scope: 只做证据盘点/只读查询/隔离冒烟，不改产品代码；缺项给最小接线子路规格与先失败验收草稿。
- 结论口径：`dash_snapshots` 真实行增长此前已确认且本路隔离冷启动再次 PASS；`applied` 标记、shadow diff 持久对账、生产 timer/cron 实况仍按 **UNKNOWN**，不标 PLAN、不把代码/单测/隔离冒烟等同于生产 PASS。

## Gate0 与隔离

| 项 | 结果 | rc |
|---|---|---|
| Lease host | hostname `1bec8bc3dd96`（仅记录，不当作沙箱证明） | 0 |
| `/work/bridge` | git work tree，`main` = `3bd5903` | 0 |
| Remote + insteadOf | origin fetch/push 经 `insteadOf` 重写到 `code.stickland.top` capability broker；未匿名直连 GitHub，无凭据输出 | 0 |
| Disk | `df -h /work /tmp`：107G available（overlay 107G，2% used） | 0 |
| Isolated clone | `git clone --depth=1 --filter=blob:none --branch main --single-branch https://github.com/stickland1101/bridge.git /work/bridge-dashverify-5870c1a4`，随后 `git checkout -b fix/dash-cutover-verify-20261223` | 0 |

未使用共享 `/work/bridge` 做写入/测试；所有中间产物在 `/tmp/dash-cutover-verify-5870c1a4`。

## 三项证据路径盘点

### 1) `applied` marker writer/reader — **UNKNOWN（缺持久 writer/reader）**

已有代码/读取面：

- `internal/dash/db_read_shadow.go:18,74-88,219`：报告固定 `Applied: false`，shadow 明确 observe-only。
- `internal/dash/db_read_shadow.go:455-497`：stderr 摘要固定输出 `applied=false`，相同行 1 分钟内节流。
- `internal/dash/dash.go:287-289,841-843`：`DBReadShadow` 挂到 `/api/state` 的 `db_read_shadow` 字段并调用节流日志。
- `internal/dash/db_read_enable.go:14-47`：切流状态由 `DashDBReadCutoverStatus` 从显式 flag/env + UTC 日期解析（`default_off` / `shadow_window_until_2026-12-28` / `rollback_disabled` / `enabled`），回滚优先。
- `internal/dash/unified_sources.go:70-88`：四个 dash 读域由该切流开关显式启用；裸 `-bridge-db` 不静默切读。
- `scripts/dash-db-read-cutover-status.sh`：状态 CLI（不是持久 marker 读写器）。

真实命令与 rc：

```sh
bash scripts/dash-db-read-cutover-status.sh
# state=default_off date=2026-12-22 enable=0 disabled=0   rc=0

BRIDGE_DASH_DB_READ_ENABLE=1 DASH_DB_READ_NOW_DATE=2026-12-22 \
  bash scripts/dash-db-read-cutover-status.sh
# state=shadow_window_until_2026-12-28 date=2026-12-22 enable=1 disabled=0   rc=0

BRIDGE_DASH_DB_READ_ENABLE=1 DASH_DB_READ_NOW_DATE=2026-12-28 \
  bash scripts/dash-db-read-cutover-status.sh --require-enabled
# state=enabled date=2026-12-28 ...   rc=0

BRIDGE_DASH_DB_READ_ENABLE=1 BRIDGE_DASH_DB_READ_DISABLED=1 \
  DASH_DB_READ_NOW_DATE=2026-12-28 bash scripts/dash-db-read-cutover-status.sh
# state=rollback_disabled date=2026-12-28 enable=1 disabled=1   rc=0
```

真实 dash 进程读取（隔离 fixture，见「冒烟」）：

```text
GET /api/state?full=1  rc=0
db_read_shadow_present=True
applied=False read_only=True status=diff
pools=[('colab','diff'),('kaggle','UNKNOWN'),('local','UNKNOWN')]
freshness_status=ok
stderr: dash: db-read-shadow applied=false status=diff ...
```

缺口证据：

- 在 smoke DB `sqlite_master` 真实查询：`marker_like=[]`（无 marker/applied/cutover/shadow 表）；真实 dash 运行后 `$BASE/dashstate`/`$HOME` 无任何 marker 文件落地。
- `applied` 目前只是**即时报告字段 + stderr 日志**：没有可写/可读的持久 marker，没有把“实际启用时刻/来源/commit/reason”记下来的 writer，也没有读取并校验 marker 的 reader/命令。
- 因此 `applied` 证据不能从当前仓库或 lease 内判定为已发生；生产 `applied` 仍为 **UNKNOWN**（不是 PASS，不标 PLAN）。

最小接线子路规格（建议独立小支）：

1. 新增小模块（或置于 `db_read_enable.go`）：marker 路径 `BRIDGE_DASH_DB_READ_MARKER`，默认 `$HOME/.local/state/bridge/dash-db-read-applied.json`；仅在其实例配置里显式给出路径时写，避免意外污染。
2. Writer：dash 启动/切流状态刷新时原子写（临时文件 + rename、0600）schema `{version:1, applied, reason, computed_at, review_date, source:"dash-startup", commit}`；即使 `applied=false` 也覆盖旧值，防止回滚后残留 `applied=true`；写失败不改变读路径。
3. Reader：`scripts/dash-db-read-cutover-status.sh` 增 `--marker PATH`，读取后校验 schema/时间/`applied` 与 `reason`，缺失/损坏/过期返回 UNKNOWN；`/api/state` 可在 `db_read_shadow` 增加只读 `marker` 摘要。Marker 只能作审计，不能反过来启用切流。
4. 登记：env/marker 路径、行号、默认值、回滚语义写入 `docs/lifecycle-registry.md`；部署面若固定路径需同步 compose/systemd/env 示例。

先失败验收草稿（当前应为红）：

```sh
BASE=/tmp/dash-cutover-verify-5870c1a4
MARKER="$BASE/applied-marker.json"
rm -f "$MARKER"
# 对已建好的隔离 fixture 起真实 dash，带 --dash-db-read-marker "$MARKER"
# 当前没有该 flag -> rc=2（参数非法）；接线后预期：
# test -f "$MARKER" && python3 校验 applied is False、reason=default_off、schema=1、mode 600
# rc=1/2 视为 RED；仅 rc=0 且重启/回滚后 applied 随状态更新才 GREEN
```

### 2) Shadow diff reconciliation — **实时观测 PASS（fixture）；持久对账 UNKNOWN（缺口）**

已有实现/真实观测：

- `internal/dash/db_read_shadow.go:18-33,129-170`：状态枚举 `match`/`diff`/`stale`/`UNKNOWN`，缺少 DB/观测为 UNKNOWN 不猜 0，nil 不合并为 0，freshness max age 300s。
- `internal/dash/db_read_shadow.go:174-219,363-445`：按 pool 对比 legacy 与 bridge.db 指标并汇总。
- 定向测试真实运行：

```sh
go test -p 1 -count=1 -run \
 'TestDBReadShadow|TestDashDBReadCutover|TestCollectorSnapshotExposesShadow|TestUnifiedDashDomainsNeedExplicitReadSwitch' \
 ./internal/dash
# ok github.com/stickland1101/bridge/internal/dash 0.367s   rc=0
# -v: 9 tests PASS（含 AppliedFalse / MissingDBIsUnknownNotZero /
#     ObservedEmptyMatchesZero / ColdEmptyDBUnobservedIsUnknown）
```

- 真实 dash HTTP（隔离 fixture）输出 `status=diff`，`colab=diff`（`components_online:diff(legacy=0,db=1)`），`kaggle/local=UNKNOWN`，`freshness=ok`，stderr 同时输出同一摘要（见上节）。

缺口证据：

- 持久对账面只有 `/api/state` 的当前快照和 `logDBReadShadow` 的 stderr 节流摘要（`db_read_shadow.go:485-497`，相同行 1 分钟去重），进程重启即丢；没有逐轮 ledger/表、没有窗口内 match/diff/UNKNOWN 统计、没有读取历史对账的 CLI。
- 7 天观察窗（`2026-12-21..2026-12-28`）所需的“连续对账证据”在当前 lease 无法回放/审计；生产 7 天 diff 对账仍为 **UNKNOWN**，不标 PLAN。

最小接线子路规格（建议独立小支）：

1. 保持 shadow 对 `bridge.db` 只读（不新增 DB 写表）；在 state 目录新增 append-only JSONL，例如 `$HOME/.local/state/bridge/dash-db-read-shadow.jsonl`（可用 `BRIDGE_DASH_DB_READ_SHADOW_LEDGER` 覆盖）。
2. Writer 接在 `db_read_shadow.go` 生成报告之后：每轮或状态变化写一行有界、无凭据 JSON（`ts`, `status`, `applied:false`, `pools[{pool,status,metrics,freshness}]`, `error`），0600 + 文件锁；加简单大小/条数轮转，不影响 dash 主循环。
3. Reader：新增轻量脚本 `scripts/dash-db-read-shadow-report.py --ledger PATH --since 7d --json`，汇总每 pool 的 match/diff/stale/UNKNOWN 次数、最新一轮、缺口/坏行；任何行出现 `applied!=false` 或坏行直接 FAIL，空/缺失 ledger 返回 UNKNOWN。

先失败验收草稿（当前应为红）：

```sh
BASE=/tmp/dash-cutover-verify-5870c1a4
LEDGER="$BASE/shadow.jsonl"
rm -f "$LEDGER"
# 真实 dash 跑 >=2 个采集轮（隔离 fixture），指定 --dash-db-read-shadow-ledger "$LEDGER"
# 当前无该 flag -> rc=2；接线后：
# test -s "$LEDGER"（>=2 行）
# python3 scripts/dash-db-read-shadow-report.py --ledger "$LEDGER" --since 7d --json
# 预期 rc=0，且每行 applied=false、colab 计数含 diff、无凭据字段
# 空 ledger 预期 UNKNOWN（非 PASS）；坏行预期 FAIL
```

### 3) Collect timer/cron solidification — **仓库形态/隔离安装/collect 真冒烟 PASS；生产调度实况 UNKNOWN**

仓库固化形态：

- Systemd（首选）：`deploy/systemd/bridge-collect-dash.timer:4-11`（`OnBootSec=30s`, `OnUnitActiveSec=60s`, `AccuracySec=5s`, `WantedBy=timers.target`）；`bridge-collect-dash.service:10-18` 单条 `flock -n /tmp/bridge-collect-dash.lock docker exec bridge-dash /usr/local/bin/bridge db collect-dash -once >> /home/collin/.local/state/bridge/collect-dash.cron.log 2>&1`。
- Cron（回退）：`deploy/cron/bridge-collect-dash.cron:38-42` 同一单条命令/同一 flock/同一日志；无第二条调度行。
- 互斥/幂等：`deploy/collect-dash-cron/install.sh:19-29,147,410-435` 同一时刻只管理一个调度器，双调度 check 失败；`deploy/collect-dash-cron/deploy-ensure.sh:4-15,82-100` 优先 user timer，无 user systemd 才回退 cron。
- 逃生开关：`BRIDGE_COLLECT_DASH_CRON_DISABLED=1`（安装器删除/跳过受管调度；`0`/未设恢复）。

真实命令与 rc：

```sh
python3 deploy/test_collect_dash_cron_install.py
# Ran 19 tests in 3.608s OK   rc=0

bash deploy/collect-dash-cron/install.sh --ensure \
  --systemd-dir "$BASE/systemd" \
  --log "$BASE/state/collect-dash.cron.log" --no-activate
# rc=0；unit written
diff -u deploy/systemd/bridge-collect-dash.timer "$BASE/systemd/bridge-collect-dash.timer"   # rc=0
diff -u deploy/systemd/bridge-collect-dash.service "$BASE/systemd/bridge-collect-dash.service" # rc=0
# no cron file present: cron_file_present=no

bash deploy/collect-dash-cron/install.sh --ensure \
  --cron-dir "$BASE/cron.d" \
  --log /home/collin/.local/state/bridge/collect-dash.cron.log
# rc=0；diff -u deploy/cron/bridge-collect-dash.cron "$BASE/cron.d/bridge-collect-dash" rc=0

bash deploy/collect-dash-cron/install.sh --check --systemd-dir "$BASE/systemd" --no-activate
# rc=1：unit 与仓库源一致，但 lease 无 docker/crontab -> 明确 UNKNOWN/不能证明 active，
# 未误报 PASS（"找不到 docker 命令" / "无法读取 crontab"）
```

真实 collect 冷启动冒烟：`bash scripts/dash-snapshots-realrows-coldstart-smoke.sh`，`smoke_rc=0`，`RESULT=PASS dash_snapshots_realrows_coldstart`；`db_before=ABSENT`，第 1 轮后目标 DB `components=2 leases=2 sessions=1 events=3 telemetry=2`，`dash_snapshots=1`，reader `status=ok age_s=0 total=1`；第 2 轮 `dash_snapshots=2`；`BRIDGE_DASH_SNAPSHOTS_WRITE=0` 轮 `dash_snapshots=0`。

缺口：lease 无法访问生产宿主的 cron/systemd/user timer 与生产 `bridge.db`，生产“当前哪种调度器已安装且最新观测新鲜”为 **UNKNOWN**。另外既有 postdeploy acceptance / freshness 脚本只验 cron 文件、不支持首选 timer 形态（见新问题 2）。最小接线子路规格见新问题 2；生产最终判定应执行真实部署侧只读命令（`deploy-ensure.sh --check` 或 `install.sh --check --systemd-dir ...` + `verify-collect-cron-freshness.py`）并附 rc/输出。

## 冒烟节（Smoke）

| 冒烟/测试 | 真实命令 | 原始 sanitized 结果 |
|---|---|---|
| 构建（隔离 clone） | `cd /work/bridge-dashverify-5870c1a4 && go build -o $BASE/bridge ./cmd/bridge` | `rc=0`，二进制可启动 |
| 切流状态 CLI | 四次 `bash scripts/dash-db-read-cutover-status.sh`（默认/窗口/启用/回滚，见上） | 四次均 `rc=0`，state 分别为 `default_off` / `shadow_window_until_2026-12-28` / `enabled` / `rollback_disabled` |
| dash 定向测试 | `go test -p 1 -count=1 -run 'TestDBReadShadow\|TestDashDBReadCutover\|TestCollectorSnapshotExposesShadow\|TestUnifiedDashDomainsNeedExplicitReadSwitch' ./internal/dash` | `ok .../internal/dash 0.367s`，`rc=0`；`-v` 9 PASS |
| collect 冷启动真路径（真实 binary+SQLite 真行） | `TMPDIR=$BASE/smoke-tmp BRIDGE_BIN=$BASE/bridge bash scripts/dash-snapshots-realrows-coldstart-smoke.sh` | `smoke_rc=0`；`RESULT=PASS dash_snapshots_realrows_coldstart`；counts `backends=2 leases=2 sessions=1 events=3 source_observations=4 dash_snapshots=1`；第 2 轮 `dash_snapshots=2`；write-off 轮 `dash_snapshots=0` |
| 真实 dash 服务 + HTTP reader | `HOME=$BASE/home BRIDGE_STATE_DIR=$BASE/dashstate $BASE/bridge dash -listen 127.0.0.1:<port> -interval 3600 -history 5 -procs 0 -config $FIX/backends.json -state '' -leases $FIX/leases.json -colab-lease $FIX/colab-lease.json -kaggle-lease $FIX/kaggle-lease.json -modelscope-lease $FIX/modelscope-lease.json -bridge-db $FIX/state/bridge.db -queue-state '' -lane-queue '' -executors '' -executor-dead '' -admin-file '' -audit-file '' -logs-file '' -events-file '' -placement '' -sched '' -tasks '' -exec-queue '' -provider-status-dir '' -agents=false`；`curl -fsS http://127.0.0.1:<port>/healthz`；`curl -fsS 'http://127.0.0.1:<port>/api/state?full=1'` | `health_ok=1`，`curl_rc=0`，state bytes `38430`；`db_read_shadow` 存在，`applied=False read_only=True status=diff`；pools `colab=diff,kaggle=UNKNOWN,local=UNKNOWN`；`freshness_status=ok`；stderr 有 `dash: db-read-shadow applied=false ...` |
| SQLite marker 面查询 | `python3` 只读打开 smoke DB 查 `sqlite_master`/`dash_snapshots`/`source_observations` | `rc=0`；`marker_like=[]`；`dash_snapshots_count=2`；4 个 source observations |
| Cron/systemd 安装器测试 | `python3 deploy/test_collect_dash_cron_install.py` | 19 tests OK，`rc=0` |
| 隔离安装+一致性 | systemd/cron `install.sh --ensure` + `diff -u`（见上） | 均 `rc=0`；systemd check `rc=1` 仅因 lease 无 docker/crontab（如实 UNKNOWN） |
| Postdeploy acceptance 缺路径 | `bash scripts/acceptance-dash-collect-postdeploy-20261221.sh --db $BASE/no-such.db --cron-file $BASE/no-such.cron` | `rc=2`；`UNKNOWN cron.installed`、`UNKNOWN db.present`、`UNKNOWN dash.api`、`SUMMARY pass=0 fail=0 unknown=3` |
| 登记面/脚本静态 | `python3 scripts/validate-lifecycle-registry.py`；`bash -n scripts/... deploy/...` | `GREEN ... rows=109` `rc=0`；`bash_n_rc=0` |

备注：首次 Go 模块下载遇到 `GOPROXY=off` setup rc=1 与默认代理超时 rc=124，重试后上述测试 rc=0；未使用 `--no-filter`/`--unshallow`/`--find-object`，未整读大文件。

## 登记面清单（registration-surface-list）

本路只新增报告，不改登记面；若按子路补缺，应同步以下面：

1. **环境变量/运行时开关**
   - 既有：`BRIDGE_DASH_DB_READ_ENABLE`、`BRIDGE_DASH_DB_READ_DISABLED`（`docs/lifecycle-registry.md:64-65`、`compose.control.yml:185-187`、`containers.spec.json:276-277`、`cmd/bridge/dash.go:120`、`internal/dash/db_read_enable.go:15-17`）。
   - 既有：`BRIDGE_DASH_SNAPSHOTS_WRITE`（registry:66、`internal/bridgedb/dash_snapshots.go:18,47-54`、compose/run-control/systemd/keepalive）。
   - 既有：`BRIDGE_COLLECT_DASH_CRON_DISABLED`（registry:63、`install.sh:78,88,297,701-703`）。
   - 子路新增（若做）：`BRIDGE_DASH_DB_READ_MARKER`、`BRIDGE_DASH_DB_READ_SHADOW_LEDGER`（默认路径/权限/轮转/缺失语义须写 registry 与示例 env）。
2. **调度/部署面**
   - Timer/service：`deploy/systemd/bridge-collect-dash.timer`、`deploy/systemd/bridge-collect-dash.service`。
   - Cron/安装器：`deploy/cron/bridge-collect-dash.cron`、`deploy/collect-dash-cron/install.sh`、`deploy/collect-dash-cron/deploy-ensure.sh`、`deploy/test_collect_dash_cron_install.py`。
   - Dash 容器部署：`deploy/docker/compose.control.yml:185-191`、`deploy/docker/containers.spec.json:268-278`、`deploy/docker/run-control-docker.sh`、`deploy/systemd/bridge-dash.service`、`deploy/dash-keepalive.sh`、`deploy/docker/control.env.example`。
3. **代码/读取面**
   - shadow/cutover：`internal/dash/db_read_shadow.go`、`db_read_enable.go`、`unified_sources.go`、`dash.go`、`cmd/bridge/dash.go`、`cmd/bridge/snapshot.go`。
   - snapshot/collect：`internal/bridgedb/dash_snapshots.go`、`dash_sources.go`、`internal/supplyread/dash_snapshots.go`、`internal/keepersnap/keepersnap.go`。
4. **脚本/验收面**
   - `scripts/dash-db-read-cutover-status.sh`、`scripts/dash-snapshots-realrows-coldstart-smoke.sh`、`scripts/acceptance-dash-collect-postdeploy-20261221.sh`、`scripts/verify-collect-cron-freshness.py`。
   - 若补 marker/ledger/timer 验收，需新增对应先失败测试/脚本登记，并保留 `install.sh --check`/`deploy-ensure.sh --check` 的双调度与 active 证明。
5. **Registry/文档**
   - `docs/lifecycle-registry.md` 行：`:63`（collect-dash-cron-disabled）、`:64-66`（dash env）、`:72`（dash-db-read-shadow）、`:161`（dash-snapshots-collect-ledger）、`:203-205`（kill-switch）。
   - `docs/collect-dash-cron.md`、`docs/dash-db-read-shadow-20261221.md`、相关 `reports/dash-*-2026122*.md`。
6. **测试护栏**
   - `internal/dash/*_test.go`（cutover/shadow/collector shadow applied=false）、`cmd/bridge/dash_deploy_test.go`（部署注入/escape 顺序）、`deploy/test_collect_dash_cron_install.py`、`deploy/test_deploy_agent.py`（containers.spec 生成一致性）、`python3 deploy/generate_container_spec.py --check`。

## 新问题（new-issues）

1. **非 compose 部署未透传 dash DB read 切流/回滚环境变量**
   - 现象：`BRIDGE_DASH_DB_READ_ENABLE/DISABLED` 只出现在 `deploy/docker/compose.control.yml:186-187` 与重生成的 `deploy/docker/containers.spec.json:276-277`；`deploy/docker/run-control-docker.sh`、`deploy/systemd/bridge-dash.service`、`deploy/dash-keepalive.sh` 均无这两个变量（只有 `BRIDGE_DASH_SNAPSHOTS_WRITE` 注入/export 在同一位置）。
   - 证据：`rg -n 'BRIDGE_DASH_DB_READ' deploy` 仅命中 compose/containers.spec/registry；`deploy/docker/run-control-docker.sh:112-120` 只 `-e BRIDGE_DASH_SNAPSHOTS_WRITE`，`bridge-dash.service:15-18` 只 `Environment=BRIDGE_DASH_SNAPSHOTS_WRITE=1` + dash.env，`dash-keepalive.sh:11` 只 export snapshots write。
   - 影响：未来 2026-12-28 复核后，若生产走 run-control docker 或 host systemd/keepalive 而非 compose，宿主设置的 `BRIDGE_DASH_DB_READ_ENABLE=1` / 回滚 `...DISABLED=1` 不会到达 dash 进程（systemd 可用 dash.env 手工绕过，run-control/keepalive 不行）；切流/回滚状态可能静默保持默认 OFF/legacy，污染 applied 证据。
   - 建议 executor：独立小支在最前 `Run dash` 命令同步加 env 默认 `0` 并在 `EnvironmentFile` 前允许覆盖；扩展 `cmd/bridge/dash_deploy_test.go` 护栏，重跑 `generate_container_spec.py --check` 与 `deploy/test_deploy_agent.py`；登记面同步 registry。先失败验收：新增 guard test 当前应红（断言三处缺 DB_READ env），接线后 `go test ./cmd/bridge -run TestDashDeployWiresDashDBReadCutoverSwitch` rc=0。

2. **Postdeploy acceptance / cron freshness 校验不识别首选 systemd timer**
   - 现象：`deploy/collect-dash-cron/deploy-ensure.sh:4-15,82-100` 首选 systemd user timer，但 `scripts/acceptance-dash-collect-postdeploy-20261221.sh:26,33,75-80` 只有 `--cron-file` 且只对比 cron 源；`scripts/verify-collect-cron-freshness.py:60` 也只接受 `--cron-file` 对比 cron 源。`install.sh --check --systemd-dir` 已支持，但未接入这两个 postdeploy 验收入口。
   - 证据：前述 `--cron-file`/脚本参数 rg 行；隔离安装 systemd 后运行 `postdeploy` 只能报 `UNKNOWN cron.installed ... absent`（`rc=2`，本路真实运行）；timer-deployed 宿主无法由同一 acceptance 证明形态一致/无双调度。
   - 影响：生产若按首选 systemd timer 部署，现有 postdeploy acceptance 与 freshness verifier 不能给出 timer PASS，只能 UNKNOWN/FAIL 或漏检双调度，timer/cron 固化证据链不完整。
   - 建议 executor：独立小支给 acceptance 增互斥 `--systemd-dir`（调用 `install.sh --check --systemd-dir DIR --no-db-check --no-crontab-check` 校验 unit 与仓库一致、无受管 cron 双调度；activation/DB freshness 仍用真实宿主命令），给 freshness verifier 增 timer 模式（校验 timer/service 与仓库源一致 + DB 最新 watermark；active 无法读取时明确 UNKNOWN）；先失败验收：temp systemd install 后 `acceptance ... --systemd-dir "$BASE/systemd"` 当前 rc=64 unknown argument，接线后 `timer.installed PASS` 且缺少 timer/出现双调度时 FAIL/UNKNOWN。

> 既有已知项（非本路新发现）：`dash_snapshots` 无 prune/retention 已在前序 writer 报告登记；本路不重复报。
