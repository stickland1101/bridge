# BRIDGE-PROMOTE-MANIFEST-DONE — 部署 manifest 五件套核查脚本与报告

- Lane：`fix/bridge-promote-manifest-20261219`
- Marker：`BRIDGE-PROMOTE-MANIFEST-DONE`
- 目标仓库：`stickland1101/bridge`
- 隔离目录：`/work/bridge-manifest-0633`
- 会话临时目录：`TMPDIR=/tmp/promote-manifest-0633`
- 基线：`origin/main` = `7d80b3e09d0cbaac732ce4af0a2f5d51ea41911a`

> 结算口径：本报告是“已结算待合”（settled, pending merge）；合并后才算完成。
> 只推本 lane 的 `fix/bridge-promote-manifest-20261219`，未推 `main`/`beta`，未删分支。

## Gate0 与隔离环境

- `hostname=70d71b782343`。12 位 hex 主机名不能单独证明沙箱，因此同时核对以下正面条件。
- `/work` 存在；`/work/bridge` 是 git 工作树（`git rev-parse --is-inside-work-tree` -> `true`）。
- `/work/bridge` 的 `origin` 指向 broker：
  `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`。
- `git config --get-regexp insteadof` 含：
  - `https://github.com/` -> `https://code.stickland.top/v1/cred/v1/git/git/github/`
  - `git@github.com:` -> 同一 broker 前缀
  - `https://cnb.cool/`、`git@cnb.cool:` -> `.../git/git/cnb/`
- `credential.helper=!cred-git-helper`（存在；未打印任何凭据值）。
- `df -h /work`：overlay 108G，可用 105G（>= 20G）。
- 隔离 clone 从 broker URL 成功创建于 `/work/bridge-manifest-0633`；未使用共享 checkout 干活。
- 本会话只在隔离 clone 内修改，`/work/bridge` 未改。

## 本轮交付

1. `deploy/promote-manifest-check.py`：租约侧五件套 manifest 核查脚本，复用
   `deploy-manifest.py`（采集/建 manifest）和 `manifest_compare.py`（known-good diff），
   不重写既有语义，只做编排与 JSON 报告封装。
2. `deploy/test_promote_manifest_check.py`：5 项测试（UNKNOWN 停放、PASS、FAIL drift、
   缺件不判 PASS、配置值不落报告）。
3. 本报告。未改生产配置、未改部署脚本、未执行 promote。

## 五件套版本+sha 采集方法

复用 `deploy/deploy-manifest.py` 的采集器；每一项缺失时写 `UNKNOWN`，绝不以缺失值判 PASS。

| 组件 | 产物 | 版本/tag 来源 | sha256 来源 | 本轮租约侧实测 |
|---|---|---|---|---|
| `bridge_image` | bridge 控制容器镜像 | 镜像 ref（`--image-ref` / `BRIDGE_IMAGE_REF` / `CONTROL_IMAGE`） | 容器运行时 `image inspect` 的 image id | **UNKNOWN**：本机无 `docker`/`podman`/`nerdctl`，不猜 |
| `acp_remote` | `acp-remote` 二进制 | sidecar、父级版本目录、或 `--version` | 文件 sha256 | **UNKNOWN**：未给路径；它是控制面产物。`/work/pi-acp-pkg.cjs` 不是 `acp-remote`，未映射 |
| `lease_bin` | 租约卷里的 bridge 二进制 | `BRIDGE_LEASE_VERSION`、sidecar、或 `--version` | 文件/目录 sha256 | **UNKNOWN**：本机无 `/data/lease/bin/bridge`（`/data` 不存在）。`/usr/local/bin/cred-lease` 只是 `bridge cred lease` 包装脚本，未当作租约卷二进制 |
| `local_bin` | `~/.local/bin/bridge`（或 `BRIDGE_LOCAL_BIN`） | `BRIDGE_LOCAL_VERSION`、sidecar、或 `bridge version` | 文件 sha256 | 默认路径 **UNKNOWN**（`HOME=/tmp`，`/tmp/.local/bin/bridge` 不存在）。显式 `--local-bin /usr/local/bin/bridge` 实测：版本 `bridge 4c29f40`，sha `141b2fd0…f1112420`（辅助路径，不代表默认路径） |
| `colab_harness` | colab harness 文件/目录 | `BRIDGE_COLAB_HARNESS_VERSION` 或 sidecar | 文件 sha256 / 确定性目录 sha256 | 显式 `--colab-harness /work/colab-lab/harness` 实测：tag **UNKNOWN**，目录 sha `eb09081d…475a970f`；该 checkout HEAD `d61da98` 仅作辅助证据，不写入 tag |

控制面侧（镜像、acp-remote、未提供的租约卷/本地默认路径等）统一保持 `UNKNOWN`，
报告中 `control_plane.state=UNKNOWN`，理由明确写出，不做推测。

## 配置 diff 键名清单

manifest 只记录 `name` / `source` / `hash`（sha256），绝不记录值。diff 按 key 名比对
`source` 与 `hash`。脚本默认纳入以下 16 个键名：

- 组件与路径选择：`BRIDGE_IMAGE_REF`、`BRIDGE_ACP_REMOTE_BIN`、`BRIDGE_LEASE_BIN`、
  `BRIDGE_LEASE_VOLUME`、`BRIDGE_LEASE_VERSION`、`BRIDGE_LOCAL_BIN`、
  `BRIDGE_LOCAL_VERSION`、`BRIDGE_COLAB_HARNESS_VERSION`、`COLAB_HARNESS_PATH`
- 运行模式：`BRIDGE_MODE`
- 凭据面非密选择项：`BRIDGE_CRED_URL`、`BRIDGE_CRED_LANE`、`BRIDGE_CRED_LEASE`、
  `BRIDGE_CRED_ID`、`BRIDGE_CRED_EXPIRES`、`BRIDGE_CRED_MAX_EXPIRES`

明确排除 `BRIDGE_CRED_TOKEN`（轮换凭据，不属于部署配置）。可用
`--config-key NAME`（可重复）覆盖默认清单，或用 `--config-env-file` 从 env 文件提取键名。
值只用于进程内 hash；`--config-key` 指向的 env 值不会出现在 stdout/stderr/报告。

## known-good / 回滚点模板

脚本输出的字段模板（占位值保持 `UNKNOWN` 时一律停放）：

```json
{
  "known_good": {
    "release_id": "<baseline release_id>",
    "manifest": "/path/to/known-good.json",
    "manifest_sha256": "<64-hex or UNKNOWN>",
    "status": "PASS|UNKNOWN",
    "reason": ""
  },
  "rollback_point": {
    "point_version": 1,
    "captured_at": "<RFC3339>",
    "previous_manifest": "/path/to/previous.json",
    "previous_manifest_sha256": "<64-hex or UNKNOWN>",
    "previous_release_id": "<release_id or UNKNOWN>",
    "previous_known_good": "<release_id|null>",
    "previous_components": {
      "bridge_image": {"tag": "<tag or UNKNOWN>", "sha256": "<64-hex or UNKNOWN>"},
      "acp_remote": {"version": "<version or UNKNOWN>", "sha256": "<64-hex or UNKNOWN>"},
      "lease_bin": {"version": "<version or UNKNOWN>", "sha256": "<64-hex or UNKNOWN>"},
      "local_bin": {"version": "<version or UNKNOWN>", "sha256": "<64-hex or UNKNOWN>"},
      "colab_harness": {"tag": "<tag or UNKNOWN>", "sha256": "<64-hex or UNKNOWN>"}
    },
    "previous_config_keys": [
      {"name": "<KEY>", "source": "<env:KEY|file:...>", "hash": "<64-hex or UNKNOWN>"}
    ],
    "status": "OK|UNKNOWN",
    "reason": ""
  }
}
```

规则：known-good 需要可读 manifest + 非 UNKNOWN 的 `release_id` + manifest sha；回滚点需要
previous release id、五件套 sha、全部 config hash 完整，才给 `status=OK`。否则
`status=UNKNOWN`，按既有三态口径停放：不 advance、不 rollback、不 release。

## 脚本用法与退出码

```text
python3 deploy/promote-manifest-check.py --release-id <id> \
  [--baseline known-good.json] [--previous-manifest previous.json] \
  [--observe-dir DIR | --image-ref REF --acp-remote PATH --lease-bin PATH \
     --local-bin PATH --colab-harness PATH] \
  [--config-key NAME ...] [--config-env-file FILE ...] \
  [--work-dir DIR] [--out FILE]
```

- 输出：单个 JSON（`schema=bridge-promote-manifest-check/1`），含 `manifest`、五件套摘要、
  `config_diff_key_names`、`comparison`、`known_good`、`rollback_point`、`control_plane`、
  `status`、`exit_code`。
- 退出码：`PASS=0`、`FAIL=1`、`UNKNOWN=2`（与 `deploy-manifest` / `manifest_compare` 一致）。

## 相关测试

```text
$ cd /work/bridge-manifest-0633
$ TMPDIR=/tmp/promote-manifest-0633 go test -count=1 ./internal/deploymanifest ./cmd/deploy-manifest
ok  	github.com/stickland1101/bridge/internal/deploymanifest	0.139s
?   	github.com/stickland1101/bridge/cmd/deploy-manifest	[no test files]
rc=0
```

```text
$ TMPDIR=/tmp/promote-manifest-0633 python3 -m unittest \
    deploy/test_deploy_manifest.py deploy/test_manifest_compare.py \
    deploy/test_promote_manifest_check.py
Ran 29 tests in 3.838s
OK
rc=0
```

```text
$ TMPDIR=/tmp/promote-manifest-0633 bash scripts/acceptance-deploy-manifest-unknown.sh
VALIDATE_PASS_RC=0
PRECHECK_PASS_RC=0
VALIDATE_UNKNOWN_RC=0
PRECHECK_UNKNOWN_RC=2
PRECHECK_FAIL_RC=1
PASS: schema accepts UNKNOWN; precheck tri-state PASS=0 FAIL=1 UNKNOWN=2 parks UNKNOWN
rc=0
```

## 冒烟

### 1) 租约宿主真跑（控制面缺项保持 UNKNOWN）

模块：`deploy/promote-manifest-check.py` + `deploy-manifest.py` 采集器。

```text
$ python3 deploy/promote-manifest-check.py --release-id lease-smoke-20261219 \
    --local-bin /usr/local/bin/bridge --colab-harness /work/colab-lab/harness \
    --work-dir /tmp/promote-manifest-0633 --out /tmp/promote-manifest-0633/lease-smoke.json
# rc=2
```

结果原文（jq 投影，保留 JSON 字段）：

```json
{"status":"UNKNOWN","exit_code":2,"components":{"bridge_image":{"state":"UNKNOWN","field":"tag","value":"UNKNOWN","sha256":"UNKNOWN"},"acp_remote":{"state":"UNKNOWN","field":"version","value":"UNKNOWN","sha256":"UNKNOWN"},"lease_bin":{"state":"UNKNOWN","field":"version","value":"UNKNOWN","sha256":"UNKNOWN"},"local_bin":{"state":"PASS","field":"version","value":"bridge 4c29f40","sha256":"141b2fd0bce2d9fd5bca7d3352e8cb112e4aea1871409835dab886fed1112420"},"colab_harness":{"state":"UNKNOWN","field":"tag","value":"UNKNOWN","sha256":"eb09081d5fe97c0552fd18b30fff0d5675d2e81a0f38fd5f8b2de4a1475a970f"}},"comparison":"UNKNOWN","known_good":"UNKNOWN","rollback":"UNKNOWN","control_plane":{"state":"UNKNOWN","reason":"control-plane values are not observable from the lease host; not guessed"}}
```

### 2) 隔离 fixture：同 manifest + 回滚点 -> PASS

```text
$ python3 deploy/promote-manifest-check.py --release-id smoke-fixture-03 \
    --observe-dir /tmp/promote-manifest-0633/obs --config-key BRIDGE_MODE \
    --baseline /tmp/promote-manifest-0633/fixture3-baseline.json \
    --previous-manifest /tmp/promote-manifest-0633/fixture3-baseline.json \
    --work-dir /tmp/promote-manifest-0633 --out /tmp/promote-manifest-0633/fixture3-pass.json
# rc=0
```

```json
{"status":"PASS","exit_code":0,"comparison":"PASS","known_good":"PASS","rollback":"OK","summary":{"PASS":6,"FAIL":0,"UNKNOWN":0}}
```

### 3) 隔离 fixture：本地二进制 drift -> FAIL

```text
$ printf 'drifted\n' > /tmp/promote-manifest-0633/obs/local_bin
$ python3 deploy/promote-manifest-check.py --release-id smoke-fixture-03 \
    --observe-dir /tmp/promote-manifest-0633/obs --config-key BRIDGE_MODE \
    --baseline /tmp/promote-manifest-0633/fixture3-baseline.json \
    --work-dir /tmp/promote-manifest-0633 --out /tmp/promote-manifest-0633/fixture3-fail.json
# rc=1
```

```json
{"status":"FAIL","exit_code":1,"comparison":"FAIL","local_bin":{"name":"component:local_bin","kind":"component","actual":"local_bin-v1@893105a87e63183bf7c064d2248bffc21f64f311cf22c700cf89d211d50e355d","expected":"local_bin-v1@162734f339c8242de5458799ad35a0f7e3ee28ff439de422654986489e861b58","state":"FAIL","reason":"sha256 mismatch"}}
```

结论：脚本真实执行并输出 JSON；缺件/控制面项为 `UNKNOWN`（exit 2），一致为 `PASS`
（exit 0），drift 为 `FAIL`（exit 1）；未泄露任何配置值。

## 新问题

无阻塞新问题。

非阻塞观察（已如实记录，未据此猜值）：

- 本机 `HOME=/tmp`，因此 `~/.local/bin/bridge` 与默认 `~/colab-lab/harness` 不存在；
  需要显式路径才能观测。显式 `/usr/local/bin/bridge`、`/work/colab-lab/harness` 的 sha 已实测。
- 本机无容器运行时，`bridge_image` 无法在租约侧采集。
- `/work/pi-acp-pkg.cjs`（sha `1477fc85…`）与 executor unit `pi-acp-pkg` 存在，但没有证据
  表明它们就是 `acp_remote` 组件，故未映射。
