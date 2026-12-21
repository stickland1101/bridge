# 控制面磁盘/内存贴线治理只读审计（DISK-MEMORY-GOVERNANCE）

- 分支：`fix/disk-memory-governance-20261218`
- Marker：`DISK-MEMORY-GOVERNANCE-DONE`
- 基线：`main` = `4c29f4071923f937ac4be9c7ca7b4feb0636055c`
- 隔离目录：`/work/bridge-disk-mem-0033`
- 会话临时目录：`/tmp/lane-disk-mem-0033`
- 主机：`f5d503d1d7cd`（非控制面 `hcss-ecs-47d5`）
- 性质：只读审计 + 代码/脚本/测试/报告；未执行删除、未部署、未重启、未改线上配置、未推 `main`/`beta`。

## Gate0 / 取仓核查

| 项 | 实测 |
|---|---|
| 主机名正面条件 | `f5d503d1d7cd` != `hcss-ecs-47d5` |
| `/work` | 存在 |
| 磁盘余量门槛 | 本执行器 `/work` 可用约 105 GiB（>20 GiB） |
| git rewrite | `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof https://github.com/`；`credential.helper !cred-git-helper` |
| 取仓 | 隔离克隆 `/work/bridge-disk-mem-0033`；`origin` 已被 rewrite 为 broker 前缀 `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`，未匿名直连、未读取密钥 |
| 目标分支 | 本地新建 `fix/disk-memory-governance-20261218`，基线 `main@4c29f40` |

## 现有机制与容器内存配置审计（rg / 文件核对）

### 1. 现有磁盘/内存机制

- `rg -i 'disk[-_]guard|disk[-_]maint' deploy docs reports Makefile` 无命中：仓内不存在名为 `disk-guard` / `disk-maint` 的脚本或 unit。
- 既有机制为 `deploy/disk-memory-governance.py` + `deploy/test_disk_memory_governance.py` + `docs/disk-memory-governance.md`：
  - 阈值：磁盘可用 `<=12 GiB` warn、`<=8 GiB` critical；`MemAvailable` `<=512 MiB` warn、`<=256 MiB` critical。
  - 仅告警/触发判定；`--apply` 且磁盘到线时只固定调用 `deploy/transcript-retention.py --apply`（永不传 `--apply-delete`）与 `deploy/provider-status-retention.py --apply`；内存压力只告警。
  - `deploy/systemd/bridge-disk-memory-governance.{service,timer}` 与 `deploy/cron/bridge-disk-memory-governance.cron` 默认 dry-run（本 lane 未安装/未改）。
- 其他低风险保留/回收工具：`deploy/transcript-retention.py`、`deploy/provider-status-retention.py`、`deploy/codeg-acp-binaries-gc.sh`。
- 本次不新建第二个清理触发器/定时器；新增的 `deploy/disk_memory_audit.py` 只做只读审计与人工复核清单，默认不执行任何动作。

### 2. 容器 / systemd 内存配置（仓内 deploy/ 实测）

| 位置 | 配置 |
|---|---|
| `deploy/docker/compose.control.yml` | 11 个常驻 service 全部有 `mem_limit` 插值：relay 512m、a2a-server 1g、dash 512m、dash-tasks 384m、mcp-relay 2g、mcp-bridge 128m、transcript-sync 256m、ui-proxy 128m、cred-broker 256m、cred-lease 128m、executor-link 128m |
| `deploy/docker/compose.relay.yml` | relay `mem_limit: ${BRIDGE_RELAY_MEM_LIMIT:-512m}`；Caddy 不设硬顶 |
| `deploy/docker/compose.executor.yml` | executor `mem_limit: ${BRIDGE_MEM_LIMIT:-0}`（默认不限，保留动态准入） |
| `deploy/systemd/bridge-relay.service` | `MemoryAccounting=yes`、`MemoryHigh=384M`、`MemoryMax=512M` |
| `deploy/systemd/bridge-dash.service` | `MemoryAccounting=yes`、`MemoryHigh=256M`、`MemoryMax=384M` |
| `deploy/systemd/bridge-runner-connect.service` | `MemoryAccounting=yes`，不写死 High/Max |
| `deploy/docker/run-control-docker.sh` | bridge-relay / bridge-dash 分别 `--memory ${BRIDGE_RELAY_MEM_LIMIT:-512m}` / `${BRIDGE_DASH_MEM_LIMIT:-512m}` |
| `docs/container-memory-limits.md` | 默认值、覆盖变量、指标口径、回滚说明齐全 |

## 交付内容

### 1. `deploy/disk_memory_audit.py`（纯标准库，只读）

- **df**：`os.statvfs` 输出 total/used/free 字节与 GiB、阈值级别，并记录 `free_below_9gib`；与既有治理阈值 `12/8 GiB`、`512/256 MiB` 对齐。
- **内存**：读取 `/proc/meminfo` 的 `MemTotal` / `MemAvailable`，缺失时保持 `UNKNOWN` 而非 0。
- **大目录构成**：对 `--root` 根目录逐项递归统计逻辑字节（不跟随 symlink），输出 top-N 构成、保护标记、错误状态；默认根为 `/home/collin`、`/var/lib/docker`、`/work`、`/tmp`（可重复 `--root` 覆盖）。
- **镜像清单分类**：读取 `docker ps -a --format '{{json .}}'` 与 `docker images --format '{{json .}}'`（也支持 `--docker-ps-fixture` / `--docker-images-fixture` 离线条目）：
  - `running`：被运行中容器引用的镜像；
  - `rollback`：被非运行容器（created/exited/dead/paused/restarting）引用，或 tag/repository 带 `rollback/prev/previous/backup/bak/keep/last-good/stable` 标记；
  - `regenerable`：未被运行中/回滚引用且无保留标记，可重建/重新拉取；
  - 容器清单不可用时不猜测分类，全部标 `UNKNOWN`。
- **JSON 三态**：顶层与各分节 `status` 仅取 `ok` / `partial` / `UNKNOWN`；缺失/不可读来源的数值字段显式输出字符串 `"UNKNOWN"`，并在 `unknowns` / `unknown_details` 记录原因。
- **低风险建议清单**：只输出人工复核建议，所有项 `executed=false`、`risk=low`、`action=manual_review_only`；再生镜像给出 `docker image rm <id>` 建议字符串但绝不执行；大目录只给 `du` 检查或调用既有保留脚本 dry-run 的建议。无 `rm -rf` / `find -delete` / `docker prune` 执行路径。
- **保护路径**：`~/.local`、`~/.codeg`、`.disk-reserve`（按路径组件）及 `--protected-path` 永不进入清理建议；仍可在构成表显示大小。

CLI：

```bash
python3 deploy/disk_memory_audit.py                 # 人类可读，只读
python3 deploy/disk_memory_audit.py --json          # 机器可读三态 JSON
python3 deploy/disk_memory_audit.py --root /path --docker-ps-fixture ps.jsonl \
  --docker-images-fixture images.jsonl --meminfo /tmp/meminfo --json
```

### 2. FAIL_TO_PASS fixture 测试

- 测试：`deploy/test_disk_memory_audit.py`（5 例），Makefile 目标 `make test-disk-memory-audit`。
- fixture：`tests/fixtures/disk-memory-audit/{meminfo,docker_ps.jsonl,docker_images.jsonl}`。
- 覆盖：running/rollback/regenerable 分类与计数；缺失磁盘/内存/目录/镜像来源全部 `UNKNOWN` 三态；格式损坏镜像行 `partial` 且计数 `unknown=1`；protected 路径不产生建议；CLI JSON 只读且文件树/fixture 的 size+mtime 前后不变。

## 构成与分类表

### 1. 控制面现状（任务书给定快照，非本执行器直连测量）

> Gate0 要求本执行器不是控制面 `hcss-ecs-47d5`；本机不能直接读取控制面磁盘/进程，以下按任务书给定现状记录，未伪造线上探测。

| 项 | 任务书给定 | 判定口径 |
|---|---|---|
| df 可用 | 8.4 GiB（`< 9G`） | `free_below_9gib=true`；既有治理：`<=12` warn、`>8` 非 critical → warn |
| MemAvailable | 约 300 MB | 既有治理：`<=512` warn、`>256` 非 critical → warn |
| codeg 数据 | 大 | 属 `~/.codeg` / `~/.local` 保护范围，只展示大小，不给出清理/删除建议 |

本执行器真实只读抽样（仅说明工具默认输出与缺失三态，不代表控制面）：

```text
$ python3 deploy/disk_memory_audit.py --top-n 5
audit host=f5d503d1d7cd status=partial level=ok read_only=true
disk path=/ status=ok free_gib=104.343 used_gib=3.356 total_gib=107.715 below_9gib=False level=ok
mem status=ok available_mib=10883.1 total_mib=12975.5 level=ok
directories status=partial total_gib=2.625 roots=4
  root path=/var/lib/docker status=UNKNOWN total_gib=UNKNOWN entries=UNKNOWN
images status=UNKNOWN running=UNKNOWN rollback=UNKNOWN regenerable=UNKNOWN unknown=UNKNOWN
unknowns UNKNOWN details=directory root /var/lib/docker: path missing; images: docker ps/docker images unavailable
```

### 2. 目录构成（fixture 实测，`--report-fixture` 临时树，非生产路径）

| 根目录 | 项 | 字节 | 归类 | 保护 | 清理建议 |
|---|---|---:|---|---|---|
| `.../home/collin` | `.codeg` | 10000 | codeg 会话/状态数据 | 是 | 无（永不建议） |
| `.../home/collin` | `.local` | 7000 | 本地数据 | 是 | 无（永不建议） |
| `.../home/collin` | `.disk-reserve` | 4000 | 磁盘保留区 | 是 | 无（永不建议） |
| `.../home/collin` | `work` | 3000 | 普通目录 | 否 | `directory_review_candidate`（仅 `du` 检查） |
| `.../home/collin` | `data` | 2000 | 普通目录（低于 `large_dir_bytes=2500`） | 否 | 无 |
| `.../var` | `lib` | 7500 | 普通目录 | 否 | `directory_review_candidate`（仅 `du` 检查） |
| 合计 | — | 33500 | — | — | 2 条目录建议，均 `executed=false` |

### 3. 镜像分类（fixture 实测）

| 镜像 | ID 前缀 | 大小 | 分类 | 依据 |
|---|---|---:|---|---|
| `bridge-control:20261217` | `sha256:run111…` | 812MB | running | 运行中容器 `bridge-relay` 引用 |
| `bridge-lane:20261217` | `sha256:run333…` | 910MB | running | 运行中容器 `bridge-lane-live` 引用 |
| `bridge-control:20261216` | `sha256:rb111…` | 805MB | rollback | 非运行容器 `bridge-relay-old` 引用 |
| `bridge-control:rollback-20261215` | `sha256:rb222…` | 798MB | rollback | tag 带 `rollback` 保留标记 |
| `<none>:<none>` | `sha256:gen111…` | 120MB | regenerable | 未运行/无保留标记，悬空可重建 |
| `bridge-lane:20261210` | `sha256:gen222…` | 900MB | regenerable | 未运行/无保留标记，可重新拉取 |

计数：`running=2`、`rollback=2`、`regenerable=2`、`unknown=0`。
低风险建议：仅 2 条 `image_reclaim_candidate`（`docker image rm <id>` 建议字符串，`executed=false`），未执行任何 Docker 命令或删除。

### 4. MemAvailable fixture 三态/阈值

`tests/fixtures/disk-memory-audit/meminfo`：`MemAvailable = 307200 kB = 300.0 MiB` → `status=ok`、`level=warn`（`<=512 MiB`，未到 `<=256 MiB` critical）。所有来源缺失的用例：
`status=UNKNOWN`，`disk.free_bytes="UNKNOWN"`、`memory.available_bytes="UNKNOWN"`、`directories.total_bytes="UNKNOWN"`、`images.counts.running="UNKNOWN"`、`suggestions=[]`、`unknowns=["UNKNOWN"]`。

## FAIL_TO_PASS：先失败后绿（原文摘录，已脱敏）

实现前先落 `deploy/test_disk_memory_audit.py` + fixture，再运行（此时脚本尚不存在）：

```text
$ python3 deploy/test_disk_memory_audit.py
Traceback (most recent call last):
  File "/work/bridge-disk-mem-0033/deploy/test_disk_memory_audit.py", line 21, in <module>
    SPEC.loader.exec_module(AUDIT)
    ~~~~~~~~~~~~~~~~~~~~~~~^^^^^^^
  File "<frozen importlib._bootstrap_external>", line 1023, in exec_module
  File "<frozen importlib._bootstrap_external>", line 1160, in get_code
  File "<frozen importlib._bootstrap_external>", line 1218, in get_data
FileNotFoundError: [Errno 2] No such file or directory: '/work/bridge-disk-mem-0033/deploy/disk_memory_audit.py'
RC:1
```

实现 `deploy/disk_memory_audit.py` 后同一条命令：

```text
$ python3 deploy/test_disk_memory_audit.py
test_cli_json_is_read_only ... ok
test_fixture_disk_memory_and_directory_composition ... ok
test_fixture_image_classification_running_rollback_regenerable ... ok
test_malformed_image_fixture_is_partial_not_silent_zero ... ok
test_missing_sources_are_explicit_unknown_tristate ... ok
----------------------------------------------------------------------
Ran 5 tests in 0.074s

OK
RC:0
```

## 验收测试结果（全绿）

```text
$ python3 -m py_compile deploy/disk_memory_audit.py deploy/test_disk_memory_audit.py
OK

$ make test-disk-memory-audit
Ran 5 tests ... OK

$ make test-disk-memory-governance
Ran 18 tests ... OK

$ python3 deploy/test_container_memory_limits.py
Ran 9 tests ... OK

$ python3 deploy/test_provider_status_retention.py
Ran 14 tests ... OK

$ python3 deploy/test_transcript_retention.py
Ran 16 tests ... OK

$ go test ./internal/dispatch ./cmd/bridge ./internal/dash
ok  github.com/stickland1101/bridge/internal/dispatch  0.081s
ok  github.com/stickland1101/bridge/cmd/bridge         31.035s
ok  github.com/stickland1101/bridge/internal/dash      13.540s
```

未执行真实删除/清理/Docker prune；未改 `~/.local`、`~/.codeg`、`.disk-reserve`；未改线上配置、未安装 cron/systemd、未重启服务。

## 回滚

- 本分支只含新增审计脚本、测试/fixture、报告与 Makefile 测试目标；不采用该分支或 `git revert` 即可。
- 审计脚本本身只读，无状态文件、无定时器、无写盘副作用；误运行默认只打印文本（`--json` 仅 stdout）。

## 新问题

1. **本执行器无法直连控制面读数**：Gate0 主机 `f5d503d1d7cd` 非 `hcss-ecs-47d5`，无法在本租约内读取控制面真实 df/8.4G、MemAvailable/300MB 与 codeg 实际目录/镜像清单；报告已将“任务书给定现状”与“fixture/本机实测”分开标注。需在控制面只读运行 `python3 deploy/disk_memory_audit.py --json` 取证后再决定人工清理。
2. **本执行器无 Docker daemon/CLI**：真实镜像分类在本机为 `UNKNOWN`，分类逻辑仅在 fixture 上验证；控制面有 Docker 时需再跑一次实机清单，确认 running/rollback 标记与本地保留习惯一致（如有额外保留 tag 约定，应按实际补充）。
3. **codeg 大目录属保护范围**：按任务约束 `.codeg`/`.local`/`.disk-reserve` 永不进入清理建议，因此即使控制面 codeg 数据最大，本审计也只展示构成，不会提出删除；若需治理 codeg 数据，须另派经批准的应用层会话保留/清理 lane（不能靠通用磁盘脚本）。
4. **镜像清理仍为人工步骤**：`regenerable` 只生成 `docker image rm <id>` 建议字符串且 `executed=false`，未自动执行；实际回收前仍需人工确认无回滚/审计依赖，且不要动回滚镜像。
5. **默认根目录不覆盖所有宿主路径**：控制面若把大目录放在 `/var/log`、`/opt` 等非默认根下，需显式追加 `--root`；本次未盲扫 `/`，避免只读审计自身产生过高 IO/延迟。

---

DISK-MEMORY-GOVERNANCE-DONE
