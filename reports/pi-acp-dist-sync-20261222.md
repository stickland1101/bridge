# pi-acp 容器旧版 vs 源 dist 差异核对 + runtime 同步机制落地 + 真会话冒烟

- 任务 marker：`PI-ACP-DIST-SYNC-DONE`
- 分支：`fix/pi-acp-dist-sync-20261222`（基于 `origin/beta` `cec4f8de24b6230154a155206e754dbb1725b6db`）
- 工作树：`/work/bridge-pi-acp-dist-sync-20261222`（隔离 clone；`/work/bridge` 共享树未改动）
- 证据目录：`/tmp/lane-pi-acp-dist-sync-20261222`
- 落地方式：仅推分支，未合 beta/main，未删除分支，未发布外部 `bridge-artifacts`，未改 `/work/pi-acp-pkg.cjs` 现网副本。

## Gate0

- 容器内 `/work/bridge` 可写；`hostname=f7bde5955077`（非 control plane `hcss-ecs-47d5`）。
- `origin` 经 broker 重写为 `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；未回显凭据。
- 共享树 `/work/bridge` 有无关分支/untracked 文件，未触碰；本 lane 在 `/work/bridge-pi-acp-dist-sync-20261222` 工作，临时文件只写 `/tmp/lane-pi-acp-dist-sync-20261222`。

## 1. 容器旧版 vs 源码 dist 差异（实测）

| 对象 | 字节数 | sha256 | `turnLength` | `max_tokens` | `PI_ACP_USAGE_UPDATE_MODE` | `usage_update` | `assistant_usage` | `stopReason === "length"` |
|---|---:|---|---:|---:|---:|---:|---:|---:|
| 容器旧 bundle `/work/pi-acp-pkg.cjs` | 615756 | `1477fc8511ebbb9c8f2277b2ba2d49f8b7b0d370392edf99383676e5e4c3f549` | 0 | 2 | 0 | 3 | 0 | 0 |
| 源码 dist `deploy/docker/pi-acp-mcp-patched-dist.js` | 130208 | `40ca1cefb779784808cb62314ff29455b9c562a508f96088a3eadf0e91bf26e9` | 5 | 4 | 1 | 6 | 1 | 1 |
| 从源码 dist 重建 bundle（可复现） | 621358 | `3a8069500dafd01fe4cdb20291a92967adbe2052f116901b206ea5a0f75f239d` | 5 | 5 | 1 | 6 | 1 | 1 |

结论：现网容器旧 bundle 是旧 dist 产物，**同时缺两块修复**：

1. 缺 silent-length 映射：`turnLength` / `stopReason === "length" -> "max_tokens"`（0 处）；
2. 缺 20261222 per-turn `usage_update` 快路径与 `PI_ACP_USAGE_UPDATE_MODE` 开关（0 处），仍只有旧 `get_session_stats` 路径（1s 超时静默丢弃）。

重建复现：同版本 `pi-acp@0.0.35` + `esbuild@0.28.2`，两次构建结果均为 `3a806950...`（manifest bundle pin 一致）。

## 2. 同步机制落地（补上容器 runtime 盲区）

原有 `deploy/pi-acp-dist-sync.json` 只覆盖 Dockerfile、发布产物、五处 consumer pins；现网另有执行器运行副本 `/work/pi-acp-pkg.cjs`，此前即使五件套全 PASS，该副本仍可能停留在旧 `1477fc85...`。本 lane 将其纳入同一单源 manifest：

- `deploy/pi-acp-dist-sync.json` 新增 `runtime_consumers`：
  - id `work-pi-acp-bundle`，root `runtime`，path `pi-acp-pkg.cjs`，kind `bundle-file`，mode `0755`。
- `scripts/sync_pi_acp_dist.py`：
  - 新增 `check-runtime`：校验 runtime consumer 字节 sha == manifest bundle sha；
  - `check-consumers` 同时校验五件套 + artifacts bundle/sidecar + `runtime_consumers`；
  - `sync` 在完成 bundle 校验后，以原子方式同步 artifacts bundle/sidecar、五处 pins 与 runtime consumer（保持可执行权限），随后全量复查；
  - 新增 `--runtime-root`（默认 `/work`，可用环境变量 `PI_ACP_RUNTIME_ROOT` 覆盖；便于隔离测试，不硬编码写生产路径）；
  - manifest 加载时 fail-closed 校验 `runtime_consumers` 的 id 唯一性、kind、root/path、八进制 mode。
- `internal/artifact/pi_acp_dist_sync_test.go`：`TestPiACPDistSyncManifest` 新增断言 `runtime_consumers` 恰好 1 项且字段固定为 `work-pi-acp-bundle / runtime / pi-acp-pkg.cjs / bundle-file / 0755`。
- `deploy/docker/Dockerfile`：修正注释中残留旧 dist sha `63afc889...` -> 当前 `40ca1cef...`（ARG 与 COPY 门禁原本已是当前 sha，仅注释漂移）。
- `scripts/test_pi_acp_dist_sync.py`：测试夹具纳入 runtime consumer，新增篡改 runtime bundle fail-closed / `check-runtime` 正反例，场景 10 -> 11。

未改 `internal/artifact/agents.json`（此前已 pin `3a806950...`）；未改 patched dist；未新增 DB 表/迁移。

## 3. 涉及面清单（registry / env / 双写 / schema / 冲突面）

| 面 | 核对结果 |
|---|---|
| registry | 新增 manifest 单一 registry 字段 `runtime_consumers`（`deploy/pi-acp-dist-sync.json`）；`internal/artifact/agents.json`、`~/.config/bridge/remote-agents.yaml`、DB registry 均无新增/变更。 |
| env | 无新增必填 env；`--runtime-root` 可用可选 `PI_ACP_RUNTIME_ROOT` 覆盖，默认 `/work`。既有 `PI_ACP_USAGE_UPDATE_MODE` / `PI_ACP_SESSION_STATS_TIMEOUT_MS` 未改。 |
| 双写 | 文件同步双路径：同一份已校验 bundle 字节原子写入 `artifacts_bundle`（`pi-acp-pkg.cjs` + `.sha256`）与 runtime consumer（`/work/pi-acp-pkg.cjs`），随后 `check-consumers` 同时校验两侧；无第二套内容来源、无 DB 双写。 |
| schema | 无 DB schema 变更。仅 JSON manifest 扩展可选 `runtime_consumers` 字段，并由 Python 加载器 + Go manifest guard 双重校验；向后兼容旧 manifest（无该字段时按 0 项处理）。 |
| 冲突面 | 改动文件仅 `deploy/pi-acp-dist-sync.json`、`deploy/docker/Dockerfile`（仅 1 行注释）、`scripts/sync_pi_acp_dist.py`、`scripts/test_pi_acp_dist_sync.py`、`internal/artifact/pi_acp_dist_sync_test.go`、本报告。未改 `/work/bridge`；未改 `internal/artifact/agents.json`、`tests/`、colab-lab 树。潜在冲突点仅 `scripts/sync_pi_acp_dist.py` / manifest（如其他 lane 同时扩展 sync 脚本）。 |

## 4. 冒烟测试（模块 + 命令 + rc，实际执行）

| 模块/路径 | 命令 | 结果 |
|---|---|---|
| 源 dist / manifest 门禁 | `python3 scripts/sync_pi_acp_dist.py check` | rc=0，`dist_sha256=40ca1cef... max_tokens=4 five_pins=5` |
| bundle 可复现构建 | `bash scripts/build-pi-acp-pkg.sh /tmp/lane-pi-acp-dist-sync-20261222/bundle2` | rc=0，输出 `3a806950...`（621358 B），`node --check` 通过 |
| ACP 启动关键路径（production package layout + built bundle） | `python3 scripts/sync_pi_acp_dist.py smoke` | rc=0，两次 `initialize` 均返回 `protocolVersion=1` |
| 同步脚本回归（11 场景） | `python3 scripts/test_pi_acp_dist_sync.py` | rc=0，`PASS test_pi_acp_dist_sync (11 scenarios)` |
| Go manifest guard | `go test ./internal/artifact/... -count=1` | rc=0，`ok github.com/stickland1101/bridge/internal/artifact` |
| 真实 ACP 会话（新 bundle） | `PIACP_BUNDLE=/tmp/lane-pi-acp-dist-sync-20261222/bundle/pi-acp-pkg.cjs python3 tests/test_piacp_usage_update.py` | rc=0，4/4 OK（128k per-turn usage_update / 1M contextWindow / shadow / off） |
| 真实 ACP 会话（旧容器 bundle 对照） | `PIACP_BUNDLE=/work/pi-acp-pkg.cjs python3 tests/test_piacp_usage_update.py` | rc=1，4/4 FAIL（旧版无 `usage_update`、无 shadow/off 行为，复现差异） |
| 既有 retry/settle 回归（新 bundle） | `PIACP_BUNDLE=/tmp/lane-pi-acp-dist-sync-20261222/bundle2/pi-acp-pkg.cjs python3 tests/test_piacp_retry_settled.py` | rc=0，11 tests OK（1 skipped 可选旧 bundle 对照） |
| 隔离端到端 sync 冒烟（临时副本，不碰现网） | `sync --bundle .../bundle2/pi-acp-pkg.cjs --bridge-root ... --colab-root ... --artifacts-root ... --runtime-root ...` | 同步前 `check-consumers` rc=1（全旧 `1477fc85...`）；`sync` rc=0；同步后 `check-consumers` rc=0、`check-runtime` rc=0，runtime 副本 sha=`3a806950...`、mode=755 |
| 现网 runtime 检查（只读） | `python3 scripts/sync_pi_acp_dist.py check-runtime` | rc=1，如实报 `/work/pi-acp-pkg.cjs sha=1477fc85... != bundle=3a806950...`（本 lane 未改现网副本） |
| 现网 consumers 检查（只读） | `python3 scripts/sync_pi_acp_dist.py check-consumers --bridge-root . --colab-root /work/colab-lab --artifacts-root /work/.colab-lab --runtime-root /work` | rc=1：colab 3 个 pin 与 runtime 仍为旧 `1477fc85...`；`/work/.colab-lab` 缺 `pi-acp-pkg.cjs` 与 `.cjs.sha256`（仅有旧名 `pi-acp-pkg.sha256`） |
| 发布通道检查（只读） | `python3 scripts/sync_pi_acp_dist.py check-published` | rc=1：`raw.githubusercontent.com/.../bridge-artifacts/main/pi-acp-pkg.cjs` 与 `.sha256` 仍为旧 `1477fc85...`，缺 `turnLength`/`PI_ACP_USAGE_UPDATE_MODE` |

## 5. 新问题 / 未完成项

1. **远端产物仍旧（阻塞真正全量生效）**：`bridge-artifacts` main 上的 `pi-acp-pkg.cjs` 与 sidecar 仍是旧 `1477fc85...`（`check-published` rc=1），且当前容器无 `bridge-artifacts` / colab-lab 写权限（此前 `git ls-remote` 经 broker 返回 403）。因此本 lane 只落地机制与测试，未执行 `publish --push`，也未批量 repin colab-lab 现网文件。
2. **现网副本仍旧**：`/work/pi-acp-pkg.cjs` 仍为 `1477fc85...`（已由 `check-runtime` 报出）；`internal/artifact/agents.json` 已指向 `3a806950...`，但远端 URL 仍是旧字节，发布前存在 pin 与内容不一致风险。需要具备写权限的发布环境按顺序：发布 bundle+sidecar -> 运行 `sync --require-published`（含 runtime consumer 同步）-> 重启 pi-remote resident / 升级容器。
3. **colab-lab 现网 pin / 目录名漂移**：`artifacts-colab.json`、executor manifest、`modelscope_lease.py` 仍 pin 旧 `1477fc85...`；`/work/.colab-lab` 只有旧 sidecar 名 `pi-acp-pkg.sha256`，缺 manifest 期望的 `pi-acp-pkg.cjs` 与 `pi-acp-pkg.cjs.sha256`。本 lane 未改 colab-lab 共享树，需同步流程或 owner 处理。
4. **PLAN 行 52 原文未在容器内找到**：全盘未找到包含该行号的 PLAN 文件，本 lane 按任务文本与 manifest/报告推断范围执行；若 PLAN 还有额外验收项需由协调方补充。
5. **旧容器版本差异已复现但未做运行时热替换**：真会话对照显示旧 bundle 4/4 FAIL、新 bundle 4/4 OK；本 lane 为避免影响共享环境，仅在 `/tmp` 隔离副本验证 sync 更新，未替换 `/work/pi-acp-pkg.cjs`。

## 6. 结算标记

- marker：`PI-ACP-DIST-SYNC-DONE`
- 分支：`fix/pi-acp-dist-sync-20261222`
- checkpoint head（本报告提交前）：`cc75878413152c185122b5c933a6900dbba925b4`
- 最终 `git ls-remote origin refs/heads/fix/pi-acp-dist-sync-20261222` head 见结算回复（报告提交后重新查询）。
