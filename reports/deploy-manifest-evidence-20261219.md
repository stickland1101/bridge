# Deploy manifest 五件套证据补核报告（fix/deploy-manifest-evidence-20261219）

- Dispatch：`dsp-20261219-12e7ddafee72:ab6579961ea122d3`；trace：`da5a13d3`
- 任务分支：`fix/deploy-manifest-evidence-20261219`
- 完成标记：`DEPLOY-MANIFEST-EVIDENCE-DONE`
- PR 上下文：`fix/bridge-beta-promote-integrate4-20261219` @ `784c608f9c9e57bf9c392b83c071512868f5af11`（PR 6525）
- 基线：`origin/main = ea5115e09b2ee8792a777b5d189e8d25200c766b`
- 隔离 checkout：`/work/bridge-deploy-evidence-20261219073837-20237-31665`
- 会话临时目录：`/tmp/lane-deploy-evidence-20261219073837-20237-31665`
- 性质：**纯证据报告 + 无凭据 pin/manifest JSON**；未部署、未改代码、未改生产配置、未改/推 `main` 或 `beta`、未运行 canary。
- 结算口径：本报告为“已结算待合”（settled, pending merge）；只推本任务分支，合并后才算完成。

## 1. Gate0、隔离与远端核对

```text
hostname=328d41eaae2a
/work: present
git -C /work/bridge rev-parse --is-inside-work-tree: true
隔离目录: /work/bridge-deploy-evidence-20261219073837-20237-31665（唯一后缀，独立 clone）
会话 tmp: /tmp/lane-deploy-evidence-20261219073837-20237-31665
df -h /work /tmp: overlay 108G, 104G available（>=20G）
origin: https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
credential.helper: !cred-git-helper
insteadOf: https://github.com/ 与 git@github.com: -> https://code.stickland.top/v1/cred/v1/git/git/github/
           https://cnb.cool/ 与 git@cnb.cool: -> https://code.stickland.top/v1/cred/v1/git/git/cnb/
```

- 12 位 hex 主机名未单独当作沙箱证明；以上 `/work` 存在、目标为 git 仓库、独立隔离 checkout、会话临时目录与磁盘余量均已正面确认。
- 未匿名克隆私仓；未打印或写入任何凭据值；共享 `/work/bridge` 未改动。

远端只读核对（推送本分支前）：

```text
main = ea5115e09b2ee8792a777b5d189e8d25200c766b
beta = aea6bbfaeecba436593a4c13fc362d2204969925
integrate4 = 784c608f9c9e57bf9c392b83c071512868f5af11
merge-base --is-ancestor origin/main integrate4 -> 0
merge-base --is-ancestor origin/beta integrate4 -> 0
main..integrate4=33  beta..integrate4=2  integrate4..main=0
```

PR 上下文 `integrate4@784c608` 已包含当前 `main`/`beta`；本证据分支从 `origin/main` 检出，仅新增证据文件。

## 2. 五件套现网取证结论

> 本地编译产物未用作任何生产组件证据；`bridge`/`acp-remote` 源码 checkout 目录不算发布制品。

| 组件 | 观测与依据 | 判定 / 缺口与 owner |
|---|---|---|
| `bridge_image` | `docker`/`podman`/`nerdctl`/`ctr`/`crictl` 均不在 PATH；`/var/run/docker.sock`、`/run/docker.sock`、`/run/containerd/containerd.sock`、`/run/podman/podman.sock` 均不存在；`/.dockerenv` 存在但仅能证明容器内；`BRIDGE_IMAGE_REF`、`CONTROL_IMAGE` 未设置 | **UNKNOWN**。容器内无法取得 image ref/ID。owner：控制面/宿主机部署方用 runtime inspect 或发布台账提供 ref+image ID/digest |
| `acp_remote` | `BRIDGE_ACP_REMOTE_BIN`、`CODEG_ACP_BINARIES` 未设置；默认 codeg 缓存目录不存在；有界 find 仅命中源码目录 `*/cmd/acp-remote`，非发布二进制；未构建本地源码冒充 | **UNKNOWN**。现有旧 manifest 的 `3ca9d246...` 未由生产缓存复核。owner：执行端/控制面 codeg 缓存维护方 + 挂载宿主运维提供生产缓存路径、版本/tag sidecar、sha256 |
| `lease_bin` | `/data`、`/data/lease/bin/bridge`、`/opt/bridge`、`/srv/bridge`、`/work/lease`、`/work/ref/lease`、`/var/lib/bridge` 均不存在；`/proc/mounts` 无 lease/data 挂载；`BRIDGE_LEASE_BIN`/`BRIDGE_LEASE_VOLUME`/`BRIDGE_LEASE_VERSION` 未设置；`/usr/sbin/bridge` 非 Bridge 应用 | **UNKNOWN**。本容器无租约卷。owner：租约卷/宿主运维提供实际挂载及 `/data/lease/bin/bridge` version+sha256，或确认未挂卷；控制面 deploy owner 回填 |
| `local_bin` | `HOME=/tmp`，默认服务账号目标 `$HOME/.local/bin/bridge` 不存在；`BRIDGE_LOCAL_BIN`/`BRIDGE_LOCAL_VERSION` 未设置。旁证：`/usr/local/bin/bridge` 实测 `version`=`bridge 4c29f40`、sha256=`141b2fd0bce2d9fd5bca7d3352e8cb112e4aea1871409835dab886fed1112420`；以**显式源** `/usr/local/bin/bridge` 生成 pin 后 precheck 为 PASS（仅该显式源） | 显式源证据 **PASS**；默认 `~/.local/bin/bridge` 路径语义仍 **UNKNOWN 缺口/HOLD**。owner：服务账号/宿主部署方确认实际 unit `ExecStart`/HOME 路径；若确认部署意图就是 `/usr/local/bin/bridge`，由控制面 deploy owner 确认并修正基线 |
| `colab_harness` | `/work/colab-lab/harness` 目录存在、clean、HEAD=`33305706178acea72886f67eda303481e00bd067`、本地 tag 数=0；无 `VERSION`/`version`/`harness.version` sidecar。`deploy/deploy-manifest.py::hash_path` 计算 sha256=`5dd381b389f8e522f71cc26eec51e4230b8530704bd2eeb32779bc6c3f43ede7`；Go pin precheck 观测同一目录 sha256=`d8ef86d341a3744d8cb53a91de40f5464635c325b72e9494c0fdcf325f041ef9`（见 §5 新问题） | **tag UNKNOWN / precheck UNKNOWN**；sha 因 Python/Go 目录哈希不一致尚不能作为可验证 PASS。旧 manifest sha `eb09081d...` 对应旧 HEAD `d61da98`，不是当前树。owner：colab-harness 发布 owner 提供正式 release tag/sidecar 与制品；deploy-manifest code owner 统一目录哈希算法 |

总结：`bridge_image`、`acp_remote`、`lease_bin`、`colab_harness` tag 仍为 UNKNOWN；`local_bin` 仅有显式 `/usr/local/bin/bridge` 旁证 PASS，默认部署目标未解。**部署判定：NO-GO / HOLD**，不得推进或执行 canary/正式部署。

## 3. 无凭据 Pin JSON 与证据 Manifest

新增文件（均不含凭据/配置值/环境变量值）：

- `reports/deploy-manifest-evidence-20261219-pins.json`
  - sha256：`5a38f323f44b7154b798c6aa178e5213babe56f2f60fc574e977514f2f4aeedb`
  - 内容：

```json
{
  "version": 1,
  "components": {
    "local_bin": {
      "probe": "file",
      "source": "/usr/local/bin/bridge",
      "version": "bridge 4c29f40",
      "sha256": "141b2fd0bce2d9fd5bca7d3352e8cb112e4aea1871409835dab886fed1112420"
    },
    "colab_harness": {
      "probe": "file",
      "source": "/work/colab-lab/harness",
      "sha256": "5dd381b389f8e522f71cc26eec51e4230b8530704bd2eeb32779bc6c3f43ede7"
    }
  }
}
```

- `reports/deploy-manifest-evidence-20261219-manifest.json`（由上述 pin 实跑 `deploy-manifest build` 生成）
  - sha256：`235b048de47830e4fbc98fcf7730219d0e5cab03825d96480f47614d39f42e0e`
  - `release_id=integrate4-784c608-evidence-20261219`
  - `local_bin` 为显式源 version+sha；`colab_harness` sha 为 Python 基线值但 tag=`UNKNOWN`；其余三个组件为 `UNKNOWN`；`config.keys=[]`、`known_good=null`、`rollback={}`。
  - 该 manifest 是证据快照，不代表可部署候选 manifest。

## 4. 真实冒烟（模块 + 确切命令 + 脱敏结果 + rc）

- 模块：`cmd/deploy-manifest` / `internal/deploymanifest` CLI、`deploy/deploy-atomic.py preflight`（真实执行，非仅单测/构建）。
- 说明：以下所有命令均在隔离 checkout 运行；临时构建的 `deploy-manifest` 仅作为检查工具，不充当任何被部署组件。

### 4.1 现有候选与证据 manifest

```bash
cd /work/bridge-deploy-evidence-20261219073837-20237-31665
CGO_ENABLED=0 go build -trimpath -o /tmp/lane-deploy-evidence-.../bin/deploy-manifest ./cmd/deploy-manifest
# BUILD_DEPLOY_MANIFEST_RC=0

deploy-manifest validate --manifest reports/bridge-beta-promote-integrate2-20261219-manifest.json
# MANIFEST_VALID release_id=integrate2-beta-65737f2; rc=0
deploy-manifest precheck --manifest reports/bridge-beta-promote-integrate2-20261219-manifest.json --observe-dir <empty>
# PRECHECK UNKNOWN release_id=integrate2-beta-65737f2; 五项均 UNKNOWN(component artifact missing); rc=2
python3 deploy/deploy-atomic.py preflight --manifest reports/bridge-beta-promote-integrate2-20261219-manifest.json --json
# status=UNKNOWN rc=2; reason 列出 bridge_image/acp_remote/lease_bin/local_bin/colab_harness tag 等缺失/UNKNOWN

deploy-manifest build --out <tmp>/evidence-manifest.json --observe-dir <empty> \
  --release-id integrate4-784c608-evidence-20261219 --created-at 2026-12-19T07:45:00Z \
  --pin-file reports/deploy-manifest-evidence-20261219-pins.json
# MANIFEST_BUILT release_id=integrate4-784c608-evidence-20261219; rc=0
deploy-manifest validate --manifest reports/deploy-manifest-evidence-20261219-manifest.json
# MANIFEST_VALID release_id=integrate4-784c608-evidence-20261219; rc=0
deploy-manifest precheck --manifest reports/deploy-manifest-evidence-20261219-manifest.json --observe-dir <empty>
# PRECHECK UNKNOWN rc=2:
#   UNKNOWN bridge_image/acp_remote/lease_bin reason=component artifact missing
#   PASS local_bin expected/actual=bridge 4c29f40@141b2fd0... probe=file:/usr/local/bin/bridge
#   UNKNOWN colab_harness expected=UNKNOWN@5dd381... reason=pin probe unavailable:
#     version/tag unverifiable at /work/colab-lab/harness (observed sha256=d8ef86d3...)
python3 deploy/deploy-atomic.py preflight --manifest reports/deploy-manifest-evidence-20261219-manifest.json --json
# status=UNKNOWN rc=2; reason 列出 bridge_image/acp_remote/lease_bin缺失与 colab_harness tag UNKNOWN
# local_bin 不在缺失 reason 中（显式源已证）
```

### 4.2 工具三态夹具实跑（仅验证工具 PASS/FAIL/UNKNOWN 行为，不是生产证据）

```bash
# 在会话 tmp 创建五个 fixture 文件及 .version sidecar 后：
deploy-manifest build --out <tmp>/fixture-manifest.json --observe-dir <tmp>/fixture-obs \
  --release-id fixture-evidence-smoke-20261219 --created-at 2026-12-19T07:50:00Z \
  --known-good fixture-prev --rollback-json '{"previous_release_id":"fixture-prev"}'
# FIXTURE_BUILD_RC=0
deploy-manifest validate --manifest <tmp>/fixture-manifest.json
# FIXTURE_VALIDATE_RC=0
deploy-manifest precheck --manifest <tmp>/fixture-manifest.json --observe-dir <tmp>/fixture-obs
# PRECHECK PASS; 五项 PASS; FIXTURE_PRECHECK_PASS_RC=0
python3 deploy/deploy-atomic.py preflight --manifest <tmp>/fixture-manifest.json --observe-dir <tmp>/fixture-obs --json
# status=PASS; readback summary PASS=5; FIXTURE_PREFLIGHT_PASS_RC=0
# 篡改 fixture local_bin 内容后：
deploy-manifest precheck --manifest <tmp>/fixture-manifest.json --observe-dir <tmp>/fixture-obs
# PRECHECK FAIL; FAIL local_bin reason=sha256 mismatch; FIXTURE_PRECHECK_FAIL_RC=1
python3 deploy/deploy-atomic.py preflight --manifest <tmp>/fixture-manifest.json --observe-dir <tmp>/fixture-obs --json
# status=FAIL; readback summary PASS=4 FAIL=1; FIXTURE_PREFLIGHT_FAIL_RC=1
```

- 相关既有测试：`go test -count=1 ./cmd/deploy-manifest ./internal/deploymanifest` -> GO_TEST_RC=0；`python3 -m unittest deploy/test_deploy_manifest.py` -> 15 tests OK, PY_DEPLOY_MANIFEST_TEST_RC=0。

## 5. New issues（已即时 `lane_notify blocked`）

1. **Python/Go 目录哈希不一致（新发现，阻断 `colab_harness` PASS）**
   - Python `deploy/deploy-manifest.py::hash_path('/work/colab-lab/harness')` = `5dd381b389f8e522f71cc26eec51e4230b8530704bd2eeb32779bc6c3f43ede7`。
   - Go `deploy-manifest precheck` 对同一目录 pin probe 观测 = `d8ef86d341a3744d8cb53a91de40f5464635c325b72e9494c0fdcf325f041ef9`。
   - 根因：Python `os.walk` 在每层先遍历当前目录全部文件再下钻子目录（每层排序）；Go `filepath.WalkDir` 按词法深度优先，遇到 `executor/` 等子目录先递归到其子文件，再到同级 `executor-colab.json` 等文件，导致哈希输入顺序不同。含嵌套子目录的组件目录（如 `colab_harness`）两者不可互认；一旦补上 tag，precheck 会因 sha mismatch 判 FAIL。
   - owner：deploy-manifest code owner（统一 Go/Python 目录哈希算法并补嵌套目录夹具）+ colab-harness 发布 owner。已通知：`lane_id=dsp-20261219-12e7ddafee72`、`external_id=ab6579961ea122d3`、`kind=blocked`、`seq=1`、trace `da5a13d3`。
2. **colab_harness 现树与旧 manifest 时点漂移**：旧 manifest sha=`eb09081d...`（旧 HEAD `d61da98`）；当前 `/work/colab-lab/harness` HEAD=`3330570...`、Python hash=`5dd381...`，且仍无正式 tag/sidecar。owner：colab-harness 发布 owner/控制面。
3. **`local_bin` 显式源与默认目标语义未确认**：`/usr/local/bin/bridge` 仅作为显式 pin 旁证 PASS，不能冒充 `$HOME/.local/bin/bridge`。owner：服务账号/宿主部署方 + 控制面 deploy owner。

## 6. known-good / rollback / 配置缺口与 owner

| 缺口 | 当前状态 | owner / 需要补齐 |
|---|---|---|
| `config.keys` | `[]`；本容器无生产配置挂载，未采集生产配置键名/哈希 | 部署/租约运维提供生产配置来源，只写 name/source/hash，绝不写值 |
| `known_good` | `null`；无 baseline manifest/release_id/manifest sha | 控制面 release owner 提供真实 baseline manifest、release_id、manifest sha256 |
| `rollback` | `{}`；无 previous manifest/rollback point | 控制面 deploy owner 提供 previous release/五件套摘要/配置哈希，并完成 rollback dry-run 验证 |
| 部署门禁 | `deploy-manifest precheck` rc=2、`deploy-atomic preflight` rc=2（UNKNOWN） | 上述缺口补齐并重新生成 manifest 后，需达到 PASS rc=0 才能解除部署 HOLD |

## 7. 结算

- 本 lane 仅新增本报告、pin JSON 与证据 manifest；未改业务/部署代码，未部署，未改 `main`/`beta`。
- 本报告提交后仅推送 `fix/deploy-manifest-evidence-20261219` 到远端；合并动作由主会话/PR 流程处理（settled, pending merge）。
- **最终判定：PR 证据交付完成；部署仍 HOLD（4 项 UNKNOWN + 目录哈希新问题 + known-good/rollback/config 缺口）。**

`DEPLOY-MANIFEST-EVIDENCE-DONE`
