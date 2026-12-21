# 执行端安装控制：部署后回测证据（2026-12-14）

- lane：`executor-deploy-backtest-20261214`
- 分支：`fix/executor-deploy-backtest-20261214`（只推报告分支，未合入）
- 基线：`bridge` `beta` @ `31f1eb0`；`colab-lab` `beta` @ `f2c9a49`
- marker：`EXECUTOR-DEPLOY-BACKTEST-20261214-DONE`
- 范围：只读核验。未改 `executor.yaml`、未改生产配置、未重启容器、未部署、未合入。
- 隔离：`/work/executor-backtest-20261214T1455Z-971c32d3/`、`/tmp/lane-executor-backtest/`

## 0. Gate0

| 检查 | 结果 |
| --- | --- |
| `hostname` | `0bc417d8a2aa`（12 位 hex，不能单独证明沙箱，仅记录） |
| 控制面主机 `hcss-ecs-47d5` | 否，未落在控制面主机 ✅ |
| `ls -ld /work` | 存在（`drwxr-xr-x 39 root root`）✅ |
| 沙箱旁证 | Colab runtime 进程（`/datalab/run.sh`、`kernel_manager_proxy`、`jupyter-server`）+ `bridge serve -name colab-e` ✅ |
| `df -BG /work` | overlay 108G，可用 **101G**（≥20G）✅ |

Gate0 通过：租约侧沙箱，未落控制面主机；磁盘充足。

## 1. 隔离与 clone

- clone 命令：`git -c credential.helper='store --file=/work/gitcred-stage/.git-credentials' clone --filter=tree:0 --single-branch --branch beta --no-tags ...`
- 凭据只经 staged helper 引用，**未读取任何凭据值**。
- `bridge`：clone 后 `beta` 已前进到 `3c2e746`（部署后又合了 ACP 镜像支），本次显式 checkout 目标 `31f1eb0e000c16bd72cfb760140e1eb06b1b3ff3`。
- `colab-lab`：`f2c9a496ae7f7ff617a57c082adc0cf38c59b614`。
- 未使用 `--no-filter` / `--unshallow`；未做全量 lazy fetch 比对。

## 2. 部署 sha 现状（补充核验）

| 对象 | 证据 | 结论 |
| --- | --- | --- |
| 本租约执行端 `bridge` 二进制 | `/usr/local/bin/bridge --version` → `bridge 30bf976`；sha256 `9ed8b095…a8d840`；mtime `2026-12-14 12:22Z` | **不是 `31f1eb0`**（`30bf976` 为 2026-12-08 的旧提交） |
| 控制面容器 sha | 本租约无法 `docker ps/inspect` 控制面 | **未验**，需 keeper 在 `hcss-ecs-47d5` 复核 |
| `colab-lab` | 目标 checkout `f2c9a49` | ✅ |

说明：keeper 的 `docker ps` 覆盖控制面容器；本 Colab 执行端是远端 runtime，不在同一 `docker ps` 内。若“全容器”只指控制面，则执行端二进制 `30bf976` 不构成反证，但**执行端侧没有新二进制/新 loader 的部署后证据**；若要求执行端也换新，则此项为 **FAIL**。需要一条部署后新建的租约才能证明。

## 3. ① 本 lane 租约 bootstrap 单元 vs 默认 profile

租约侧落盘证据 `/work/.executor/state.json`（mtime `2026-12-14 12:22:58Z`）：

```json
{
  "profile": "default",
  "default_model": "pi/1.8.0",
  "units": [
    {"kind": "agent", "name": "pi", "version": "1.8.0", "status": "ok"},
    {"kind": "artifact", "name": "pi-acp-pkg", "status": "ok"}
  ]
}
```

`colab-lab@f2c9a49` 的镜像默认 profile：

```json
{"agents":[{"manifest":"agents/pi.json"}],
 "artifacts":[{"manifest":"artifacts/pi-acp-pkg.json"}],
 "default_model":"pi/1.8.0"}
```

- 单元集合与默认 profile **一致**：`pi`（agent）+ `pi-acp-pkg`（artifact），无额外 mcp/skill。
- 本机 `pi --version` = `1.8.0`，`/work/pi-acp-pkg.cjs` 内容 sha256 = `1477fc85…3f549`，与 `f2c9a49` 的 `pi-acp-pkg.json` 声明一致。
- `/work/.executor/executor.yaml` 与 `f2c9a49` 镜像 `executor.yaml` **逐字段相等**（`default` / `agents` / `mcp` / `skills` / `pi-plus` 全同）。

**未验 / 缺口**：

- 租约侧**没有**找到 `__EXECUTOR_UNITS__` 行；`/work/.executor/evidence.json` 也不存在（新 loader 会写该文件并删掉 state 目录里的旧 `executor.yaml`）。
- `state.json` 时间 `12:22:58Z` 早于部署时间（keeper 22:49 CST ≈ 14:49Z），说明本租约是**部署前启动的旧容器**，不能证明 `f2c9a49` 新 loader 的 bootstrap 路径。
- 环境里也没有单元信息；`/tmp/.acp-env/acp-971c32d3.env` 只有 trace/task 等键。

结论：**单元与默认 profile 一致 = PASS（基于租约落盘 state）**；**`__EXECUTOR_UNITS__` 证据行 = 未验**。缺控制面 bootstrap stdout/日志（需 keeper 在 `hcss-ecs-47d5` 查控制面日志），或一条部署后新建租约的 `evidence.json`。

## 4. ② executor 运行时配置目录契约

代码契约（`colab-lab@f2c9a49`）：

| 项 | 代码位置 | 值 |
| --- | --- | --- |
| 配置根 | `harness/config.py:213` | `COLAB_LAB_CONFIG`，默认 `~/.config/colab-lab` |
| 运行时子目录 | `harness/executor_lease.py:130` | `~/.config/colab-lab/executor/` |
| 运行时配置 | `harness/executor_lease.py:140` | `<dir>/executor.yaml` |
| overlay 根 | `harness/executor_lease.py:145` | `<dir>/manifests/` |
| 优先级 | `harness/executor_lease.py:153` | `COLAB_LEASE_EXECUTOR_CONFIG` > `config-dir` > 镜像 `executor.yaml` |

bridge 侧（`bridge@31f1eb0`）：

| 项 | 代码位置 | 值 |
| --- | --- | --- |
| dash flag | `cmd/bridge/dash.go:77` | `-executor-config` |
| env | `internal/dash/executor_install.go:187` | `BRIDGE_EXECUTOR_CONFIG_DIR` |
| 默认挂载目录 | `internal/dash/executor_install.go:31` | `/home/bridge/.config/colab-lab-executor` |

隔离实测（`/tmp` 临时配置根，未碰生产）：

```
runtime-valid    | source= config-dir     | path= .../executor/executor.yaml | profile=default | fallback=False
runtime-invalid  | source= image-fallback | path= .../colab-lab/executor.yaml | profile=default | fallback=True
runtime-deleted  | source= image          | path= .../colab-lab/executor.yaml | profile=default | fallback=False
```

本机证据：

- `$HOME=/tmp`，`/tmp/.config/colab-lab/executor/` **不存在**；`/tmp/.config/colab-lab/` 只有 `audit.jsonl`、`uploads/`。因此本租约解析到 `source=image`，与 `state.json` 的默认单元一致。
- `/work/.executor/executor.yaml` 是旧 loader 落在 state 目录的副本（新 loader 会删除并改写成 `executor.snapshot.json`），内容恰好等于镜像默认。

**部署挂载核验**：

- `bridge@31f1eb0` 的 `deploy/docker/compose.control.yml` 的 `dash` 服务**没有** `/home/collin/.config/colab-lab/executor:/home/bridge/.config/colab-lab-executor` 挂载，也**没有** `BRIDGE_EXECUTOR_CONFIG_DIR`。仓库里该挂载只出现在 `reports/bridge-executor-ui-20261214.md` 的部署命令建议中。
- 因此：**代码契约 PASS**；**仓库 compose 落地 = FAIL/缺口**（若实际部署用 `docker run` 手工命令则不受 compose 影响）；**控制面 `bridge-dash` 实际挂载/env = 未验**，需 keeper 在 `hcss-ecs-47d5` 执行 `docker inspect bridge-dash` 核对。

## 5. ③ 非法配置回退 + 删运行时文件回默认

只读代码路径 + 现有测试（未在生产写非法配置）：

| 验证 | 命令 | 结果 |
| --- | --- | --- |
| colab executor targeted | `pytest tests/test_executor_evidence_persist_20261214.py tests/test_executor_runtime_config_20261214.py tests/test_executor_loader_phase1_20261212.py tests/test_executor_units_phase5_20261212.py tests/test_executor_yaml_packaging_20261212.py tests/test_foresight_mcp_executor_20261214.py tests/test_rotation_executor_events.py tests/test_bridge_executor.py -q` | **123 passed**，29.61s |
| bridge executor 包 | `go test ./internal/executor/... ./internal/executorlink/... -count=1` | ok / ok |
| bridge dash executor | `go test ./internal/dash -run 'Executor\|PageHasExecutor' -count=1` | ok |
| bridge cmd executor | `go test ./cmd/bridge -run 'Executor' -count=1` | ok（11 个 Test 全 PASS） |

覆盖点（测试名即语义）：

- `test_unparsable_runtime_config_falls_back`
- `test_missing_profile_reference_falls_back`
- `test_secret_field_in_runtime_config_rejected_and_falls_back`
- `test_secret_field_in_overlay_manifest_rejected_and_overlay_disabled`
- `test_no_runtime_file_matches_image_bundle`
- `test_edit_takes_effect_on_next_bootstrap_without_restart`（含删除运行时文件后回到镜像默认）

隔离 demo 也复现了：解析失败 → `image-fallback` + `fallback.reason=ConfigError: executor 配置缺少 profiles` + overlay 关闭；删除文件 → `source=image`，无 fallback。

结论：**PASS**。

## 6. ④ skill/mcp URL 导入实跑证据

仓库内已有实跑证据（`bridge@31f1eb0`，非本轮重跑）：

- 报告：`docs/executor-import-verify-20261214.md`，marker `EXECUTOR-IMPORT-VERIFY-DONE`
- 证据目录：`docs/executor-import-verify-20261214-evidence/`
  - `03_import_skill.json`：真实 `https://raw.githubusercontent.com/anthropics/skills/main/skills/pdf/SKILL.md` → 200，落盘 sha256 `d1c7caf5…b4ee`，逐字节一致
  - `04_import_mcp.json`：真实 `https://raw.githubusercontent.com/microsoft/playwright-mcp/main/server.json` → 200，落盘语义一致
  - `14_final_state.json`：终态文件清单、权限、sha256
  - 负例：secret 字段、回环/私网/userinfo、重名、首次未保存 409

- 本轮受“只读、不改配置”约束，**未重新发起导入**；上述为部署前已完成的真实 URL 实跑，可引用。
- “4906”未能在本机/仓库定位到独立记录（codeg session 4906 查询返回 broker 不可用）；以仓库内 `EXECUTOR-IMPORT-VERIFY-DONE` 证据为准。

结论：**PASS（引用既有实跑证据）**；若要求“部署后在本机重跑”，则 **未验**（本轮明确不写配置）。

## 7. 逐项结论

| 项 | 结论 | 证据 / 缺口 |
| --- | --- | --- |
| Gate0 | **PASS** | 非控制面主机、`/work` 存在、可用 101G |
| ①a 单元 vs 默认 profile | **PASS** | `state.json`：`default` + `pi 1.8.0` + `pi-acp-pkg`；与 `f2c9a49` 默认一致 |
| ①b `__EXECUTOR_UNITS__` 行 | **未验** | 租约侧无该行、无 `evidence.json`；state 时间早于部署；需控制面 bootstrap 日志或新租约 |
| ②a 代码契约 | **PASS** | `~/.config/colab-lab/executor/executor.yaml` + `manifests/`，优先级/默认目录与 bridge dash flag/env 对齐 |
| ②b 仓库 compose 挂载 | **FAIL / 缺口** | `compose.control.yml@31f1eb0` 未挂 `colab-lab-executor`、未设 env；仅报告里有手工命令 |
| ②c 控制面实际挂载 | **未验** | 需 keeper 在 `hcss-ecs-47d5` `docker inspect bridge-dash` |
| ③ 非法回退 / 删除回默认 | **PASS** | 123 pytest + 4 组 go test 全绿；隔离 demo 复现 image-fallback / image |
| ④ skill/mcp URL 导入实跑 | **PASS（引用）** | `docs/executor-import-verify-20261214.md` + evidence；本轮未重跑 |
| 部署 sha（执行端 binary） | **FAIL / 偏离** | 本租约 `bridge 30bf976`，非 `31f1eb0`；旧容器、部署前启动 |
| 部署 sha（控制面容器） | **未验** | 本租约无控制面 docker 权限；需 keeper |

## 8. 需要谁补什么

1. **keeper / 控制面（hcss-ecs-47d5）**：`docker inspect bridge-dash` 核对 `BRIDGE_EXECUTOR_CONFIG_DIR` 与 `/home/collin/.config/colab-lab/executor → /home/bridge/.config/colab-lab-executor` 挂载；各控制面容器 `bridge --version` / 镜像 sha 核对 `31f1eb0`。
2. **控制面日志**：本 lane 租约 bootstrap 的 `__EXECUTOR_UNITS__` 行；或新建一条部署后租约，读 `/work/.executor/evidence.json`（应含 `config_path` / `config_source` / `units` / `ts`）。
3. **部署后新租约**：确认执行端 loader 为 `f2c9a49`（有 `evidence.json`、`executor.snapshot.json`、不再有 state 目录 `executor.yaml`），并确认执行端 bridge 二进制版本。
4. **若要求部署后 UI 导入重跑**：需允许在隔离目录写运行时配置的 lane（本轮按约束未写）。

## 9. Marker

`EXECUTOR-DEPLOY-BACKTEST-20261214-DONE`
