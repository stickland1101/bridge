# Bridge beta 推广最终定版评估（2026-12-19）

- 任务分支：`fix/bridge-beta-promote-final-20261219`
- 最终标记：`BRIDGE-BETA-PROMOTE-FINAL-DONE`
- 评估基线（只读 pin）：`origin/main=9351369ca1a5b189c06d2ae1cfe3e1d0e76bab06`，`origin/beta=eada12180309dcffb31ccab2d55549208551a33c`，`merge-base=65737f22d263830f3bee2408843ae22e5ca938f7`
- 证据快照：6432 `6ab1b6040e20d70ecbbdbb95ee3ca0646c2db9ac`（五件套 UNKNOWN5 复核）、6433 `10998727f653235b1237e7f2a2f0d1a974d5e8f4`（laneq cutover 复核与 shadow 验收脚本）、6434 `f5f94a1eb75246bba477b107ada8d99736112880`（BH 合批结算报告）
- 性质：**定版评估报告**；未部署、未合并 `main`、未推送 `main`/`beta`、未删分支；仅推送本任务分支。
- 隔离：`/work/bridge-promote1033`（唯一后缀 `1033`）；临时目录 `/tmp/bridge-promote1033-7cad1ee4`。远端经 broker capability 与 `insteadOf` 重写；报告不含任何凭据值。

## 1. 结论（先看）

| 维度 | 判定 | 依据 |
|---|---|---|
| beta-only 代码/集成 | **代码 GO；推荐整提（whole-promotion）** | 21 个 beta-only 提交中仅 `99614b0` 改运行时模块（5 文件，含 358 行新测试），其余为文档/脚本/配置示例/合并报告；`main...beta` 未发现需 cherry-pick 的冲突；现有测试与真实 dash 启动通过 |
| 部署（实际 roll out） | **NO-GO / HOLD** | 6432 五件套 UNKNOWN5 仍未补齐：`deploy-manifest validate` rc=0 仅证明 schema 合法；`precheck` rc=2、`deploy-atomic.py preflight` rc=2（status=UNKNOWN），缺 `bridge_image`/`acp_remote version`/`lease_bin`/`local_bin`/`colab_harness tag` 的真实制品绑定 |
| laneq shadow | **NO-GO，但可延后；不单独否决代码整提** | 6433 常驻 wiring/单实例/pause 为 GO；shadow 双跑 rc=2、pass=7 fail=0 unknown=6，缺真实隔离 queue/ledger/sink 证据。`95040d9` 未改生产默认、shadow 路径强制隔离、preflight 缺 env 故意失败关闭，故可保持 disabled 并作为切流前的独立后置门禁 |
| 6255/6244 等供 PR | 6244 已双含，作废/无需重复合；6351/6396/6412/6429 **无法映射** | 仓库、全部远端分支/提交与 beta 报告对后四个编号零命中且任务未给 SHA/分支；不得臆断或纳入整提范围 |

**一句话建议：整提 beta `eada121`（保留 main 侧 `595493b` 报告）到 main 作为代码推广范围；但部署保持 HOLD，直至最终合入头重新生成并补齐五件套 manifest、preflight rc=0，且 laneq shadow 在未取得 rc=0 前保持禁用。**

## 2. 6432 五件套证据逐项判定

6432 分支 `fix/deploy-manifest-unknown5-resolve-20261219` @ `6ab1b60` 的 acceptance rc=0 表示“证据核查脚本执行完成”，**不是部署门禁 rc=0**。候选 manifest 仍为旧 `release_id=integrate2-beta-65737f2`（main 侧文件 sha256 `a519205f0770ca1ad3cf1e171e6bae0432bd28f1299e80f775edef6226503adc`），并非 `eada121` 最终头。

| 组件 | manifest 现值 | 本机/既有证据 | 定版 |
|---|---|---|---|
| `bridge_image` | `tag=UNKNOWN, sha256=UNKNOWN` | 容器内无 docker/podman/nerdctl runtime socket，不能从主机推导 image ref/digest | **仍缺**；控制面/宿主机 deploy owner 用容器运行时或发布台账回填真实 image tag + digest |
| `acp_remote` | `version=UNKNOWN, sha256=3ca9d246...682d3e` | 无生产缓存目录/版本 sidecar；临时构建 sha `a5247fcc...` 只能作旁证，不能替代生产缓存证据 | **仍缺 version**；需提供实际部署 acp-remote 路径、sha256、version/tag |
| `lease_bin` | `version=UNKNOWN, sha256=UNKNOWN` | `/data` 租约卷不存在；`/usr/sbin/bridge` 是 iproute2 工具 | **仍缺**；租约卷/宿主运维提供真实 `/data/lease/bin/bridge` 的 version+sha256 |
| `local_bin` | `version=UNKNOWN, sha256=UNKNOWN` | `$HOME/.local/bin/bridge` 缺失；`/usr/local/bin/bridge`（`bridge 4c29f40`）不是目标路径制品 | **仍缺**；服务账号/unit 运维提供真实 `ExecStart` 路径、version、sha256 |
| `colab_harness` | `tag=UNKNOWN, sha256=eb09081d...5a970f` | 本地 `/work/colab-lab/harness` sha 与 manifest 一致，但无 VERSION/tag | **仅 sha 已核，tag 仍缺**；发布 owner 提供正式 release tag/sidecar |

结论：**五件套不完整（UNKNOWN5 未消除）**。配置 diff/known-good/rollback 也尚未补齐（6432 报告 §4/§5 明确不能把历史候选 manifest 当现网 known-good）。因此任何部署 GO 都必须是 **HOLD**；不得把 UNKNOWN 写成 PASS。

## 3. 6433 laneq 证据逐项判定与“是否阻塞整提”

6433 分支 `fix/laneq-cutover-unknown-resolve-20261219` @ `1099872`：

| 项 | 判定 | 说明 |
|---|---|---|
| 常驻 wiring | **GO（静态/配置核验）** | compose profile/systemd/entrypoint/healthcheck wiring 存在；`95040d9` 后零 diff；未改生产默认值 |
| 单实例 | **PASS（实现/既有真跑）** | `<queue>.serve.lock` 拒绝第二实例 rc=2；残余低风险：仓库无独立 Go 自动化测试锁定该 CLI 行为 |
| pause/resume rollback | **PASS（含运行注意）** | `queue_paused`/`pause_reason`/`pause_at_ms` 持久化，dispatcher tick 与逐 claim 重查暂停；自动结算在 pause 下仍运行 |
| shadow 双跑切流 | **NO-GO（待真实环境证据，不是代码 FAIL）** | `scripts/laneq-shadow-cutover-acceptance.sh` 实跑 `rc=2, pass=7 fail=0 unknown=6`；缺真实隔离 queue/ledger/sink 的备票≥6、补位≤1min、双派零、shadow sink 成功记录等证据 |
| 祖先确认 | `6384 shadow fix ca2b17b`、`6408 deploy-owner verify 95040d9` 已在 beta 历史 | 6433 §2 已核 |

**是否阻塞整个 promotion：否（可延后），但有前提。**
1. shadow wiring 与生产默认解耦：显式隔离路径，默认不启用 shadow/real 切流；`95040d9` 的 preflight 在缺 `BRIDGE_LANE_QUEUE`/`BRIDGE_DISPATCH_LEDGER` 时故意 NO-GO/失败关闭。
2. 整提/合入 main 只带代码与文档，不等于启用 shadow；上线部署时应保持 laneq 未切流（不得设置 `BRIDGE_LANE_ALLOW_REAL=1`），把 shadow 验收作为切流前独立门禁，取得 `rc=0、unknown=0` 后再 GO。
3. 若某部署 profile 默认启用 `bridge-laneq-sink.service` shadow 档，则该 profile 必须先满足 shadow 门禁，否则不得部署。当前沙箱无生产 docker/systemd/`laneq.env`，生产 laneq 运行路径仍为 UNKNOWN。

## 4. beta-only 提交清单与风险

`git log --reverse origin/main..origin/beta` 共 **21** 提交（`origin/main..origin/beta`；不是相对旧基线 `45db7a2` 的 17 个）。分类如下：

| # | 提交 | 类型 | 风险/说明 |
|---:|---|---|---|
| 1 | `3b1de7f` | premerge manifest-schema/cred-healthz 报告 | 低，纯文档 |
| 2 | `432c671` | merge batch BD | 低，文档增量 |
| 3 | `95040d9` | laneq shadow 隔离配置示例 + owner 测试 + cutover preflight 脚本 | 低；只改示例/脚本/测试，不改生产默认，缺 env 失败关闭 |
| 4 | `e3e39b2` | laneq deploy-owner verify 报告 | 低，文档 |
| 5 | `5333442` | batch BE no-op 结算报告 | 低，文档 |
| 6 | `8388cdd` | branch audit incremental3 报告/TSV/inventory | 低，文档/审计 |
| 7 | `4e1ce4a` | merge audit incremental3 | 低，文档增量 |
| 8 | `9ea9054` | merge batch BE no-op | 低，文档 |
| 9 | `45db7a2` | merge laneq deploy-owner verify + shadow NO-GO | 低，报告/脚本 |
| 10 | `6947bca` | batch BF 结算报告 | 低，文档 |
| 11 | `c44c7b7` | beta promote manifest2 证据报告 | 低，文档 |
| 12 | `6588f8c` | cred delete grant verify 报告 + 验收脚本 | 低，文档/脚本 |
| 13 | `340204a` | 外部 main/beta 推进记录 | 低，文档 |
| 14 | `99614b0` | **运行时修复：dispatch 瞬态 repo probe 失败在另一 lease 重试** | **中/高关注**；改 `cmd/acp-remote/{cred_repo_probe.go,main.go,migrate.go}`、`internal/sessionclient/pump.go`，新增 358 行 `cred_repo_probe_retry_test.go`，合计 +700/-53；外部直接落到 beta，需重点 canary（见下） |
| 15 | `e0a846f` | merge BG cred 报告 | 低，文档/脚本合并 |
| 16 | `da1fe75` | merge BG manifest2 报告 | 低，文档 |
| 17 | `d5fdd31` | merge BG batchbf 报告 | 低，文档 |
| 18 | `490efc6` | BG 结算报告 | 低，文档 |
| 19 | `a8e2d8d` | beta45 recheck 报告 | 低，文档（记录代码 GO/部署 HOLD） |
| 20 | `0750178` | merge beta45 recheck | 低，文档 |
| 21 | `eada121` | merge BH batch BG 结算报告 | 低，文档 |

风险结论：
- 21 个提交里只有 `99614b0` 改运行时代码，其余 20 个为报告/配置示例/测试/脚本/合并；`d5fdd31..eada121` 仅新增 `bridge-beta45-recheck` 与 `merge-bridge-batch-bg` 两份报告，无运行时变化。
- `99614b0` 已纳入 beta45 recheck 的代码 GO 依据（该快照 d5fdd31 已包含它），相关包测试通过；但其跨 `acp-remote` 探针、lease 迁移与 `sessionclient` pump，canary 必须专门覆盖。
- 与 `main` 的差异：`main...beta` 运行时代码/配置/脚本改动 12 文件，另有报告/审计文件新增与 main 侧旧 integrate2 报告两文件不在 beta；无证据显示冲突或需要丢弃 main 功能。推荐整提避免 cherry-pick 历史合并提交与重复旧 manifest。

## 5. 供 PR 清单与整提顺序

### 5.1 任务号映射与处置

| 任务号 | 映射 | 祖先状态 | 处置 |
|---|---|---|---|
| `6244` | PR #39 `fix/bridge-beta-promote-integrate-20261219` @ `4316cc91fc0ae08cc8e41a8b2ab5ba5fd9ee32cf` | 已是 `main` 与 `beta` 共同祖先（已核 `merge-base --is-ancestor` rc=0） | **作废/无需再合**；不单独 cherry-pick |
| `6351` | **未找到映射** | — | 无 SHA/分支/报告证据；不得猜测纳入 |
| `6396` | **未找到映射** | — | 同上 |
| `6412` | **未找到映射** | — | 同上 |
| `6429` | **未找到映射** | — | 同上 |
| （已知 main-only）`PR #40` | `9351369`（merge）+ `595493b`（integrate2 结算报告） | 仅 main；其父内容已含 `65737f2` 及 PR39/38 祖先 | 整提合并时保留 main 父链即可，不丢 `595493b` |
| （历史 PR #38/#37） | `b4b9d08` / `d51f809` | 已在 main 与 beta 祖先链 | 无需单独操作 |

> 6351/6396/6412/6429 在 beta 报告、远端 `refs/heads/*` 名称/提交信息与 `git grep` 中均零命中；本任务没有收到对应分支 head/SHA。若它们是本仓库未合入供支，需供方补 SHA/分支后再做祖先/merge-tree 核验并排序；在此之前整提范围仅覆盖当前 `origin/beta`。

### 5.2 推荐整提顺序（仅建议，本次未执行）

```text
0) 冻结 pin：main=9351369, beta=eada121；确认 6432/6433/6434 证据分支是否需先由 merge lane 合入 beta
   （6ab1b60、1099872、f5f94a1 当前均非 beta 祖先，仅文档/脚本，非运行时阻塞）
1) merge lane 将 origin/beta（eada121，21 commits）整提并入 main，保留 main 侧 595493b；
   推荐 --no-ff/PR 合并，不做逐提交 cherry-pick
2) 若 6351/6396/6412/6429 补来 SHA/分支：先逐支核验祖先与 merge-tree，再按供方给出的顺序并入；
   当前不得把它们写入本次 scope
3) 合入后由集成验证 lane 在最终 merge head 重新执行 build、Go/Python 测试、regress 与真 dash smoke
4) 以最终 main SHA 重新生成 manifest，补齐五件套、config.keys、known_good、rollback；
   deploy-manifest validate / precheck / deploy-atomic.py preflight 全部 rc=0 后才可改判部署 GO
5) laneq shadow 保持 disabled；需要切流时按 6433 §4.2 取得真实隔离证据并跑 acceptance rc=0 后再启用
```

## 6. 部署 canary checklist（改判 GO 前逐项满足）

1. **最终头**：main 整提后的最终提交重新走全仓构建 + 目标包测试 + `test/regress.sh`；禁止用旧 `65737f2`/`eada121` 快照冒充发布头。
2. **manifest 完整**：最终头生成新 manifest，`bridge_image` tag+digest、`acp_remote` version+sha256、`lease_bin` version+sha256、`local_bin` version+sha256、`colab_harness` tag+sha256 全部确定值；`deploy-manifest validate` rc=0、`precheck` rc=0、`deploy-atomic.py preflight` rc=0；补齐 `config.keys`、`known_good`、`rollback`。
3. **代码 canary（重点 99614b0）**：受控 lease/失败注入验证 repo probe 瞬态失败会在另一 lease 重试且不重复派发；覆盖 `cmd/acp-remote` migrate/main、`internal/sessionclient/pump`、`cmd/bridge`；观察日志无异常循环/泄漏。
4. **dash 真启动**：隔离 HOME/config/state，`/healthz` 200 `{"ok":true}`，`/api/state?full=1` 200 JSON，退出 rc=0。
5. **laneq 保持未切流**：`BRIDGE_LANE_ALLOW_REAL` 不启用；shadow preflight 保持失败关闭；若只验证常驻 wiring，确认单实例第二 serve rc=2、pause/resume 行为，并确认外层编排器在 pause 演练时不会按 unhealthy 自动重启。
6. **回滚点**：禁止把旧 `integrate2-beta-65737f2`（UNKNOWN5）当 known-good；由 deploy owner 提供实际生产 known-good manifest 后钉死 rollback；代码回滚基线可记录 `main=9351369`。
7. **任何 FAIL/UNKNOWN 继续 HOLD**；不把 UNKNOWN 改写为 PASS，不部署、不直推 main/beta。

## 7. 冒烟与测试（模块 + 确切命令 + 原始结果脱敏）

环境：`cd /work/bridge-promote1033`；`TMPDIR=/tmp/bridge-promote1033-7cad1ee4/tmp`；`GOCACHE=/tmp/bridge-promote1033-7cad1ee4/gocache`；候选 manifest 为 `git show origin/main:reports/bridge-beta-promote-integrate2-20261219-manifest.json` 写入临时文件（不写仓库）。未使用任何生产凭据/生产状态目录。

### 7.1 manifest CLI 与 preflight 实跑

```text
go build -o /tmp/bridge-promote1033-7cad1ee4/bin/deploy-manifest ./cmd/deploy-manifest
BUILD_DM_RC=0
go build -o /tmp/bridge-promote1033-7cad1ee4/bin/bridge ./cmd/bridge
BUILD_BRIDGE_RC=0

bin/deploy-manifest validate --manifest <tmp>/candidate-manifest.json
rc=0 原文:
MANIFEST_VALID release_id=integrate2-beta-65737f2

bin/deploy-manifest precheck --manifest <tmp>/candidate-manifest.json --observe-dir <tmp>/observe
rc=2 原文:
PRECHECK UNKNOWN release_id=integrate2-beta-65737f2
UNKNOWN bridge_image expected=UNKNOWN@UNKNOWN reason=component artifact missing
UNKNOWN acp_remote expected=UNKNOWN@3ca9d24679306e31b4d1f58cc1f3e61e4ad2a3eb93c4f5a8c74484b099682d3e reason=component artifact missing
UNKNOWN lease_bin expected=UNKNOWN@UNKNOWN reason=component artifact missing
UNKNOWN local_bin expected=UNKNOWN@UNKNOWN reason=component artifact missing
UNKNOWN colab_harness expected=UNKNOWN@eb09081d5fe97c0552fd18b30fff0d5675d2e81a0f38fd5f8b2de4a1475a970f reason=component artifact missing

python3 deploy/deploy-atomic.py preflight --manifest <tmp>/candidate-manifest.json --json
rc=2 原文（节选，脱敏）:
{
  "status": "UNKNOWN",
  "manifest_sha256": "a519205f0770ca1ad3cf1e171e6bae0432bd28f1299e80f775edef6226503adc",
  "release_id": "integrate2-beta-65737f2",
  "reason": "component bridge_image: tag missing or UNKNOWN; component bridge_image: sha256 missing or UNKNOWN; component acp_remote: version missing or UNKNOWN; component lease_bin: version missing or UNKNOWN; component lease_bin: sha256 missing or UNKNOWN; component local_bin: version missing or UNKNOWN; component local_bin: sha256 missing or UNKNOWN; component colab_harness: tag missing or UNKNOWN",
  "readback": null,
  "drift": null
}
```

### 7.2 dash 真启动 + 真 HTTP

```text
HOME=<tmp>/smoke/home bin/bridge dash -listen 127.0.0.1:47633 -interval 1 -history 5 \
  -config <tmp>/smoke/backends.json -state <tmp>/smoke/state/history.jsonl
启动日志原文:
bridge dash 已启动: http://127.0.0.1:47633/  采集 1s · 历史 5 点 · 认证 关闭（仅回环）
DASH_RC=0

curl -sS -o healthz.body -w '%{http_code}' http://127.0.0.1:47633/healthz
HEALTHZ_CURL_RC=0 HTTP=200 BODY={"ok":true}

curl -sS -o state.json -w '%{http_code} %{size_download}' 'http://127.0.0.1:47633/api/state?full=1'
STATE_CURL_RC=0 HTTP_BYTES=200 24756
STATE_JSON_OK=1 TOP_KEYS=25 HAS_BACKENDS=True HAS_QUEUE=True
```

### 7.3 测试

```text
go test -count=1 ./cmd/deploy-manifest ./internal/deploymanifest
GO_TEST_RC=0
?   github.com/stickland1101/bridge/cmd/deploy-manifest [no test files]
ok  github.com/stickland1101/bridge/internal/deploymanifest 0.369s

go test -count=1 ./internal/dash
GO_DASH_TEST_RC=0
ok  github.com/stickland1101/bridge/internal/dash 29.643s

python3 -m unittest discover -s deploy -p 'test_*manifest*.py'
PY_TEST_RC=0
Ran 29 tests in 14.211s
OK
```

补充：6432/6433/6434 原有报告已记录更广包测试（`cmd/acp-remote`、`internal/sessionclient`、`internal/lanequeue`、`internal/laneqsink`、`cmd/bridge`、dash smoke、laneq owner/serve/pause smoke）；本次基于 `eada121` 的独立实跑覆盖 manifest CLI/preflight、真实 dash 启动与 HTTP、deploymanifest/dash/29 项 deploy Python 测试，全部通过；生产 container/systemd/laneq 运行路径仍因沙箱缺失标 UNKNOWN，不写成 PASS。

## 8. 新问题（New issues）

| 级别 | 现象 | 证据 | 影响/建议 |
|---|---|---|---|
| 发布阻塞（确认） | 当前五件套仍 UNKNOWN5，manifest 仍绑定旧 `integrate2-beta-65737f2` | §2、§7.1：validate rc=0 但 precheck/preflight rc=2 | 部署保持 HOLD；最终头重新生成并由 deploy owner 补齐五件套/known-good/rollback |
| 已有门禁（确认） | laneq shadow 双跑无真实隔离数据，acceptance rc=2 unknown=6 | 6433 §5；beta 只有 `laneq-cutover-preflight.sh`（缺 env NO-GO），shadow acceptance 脚本 `1099872` 尚未合入 beta | 可延后；未取得 rc=0 前保持 disabled，不启 shadow/real 切流 |
| 输入缺失（新） | 任务给出的 `6351/6396/6412/6429` 无法映射到仓库分支/SHA/报告 | `git log`/`git grep`/远端 refs/报告检索零命中；仅 6244 可确定映射 | 不能纳入本次整提顺序；请供方补 head/SHA/分支；本报告明确标 UNKNOWN |
| 过程/运行风险（新） | `99614b0`（DISPATCH-PROBE-FAILED-RETRY）为外部直接落到 beta 的 700 行运行时改动，beta 树未见其专用报告 | `git show --stat 99614b0`；`merge-bridge-batch-bg` 报告仅注记其先于批次落 beta | 已由 beta45 recheck 覆盖并测试通过，但整提后必须作为 canary 重点；建议以后走独立供支+结算报告 |
| 运维风险（新） | laneq `pause` 后 healthcheck 要求 `paused=false`，人工 pause 可能被外层 autoheal/restart 拉回 | 6433 §3/§4.2、laneq deploy-owner verify 新问题第 4 条 | 演练/切流前必须关闭 autoheal 或在编排中区分合法人工 paused 状态 |
| 低风险缺口（新） | `laneq status` 子命令不存在（真跑 rc=2）；单实例拒绝缺独立 Go 回归测试 | 6433 §3、§6、§8 | 用 `list`/healthz/preflight 取证；后续补 second-serve CLI 回归测试 |
| 审计证据未合并（观察） | 6432/6433/6434 分支 tip `6ab1b60`/`1099872`/`f5f94a1` 均非 `main`/`beta` 祖先 | §1、`git merge-base --is-ancestor` | 纯报告/脚本，不阻塞运行时整提；若治理要求审计链完整，由 merge lane 合入 beta 后再整提 |

## 9. 交付与自核

- 本任务仅新增本报告并推送到 `fix/bridge-beta-promote-final-20261219`；未改任何业务代码、未部署、未合入/推送 `main` 或 `beta`、未删除远端分支。
- 标记：`BRIDGE-BETA-PROMOTE-FINAL-DONE`
- 结算状态：已结算，待合并。实际推送后的远端 head 自核记录见交付摘要（不将自身 commit hash 写死进报告以免自引用改变 hash）。
