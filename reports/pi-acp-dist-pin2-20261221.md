# pi-acp dist pin2 (2026-12-21)

- Lane: `fix/pi-acp-dist-pin2-20261221`
- Base: `beta` @ `223f047d402d6d3d0fc0b281ee937a82a4802692`
- Marker: `PI-ACP-DIST-PIN2-DONE`

## 0. Gate0 / 工作区

- hostname `df1222a97c47` 只是 12-hex 主机名，**没有**拿它单独当沙箱证明。
- 正面检查：`/work` 存在；`/work/bridge` 是 git checkout（`git status` 显示 `## main...origin/main`）；根文件系统为 overlay，`df` 可用 106G（>= 20G 门槛）。
- 隔离工作目录：`/work/bridge-piacp-32147`（beta，depth 80）；session tmp：`/tmp/bridge-piacp-32147`。
- clone 走注入的 `insteadOf`（GitHub -> `code.stickland.top` broker）+ credential helper；未直连 github.com，未匿名 clone。
- 未修改共享 `/work/bridge`。

## 1. 结论

**DONE，带外部 UNKNOWN。** 本仓能控制的部分已验证：

1. beta 的 `deploy/pi-acp-dist-sync.json` 与源 dist 一致：`check` rc=0，`dist_sha256=63afc889...fc1a06`，`max_tokens=4`，`five_pins=5`。
2. 用源 dist **真实重建** bundle，得到 `58ab67b0...6068153`，与 manifest 完全一致（此前“不可复现”的 UNKNOWN 已消除）。
3. ACP initialize 真调用 smoke rc=0：npm `pi-acp@0.0.35` 生产布局与重建 bundle 都完成 initialize 往返。
4. 线上 bundle 仍是旧 `1477fc85...3f549`；`bridge-artifacts` push 实测 **403**，只能记 **UNKNOWN**，没有伪造发布成功。
5. 五个 consumer pin 仍未同步（一个旧值、其余根目录/文件在沙箱不可见）。
6. 五件套运行时 pin 在本沙箱大多不可观测：仅显式 `/usr/local/bin/bridge` 可核；其余（bridge_image / acp_remote / lease_bin / colab_harness 的 tag）为 **UNKNOWN**。
7. 修了一个真实校验脚本缺陷：Go `hashDir` 与 Python `_sha256_dir` 的目录遍历顺序不一致，导致同一个目录 pin 在两侧算出不同 sha。已统一为 Python `os.walk` 顺序并补双语言测试。

## 2. dist / bundle 现场

Manifest: `deploy/pi-acp-dist-sync.json`

| 项 | 值 | 证据 |
|---|---|---|
| `pi_acp_version` | `0.0.35` | manifest 声明；npm 生产布局 initialize 返回 `version=0.0.35` |
| `esbuild_version` | `0.28.2` | manifest |
| dist sha256 | `63afc889e56889e5b3f7a2f39410e7a65e61f3578ddf90e68cde452106fc1a06` | `check` 实测 |
| bundle sha256 | `58ab67b0812c0a5e4e168844d7dfb0316ece837ec7a36bf33e4edc06b6068153` | `build-pi-acp-pkg.sh` 实测 |
| bundle 大小 | `613815` bytes | 实测 |

```text
$ python3 scripts/sync_pi_acp_dist.py check
PASS source: dist_sha256=63afc889...fc1a06 max_tokens=4 five_pins=5
rc=0

$ bash scripts/build-pi-acp-pkg.sh /tmp/bridge-piacp-32147/bundle
    patched dist sha256: 63afc889...fc1a06
    bundle sha256: 58ab67b0...6068153
rc=0
```

说明：dist 文件本身不内嵌 `0.0.35` 字符串，版本仍是 manifest 声明 + npm 包布局调用验证；这不是本轮引入的问题，但属于可观测性缺口（见「新问题」）。

## 3. 线上 bundle / 发布

```text
$ python3 scripts/sync_pi_acp_dist.py check-published
FAIL published bundle stale: expected=58ab67b0...6068153 actual=1477fc85...3f549 source=https://raw.githubusercontent.com/stickland1101/bridge-artifacts/main/pi-acp-pkg.cjs
FAIL published sidecar stale: expected=58ab67b0...6068153 actual=1477fc85...3f549 source=.../pi-acp-pkg.cjs.sha256
FAIL published bundle missing markers ['turnLength'] source=.../pi-acp-pkg.cjs
rc=1
```

```text
$ GIT_TERMINAL_PROMPT=0 git ls-remote https://github.com/stickland1101/bridge-artifacts.git
fatal: unable to access 'https://code.stickland.top/.../bridge-artifacts.git/': The requested URL returned error: 403
rc=128
```

- 403 是外部权限阻塞，**不是**发布成功。线上 bundle/sidecar 状态：**UNKNOWN（无法更新）**，已知仍是旧 sha。
- 本沙箱只有 bridge lane 的 credential，没有 bridge-artifacts 写权限；没有尝试绕过或匿名访问。

## 4. 五个 consumer pin

`python3 scripts/sync_pi_acp_dist.py check-consumers --bridge-root . --colab-root /work/.colab-lab --artifacts-root /work/.colab-lab` -> rc=1。

| pin | 位置 | 现场 | 状态 |
|---|---|---|---|
| bridge-agents | `internal/artifact/agents.json` | `1477fc85...3f549`（旧） | **FAIL** |
| colab-artifacts | `harness/artifacts-colab.json` | 沙箱根下不存在 | **UNKNOWN** |
| colab-executor-manifest | `harness/executor/manifests/artifacts/pi-acp-pkg.json` | 不存在 | **UNKNOWN** |
| colab-modelscope | `harness/modelscope_lease.py` `PI_ACP_PKG_SHA256` | 不存在 | **UNKNOWN** |
| artifacts-sidecar | `pi-acp-pkg.cjs.sha256` | 不存在 | **UNKNOWN** |
| artifacts bundle | `pi-acp-pkg.cjs` | 不存在 | **UNKNOWN** |

说明：`/work/.colab-lab` 只是本机可见的 harness 目录，不是完整的 colab/artifacts 生产根；不能据此宣称生产 pin 已通过或已损坏。需要 artifacts owner 先发布 `58ab...`，再在真实根上跑 `sync`/`check-consumers`。

## 5. 五件套运行时 pin 清单

校验脚本：`deploy/promote-manifest-check.py`（底层 `deploy/deploy-manifest.py` + `internal/deploymanifest`）。

```text
$ python3 deploy/promote-manifest-check.py \
    --release-id pin2-fivepiece-20261221 --created-at 2026-12-21T00:00:00Z \
    --local-bin /usr/local/bin/bridge --colab-harness /work/.colab-lab/harness \
    --work-dir /tmp/bridge-piacp-32147 --out /tmp/bridge-piacp-32147/promote-check.json
status UNKNOWN exit_code 2
```

| 组件 | 现场源 | 观测 | 状态 |
|---|---|---|---|
| `bridge_image` | 无 image ref / 无 docker、podman | 无法 inspect | **UNKNOWN** |
| `acp_remote` | 默认 `~/.local/share/codeg/acp-binaries/pi-remote`（本沙箱 HOME=/tmp）不存在 | 无二进制 | **UNKNOWN** |
| `lease_bin` | 默认 `/data/lease/bin/bridge` 不存在 | 无二进制 | **UNKNOWN** |
| `local_bin` | 默认 `~/.local/bin/bridge` 不存在；显式 `/usr/local/bin/bridge` 存在 | `bridge 4c29f40`，sha `141b2fd0...1112420` | 显式源 **PASS**；默认位置 **UNKNOWN** |
| `colab_harness` | `/work/.colab-lab/harness` | 无 `VERSION`/tag；目录 sha `7b78ebe5...2755143`（Go/Python 现已一致） | **UNKNOWN**（tag 不可核） |

- 综合：`UNKNOWN`，rc=2（不是 PASS）。
- 没有拿 git HEAD、目录名或猜的 tag 冒充 release tag；缺失组件不填假值。
- 所有可用 pin 值都是现场观测；不可观测的保持 UNKNOWN。

## 6. 代码修复：Go/Python 目录哈希不一致

**问题**：`internal/deploymanifest/probe.go::hashDir` 用 `filepath.WalkDir` 的字典序深度优先；`deploy/deploy-manifest.py::_sha256_dir` 用 `os.walk`，先当前目录文件、再子目录。目录名与同级文件名交错时两者顺序不同 -> 同一目录 pin 在 Python 生成、Go precheck 时误报。

**修复**：
- `internal/deploymanifest/probe.go`：`hashDir` 改为与 `os.walk(topdown=True, followlinks=False)` 完全一致的顺序（当前目录文件按名排序，再子目录按名递归）；symlink-to-dir 与 Python 一样既不 hash 也不下钻。
- `internal/deploymanifest/pins_test.go`：新增 `TestDirectoryPinHashMatchesPythonReference`，用固定嵌套目录向量断言 `b1e2b9c7...26cc2c0` 并跑真实 precheck PASS。
- `deploy/test_deploy_manifest.py`：同一 fixture/同一参考值，防止任一侧单独漂移。

没有改 pin 值、没有改 manifest、没有放宽 UNKNOWN/FAIL 语义。

## 7. 冒烟

| 模块 | 确切命令 | 结果 |
|---|---|---|
| pi-acp initialize（真 ACP 调用） | `python3 scripts/sync_pi_acp_dist.py smoke` | rc=0；npm 布局 initialize rc=0（`agentInfo.name=pi-acp`, `version=0.0.35`）；重建 bundle initialize rc=0（`version=0.0.0`）；`PASS initialize smoke` |
| dist -> bundle 可复现 | `bash scripts/build-pi-acp-pkg.sh /tmp/bridge-piacp-32147/bundle` | rc=0；bundle sha `58ab67b0...6068153` |
| 源 dist/manifest | `python3 scripts/sync_pi_acp_dist.py check` | rc=0；`PASS source ... max_tokens=4 five_pins=5` |
| 线上 bundle | `python3 scripts/sync_pi_acp_dist.py check-published` | rc=1；stale + missing `turnLength` |
| consumer pins | `python3 scripts/sync_pi_acp_dist.py check-consumers --bridge-root . --colab-root /work/.colab-lab --artifacts-root /work/.colab-lab` | rc=1；bridge-agents 旧，其余缺失 |
| 五件套 | `python3 deploy/promote-manifest-check.py ...`（见 §5） | rc=2；UNKNOWN（local_bin 显式源 PASS） |
| Go 单测 | `go test ./internal/deploymanifest ./cmd/deploy-manifest` | rc=0 |
| Python 单测 | `python3 -m unittest deploy/test_deploy_manifest.py` | rc=0；16 tests OK |
| 跨语言真 CLI smoke | `go run ./cmd/deploy-manifest build --pin-file ... --observe-dir ... --release-id hashdir-smoke-20261221 --out ...` 然后 `go run ./cmd/deploy-manifest precheck --manifest ... --observe-dir ... --json` | rc=0；`STATUS PASS`；`colab_harness PASS harness-v1@8fd19696...32a57a`（与 Python 参考值一致） |
| 线上发布 | `GIT_TERMINAL_PROMPT=0 git ls-remote .../bridge-artifacts.git` | rc=128；HTTP 403 |

## 8. 新问题

1. **bridge-artifacts 写权限 403**：线上 `pi-acp-pkg.cjs` 仍是旧 `1477fc85...`，无法从本 lane 发布 `58ab...`。owner：bridge-artifacts 发布 owner / 控制面授权。
2. **五个 consumer pin 未同步**：`internal/artifact/agents.json` 仍是旧 sha；colab/artifacts 根在沙箱不完整，无法验证其余四个。owner：artifacts 发布后由部署 owner 在真实根跑 sync。
3. **五件套运行时 pin 缺证据**：bridge_image / acp_remote / lease_bin / colab_harness 的正式 pin 从本沙箱不可观测；`~/.local/bin/bridge` 与 `/data/lease/bin/bridge` 不存在。owner：控制面/运行时 owner 提供制品与 release tag。
4. **colab harness 无版本 sidecar**：目录存在但 `VERSION`/`version`/`harness.version` 均缺，只能记 tag UNKNOWN。owner：colab-harness 发布 owner。
5. **bundle initialize 版本是 `0.0.0`**：npm 包布局报 `0.0.35`，单文件 bundle 报 `0.0.0`。不影响 dist sha，但版本可观测性不足；若要修需改构建注入并会改变 bundle sha，应与下次发布一起做。
6. **dist 不内嵌版本**：`pi_acp_version` 只能由 manifest + npm 布局调用佐证，不能从 dist 字节直接读出。

## 9. 剩余 / 交接

- 本 lane 可交付：`hashDir` 一致性修复 + 双语言测试 + 本报告。
- 需要外部权限/制品：发布 `58ab...` 到 bridge-artifacts；同步五个 consumer pin；提供五件套运行时 pin 与 release tag。
- 未直接推 `main`/`beta`；只推自己的 `fix/pi-acp-dist-pin2-20261221`，合入目标 `beta`。

PI-ACP-DIST-PIN2-DONE
