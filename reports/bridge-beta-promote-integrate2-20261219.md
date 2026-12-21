# Bridge beta 整提集成2结算报告（BRIDGE-BETA-PROMOTE-INTEGRATE2-DONE）

- 任务分支：`fix/bridge-beta-promote-integrate2-20261219`
- 仓库：`bridge`（`stickland1101/bridge`）
- 隔离目录：`/work/bridge-promote2-20261219-adbbccd4`（独立 clone，未共用共享 checkout；`/work/bridge` 未改）
- 会话临时目录：`/tmp/lane-bridge-promote2/`（含 `logs/`、`bin/`、manifest 核对产物）
- 性质：**纯报告 + 候选 manifest**；未改代码、未部署、未推 `main`、未改/推 `beta`、未删分支。
- 代码基线/集成头：`origin/beta = 65737f22d263830f3bee2408843ae22e5ca938f7`
- 台账：`origin/main = 7d80b3e09d0cbaac732ce4af0a2f5d51ea41911a`
- 候选 manifest：`reports/bridge-beta-promote-integrate2-20261219-manifest.json`（sha256 `a519205f0770ca1ad3cf1e171e6bae0432bd28f1299e80f775edef6226503adc`）
- Marker：`BRIDGE-BETA-PROMOTE-INTEGRATE2-DONE`

## 0. Gate0 与隔离环境

- `hostname=bb6a8bee2929`（12 位 hex 不能单独证明沙箱）；正面核对：
  - `/work` 存在；`/work/bridge` 为 git 工作树且 `origin` 指向 broker `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；
  - `git config --get-regexp insteadof` 确认 `https://github.com/`、`git@github.com:` 重写到 `https://code.stickland.top/v1/cred/v1/git/git/github/`（cnb 同形 rewrite 亦在）；`credential.helper=!cred-git-helper`；凭据值未入日志/报告；
  - 磁盘预检 `df -h /work /tmp`：overlay 108G，可用 106G（≥20G）。
- 隔离 clone 通过 broker rewrite 配方从 `https://github.com/stickland1101/bridge.git` 克隆到 `/work/bridge-promote2-20261219-adbbccd4`，仅推本任务分支；未匿名直连私仓。
- 本支从 `origin/beta` 头 `65737f2` 检出，追加本报告与候选 manifest（无代码改动；`git diff --quiet` 基线树见 §1）。

## 1. main/beta 头、祖先关系与计数（ls-remote 实测）

`git ls-remote origin refs/heads/main refs/heads/beta` 原文（日志 `/tmp/lane-bridge-promote2/lsremote.txt`）：

```text
65737f22d263830f3bee2408843ae22e5ca938f7	refs/heads/beta
7d80b3e09d0cbaac732ce4af0a2f5d51ea41911a	refs/heads/main
```

| 项 | 结果 |
|---|---|
| `origin/main` | `7d80b3e09d0cbaac732ce4af0a2f5d51ea41911a` |
| `origin/beta` | `65737f22d263830f3bee2408843ae22e5ca938f7` |
| `git merge-base origin/main origin/beta` | `7d80b3e09d0cbaac732ce4af0a2f5d51ea41911a` |
| `merge-base --is-ancestor origin/main origin/beta` | rc=0（**main 是 beta 祖先**） |
| `rev-list --count origin/main..origin/beta`（beta-only） | **104** |
| `rev-list --count origin/beta..origin/main`（main-only） | **0** |
| 本支集成头（报告提交前） | `65737f22d263830f3bee2408843ae22e5ca938f7`（= beta 头） |
| 本支相对 beta 变更 | 仅新增本报告与候选 manifest；无代码差异 |

结论：main 完全被 beta 包含，可零冲突整提；本支直接以当前 beta 头为集成头，无 cherry-pick、无回退风险。

## 2. PR 就绪判定与部署判定

- **PR 就绪：GO（可合并到 main）。**
  - 当前 beta 头 `65737f2` 以 main `7d80b3e` 为严格祖先，beta-only=104、main-only=0；
  - `go build ./...` rc=0；21 个关键 Go 包测试全部通过（1 个 `cmd/deploy-manifest` 无测试文件）；deploy 相关 Python 测试 42 项通过（1 skip）；
  - `dash` 真启动冒烟 `/healthz`、`/api/state` 均 200 且 JSON 有效；未发现阻塞合并的新问题。
  - 合并动作由主会话执行：将本支（`fix/bridge-beta-promote-integrate2-20261219`，含报告提交）作为 PR 头合入 `main`。本 lane 不推 main、不改 beta。
- **部署判定：NO-GO / HOLD（暂不可提升部署）。**
  - 候选 manifest 五件套中 `bridge_image`、`lease_bin`、`local_bin` 以及 `acp_remote` 版本、`colab_harness` tag 仍为 `UNKNOWN`；`known_good=null`、`rollback={}`、`config.keys=[]`；
  - `promote-manifest-check.py` rc=2 `status=UNKNOWN`，`deploy-atomic.py preflight` rc=2 `status=UNKNOWN`；按三态护栏不得作为 PASS 推进。

## 3. Manifest 五件套逐项核对（诚实标注 UNKNOWN）

候选 manifest：`reports/bridge-beta-promote-integrate2-20261219-manifest.json`（`release_id=integrate2-beta-65737f2`，`created_at=2026-12-19T01:03:52Z`）。

| 五件套字段 | 候选值（version/tag + sha256） | 本机观测/依据 | 缺口/判定 |
|---|---|---|---|
| `bridge_image`（容器镜像） | `tag=UNKNOWN`, `sha256=UNKNOWN` | 无 `/var/run/docker.sock`；`docker/podman/nerdctl/ctr/crictl` 均不在 PATH，无法 `image inspect` | **UNKNOWN 缺口/HOLD**：缺真实镜像 ref 与 image id |
| `acp_remote` | `version=UNKNOWN`, `sha256=3ca9d24679306e31b4d1f58cc1f3e61e4ad2a3eb93c4f5a8c74484b099682d3e` | 本支源码构建 `cmd/acp-remote` 的 SHA-256 已实测；该二进制无 `--version` 且无 sidecar，版本字段诚实标 UNKNOWN；生产发布制品未在此宿主观测 | **部分缺口/HOLD**：版本及生产制品未核 |
| `lease_bin`（租约卷） | `version=UNKNOWN`, `sha256=UNKNOWN` | `/data` 不存在，`/data/lease/bin/bridge` 不存在（`BRIDGE_LEASE_BIN`/`BRIDGE_LEASE_VOLUME` 未提供） | **UNKNOWN 缺口/HOLD** |
| `local_bin`（`~/.local/bin/bridge`） | `version=UNKNOWN`, `sha256=UNKNOWN` | `HOME=/tmp`；`/tmp/.local/bin/bridge` 不存在。辅助观测：宿主 `/usr/local/bin/bridge` 存在，`bridge version` 输出 `bridge 4c29f40`，但不属于 `~/.local/bin/bridge` 目标路径，未冒充该字段 | **UNKNOWN 缺口/HOLD** |
| `colab_harness` | `tag=UNKNOWN`, `sha256=eb09081d5fe97c0552fd18b30fff0d5675d2e81a0f38fd5f8b2de4a1475a970f` | `/work/colab-lab/harness` 存在，确定性目录哈希已实测；无 VERSION/sidecar 发布 tag，git checkout HEAD `d61da98f3642e8a68e3d2792d5f79684a6e7a601` 仅作辅助证据不写入 tag | **tag UNKNOWN 缺口/HOLD** |
| `config.keys` | `[]`（候选 manifest） | lease 侧 `promote-manifest-check.py` 对 16 个默认键名做了探针（仅记 hash，不记值）；候选 manifest 未采集生产配置键，不冒充生产 baseline | **缺口/HOLD** |
| `known_good` | `null` | 未提供 baseline manifest/release_id | **UNKNOWN/HOLD** |
| `rollback.point` | `{}` | 未提供 previous manifest/rollback point | **UNKNOWN/HOLD** |

`promote-manifest-check.py` 实跑（`--acp-remote /tmp/lane-bridge-promote2/bin/acp-remote --colab-harness /work/colab-lab/harness --out /tmp/lane-bridge-promote2/logs/promote-check.json`）：

```text
PROMOTE_CHECK_RC=2
schema="bridge-promote-manifest-check/1"
mode="lease-side"
release_id="integrate2-beta-65737f2"
status="UNKNOWN"
exit_code=2
comparison={"baseline_release_id": null, "checks": [], "current_release_id": "integrate2-beta-65737f2", "reason": "no --baseline supplied; nothing promoted on UNKNOWN", "status": "UNKNOWN", "summary": {"FAIL": 0, "PASS": 0, "UNKNOWN": 5}}
known_good={"manifest": "UNKNOWN", "manifest_sha256": "UNKNOWN", "reason": "no --baseline supplied", "release_id": "UNKNOWN", "status": "UNKNOWN"}
control_plane={"reason": "control-plane values are not observable from the lease host; not guessed", "state": "UNKNOWN"}
```

`deploy-atomic.py preflight` 原文（`--manifest reports/bridge-beta-promote-integrate2-20261219-manifest.json --json`）：

```text
PREFLIGHT_RC=2
{
  "status": "UNKNOWN",
  "manifest": "/tmp/lane-bridge-promote2/candidate-manifest.json",
  "manifest_sha256": "a519205f0770ca1ad3cf1e171e6bae0432bd28f1299e80f775edef6226503adc",
  "release_id": "integrate2-beta-65737f2",
  "reason": "component bridge_image: tag missing or UNKNOWN; component bridge_image: sha256 missing or UNKNOWN; component acp_remote: version missing or UNKNOWN; component lease_bin: version missing or UNKNOWN; component lease_bin: sha256 missing or UNKNOWN; component local_bin: version missing or UNKNOWN; component local_bin: sha256 missing or UNKNOWN; component colab_harness: tag missing or UNKNOWN",
  "readback": null,
  "drift": null
}
```

## 4. 部署 HOLD 项清单（补齐前不得推进）

1. **容器镜像**：提供真实 `bridge_image` tag/ref，并由目标容器运行时 `image inspect` 提供 sha256（当前 UNKNOWN）。
2. **acp-remote 发布制品**：补齐正式发布制品及其版本标识/发布 sidecar（当前仅本地源码构建 SHA，version UNKNOWN）。
3. **租约卷二进制**：提供 `/data/lease/bin/bridge` 或 `BRIDGE_LEASE_BIN`/卷路径及真实版本/哈希（当前 UNKNOWN）。
4. **`~/.local/bin/bridge`**：在目标部署上下文核对实际文件版本与 sha256（当前默认路径缺失，UNKNOWN）。
5. **colab harness**：提供正式 tag/版本与制品摘要（当前仅目录哈希，tag UNKNOWN）。
6. **配置 baseline**：采集生产配置键名与逐键哈希（只记 hash，不记值），写入 manifest `config.keys`（当前 `[]`）。
7. **known-good**：提供 baseline manifest JSON、release_id 与 manifest sha256（当前 `null`）。
8. **回滚点**：提供 previous manifest/rollback point（前次 release_id、五件套摘要、配置键哈希）并验证回滚 dry-run（当前 `{}`）。
9. **preflight 门禁**：补齐后重生成 manifest，`deploy-atomic.py preflight` 必须达到 `status=PASS` rc=0、UNKNOWN=0；`promote-manifest-check.py` 对 baseline/rollback 核验达到 PASS；在此之前保持 HOLD。
10. **部署后核验**：按既有 canary/回滚门禁执行，不得把本报告 PR GO 等同于可部署。

## 5. 构建、关键包测试与真启动冒烟（模块 + 确切命令 + 结果原文）

> 说明：本任务仅新增报告/manifest，未修改任何代码模块（纯文档/报告）；仍按任务要求完成真实构建、关键包测试与 `dash` 真启动冒烟。日志位于 `/tmp/lane-bridge-promote2/logs/`。

### 5.1 构建

```text
$ cd /work/bridge-promote2-20261219-adbbccd4
$ TMPDIR=/tmp/lane-bridge-promote2 go build ./...
BUILD_ALL_RC=0   (real 2m52s)

$ CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.Version=integrate2-65737f2" -o /tmp/lane-bridge-promote2/bin/bridge ./cmd/bridge
BUILD_BRIDGE_RC=0
$ /tmp/lane-bridge-promote2/bin/bridge version
bridge integrate2-65737f2

$ CGO_ENABLED=0 go build -trimpath -o /tmp/lane-bridge-promote2/bin/acp-remote ./cmd/acp-remote
BUILD_ACP_RC=0
$ sha256sum /tmp/lane-bridge-promote2/bin/bridge /tmp/lane-bridge-promote2/bin/acp-remote
045774337007ecce5d4e0d670936e0fed67ca40ae51057746db8a7a359e1c83f  /tmp/lane-bridge-promote2/bin/bridge
3ca9d24679306e31b4d1f58cc1f3e61e4ad2a3eb93c4f5a8c74484b099682d3e  /tmp/lane-bridge-promote2/bin/acp-remote
```

### 5.2 关键 Go 包测试（21 包，rc=0）

```text
$ go test -p 2 -count=1 -timeout=450s ./cmd/bridge ./cmd/acp-remote ./cmd/deploy-manifest ./internal/artifact ./internal/agents ./internal/archive ./internal/server ./internal/deploymanifest ./internal/channelhealth ./internal/lanequeue ./internal/laneqsink ./internal/dashcollect ./internal/credevents ./internal/stateowner ./internal/credbroker ./internal/credtools ./internal/dash ./internal/sched ./internal/lanelledger ./internal/credgate ./internal/relay ./internal/branchcleanup
GO_TEST_RC=0
ok  	github.com/stickland1101/bridge/cmd/bridge	42.801s
ok  	github.com/stickland1101/bridge/cmd/acp-remote	116.924s
?   	github.com/stickland1101/bridge/cmd/deploy-manifest	[no test files]
ok  	github.com/stickland1101/bridge/internal/artifact	1.152s
ok  	github.com/stickland1101/bridge/internal/agents	0.156s
ok  	github.com/stickland1101/bridge/internal/archive	0.130s
ok  	github.com/stickland1101/bridge/internal/server	37.405s
ok  	github.com/stickland1101/bridge/internal/deploymanifest	0.382s
ok  	github.com/stickland1101/bridge/internal/channelhealth	1.768s
ok  	github.com/stickland1101/bridge/internal/lanequeue	32.586s
ok  	github.com/stickland1101/bridge/internal/laneqsink	1.711s
ok  	github.com/stickland1101/bridge/internal/dashcollect	2.788s
ok  	github.com/stickland1101/bridge/internal/credevents	2.046s
ok  	github.com/stickland1101/bridge/internal/stateowner	1.771s
ok  	github.com/stickland1101/bridge/internal/credbroker	178.203s
ok  	github.com/stickland1101/bridge/internal/credtools	26.262s
ok  	github.com/stickland1101/bridge/internal/dash	32.870s
ok  	github.com/stickland1101/bridge/internal/sched	7.523s
ok  	github.com/stickland1101/bridge/internal/lanelledger	2.460s
ok  	github.com/stickland1101/bridge/internal/credgate	1.315s
ok  	github.com/stickland1101/bridge/internal/relay	3.481s
ok  	github.com/stickland1101/bridge/internal/branchcleanup	2.283s
```

### 5.3 deploy Python 测试（辅助门禁）

```text
$ python3 -m unittest deploy/test_deploy_manifest.py deploy/test_manifest_compare.py deploy/test_deploy_atomic.py deploy/test_promote_manifest_check.py
Ran 42 tests in 31.964s
OK (skipped=1)
PYTEST_RC=0
```

### 5.4 冒烟：`cmd/bridge` + `internal/dash` 真启动（隔离端口 127.0.0.1:19731）

模块：`cmd/bridge`（`dash` 子命令）与 `internal/dash` HTTP 接口；隔离 `HOME`/`TMPDIR`/`backends.json={"backends":[]}`/`-auth-file`（0600 测试凭据，输出已脱敏）。启动命令要点：

```text
HOME=/tmp/lane-bridge-promote2/dash-smoke/home TMPDIR=/tmp/lane-bridge-promote2/dash-smoke/tmp \
  /tmp/lane-bridge-promote2/bin/bridge dash \
  -listen 127.0.0.1:19731 -interval 1 -history 5 \
  -config /tmp/lane-bridge-promote2/dash-smoke/backends.json \
  -auth-file /tmp/lane-bridge-promote2/dash-smoke/auth -agents=false
```

真请求结果原文（日志 `/tmp/lane-bridge-promote2/logs/dash-smoke.txt`，脱敏）：

```text
PID=74742 PORT=19731
READY=1
NOAUTH_HEALTHZ_HTTP=401
AUTH_HEALTHZ_HTTP=200
HEALTHZ_BODY={"ok":true}
STATE_HTTP=200
STATE_BYTES=24655
STATE_JSON_OK=1
STATE_TOP_KEYS=backends,codeg_connections,data_sources,devices_on,events_err,exec_queue_on,exec_queue_status,failures,history_err,lane_queue,lane_queue_on,me,overview,queue,registry,relay,rev,sched,session_reconcile,session_transcripts,sessions,tasks_on,three_pool,ts,version
STATE_ts=1797642172
STATE_sessions_TYPE=list_LEN=0
STATE_lane_queue_TYPE=dict_LEN=5
STATE_relay_TYPE=dict_LEN=5
STATE_sched_TYPE=dict_LEN=23
STATE_backends_TYPE=list_LEN=0
STATE_failures_TYPE=list_LEN=0
STATE_events_err=事件文件不可读: open /tmp/lane-bridge-promote2/dash-smoke/home/.local/state/bridge/sessions.jsonl: no such file or directory
PATH_/healthz_HTTP=200 CT=application/json; charset=utf-8 BODY={"ok":true}
PATH_/healthz/_HTTP=200 CT=application/json; charset=utf-8 BODY={"ok":true}
PATH_/dash/healthz_HTTP=200 CT=application/json; charset=utf-8 BODY={"ok":true}
PATH_/dash/healthz/_HTTP=200 CT=application/json; charset=utf-8 BODY={"ok":true}
bridge dash 已启动: http://127.0.0.1:19731/  采集 1s · 历史 5 点 · 认证 Basic <redacted-user>
  趋势历史: /tmp/lane-bridge-promote2/dash-smoke/home/.local/state/bridge/dash-history.jsonl (legacy writer=false)
  串行闸门: /tmp/lane-bridge-promote2/dash-smoke/home/memmon/queue_state.json
  Lane 队列: /tmp/lane-bridge-promote2/dash-smoke/home/.local/state/bridge/lane-queue.db
  日志源: 8 配置 · 0 自动发现
DASH_RC=0
```

说明：`NOAUTH_HEALTHZ_HTTP=401` 是启用 Basic auth 后未带凭据的预期拒绝；带测试凭据的 `/healthz`、`/api/state` 与四个 healthz 变体均 200；`backends_len=0` 及 `events_err` 为隔离环境无真实后端/事件文件的预期形态，不代表生产数据面已验证。

### 5.5 Manifest 工具真跑（模块：`deploy/deploy-manifest.py`、`deploy/promote-manifest-check.py`、`deploy/deploy-atomic.py`）

- `deploy-manifest.py` 生成候选 manifest：`MANIFEST_GEN_RC=0`；
- `promote-manifest-check.py`：`PROMOTE_CHECK_RC=2`，`status=UNKNOWN`（见 §3 原文）；
- `deploy-atomic.py preflight`：`PREFLIGHT_RC=2`，`status=UNKNOWN`（见 §3 原文）；
- 均为真实命令执行，UNKNOWN 按护栏停放而非判 PASS。

## 6. 新问题

无（本 lane 未发现新的代码/集成回归）。已知阻塞为 §3/§4 的 manifest 五件套 UNKNOWN、known-good/rollback 缺失等部署前置缺口；另有任务背景中已结算的 6393 manifest-healthz 核验（schema/healthz 对 beta 为祖先 no-op）作为已结算事实记录，不重复开题。

## 7. 范围与自核

- 只推本任务分支 `fix/bridge-beta-promote-integrate2-20261219`（含本报告与候选 manifest 的结算提交），未推 `main`/`beta`，未 force，未删除分支，未部署。
- 推送后以 `git ls-remote origin refs/heads/fix/bridge-beta-promote-integrate2-20261219` 自核远端分支头与本地 `HEAD` 一致（结果见结算输出）；本报告内的基线/集成头为报告提交前 `65737f2`。

`BRIDGE-BETA-PROMOTE-INTEGRATE2-DONE`
