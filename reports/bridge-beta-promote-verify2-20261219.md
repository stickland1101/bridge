# Bridge beta 提升定版核验（verify2）— 2026-12-19

- 任务分支：`fix/bridge-beta-promote-verify2-20261219`
- Marker：`BRIDGE-BETA-PROMOTE-VERIFY2-DONE`
- 性质：定版核验报告 + 真跑冒烟；**只推本报告分支**，未合并 `beta`、未合并/推送 `main`、未部署、未整提、未删远端分支、未改共享 `/work/bridge`。
- 核验起时：`2026-12-19T06:13:05Z`；因会话迁移重建当前隔离环境后复跑冒烟；推送前末次远端头核对：`2026-12-19T06:50:30Z`。
- 隔离 clone：`/work/bridge-beta-verify2-d56c4b3b/repo`（唯一后缀 `d56c4b3b`）；会话临时目录：`/tmp/verify2-d56c4b3b`。共享 `/work/bridge` 仅只读复核。

## 0. Gate0 与 clone 配方

| 检查 | 结果 |
|---|---|
| hostname | `3d55171a43c6`（12-hex 仅环境标识，不作沙箱单独证明） |
| `/work` 与目标仓正面核验 | `/work` 存在；`git -C /work/bridge rev-parse --is-inside-work-tree` → `true`；`/work/bridge` 当前 `HEAD=ea5115e` |
| 磁盘 | `df -BG /work` → overlay 108G，Avail ≥ 103G（远超 20G） |
| git 通路 | `credential.helper=!cred-git-helper`；全局 `url.*.insteadOf` 已把 `https://github.com/`、`git@github.com:` 重写到 `https://code.stickland.top/v1/cred/v1/git/git/github/`（另含 cnb）；隔离 clone 经 broker，未匿名 clone、未读/打印任何真实密钥 |
| clone 配方 | 独立 `git init` + 明确单个 refspec、`--filter=tree:0 --no-tags` 分别取 `beta`、`main`；未 `--unshallow`、未全量取回、未做懒取回全量比对 |
| 会话迁移说明 | 网关旧租约中断/会话迁移导致先前 `/tmp/bridge-verify2-d56c4b3b` 克隆消失；按磁盘现状在 `/work` 唯一后缀重建隔离 clone，后续全部核验、测试与冒烟均在当前 clone 实跑，未假设旧路径工作仍存在 |

## 1. 顶点、拓扑与祖先方向

`git ls-remote origin refs/heads/main refs/heads/beta` 原文（06:13:05Z 首次、06:21:27Z、06:46:41Z、06:50:30Z 四次一致）：

```text
fb5553d471bdf09e2ac280662033ba4334b24b71	refs/heads/beta
ea5115e09b2ee8792a777b5d189e8d25200c766b	refs/heads/main
```

- `origin/main = ea5115e09b2ee8792a777b5d189e8d25200c766b`（PR #41 合并头；与任务所述现网已部署 `ea5115e` 一致）
- `origin/beta = fb5553d471bdf09e2ac280662033ba4334b24b71`（父：`b81e69d` + `f70b834`，relay-detach semantic merge 报告合入；任务提示 merge-BP 6504 在飞，以上为核查时刻头）
- `git merge-base --all origin/main origin/beta` = **两个共同基**：`348f7e557f2931a72166959622d8254ad35eb319`、`3ba91432fe6b5469f352c45a13847d27d715ef1a`（criss-cross；后续计数/重放必须保留 `--all`，不能只引用默认单基）
- 祖先方向：`merge-base --is-ancestor origin/main origin/beta` → rc=1（否）；`... origin/beta origin/main` → rc=1（否）。**main/beta 已双向分叉，beta 不是 main 后继，main 也不是 beta 祖先。**
- 独有提交：`git rev-list --count origin/main..origin/beta` = **20**（11 非 merge + 9 merge）；`origin/beta..origin/main` = **6**（3 非 merge + 3 merge，全部为 PR#41 checkout UNKNOWN 修复及报告）。
- 合前冲突模拟：`git merge-tree --write-tree origin/main origin/beta` → **rc=0**，结果树 `dcfe44f950c09f6df4e366078ca0c0563a7bceb0`；结果同时保留 main 侧 `cmd/acp-remote/checkout_origin_unknown_test.go` 等 PR#41 修复与 beta 侧新增测试/脚本/报告，无文本冲突。

## 2. beta-only 20 提交按族分组与逐族定版

| 族 | beta-only 提交（时间 UTC / SHA） | 实际变化 | 定版判定 |
|---|---|---|---|
| **deploy-manifest 五件套** | `91f518c` merge BN 04:43:54 | 五件套 pin/probe 代码+测试+报告；与 main 同路径文件内容**逐一 SAME**（经 PR#41 `ca71d4a`/`3ba9143` 已在 main） | **整提自然吸收 / 无需 cherry-pick**；代码零增量，不作为重复合入 |
| **dash-unified / owner-lock collect** | `576d9b8` 04:29:56；`667d032` 04:30:51；`59d43f7` merge BN 04:43:54 | 仅测试（`internal/dashcollect/collect_test.go`、`internal/stateowner/owner_test.go`）+ 验收脚本追加强化 + 报告；无生产运行时差异 | **整提**（测试/证据随 beta 带入；无需 cherry-pick） |
| **dispatch / spawn-cancelled recurrence** | `500dc49` 04:32:41；`fcf5a74` merge BN 04:43:53 | 验收脚本 + overlay fixture + 报告；运行时修复 `99614b0` 已是 main+beta 共同祖先 | **整提**（只带验收证据；不重复修复代码） |
| **relay-detach semantic** | `f00aee2` 04:22:56；`adea86b` merge BN 04:43:53；`f70b834` 06:03:51；`fb5553d` 06:04:13 | 报告/合并提交；beta 既有 `c1f9349` 实现及回归已同时是 main/beta 祖先；源支 `2886565` 冲突且语义等价/较弱 | **整提报告合并历史**；源支 `fix/relay-detach-backend-stream-20261219@2886565` **作废**（不强解冲突、不 cherry-pick） |
| **branch-cleanup batch5 / batch6** | `603970f` 04:10:42；`0bafc64` 04:43:55；`251a354` 04:52:44；`73182c2` 04:54:14；`f89fa5d` 05:15:56 | 仅报告/TSV/合并提交；batch6 记录 0 删除、110 heads | **整提**（纯文档，无需 cherry-pick） |
| **merge batch 结算（BM/BN/BO 历史）** | `011fbd3` 04:31:53；`6d9914c` 04:57:48；`073b67c` 04:58:28；`caaec1c` 05:15:56；`b81e69d` 05:15:57 | merge/report 提交，无独立运行时增量 | **整提**（保留历史合并链，避免逐条 cherry-pick 重复历史） |
| **laneq** | 0 个 beta-only 运行时提交；beta 与 main 在 `cmd/bridge/laneq.go`、`internal/lanequeue/*`、`deploy/*/laneq.env.example`、`deploy/systemd/bridge-laneq-sink.service`、`scripts/laneq-shadow-cutover-acceptance.sh` 零 diff | 无新增 laneq 变更；shadow NO-GO 残留仍在（见 §4） | **整提不夹带 laneq 变更；维持未切流/HOLD** |
| **cred-secrets** | 0 个 beta-only 提交（无 beta 侧 cred 文件差异） | 既有 cred 集成分支/报告已在共同历史 | **无增量，无需操作** |
| **quarantine** | 0 个 beta-only 提交（beta 与 main 差异无 quarantine 运行时文件） | main 侧 PR#41 修复需在整提时保留 | **整提保留 main 侧，不 cherry-pick** |
| **dash 其他/前端** | 0 个 beta-only 前端代码提交 | 无前端改动 | 无操作 |

**代码差异结论（two-dot `origin/main origin/beta`）**：beta 相对 main 仅新增 2 个测试文件改动、2 个验收脚本、1 个 fixture 与报告；非测试 Go 差异只有 main 侧 3 个文件（`cmd/acp-remote/main.go`、`internal/sched/checkout.go`、`internal/sched/checkout_origin.go`）以及对应 main 测试——即 **beta 缺少 main 的 PR#41 checkout 修复，而没有 beta 独有的生产 Go 代码新增**。因此整提必须是 `merge --no-ff beta -> main`（保留 main 侧 PR#41），**绝不能用 beta 树覆盖 main**。

## 3. Manifest 五件套 UNKNOWN 逐项消解/保留

候选 manifest：`reports/bridge-beta-promote-integrate2-20261219-manifest.json`（`release_id=integrate2-beta-65737f2`，`created_at=2026-12-19T01:03:52Z`，sha256 `a519205f0770ca1ad3cf1e171e6bae0432bd28f1299e80f775edef6226503adc`）。该文件针对旧快照，不是当前 main `ea5115e` 或 beta `fb5553d` 的最终头制品；以下逐项实测本环境可得性。

| 五件套项 | manifest 现值 | 本机正面探测（不读密钥） | 定版 |
|---|---|---|---|
| `bridge_image` | `tag=UNKNOWN, sha256=UNKNOWN` | `docker/podman/nerdctl` 均 absent；`BRIDGE_IMAGE_REF`、`CONTROL_IMAGE` 均 unset | **仍 UNKNOWN**；需控制面/宿主机 deploy owner 提供真实 image ref/tag + digest |
| `acp_remote` | `version=UNKNOWN, sha256=3ca9d246...682d3e` | 生产缓存 `/home/collin/.local/share/codeg/acp-binaries/pi-remote` absent；`BRIDGE_ACP_REMOTE_BIN` unset | **version 仍 UNKNOWN**（sha 仅为旧候选 manifest 记录，非当前生产绑定）；需 codeg 缓存 owner 提供版本/tag+sha |
| `lease_bin` | `version=UNKNOWN, sha256=UNKNOWN` | `/data/lease/bin/bridge` absent；`BRIDGE_LEASE_BIN` unset | **仍 UNKNOWN**；需租约卷/宿主运维提供真实 artifact version+sha |
| `local_bin` | `version=UNKNOWN, sha256=UNKNOWN` | `/root/.local/bin/bridge`、`/home/collin/.local/bin/bridge`、`/tmp/.local/bin/bridge` 均 absent；`BRIDGE_LOCAL_BIN` unset；`/usr/local/bin/bridge` 存在但不是目标 `~/.local/bin` 制品 | **仍 UNKNOWN**；需服务账号/unit 运维提供 `ExecStart` 实际路径 version+sha |
| `colab_harness` | `tag=UNKNOWN, sha256=eb09081d...5a970f` | `/work/colab-lab/harness` 目录 present；`VERSION`/`version`/`harness.version` sidecar 均 absent；`COLAB_HARNESS_PATH` unset | **tag 仍 UNKNOWN**（不拿目录或 git 头冒充 release tag）；需发布 owner 提供 release tag/sidecar |
| 附加缺口：`config.keys` / `known_good` / `rollback` | `config.keys=[]`、`known_good=null`、`rollback={}` | `/etc/bridge`、`/home/collin/.config/bridge`、`/home/bridge/.config/bridge` 均 absent | **缺口未闭合**：需采集生产 config 键哈希（只记 hash）、known-good 与 previous manifest/rollback |

实跑候选 manifest 校验与门禁原文（当前 beta 树）：

```text
$ deploy-manifest validate --manifest reports/bridge-beta-promote-integrate2-20261219-manifest.json
MANIFEST_VALID release_id=integrate2-beta-65737f2
VALIDATE_RC=0

$ deploy-manifest precheck --manifest ... --observe-dir <empty>
PRECHECK UNKNOWN release_id=integrate2-beta-65737f2
UNKNOWN bridge_image expected=UNKNOWN@UNKNOWN reason=component artifact missing
UNKNOWN acp_remote expected=UNKNOWN@3ca9d246...682d3e reason=component artifact missing
UNKNOWN lease_bin expected=UNKNOWN@UNKNOWN reason=component artifact missing
UNKNOWN local_bin expected=UNKNOWN@UNKNOWN reason=component artifact missing
UNKNOWN colab_harness expected=UNKNOWN@eb09081d...5a970f reason=component artifact missing
PRECHECK_RC=2

$ python3 deploy/deploy-atomic.py preflight --manifest ... --json
{"status":"UNKNOWN","manifest_sha256":"a519205f...6503adc","release_id":"integrate2-beta-65737f2","reason":"component bridge_image: tag/sha256 missing or UNKNOWN; acp_remote version; lease_bin version+sha256; local_bin version+sha256; colab_harness tag","readback":null,"drift":null}
PREFLIGHT_RC=2
```

**UNKNOWN 未当 PASS；部署/提升判定：NO-GO / HOLD。** 整提后必须按最终合并头重建 manifest，五件套、config.keys、known_good、rollback 补齐且 validate/precheck/preflight rc=0 后才可评估 canary/部署。

## 4. laneq shadow NO-GO 残留核

- beta 与 main 的 laneq 生产/配置/脚本/测试路径零 diff（`git diff --quiet origin/main origin/beta -- ...` rc=0）；当前 beta 增量没有新增 laneq 代码或放宽默认值。
- 默认仍为安全 shadow：`cmd/bridge/laneq.go` 默认 `BRIDGE_LANE_SINK_MODE=shadow`；`-sink-mode real` 必须显式指定；`internal/lanequeue/shadow_isolation.go` 对 shadow 模式显式隔离路径 fail-closed（拒绝生产/共享 state）；`deploy/systemd/bridge-laneq-sink.service` 固定 `-sink-mode shadow`。
- **残留 NO-GO 原样存在**：`scripts/laneq-shadow-cutover-acceptance.sh` 既有实跑 `rc=2, pass=7 fail=0 unknown=6`（缺真实隔离 queue/ledger/sink 备票/补位/双派/shadow sink 证据）；shadow-fix 报告另有 2 项环境 UNKNOWN（`runtime.backends_json`、`runtime.deployment_manager`）。本任务未启用 laneq、未产生真实 shadow 数据，不能将 unknown 改写为 PASS。
- 结论：laneq shadow 维持 **NO-GO（未切流）**，不阻塞本次代码整提（默认 disabled/fail-closed），但属于上线切流前独立后置门禁；上线时必须不设 `BRIDGE_LANE_ALLOW_REAL=1`，等真实隔离 shadow 验收 `rc=0, unknown=0` 后再切流。

## 5. 冒烟（真跑，模块 + 命令 + 原始结果脱敏）

环境：隔离 checkout `/work/bridge-beta-verify2-d56c4b3b/repo` @ `fb5553d`；`TMPDIR=/tmp/verify2-d56c4b3b/tmp`、`GOCACHE=/tmp/verify2-d56c4b3b/gocache`；使用合成空配置与假口令，未触生产状态/凭据。

### 5.1 构建与关键包测试

```text
$ go build -o /tmp/verify2-d56c4b3b/smoke/bridge ./cmd/bridge
BUILD_BRIDGE_RC=0
$ go build -o /tmp/verify2-d56c4b3b/smoke/deploy-manifest ./cmd/deploy-manifest
BUILD_DM_RC=0

$ go test ./internal/deploymanifest ./internal/dashcollect ./internal/stateowner ./internal/lanequeue -count=1
ok  github.com/stickland1101/bridge/internal/deploymanifest 0.906s
ok  github.com/stickland1101/bridge/internal/dashcollect 5.494s
ok  github.com/stickland1101/bridge/internal/stateowner 4.312s
ok  github.com/stickland1101/bridge/internal/lanequeue 38.648s
GO_TEST_RC=0

$ go test ./internal/relay -count=1
ok  github.com/stickland1101/bridge/internal/relay 6.997s
RELAY_TEST_RC=0

$ python3 -m unittest deploy/test_deploy_manifest.py deploy/test_deploy_atomic.py
Ran 29 tests in 95.597s
OK (skipped=1)
PY_TEST_RC=0
```

### 5.2 `bridge` 二进制真实启动 + `/healthz` + `/api/state` 真调用

```text
$ bridge version
bridge dev
VERSION_RC=0

# 真实启动隔离 dash（loopback 随机端口，隔离 HOME，假 auth admin:pw）
HEALTHZ_GET_RC=0 HEALTHZ_HTTP=200 HEALTHZ_BODY={"ok":true}
STATE_GET_RC=0 STATE_HTTP=200 STATE_BYTES=24081
STATE_JSON_VALID=1 TOP_KEYS=backends,codeg_connections,data_sources,devices_on,events_err,exec_queue_on,exec_queue_status,failures,history_err,lane_queue_on,me,overview,queue,registry,relay,rev,sched,session_reconcile,session_transcripts,sessions,three_pool,ts,version
DASH_PROCESS_WAIT_RC=0
```

未认证 `/healthz` 返回 401（预期门禁），带假 auth 后 `200 {"ok":true}`；`/api/state?full=1` 为合法 JSON（24081 bytes）。冒烟判定：**PASS**（仅针对 beta `fb5553d` 候选树；未部署、未对最终 merge head 重跑）。

## 6. 供 PR 支清单与起时

核验起时：`2026-12-19T06:13:05Z`；下表时间为各支 tip 提交时间（UTC）与当前远端头（06:50:30Z 核对）。

| 供 PR / 分支 | tip（完整 SHA） | tip 时间（起时） | 与 main/beta | 定版建议 |
|---|---|---|---|---|
| `refs/pull/41/head`（PR#41，已合 main） | `9024efc20e1c24cffcd4e2190b6914995e3d3f65` | 2026-12-19T04:46:23Z | main=ancestor；beta 否（其 6 个提交为 main-only） | **已合 main/现网 ea5115e**；整提 beta→main 时保留这 6 提交，不重复/不回退 |
| `origin/beta`（本次整提供体） | `fb5553d471bdf09e2ac280662033ba4334b24b71` | 2026-12-19T06:04:13Z | 非 main 祖先；20 beta-only / 6 main-only | **整提 GO（代码）**：`merge --no-ff origin/beta` 到 main；保留 main PR#41；merge-tree rc=0；**不 cherry-pick、不作废** |
| `fix/relay-detach-semantic-merge-20261219` | `f70b834256d8fb2a0598be60cba97a1012c9f4ef` | 2026-12-19T06:03:51Z | beta=ancestor（0 独有），已随 fb5553d 入 beta | **已被 beta 吸收/无需再合** |
| `fix/relay-detach-backend-stream-20261219` | `28865652552a8a7a9d128b2aede4da7967abd740` | 2026-12-18T22:29:40Z | main=否、beta=否；1 独有，冲突且 beta `c1f9349` 等价更优 | **作废**：不整提、不强解冲突、不 cherry-pick |
| `fix/merge-bridge-batch-bo-20261219` | `5cbb4310697fe1ccba424621039ac0feb2f59552` | 2026-12-19T05:42:08Z | main=否、beta=否；相对 beta 1 独有（`reports/merge-bridge-batch-bo-20261219.md`，基于 beta `b81e69d`） | **待 merge lane 按批结转**（纯报告；在飞，不纳入当前 beta-only 20） |
| `fix/branch-cleanup-batch7-20261219` | `272dd5a5a96a5f8d9c6df7c00736f14a0876cc12` | 2026-12-19T05:44:52Z | main=否、beta=否；基于 main `ea5115e`，相对 beta 含 main-only 6 + 1 报告提交 | **待独立 PR/merge lane 核验**（纯报告；不要盲目合 beta 以免带入未排序 main 链路） |
| `fix/dash-reconcile-bypool-20261219` | `372bb45ead7c041d1adf64e8f1582d69ab34e6bd` | 2026-12-19T05:37:36Z | main=否、beta=否；改 `internal/dash/session_reconcile.go` 及测试 | **未纳入本次 beta 增量；需独立评审/测试后另案 PR** |
| `fix/windows-native-lane-20261219` | `3ac0fc3860ddf9f47d708bdf1ec2b61ebf886cec` | 2026-12-19T05:40:42Z | main=否、beta=否；改 Windows/serve 多文件 | **未纳入本次 beta 增量；需独立评审/测试后另案 PR** |
| `fix/laneq-auto-settle-20261219` | `cf9fd87f927a37c4c00394d0f926d4deade31e57` | 2026-12-18T18:05:35Z | main=否、beta=否；与 beta 4 独有差 | **未纳入本次整提；laneq 相关另行核验，不擅自合入** |
| `fix/laneq-dispatch-sink-20261219` | `58bfdbfb6c5738a6762640677684a61f92bdc0ac` | 2026-12-18T17:56:58Z | main=否、beta=否；与 beta 2 独有差 | 同上，另案核验 |
| `fix/laneq-inflight-ledger-20261219` | `9aadab954c47c0cf42403ec9f7440119a1b87689` | 2026-12-18T18:44:34Z | main=否、beta=否；与 beta 2 独有差 | 同上，另案核验 |
| `fix/disk-retention-verify-20261219` | `d81b2dcbd54fa6b1cb907154292a9ffa49ffc53d` | 2026-12-19T05:07:27Z | main=否、beta=否；基于 main 的报告支（1 独有 vs main） | 待报告支归并；不在 beta-only 20 |
| `fix/retention-delete-to-main-20261219` | `97ad6c843714751cb8969bfc05c5d58f8a441939` | 2026-12-18T16:28:36Z | main=否、beta=否；4 独有 | 未纳入，另案核验 |
| `fix/transcript-archive-disk-20261219` | `bf9845ca35aea9016d206a9f020245302864bb5f` | 2026-12-18T16:47:01Z | main=否、beta=否；2 独有 | 未纳入，另案核验 |
| `fix/canary-ea5115e-bridge-20261219` | `ea5115e09b2ee8792a777b5d189e8d25200c766b` | 2026-12-19T04:49:16Z | 与 main 同头 | canary 用分支，无新内容 |

> 其他 refs/pull/37、38、40 均为 main 已合历史（`d51f809`、`b4b9d08`、`595493b`），无需重复操作；`fix/branch-cleanup-batch5/6` 等源支远端已不在 heads 快照中（其 tip 已作为 beta 历史/报告存在）。

## 7. 定版建议（供主会话定版）

1. **代码定版：整提 GO（whole-branch merge）**。将 `origin/beta@fb5553d...` 以 `--no-ff` 合并入 `main`，一次保留 20 个 beta-only 提交历史；**保留 main 侧 PR#41 `ea5115e` 的 6 个 checkout 修复提交**，不做逐提交 cherry-pick，不作废。
   - 合前核验已做：顶点/双 merge-base/祖先方向/独有计数/`merge-tree` rc=0/合并树内容核对（同时含 main PR#41 测试与 beta 新测试脚本；无冲突）。
   - 合后必须由集成/验证 lane 在**最终合并头**重跑构建、关键包 `go test`、真实 `bridge` `/healthz` 冒烟与 manifest/preflight（本报告冒烟只覆盖当前 beta 候选树 `fb5553d`）。
2. **作废/不纳入**：`fix/relay-detach-backend-stream-20261219@2886565`（冲突且语义被 beta `c1f9349` 更优实现覆盖）；其余未合入的 20261219 支（BO/批7报告、dash-reconcile-bypool、windows-native、laneq 旧支等）不在本次 beta-only 范围，另行按供 PR 清单核验，不混入整提。
3. **部署定版：仍 NO-GO / HOLD**。当前候选 manifest 陈旧且五件套 UNKNOWN（`bridge_image`、`acp_remote.version`、`lease_bin`、`local_bin`、`colab_harness.tag`）以及 config.keys/known_good/rollback 缺口未闭合；precheck/preflight rc=2 UNKNOWN 不得当 PASS。整提后按最终合并头重建 manifest，由对应 owner 补齐真实制品/版本/tag/sha、config 键哈希、known-good、rollback，跑至 validate/precheck/preflight rc=0 后再评估 canary/部署。
4. **laneq 定版**：维持 shadow 默认、**NO-GO 未切流**；不设 `BRIDGE_LANE_ALLOW_REAL=1`，真实隔离 shadow 验收 `rc=0, unknown=0` 前不得切流；此残留不是本次 beta 代码整提阻塞项，但为部署切流前置门禁。

## 8. 新问题 / 风险记录

1. **会话迁移**：旧租约中断导致 `/tmp` 隔离目录丢失；按迁移说明以磁盘现状在 `/work` 重建唯一后缀隔离 clone 并重新实跑全部测试/冒烟，未重做已完成报告内容、未假设旧路径保留。
2. **criss-cross 双 merge-base**：`348f7e5` 与 `3ba9143` 同时为共同基；任何后续 diff/计数必须注明 `--all`，避免默认单基误导。
3. **main/beta 双向分叉**：beta 不是 main 超集（缺 PR#41 6 提交）；只能合并保留 main，不可用 beta 树覆盖 main，也不要以 `merge-base --is-ancestor` 单侧误判。
4. **在飞头部风险**：merge-BP 6504 在飞，任务提示 beta 头可能继续前进；本报告 pin 为 `fb5553d`（06:50:30Z 复核未变），若合入前 beta 再前进必须重核增量并重跑门禁。
5. **当前候选 manifest 过期**：`integrate2-beta-65737f2` 非当前头，且五件套/配置/known-good/rollback 未闭合；部署必须 HOLD。

## 9. 推送与自核

- 仅推送本报告分支 `fix/bridge-beta-promote-verify2-20261219`（报告提交位于 `origin/beta@fb5553d` 之上，不推 main/beta、不合并、不部署）。
- 推送后以 `git ls-remote` 核验本支头与本地 HEAD 一致，并在最终结算回执记录精确 HEAD。

`BRIDGE-BETA-PROMOTE-VERIFY2-DONE`
