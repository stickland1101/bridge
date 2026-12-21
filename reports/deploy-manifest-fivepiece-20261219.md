# deploy manifest 五件套 pin 校验落地报告（fix/deploy-manifest-fivepiece-20261219）

- 日期：2026-12-19（UTC）
- 完成标记：`DEPLOY-MANIFEST-FIVEPIECE-DONE`
- 范围：`manifest` / `precheck` 对五件套（`bridge_image`、`acp_remote`、`lease_bin`、`local_bin`、`colab_harness`）的显式 pin 来源与校验；未部署、未改生产配置、未整仓提升。
- 基线：`beta=a0b3d4c0e29ee9743375ac705f71052037fa6f1f`；`main=9351369ca1a5b189c06d2ae1cfe3e1d0e76bab06`。
- 隔离 checkout：`/work/bridge-fivepiece-20261219040007-51840`（唯一后缀）；会话临时目录：`/tmp/lane-fivepiece-20261219040007-51840`；未修改共享 `/work/bridge`。
- 远端：只推本分支 `fix/deploy-manifest-fivepiece-20261219`。

## 1. 代码化 pin 与校验契约

新增可选 manifest 字段 `pins`（旧 manifest 无 `pins` 时完全兼容，PASS_TO_PASS）：

```json
"pins": {
  "bridge_image": {"probe": "file", "source": "/abs/path/bridge_image"}
}
```

外部 `--pin-file`（构建输入）为每个组件声明 `probe`、`source` 与预期 `tag`/`version`、`sha256`：

- `probe=file`：对文件或目录按内容计算 sha256；版本/tag 从 sidecar（文件 `<source>.version`；目录 `VERSION`、`version`、`<source>.version`）读取。`acp_remote` 支持父目录 `linux-*` 的版本目录推断；可执行文件才允许回退执行 `version` / `acp_remote --version`。
- `probe=docker-image`：仅允许 `bridge_image`；只读调用 `docker image inspect --format '{{.Id}}' <source>`，tag 取 source ref，digest 取 image ID。docker/runtime 不可用即 UNKNOWN，不猜测。
- 缺省或缺某个组件 pin 时组件保持 `UNKNOWN`，`overall_status=UNKNOWN`，precheck 返回 rc=2；绝不把 UNKNOWN 判 PASS。
- 探针缺失、路径不存在、版本/tag 无法验证、runtime 不可用均返回逐条 `UNKNOWN`，带 `probe=<probe>:<source>` 与 `reason=pin probe unavailable: ...` 证据。
- 观测值/版本/tag 与 pin 期望不一致返回 `FAIL`（rc=1）。
- 严格 schema：`--pin-file` 与 manifest `pins` 拒绝未知字段、未知组件、非法 probe、非 `bridge_image` 使用 `docker-image`、错误字段（如 tag 组件写 `version`）、非法 `sha256`、空 source；不存储/不打印凭据值。
- `deploy/` Python manifest builder、Go `deploy-manifest` build/validate/precheck 均支持；`deploy-atomic.py` schema 允许并校验可选 `pins`。

改动文件：

- `internal/deploymanifest/{manifest.go,observe.go,cli.go,precheck.go,pins.go,probe.go,pins_test.go}`
- `deploy/{deploy-manifest.py,deploy-atomic.py,test_deploy_manifest.py,test_deploy_atomic.py}`
- `scripts/acceptance-deploy-manifest-fivepiece-20261219.sh`
- 本报告

## 2. 五件套 pin 来源核查（逐条，不把 UNKNOWN 当 PASS）

本机 hostname=`7e654dc8aafc`（12 位 hex 仅作环境标识，不作沙箱证明）；`/work` 存在；`df -h /work` 可用约 106G。以下仅做存在性/类型/环境变量是否设置探测，不输出任何凭据值。

| 组件 | 期望 pin 来源 | 本机 probe 证据 | 结论 / 需谁提供 |
|---|---|---|---|
| `bridge_image` | 容器 image ref/ID（`docker-image`）或发布台账导出的 artifact | `docker_bin=absent`；`BRIDGE_IMAGE_REF=unset`；`CONTROL_IMAGE=unset` | **UNKNOWN**。本机无容器运行时，无法观测 image tag/digest；需控制面/宿主机 deploy owner 提供 `docker inspect`/发布台账 image ref+ID，或受控 file artifact+tag。 |
| `acp_remote` | codeg 缓存 `~/.local/share/codeg/acp-binaries/pi-remote` 或 `BRIDGE_ACP_REMOTE_BIN` | `HOME=/tmp`；`/tmp/.local/share/codeg/acp-binaries/pi-remote` absent；`CODEG_ACP_BINARIES=unset`；`BRIDGE_ACP_REMOTE_BIN=unset` | **UNKNOWN**。需执行端/控制面 codeg 缓存维护方提供生产缓存路径、version sidecar/tag、sha256。 |
| `lease_bin` | `/data/lease/bin/bridge` 或租约卷环境 | `/data/lease/bin/bridge` absent；`BRIDGE_LEASE_BIN=unset`；`BRIDGE_LEASE_VOLUME=unset` | **UNKNOWN**。本容器未挂租约卷；需租约卷/宿主运维提供实际挂载与 artifact version+sha256。 |
| `local_bin` | 服务账号 `~/.local/bin/bridge` | `/tmp/.local/bin/bridge` absent；`BRIDGE_LOCAL_BIN=unset` | **UNKNOWN**。需服务账号/宿主部署方提供服务 `HOME` 下实际 binary 的 version+sha256。 |
| `colab_harness` | `/work/colab-lab/harness`（目录 pin） | 目录 present (`drwxr-xr-x`)；`VERSION` absent、`version` absent、`harness.version` absent；不是可执行文件 | **tag UNKNOWN**。sidecar 缺失，file 探针无法验证 tag；按“验不了逐条 UNKNOWN”处理，不拿 git HEAD 冒充 tag。此前报告已核该目录 sha=`eb09081d...5a970f`；本轮为避免大目录读取未重算，需 colab-harness 发布 owner 提供正式 release tag/sidecar（`COLAB_HARNESS_PATH` 未设置）。 |

说明：代码已能把可获得的 source 转成显式 pin 并由 precheck 实测；生产五件套 artifact 在当前容器仍不可得，因此现网值的逐项结论保持 UNKNOWN，不伪造 PASS。

## 3. 失败验收 → 实现 → 通过（真实 CLI）

### 3.1 红（实现前，基线 commit `a0b3d4c` + 仅验收脚本）

运行 `TMPDIR=... ./scripts/acceptance-deploy-manifest-fivepiece-20261219.sh`，结果 `RED_ACCEPTANCE_RC=1`，关键原文：

```text
STEP missing pin fixture cannot PASS
build: observe component bridge_image artifact: .../empty-observe/bridge_image: no such file or directory
NO_PIN_BUILD_RC=1
MANIFEST_VALID release_id=integrate2-beta-65737f2
PRECHECK UNKNOWN release_id=integrate2-beta-65737f2
UNKNOWN bridge_image expected=UNKNOWN@UNKNOWN reason=component artifact missing
...
EXISTING_VALIDATE_RC=0
EXISTING_PRECHECK_RC=2
STEP build with explicit pin file
flag provided but not defined: -pin-file
PIN_BUILD_RC=2
validate: open .../pinned.json: no such file or directory
precheck: open .../pinned.json: no such file or directory
```

即：缺 pin fixture 不能 PASS；既有 manifest 仍 validate rc=0 / precheck UNKNOWN rc=2；显式 pin 路径尚不存在，红验收失败。

### 3.2 绿（实现后）

`TMPDIR=/tmp/lane-fivepiece-20261219040007-51840 ./scripts/acceptance-deploy-manifest-fivepiece-20261219.sh` → `ACCEPTANCE_RC=0`。原始输出（路径为会话临时目录，无凭据）：

```text
BUILD_DEPLOY_MANIFEST_RC=0
NO_PIN_BUILD_RC=1
EXISTING_VALIDATE_RC=0
EXISTING_PRECHECK_RC=2
PIN_BUILD_RC=0
MANIFEST_VALID release_id=rel-pinned
PRECHECK PASS release_id=rel-pinned
PASS bridge_image expected=fivepiece-bridge_image-v1@cfb4298c... probe=file:/tmp/.../fixture/bridge_image
PASS acp_remote ... probe=file:/tmp/.../fixture/acp_remote
PASS lease_bin ... probe=file:/tmp/.../fixture/lease_bin
PASS local_bin ... probe=file:/tmp/.../fixture/local_bin
PASS colab_harness ... probe=file:/tmp/.../fixture/colab_harness
PIN_VALIDATE_RC=0
PIN_PRECHECK_RC=0
PARTIAL_BUILD_RC=0
PARTIAL_VALIDATE_RC=0
UNKNOWN lease_bin expected=UNKNOWN@UNKNOWN reason=component artifact missing
PARTIAL_PRECHECK_RC=2
FAIL local_bin expected=... actual=... probe=file:/tmp/.../fixture/local_bin reason=sha256 mismatch
DRIFT_PRECHECK_RC=1
UNKNOWN colab_harness expected=... probe=file:/tmp/.../fixture/colab_harness reason=pin probe unavailable: artifact missing: /tmp/.../fixture/colab_harness
MISSING_PROBE_RC=2
ACCEPTANCE_DEPLOY_MANIFEST_FIVEPIECE_RC=0
```

覆盖：缺 pin FAIL、部分 pin UNKNOWN（rc=2）、补全 pin PASS（rc=0）、artifact drift FAIL（rc=1）、pin source 缺失 UNKNOWN + probe 证据（rc=2）、既有 manifest validate PASS_TO_PASS（rc=0）/precheck UNKNOWN（rc=2）。

## 4. 真实模块冒烟（validate / precheck / Python builder / atomic preflight）

命令与脱敏原文（会话临时目录下的 fixture；无凭据）：

```text
$ python3 deploy/deploy-manifest.py --release-id smoke-pins --created-at 2026-12-19T04:00:00Z --pin-file /tmp/.../smoke/pins.json --observe-dir /tmp/.../smoke/empty --out /tmp/.../smoke/manifest.json
PY_BUILD_RC=0

$ go build -o /tmp/.../smoke/deploy-manifest ./cmd/deploy-manifest
GO_BUILD_RC=0

$ /tmp/.../smoke/deploy-manifest validate --manifest /tmp/.../smoke/manifest.json
MANIFEST_VALID release_id=smoke-pins
VALIDATE_RC=0

$ /tmp/.../smoke/deploy-manifest precheck --manifest /tmp/.../smoke/manifest.json --observe-dir /tmp/.../smoke/empty
PRECHECK PASS release_id=smoke-pins
PASS bridge_image ... probe=file:/tmp/.../smoke/fixture/bridge_image
PASS acp_remote ... probe=file:/tmp/.../smoke/fixture/acp_remote
PASS lease_bin ... probe=file:/tmp/.../smoke/fixture/lease_bin
PASS local_bin ... probe=file:/tmp/.../smoke/fixture/local_bin
PASS colab_harness ... probe=file:/tmp/.../smoke/fixture/colab_harness
PRECHECK_RC=0

$ python3 deploy/deploy-atomic.py preflight --manifest /tmp/.../smoke/manifest.json
DEPLOY_ATOMIC_PREFLIGHT status=PASS release_id=smoke-pins manifest=/tmp/.../smoke/manifest.json
ATOMIC_PREFLIGHT_RC=0
```

冒烟判定：`PASS`（Python builder、Go validate、Go precheck、deploy-atomic preflight 均真实 CLI 启动并返回预期 rc）。

## 5. 自动化测试（PASS_TO_PASS）

```text
$ go test ./internal/deploymanifest ./cmd/deploy-manifest
ok  	github.com/stickland1101/bridge/internal/deploymanifest	1.094s
?   	github.com/stickland1101/bridge/cmd/deploy-manifest	[no test files]
Go test rc=0

$ python3 -m unittest deploy/test_deploy_manifest.py deploy/test_manifest_compare.py deploy/test_deploy_atomic.py deploy/test_promote_manifest_check.py
Ran 46 tests in 62.280s
OK (skipped=1)
Python unittest rc=0
```

新增用例覆盖：pin 全量/部分/缺失、probe 缺失证据、drift FAIL、CLI rc、schema 非法 pin 拒绝、Python/Go/atomic 兼容与无凭据泄露；旧 manifest 无 `pins` 的 validate/precheck 用例保持通过。

## 6. 环境/新问题与恢复记录

- 本 turn 开始前发生网关错误/会话迁移，原隔离目录工作树被快照恢复流程清空，仅留 `.bridge-preserve/3b8eac8b`（含 `work.patch`、`untracked-files/`）。按迁移说明在 `/tmp/lane-fivepiece-.../preserve-3b8eac8b` 备份后重新 clone beta，并 `git apply` patch + 恢复未跟踪文件，未重做已完成工作、无内容丢失。
- 重新 clone 首次经 broker 返回 `HTTP 520`（`git clone` rc≠0）；立即重试成功（rc=0），随后正常使用既有 `insteadOf` broker 路径，未匿名 clone、未打印凭据。
- 除生产五件套 artifact 在本机不可得（逐条 UNKNOWN，已在 §2 指定 owner 补证）外，本 lane 未发现新的代码阻断问题。
- 未部署、未改生产配置、未直推 main、未触碰共享 `/work/bridge`。

## 7. 提交与推送核验

- 代码/测试/验收脚本/报告代码提交：`7de4ed1 fix(deploy): add explicit five-piece manifest pins and probes`。
- 推送仅本分支：`git push -u origin fix/deploy-manifest-fivepiece-20261219` → `PUSH_RC=0`（`* [new branch] fix/deploy-manifest-fivepiece-20261219 -> fix/deploy-manifest-fivepiece-20261219`，经既有 broker URL 重写，日志无凭据）。
- 远端核验：`remote_fix=7de4ed1d02f3fc41db9728863bccd00764a9d45f`；`remote_beta=a0b3d4c0e29ee9743375ac705f71052037fa6f1f`；`remote_main=9351369ca1a5b189c06d2ae1cfe3e1d0e76bab06`。
- 祖先/独有/冲突核验：`origin/beta` 是 HEAD 祖先（YES）；相对 beta 独有提交 1 个；`git merge-tree --write-tree origin/beta HEAD` rc=0（无冲突）。
- 结算报告证据随后单独提交并推送到同一 fix 分支，不直推 main、不合入 beta、不部署。
