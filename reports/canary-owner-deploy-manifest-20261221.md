# canary-owner deploy manifest 五件套 + 回滚点 + 部署后五表/canary 验收

- 分支：`fix/canary-owner-deploy-manifest-20261221`
- 基线：`53f7c50853d79db53b334b8c034315c16dfea26e`（`origin/main` PR #51）
- 回滚点：`f3d96344f2c4161f9efa5454f066d4bbc948657c`
- 隔离目录：`/tmp/lane-canarymf-2003/bridge`
- 结论：本路交付物已完成并推分支；**未合并 beta/main、未部署**（按任务边界；7540/7571 仍未合未部署，7576 `merge-rehearsal-b` 在飞未触碰）。生产 canary 仍是 **UNKNOWN**；
  五表真行验收当前必须 **FAIL**（先红），本路没有把 UNKNOWN/缺数据写成 PASS。

## 产物清单

| 文件 | 作用 |
| --- | --- |
| `reports/canary-owner-deploy-manifest-20261221-pins.json` | 五件套显式 pin 源与版本/sha 占位（全部 `UNKNOWN`） |
| `reports/canary-owner-deploy-manifest-20261221-manifest.json` | 由真实 `cmd/deploy-manifest` 生成的 v1 manifest（内嵌 pins + 回滚点） |
| `scripts/postdeploy-five-table-canary-acceptance.py` | 部署后只读验收：五表真行 + `deploy_canary_results` 判定；0/1/2 三态 |
| `scripts/acceptance-canary-owner-deploy-manifest-20261221.sh` | 本路红绿验收：真实构建两个 CLI，验证占位 UNKNOWN、fixture PASS/漂移 FAIL、回滚 commit、五表红/UNKNOWN/绿 |
| `reports/canary-owner-deploy-manifest-20261221.md` | 本报告 |

复用现有模块，未复制粘贴新实现：`cmd/deploy-manifest` / `internal/deploymanifest`、`deploy/deploy-manifest.py`、`deploy/deploy-atomic.py`、`cmd/bridge db migrate/deploy-canary-record`、`internal/bridgedb` 的 schema 与 canary 结果模型。
无凭据值写入 manifest/pins/报告/提交；manifest 的 config keys 为空，`BRIDGE_CRED_TOKEN` 未出现。

## 五件套占位与核法

manifest：`release_id=canary-owner-deploy-20261221`，`created_at=2026-12-21T12:24:59Z`，五个组件均为占位 `UNKNOWN` + 一对一显式 pin 探针源。

| 组件 | probe:source 占位 | manifest 占位 | 核法（部署 host 上实际观测后填 pins 再重建 manifest） | 不可观测时 |
| --- | --- | --- | --- | --- |
| `bridge_image` | `docker-image:bridge-control:local` | `tag=UNKNOWN, sha256=UNKNOWN` | `docker image inspect --format '{{.Id}}' "$BRIDGE_CONTROL_IMAGE"`（默认 `bridge-control:local`），去掉前缀 `sha256:` 得 64 hex；pin 填 `tag=<实际镜像 ref>`、`sha256=<image id>` | docker/镜像不存在 → precheck `UNKNOWN` |
| `acp_remote` | `file:/home/collin/.local/share/codeg/acp-binaries/pi-remote` | `version=UNKNOWN, sha256=UNKNOWN` | 用现有发现逻辑/`BRIDGE_ACP_REMOTE_BIN` 定位具体二进制 `<root>/<version>/linux-x86_64/acp-remote`；version 取 `<version>` 目录/`--version`，`sha256sum`；**把 pin source 改成具体二进制路径后填 version+sha**。根目录是发现根，无 sidecar 时探测返回 `version/tag unverifiable` → 保持 UNKNOWN，不猜版本 | 缓存未挂载/无具体二进制 → `UNKNOWN` |
| `lease_bin` | `file:/data/lease/bin/bridge` | `version=UNKNOWN, sha256=UNKNOWN` | 租约卷上 `sha256sum /data/lease/bin/bridge`；version 用 `BRIDGE_LEASE_VERSION`/sidecar/`bridge version` | 租约卷不存在 → `UNKNOWN` |
| `local_bin` | `file:/usr/local/bin/bridge` | `version=UNKNOWN, sha256=UNKNOWN` | 本次 owner 部署的 systemd `ExecStart` 与容器内路径均使用 `/usr/local/bin/bridge`；`sha256sum /usr/local/bin/bridge`，version 用 `BRIDGE_LOCAL_VERSION`/sidecar/`bridge version`（如实际目标不同用 `BRIDGE_LOCAL_BIN` 并在 pins 更新 source） | 文件不存在 → `UNKNOWN` |
| `colab_harness` | `file:/work/colab-lab/harness` | `tag=UNKNOWN, sha256=UNKNOWN` | 目录确定性哈希（`deploy/deploy-manifest.py::hash_path` 与 Go `hashDir` 同契约）；tag 取显式 `BRIDGE_COLAB_HARNESS_VERSION` 或 harness sidecar `VERSION`/`version`；不得用 git HEAD 冒充发布 tag | 缺 tag sidecar/env → `UNKNOWN` |

操作流程（部署前，由部署 lane 执行）：

```bash
# 1) 按上表观测真实值，填一份新的 pin file（字段：probe/source/(tag|version)/sha256）
# 2) 重建 manifest（复用现有生成器；rollback 点沿用/更新）
go run ./cmd/deploy-manifest build \
  --out reports/canary-owner-deploy-manifest-20261221-manifest.json \
  --observe-dir <empty-dir> \
  --release-id canary-owner-deploy-20261221 \
  --created-at <RFC3339> \
  --pin-file <filled-pins.json> \
  --rollback-json "$(cat <rollback.json>)"
# 3) 三态验证（0=PASS 1=FAIL 2=UNKNOWN）
go run ./cmd/deploy-manifest validate --manifest reports/canary-owner-deploy-manifest-20261221-manifest.json
go run ./cmd/deploy-manifest precheck --manifest reports/canary-owner-deploy-manifest-20261221-manifest.json \
  --observe-dir <empty-dir> --json
python3 deploy/deploy-atomic.py preflight --manifest reports/canary-owner-deploy-manifest-20261221-manifest.json --json
```

本机观测仅作探针有效性证据（**不是生产定值，未写入 pins**）：

- `local_bin` 实际观测到 `bridge 4c29f40@141b2fd0bce2d9fd5bca7d3352e8cb112e4aea1871409835dab886fed1112420`，但 manifest 期望仍为 `UNKNOWN`，所以 precheck 记 `UNKNOWN`。
- `colab_harness` 目录观测 sha256 `073bd2132b262d0a5867c4e1c3c488664009890afee89feac95cda87f02b469b`，无 tag sidecar，记 `UNKNOWN`。
- 本机无 docker、无 `/home/collin/.local/share/codeg/acp-binaries/pi-remote`、无 `/data/lease/bin/bridge`，对应三项探针证据均为 `UNKNOWN`。
- 没有沿用 12/19 旧 evidence 的 sha/tag（避免拿过期样本冒充当前部署值）。

## 回滚点 `f3d9634`

manifest 内 `rollback.point`：

```json
{
  "point_version": 1,
  "captured_at": "2026-12-21T12:24:59Z",
  "kind": "git-commit",
  "previous_manifest": null,
  "previous_manifest_sha256": "UNKNOWN",
  "previous_release_id": "main-f3d96344f2c4",
  "previous_known_good": null,
  "previous_components": {},
  "previous_config_keys": [],
  "rollback_commit": "f3d96344f2c4161f9efa5454f066d4bbc948657c",
  "status": "UNKNOWN",
  "reason": "rollback commit pinned; no deployed baseline manifest captured, artifact values stay UNKNOWN"
}
```

- 已核对象存在且为当前 HEAD 祖先：`git cat-file -t f3d9634...` = `commit`；`git log -1` = `Merge pull request #50 from stickland1101/fix/spawn-probe-transient-main-20261221`；`git merge-base --is-ancestor f3d9634... HEAD` = rc0。
- 诚实保持 `status=UNKNOWN`：没有可用的已部署 baseline manifest，故 `previous_components` 不伪造；`deploy-atomic.py preflight` 因此继续停在 UNKNOWN。真正部署前必须抓取上一版 manifest（或由部署 lane 提供 baseline）把 rollback point 变为可执行回滚记录。

## 部署后五表真行 / canary 判定验收脚本

`scripts/postdeploy-five-table-canary-acceptance.py`：

- 只读打开 SQLite：`file:<db>?mode=ro` + `PRAGMA query_only=ON`，不写库。
- 检查五表：`lanes`、`lane_events`、`dynconc_ticks`、`dynconc_state`、`dynconc_metrics`；任一表缺失或 `count(*) == 0` → `FAIL`。
- 检查 `deploy_canary_results` 最新一行（按 `observed_at_ms DESC, run_id DESC`）：
  - 四探针必须精确为 `spawn` / `capability_exact_repo` / `four_repo_read` / `insteadof`；
  - `overall=pass` 时四探针必须全 `ok=true` 且非 unknown，且 `rollback.attempted=false`；
  - `overall=unknown` 时不得有确定失败探针、必须存在 unknown 探针、不得尝试回滚 → 验收返回 `UNKNOWN`（rc2），绝不升级 PASS；
  - `overall=fail`、缺 canary 行、malformed JSON、回滚已尝试、`--expected-tag/sha256` 不匹配 → `FAIL`。
- 退出码：`0=PASS`（五表 >0 行且最新 canary pass），`1=FAIL`，`2=UNKNOWN`（SQLite 运维错误或 canary 明确 unknown）。任何 FAIL/UNKNOWN 都不会 PASS。

## 红绿实测证据

真实执行命令：`bash scripts/acceptance-canary-owner-deploy-manifest-20261221.sh`，总 rc：

```
ACCEPTANCE_CANARY_OWNER_DEPLOY_MANIFEST_RC=0
```

关键原始输出（脚本内真实构建/真实调用）：

```
BUILD_DEPLOY_MANIFEST_RC=0
BUILD_BRIDGE_RC=0
MANIFEST_CONTRACT_RC=0
ROLLBACK_COMMIT_GIT_CHECK=OK_ANCESTOR
TEMPLATE_VALIDATE_RC=0
TEMPLATE_PRECHECK_RC=2
TEMPLATE_ATOMIC_PREFLIGHT_RC=2
TEMPLATE_UNKNOWN_SHAPE_RC=0
PIN_BUILD_RC=0
PIN_VALIDATE_RC=0
PIN_PRECHECK_RC=0
PIN_ATOMIC_PREFLIGHT_RC=0
DRIFT_PRECHECK_RC=1
RED_MISSING_DB_RC=1
MIGRATE_EMPTY_DB_RC=0
RED_ZERO_ROWS_RC=1
ROWS_NO_CANARY_RC=1
RECORD_UNKNOWN_CANARY_RC=0
UNKNOWN_CANARY_RC=2
RECORD_PASS_CANARY_RC=0
GREEN_FIVE_ROWS_CANARY_RC=0
EXPECTED_TAG_MISMATCH_RC=1
```

先红（现网状态对应五表 0 行）：真实 `bridge db migrate` 生成 schema 13 空库，再跑验收脚本：

```
POSTDEPLOY_FIVE_TABLE_CANARY_ACCEPTANCE
DB path=/tmp/.../empty.db exists=1
TABLE lanes rows=0 status=FAIL reason=zero rows
TABLE lane_events rows=0 status=FAIL reason=zero rows
TABLE dynconc_ticks rows=0 status=FAIL reason=zero rows
TABLE dynconc_state rows=0 status=FAIL reason=zero rows
TABLE dynconc_metrics rows=0 status=FAIL reason=zero rows
CANARY run_id= overall= status=FAIL reason=no persisted deploy_canary_results row
OVERALL status=FAIL rc=1
RED_ZERO_ROWS_RC=1
```

本容器没有生产挂载的 `/home/collin/.local/state/bridge/bridge.db`，直接对 live 路径运行同样必须 FAIL：

```
DB path=/home/collin/.local/state/bridge/bridge.db exists=0
TABLE lanes rows=NA status=FAIL reason=db missing
...
OVERALL status=FAIL rc=1
LIVE_STATE_ACCEPTANCE_RC=1
```

绿只在 fixture 中验证脚本逻辑（不冒充生产）：用真实 `bridge db deploy-canary-record` 写入 canary 行；先 UNKNOWN canary → `OVERALL status=UNKNOWN rc=2`；再 pass canary → `OVERALL status=PASS rc=0`；五表 fixture 各 1 行由 schema 约束允许的列真实插入。`--expected-tag` 不匹配 -> `reason=tag mismatch`、rc1。

## 模块冒烟（真实启动 / 关键路径 / 真接口）

修改模块为新脚本 + 新验收脚本；下列均为真实编译产物/真实 CLI/真实 SQLite 调用，不是仅 unit/build：

| 模块 | 确切命令 | 原始结果 |
| --- | --- | --- |
| `cmd/deploy-manifest` validate | `go run ./cmd/deploy-manifest validate --manifest reports/canary-owner-deploy-manifest-20261221-manifest.json` | `MANIFEST_VALID release_id=canary-owner-deploy-20261221`，`RC=0` |
| `cmd/deploy-manifest` precheck（真实二进制） | `go build -o /tmp/lane-canarymf-2003/deploy-manifest ./cmd/deploy-manifest && /tmp/lane-canarymf-2003/deploy-manifest precheck --manifest reports/canary-owner-deploy-manifest-20261221-manifest.json --observe-dir /tmp/lane-canarymf-2003/empty-observe` | `PRECHECK UNKNOWN release_id=canary-owner-deploy-20261221`；五件套均 `UNKNOWN`；`BUILT_BINARY_PRECHECK_RC=2` |
| `deploy/deploy-atomic.py` preflight | `python3 deploy/deploy-atomic.py preflight --manifest reports/canary-owner-deploy-manifest-20261221-manifest.json --json` | `"status": "UNKNOWN"`，`RC=2`（占位 manifest 停泊） |
| `cmd/bridge` migrate/deploy-canary-record + 新验收脚本 | `bash scripts/acceptance-canary-owner-deploy-manifest-20261221.sh` | 见上原始 RC：build/migrate/record/红绿全部通过，`ACCEPTANCE_CANARY_OWNER_DEPLOY_MANIFEST_RC=0` |
| 新验收脚本 live 路径（红） | `python3 scripts/postdeploy-five-table-canary-acceptance.py --db /home/collin/.local/state/bridge/bridge.db` | 五表 `FAIL reason=db missing`，`OVERALL status=FAIL rc=1`，`LIVE_STATE_ACCEPTANCE_RC=1` |

## 新问题节

- 网关错误导致会话迁移（时间 `2026-12-21T12:17:43Z`）：恢复系统发现 `/tmp/lane-canarymf-2003/bridge` 无 `.git`，旧隔离 clone 被清空，刚写的新验收脚本也随之丢失（仅 `.bridge-preserve/81d742df` 空 bundle，`work.patch` 0 字节）。
- 处理：立即重核 Gate0（hostname `086afc93021c` ≠ 控制面 `hcss-ecs-47d5`；`/work` 存在且为 git 仓；`insteadOf` 两条 GitHub rewrite + cnb rewrite 均在；`origin` 经 broker；`df -Pk /tmp` 可用 110898652 KB）；从 broker 重新隔离 clone `53f7c508`，重建 `scripts/postdeploy-five-table-canary-acceptance.py`（内容从对话上下文恢复，先红验证 rc1），12:25Z 前推 checkpoint `69a7458` 并在 `lane_notify` 发送 milestone（seq 2）记录该新问题。
- 未丢其它产物，也未触碰共享 `/work/bridge`；后续产物/验收在重建 clone 完成并再次推分支。
- 当前没有新的阻塞问题；剩余 UNKNOWN 是任务预期的部署前占位与生产五表 0 行。

## 全流程节

- 触碰资源：仅本隔离 clone 的 4 个新增文件和本报告；只推 `fix/canary-owner-deploy-manifest-20261221`。未写共享 `/work/bridge`，未写生产 DB/容器/systemd/租约卷，未 merge beta/main，未部署，未触碰 7576。
- 缺失怎么办：
  - 生产 Docker/镜像不可见 → `bridge_image` 保持 UNKNOWN 停泊，不猜 sha；
  - codeg acp 缓存/租约卷/bin 缺失 → 对应 pin 探针 UNKNOWN，不拿其他机器文件顶替；
  - colab harness 无 tag sidecar → tag 保持 UNKNOWN，不用 git HEAD 当 tag；
  - 上一版 deployed manifest 缺失 → rollback point 固定 commit 但 `status=UNKNOWN`，preflight 停泊；部署前必须补 baseline；
  - 生产 `bridge.db` 缺失或五表 0 行 → 验收脚本 FAIL rc1，绝不 PASS；
  - 7540/7571 未合未部署 → 本路不做合并/部署，不伪称五表真行已满足。
- 欠账（入 PLAN）：
  1. 在真正部署 host 观测五件套实际 version/tag/sha，填 pins 并重建 manifest，重新跑 validate/precheck/atomic preflight 直到 PASS；
  2. 部署前抓取上一版 baseline manifest，补齐 rollback point 的 `previous_manifest_sha256`/`previous_components`，使 `status=OK` 或保留明确的 UNKNOWN 停泊理由；
  3. 由合并/部署 lane 在 7576 结束后处理 7540+7571 的合并部署与 owner 冷启接线，产出五表真行；
  4. 部署后跑真实 `deploy_canary_gate.py`/`bridge db deploy-canary-record` 落 `deploy_canary_results`，再跑本路 postdeploy 验收脚本要求 rc=0；
  5. 生产 PASS 后补记 `known_good` 指针与新 manifest 归档。

## 验证边界

- 本路**没有执行部署**，因此不能宣称“完成=合并+部署+接线+真行”；本路完成的是部署 manifest 五件套占位与核法、回滚点固定、部署后五表/canary 红绿验收脚本与实测证据。
- 生产 canary 仍 **UNKNOWN**；五表真行验收当前 **FAIL**（红），这正是先红要求。
- 只推本分支；未合 beta/main。

CANARY-OWNER-DEPLOY-MANIFEST-DONE
