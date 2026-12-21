# deploy manifest UNKNOWN5 核查报告（fix/deploy-manifest-unknown5-resolve-20261219）

- 日期：2026-12-19（UTC）
- 结论标记：`DEPLOY-MANIFEST-UNKNOWN5-RESOLVE-DONE`
- 性质：纯报告 + 验收脚本；**未部署、未改任何运行配置、未改业务代码**。
- 隔离 checkout：`/work/bridge-manifest1018`；会话临时目录：`/tmp/bridge-manifest1018-203892`；未使用共享 checkout `/work/bridge`。
- 基线（开始核查时）：`origin/beta = d5fdd31dd389fb63f231ddb4956f15bf7f985bce`；`origin/main = 9351369ca1a5b189c06d2ae1cfe3e1d0e76bab06`；`merge-base = 65737f22d263830f3bee2408843ae22e5ca938f7`。推送后并发变化见第 6/7 节。
- 候选 manifest：`origin/main:reports/bridge-beta-promote-integrate2-20261219-manifest.json`，`release_id=integrate2-beta-65737f2`，manifest sha256=`a519205f0770ca1ad3cf1e171e6bae0432bd28f1299e80f775edef6226503adc`。

## 1. 五件套结论摘要

| 组件 | manifest 现值 | 本机可核结果 | 结论 / 确切阻塞 / 谁补 |
|---|---|---|---|
| `bridge_image` | `tag=UNKNOWN, sha256=UNKNOWN` | 本机是容器内（`/.dockerenv` 存在），但无 `docker/podman/nerdctl/ctr/crictl`，无 runtime socket；容器内不能从主机名推导 image ref/digest | 仍未解。控制面/宿主机部署方用容器运行时或发布台账提供 image ref + image ID/digest（如 `docker inspect --format '{{.Config.Image}} {{.Image}}' <container>`），并回填 manifest |
| `acp_remote` | `version=UNKNOWN, sha256=3ca9d246...682d3e`（manifest 旧值） | 默认 codeg 缓存 `~/.local/share/codeg/acp-binaries` 不存在（`/root`、`/tmp`、`/work`、`/home`、`/opt`、`/var/lib` 范围未发现该目录）。当前 beta 源码临时构建产物 sha256=`a5247fcc863e23c550a6bdc088ecc4900ffa9e4e9669b17c57a7b2737232a5f8`；`--version` rc=2（`flag provided but not defined: -version`），无版本 sidecar | 现网缓存版本/sha 仍未解；当前源码构建只能作旁证，不能代替生产缓存证据。执行端/控制面 codeg 缓存维护方提供生产缓存路径、文件 sha256、版本 sidecar/发布 tag；若缓存应挂入本 lane，由挂载/lease 宿主运维补只读挂载 |
| `lease_bin` | `version=UNKNOWN, sha256=UNKNOWN` | `/data`、`/data/lease/bin/bridge`、`/opt/bridge`、`/work/data` 均不存在；`BRIDGE_LEASE_BIN`/`BRIDGE_LEASE_VOLUME`/`BRIDGE_LEASE_VERSION` 未设置。`/usr/sbin/bridge` 是 iproute2 工具（usage 以 `bridge [ OPTIONS ] OBJECT` 开头），不是 Bridge 应用 | 仍未解。租约卷/宿主运维提供实际租约卷挂载及 `/data/lease/bin/bridge` 的 version+sha256，或确认本 toolbox 容器未挂租约卷；控制面 deploy owner 负责回填 |
| `local_bin` | `version=UNKNOWN, sha256=UNKNOWN` | 目标 `$HOME/.local/bin/bridge` 不存在（`HOME=/tmp`，`/tmp/.local/bin/bridge`、`/root/.local/bin/bridge` 均缺失）；`BRIDGE_LOCAL_BIN`/`BRIDGE_LOCAL_VERSION` 未设置。旁证：`/usr/local/bin/bridge` 存在，sha256=`141b2fd0bce2d9fd5bca7d3352e8cb112e4aea1871409835dab886fed1112420`，`version` 输出 `bridge 4c29f40`；不能把它冒充 `~/.local/bin/bridge` | 仍未解。服务账号/宿主部署方提供实际服务 `HOME` 下的 `~/.local/bin/bridge` sha256+version（或 unit `ExecStart` 的真实路径）；若部署意图改用 `/usr/local/bin/bridge`，由控制面 deploy owner 确认并修正 manifest 基线 |
| `colab_harness` | `tag=UNKNOWN, sha256=eb09081d...5a970f` | 目录 `/work/colab-lab/harness` 按 `deploy/deploy-manifest.py::hash_path` 计算 sha256=`eb09081d5fe97c0552fd18b30fff0d5675d2e81a0f38fd5f8b2de4a1475a970f`，**与 manifest sha 一致**；该 repo HEAD=`d61da98f3642e8a68e3d2792d5f79684a6e7a601`，无 `VERSION`/`version`，HEAD 上无 git tag。另有 `/work/.colab-lab/harness` sha=`7b78ebe...55143`（仅 `okx_hygiene.py`，非该目标树） | sha 已核；tag 仍未解。colab-harness 发布 owner/控制面提供 `d61da98...` 对应的正式 release tag/sidecar；不要拿本地 git HEAD 自动当 tag |

## 2. Gate0 与隔离/远端重写证据

```text
hostname=d487938ae0ea
df -h /work: overlay 108G 11G 97G 11% /
df -h /tmp:  overlay 108G 11G 97G 11% /
git -C /work/bridge remote -v:
origin  https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git (fetch)
origin  https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git (push)
git config --get-regexp 'url\..*\.insteadof':
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof https://github.com/
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof git@github.com:
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof https://cnb.cool/
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof git@cnb.cool:
```

- 12 位 hex hostname 仅作环境标识，不作沙箱证明；隔离依据是独立已记录路径 checkout 与会话 `/tmp` 目录。
- Git clone 通过既有 GitHub→broker `insteadOf` 重写完成；日志中未记录任何凭据值。
- 共享 checkout `/work/bridge` 保持 `main` 未改动（其原有 untracked `.pi/mcp.json` 未触碰）。

## 3. 五件套逐项原始证据（已脱敏）

### 3.1 `bridge_image`

```text
$ command -v docker podman nerdctl ctr crictl
（全部无输出；各 which rc=1）
$ test -S /var/run/docker.sock; test -S /run/docker.sock; test -S /run/containerd/containerd.sock; test -S /run/podman/podman.sock
/var/run/docker.sock=absent
/run/docker.sock=absent
/run/containerd/containerd.sock=absent
/run/podman/podman.sock=absent
hostname=d487938ae0ea
/proc/1/cgroup: 0::/;
/.dockerenv: present
```

判定：只能证明运行在容器内；**无法**从容器内部取得容器 image tag/digest。需要外部运行时/发布记录，owner=控制面/宿主机部署方。

### 3.2 `acp_remote`

```text
HOME=/tmp
BRIDGE_ACP_REMOTE_BIN=UNSET
/root/.local/share/codeg/acp-binaries: ABSENT
find /root /home /work /tmp /opt /var/lib -maxdepth 6 -type d -name acp-binaries
（无输出）
```

源码旁证（从当前 beta `d5fdd31` 临时构建，未部署）：

```text
$ CGO_ENABLED=0 go build -trimpath -o /tmp/bridge-manifest1018-203892/bin/acp-remote ./cmd/acp-remote
BUILD_ACP_RC=0
$ sha256sum /tmp/bridge-manifest1018-203892/bin/acp-remote
a5247fcc863e23c550a6bdc088ecc4900ffa9e4e9669b17c57a7b2737232a5f8  .../bin/acp-remote
$ acp-remote --version
flag provided but not defined: -version
Usage of acp-remote:
...
ACP_VERSION_RC=2
ACP_HELP_RC=0
```

判定：生产 codeg 缓存不在本机；`--version` 不支持且 rc=2，manifest 里的旧 sha `3ca9d246...` 未由本机生产缓存复核。当前 beta 源码构建 sha=`a5247fcc...` 只是代码快照旁证，不是现网 artifact。owner=执行端/控制面 codeg 缓存维护方 + 挂载宿主运维。

### 3.3 `lease_bin`

```text
$ for p in /data /data/lease/bin/bridge /work/data /opt/bridge /opt/bridge/data; do ...; done
ABSENT /data
ABSENT /data/lease/bin/bridge
ABSENT /work/data
ABSENT /opt/bridge
ABSENT /opt/bridge/data
BRIDGE_LEASE_BIN=UNSET
BRIDGE_LEASE_VOLUME=UNSET
BRIDGE_LEASE_VERSION=UNSET
$ sha256sum /usr/sbin/bridge
c86b054589236cff6ef011e9099fda4c53a6ab4da8b1fd92170debc61d34e4a2  /usr/sbin/bridge
$ /usr/sbin/bridge 2>&1 | head -n 2
Usage: bridge [ OPTIONS ] OBJECT { COMMAND | help }
       bridge [ -force ] -batch filename
```

判定：`/usr/sbin/bridge` 是网络 bridge 工具，不能当 lease bin；本容器无 `/data` 租约卷。owner=租约卷/宿主运维、控制面 deploy owner。

### 3.4 `local_bin`

```text
HOME=/tmp
ABSENT /tmp/.local/bin/bridge
ABSENT /root/.local/bin/bridge
BRIDGE_LOCAL_BIN=UNSET
BRIDGE_LOCAL_VERSION=UNSET
$ sha256sum /usr/local/bin/bridge
141b2fd0bce2d9fd5bca7d3352e8cb112e4aea1871409835dab886fed1112420  /usr/local/bin/bridge
$ /usr/local/bin/bridge version
bridge 4c29f40
local_bin_version_rc=0
```

判定：host 级 `/usr/local/bin/bridge` 可观测为 `4c29f40`/`141b2fd0...`，但任务指定目标 `~/.local/bin/bridge` 在本容器不存在。需服务账号/宿主部署方确认实际 unit 路径与 artifact；不要无证据等同路径。

### 3.5 `colab_harness`

```text
$ python3 -c 'load deploy/deploy-manifest.py; dm.hash_path(...)'
/work/colab-lab/harness eb09081d5fe97c0552fd18b30fff0d5675d2e81a0f38fd5f8b2de4a1475a970f
/work/.colab-lab/harness 7b78ebe57d13249ba7f1637a10e079a9c2a13c5d06c6bbd714cd8ce9c2755143
$ git -C /work/colab-lab rev-parse HEAD
d61da98f3642e8a68e3d2792d5f79684a6e7a601
$ git -C /work/colab-lab log -1 --format='%H %ci %s'
d61da98f3642e8a68e3d2792d5f79684a6e7a601 2026-12-18 09:03:34 +0800 Merge pull request #8 ...
$ git -C /work/colab-lab tag --points-at HEAD
（无输出；tag_count=0）
ABSENT /work/colab-lab/harness/VERSION
ABSENT /work/colab-lab/harness/version
```

判定：manifest 的 `colab_harness.sha256` 与现机目标树一致；tag 因无发布元数据仍未解。owner=colab-harness 发布 owner/控制面。

## 4. 配置 diff 键名

`deploy/promote-manifest-check.py` 的默认 16 个配置键；候选 manifest `config.keys=[]`。用 `promote-manifest-check.py --release-id integrate2-beta-65737f2` 实跑后，报告 `config_diff_key_names_count=16`，16 个键全部相对 manifest 缺失。当前进程环境只按**键名/是否设置**探测（不记录值）：

- 已设置（6，只读 hashes，不输出值）：`BRIDGE_CRED_URL`、`BRIDGE_CRED_LANE`、`BRIDGE_CRED_LEASE`、`BRIDGE_CRED_ID`、`BRIDGE_CRED_EXPIRES`、`BRIDGE_CRED_MAX_EXPIRES`。
- 未设置（10）：`BRIDGE_MODE`、`BRIDGE_IMAGE_REF`、`BRIDGE_ACP_REMOTE_BIN`、`BRIDGE_LEASE_BIN`、`BRIDGE_LEASE_VOLUME`、`BRIDGE_LEASE_VERSION`、`BRIDGE_LOCAL_BIN`、`BRIDGE_LOCAL_VERSION`、`BRIDGE_COLAB_HARNESS_VERSION`、`COLAB_HARNESS_PATH`。
- 完整 16 键 diff 清单即以上 6 + 10 项；`BRIDGE_CRED_TOKEN` 存在于 agent 进程环境，但不在默认 16 键清单内，报告未采集其值或 hash；实际服务配置目录 `~/.config/bridge` 在本容器缺失（`/root/.config/bridge`、`/tmp/.config/bridge` 均 absent）。
- 阻塞：本 lane 不是实际服务挂载环境，无法提供生产配置源；owner=部署/租约运维提供不含值的生产 config key 源名+hash 清单，以及对应 known-good baseline manifest。

## 5. known-good 与回滚点

- 候选 manifest 明确 `known_good=null`、`rollback={}`。
- 本容器未发现生产 baseline manifest/known-good 指针：`/root/.local/state/bridge` 内仅 `shim.log`；`/data` 不存在；`/tmp/.config/bridge` 不存在。
- 仓库历史候选 manifest（`refresh-beta-7f1bd8d`、`integrate-beta-9db4f7a` 等）只能证明过去生成过候选记录，不是现网 artifact 复核结果，不能据此宣判 known-good。
- 仓库 git 基线可记为：`merge-base/beta 祖先 65737f2`、`main 9351369`、当前 `beta d5fdd31`；但代码 commit 不等于容器/卷/二进制 artifact 回滚点，不能替代 known-good manifest。
- 阻塞：控制面发布 owner/部署运维需提供最近一次已验收 known-good manifest（含五件套 version/sha）与回滚 artifact 映射；随后用 `deploy/promote-manifest-check.py` / `deploy/manifest_compare.py` 做真实对比。当前只能明确标 `UNKNOWN`，不猜测。

## 6. main/beta 与 manifest 状态复核

```text
origin/main 9351369ca1a5b189c06d2ae1cfe3e1d0e76bab06
origin/beta d5fdd31dd389fb63f231ddb4956f15bf7f985bce
merge-base  65737f22d263830f3bee2408843ae22e5ca938f7
main_anc_beta_rc=1
beta_anc_main_rc=1
origin/main..origin/beta count=17
origin/beta..origin/main count=2
git merge-tree --write-tree origin/main origin/beta -> rc=0 tree 3370e50392f7967508e851e1998185771e174d99
```

候选 manifest 仍是旧 `release_id=integrate2-beta-65737f2` 且五件套存在 UNKNOWN；开始核查时 beta 为 `d5fdd31`，本分支即基于该提交。

推送后远端复核（`git ls-remote origin ...`）：

```text
main = 9351369ca1a5b189c06d2ae1cfe3e1d0e76bab06（未变）
beta = eada12180309dcffb31ccab2d55549208551a33c（核查期间被其他并发 lane 推进；本 lane 未推送 beta）
本 lane 分支 = 440509e831617248b268f8d57e26455c6258f174（首次推送后 head，与本地一致）
```

推送命令明确为 `git push origin HEAD:refs/heads/fix/deploy-manifest-unknown5-resolve-20261219`，远端 raw 输出为 `* [new branch] HEAD -> fix/deploy-manifest-unknown5-resolve-20261219`，未触达 `main`/`beta`。本报告不修改 `main`/`beta`，不生成新部署 manifest（纯报告 lane）。

## 7. New issues

1. **容器 image 身份不可在 toolbox 内取证**：无 runtime CLI/socket；需宿主机/控制面提供 image ref+digest（owner：控制面/宿主部署方）。
2. **生产 codeg `acp-binaries` 缓存未挂载**：默认缓存不存在，`--version` 不支持；旧 manifest sha `3ca9...` 无法现场复核（owner：执行端/控制面 codeg 缓存维护方 + 挂载宿主运维）。
3. **租约卷 `/data` 缺失**：`lease_bin` 无法定位；`/usr/sbin/bridge` 是无关网络工具（owner：租约卷/宿主运维）。
4. **`~/.local/bin/bridge` 目标缺失**：`/usr/local/bin/bridge` 的 `4c29f40`/`141b...` 只能作旁证，路径语义需部署 owner 确认（owner：服务账号/宿主部署方）。
5. **`colab_harness` tag 缺失**：sha 已现场证实为 `eb09081d...`，但无 VERSION/version/tag；且 `/work/.colab-lab/harness` 是不同 hash 的旁支目录，需避免误取（owner：colab-harness 发布 owner）。
6. **配置清单全量 diff**：候选 manifest `config.keys=[]`，16 个默认配置键全部缺失；生产配置挂载不在本容器；当前环境仅 6/16 键存在（owner：部署/租约运维）。
7. **known_good/rollback 无法落地**：manifest 为 `null`/`{}`，本机无生产 baseline/指针；需控制面 release owner 提供 artifact 级 baseline 与回滚映射。
8. **候选 manifest 与当前 beta 存在时点差**：manifest 仍锚定 `integrate2-beta-65737f2`，本分支基线 beta=`d5fdd31`；本 lane 只报告不改 manifest。后续发布前需由 deploy owner 用真实挂载观测重新生成并验收（不得把本机缺失的 UNKNOWN 猜成 PASS）。
9. **核查期间并发 beta 推进**：推送后 `ls-remote` 见 beta 从 `d5fdd31` 变为 `eada1218`（另一并发 lane 所推，非本 lane）；部署复核前需由控制面 deploy owner 确认目标 beta 头与是否需要重新对齐 manifest/报告基线。

## 8. Smoke（验收脚本实跑）

- 纯报告说明：本 lane 未改任何业务/运行模块；以下是对**现有** `cmd/deploy-manifest` CLI 与 `cmd/bridge dash` 的真实构建/启动/HTTP smoke，以及现有 deploy manifest 相关 Python/Go 测试。生产路径缺失项只在第 1-5 节报告为 UNKNOWN，不在 smoke 中假装存在。

- 模块：`cmd/deploy-manifest` / `internal/deploymanifest`；`cmd/bridge dash`；`deploy/test_deploy_manifest.py`、`deploy/test_manifest_compare.py`、`deploy/test_promote_manifest_check.py`。
- 精确命令（从 `/work/bridge-manifest1018`，`TMPDIR=/tmp/bridge-manifest1018-203892/tmp`）：

```bash
bash scripts/acceptance-deploy-manifest-unknown5-resolve-20261219.sh
```

- 原始结果（脱敏；完整输出在会话日志，脚本内临时认证口令未打印）：

```text
ACCEPTANCE_SCRIPT_RC=0
BUILD_DEPLOY_MANIFEST_RC=0
BUILD_BRIDGE_RC=0
MANIFEST_VALID release_id=rel-fixture-20261219
PASS_VALIDATE_RC=0
PASS_PRECHECK_RC=0
MANIFEST_VALID release_id=integrate2-beta-65737f2
UNKNOWN_VALIDATE_RC=0
PRECHECK UNKNOWN release_id=integrate2-beta-65737f2
UNKNOWN bridge_image expected=UNKNOWN@UNKNOWN reason=component artifact missing
UNKNOWN acp_remote expected=UNKNOWN@3ca9d24679306e31b4d1f58cc1f3e61e4ad2a3eb93c4f5a8c74484b099682d3e reason=component artifact missing
UNKNOWN lease_bin expected=UNKNOWN@UNKNOWN reason=component artifact missing
UNKNOWN local_bin expected=UNKNOWN@UNKNOWN reason=component artifact missing
UNKNOWN colab_harness expected=UNKNOWN@eb09081d5fe97c0552fd18b30fff0d5675d2e81a0f38fd5f8b2de4a1475a970f reason=component artifact missing
UNKNOWN_PRECHECK_RC=2
UNKNOWN_PREFLIGHT_RC=2
DASH_UNAUTH_RC=0 DASH_UNAUTH_HTTP=401
HEALTHZ_GET_RC=0 HEALTHZ_HTTP=200 HEALTHZ_BODY={"ok":true}
STATE_GET_RC=0 STATE_HTTP=200 STATE_BYTES=27372
STATE_JSON_VALID=1 STATE_TOP_KEYS=backends,codeg_connections,data_sources,devices_on,events_err,exec_queue_on,exec_queue_status,failures,history_err,lane_queue,lane_queue_on,me
DASH_PROCESS_WAIT_RC=0
?   	github.com/stickland1101/bridge/cmd/deploy-manifest	[no test files]
ok  	github.com/stickland1101/bridge/internal/deploymanifest	0.498s
GO_TEST_RC=0
Ran 29 tests in 16.715s
OK
PY_TESTS_RC=0
ACCEPTANCE_DEPLOY_MANIFEST_UNKNOWN5_RESOLVE_RC=0
```

- 额外独立 CLI smoke（对 `origin/main` 的 integrate2 候选 manifest 原文件，不是 fixture）：

```text
$ deploy-manifest validate --manifest <integrate2-manifest.json>
MANIFEST_VALID release_id=integrate2-beta-65737f2
rc=0
$ deploy-manifest precheck --manifest <integrate2-manifest.json> --observe-dir <empty>
PRECHECK UNKNOWN release_id=integrate2-beta-65737f2
...五件套均 UNKNOWN（component artifact missing）...
rc=2
$ python3 deploy/deploy-atomic.py preflight --manifest <integrate2-manifest.json> --json
{"status":"UNKNOWN", ..., "reason":"component bridge_image: ...; component colab_harness: tag missing or UNKNOWN", ...}
rc=2
```

`DEPLOY-MANIFEST-UNKNOWN5-RESOLVE-DONE`
