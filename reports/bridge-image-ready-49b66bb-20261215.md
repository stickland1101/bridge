# bridge 镜像就绪核查：`49b66bb`（BRIDGE-IMAGE-READY-1126）

- 分支：`investigate/bridge-image-ready-49b66bb-20261215`（只推本分支，**不合 beta/main**）
- lane：`bridge-image-ready-1126`｜核查时间：2026-12-15T03:37–03:44Z（UTC）
- 目标：cred-broker/执行端部署前置——只核查 GHCR 三镜像是否已就绪，供 supervisor 决定是否部署。
- 性质：**只读核查**。未部署、未重启容器、未改配置、未触发构建、未读/回显任何凭据值、未删分支或凭据。
- 结论：**NOT-READY**——`bridge-relay` / `bridge-executor` 的 `sha-49b66bb` 已就绪，但 `bridge-control` 的 `sha-49b66bb` 仍为 **HTTP 404**，其 `latest` 仍指向 `sha-2f7a154`；三镜像未全部就绪，supervisor **暂不可部署**。

## 0. Gate0（正面通过）

| 条件 | 实测 | 结果 |
| --- | --- | --- |
| hostname 为租约主机（非 `hcss-ecs-47d5`） | `55a79afdfda1` | PASS |
| `/work` 存在 | `/work`（staged 凭据 `/work/gitcred-stage/.git-credentials`，0600，未读取内容） | PASS |
| staged 凭据可读 bridge main/beta | 核查起止 `git ls-remote https://github.com/stickland1101/bridge` 均退出 0；`main=49b66bb8e39fb04bb943d1bd0ac8d4e7837dc640` | PASS |
| 隔离目录可建 | `/work/bridge-image-ready-1126`（新建，含 clean 克隆） | PASS |
| 临时文件只写 `/tmp/lane-bridge-image-ready-1126/` | Go 缓存/模块缓存/探针输出/canary 日志均在此 | PASS |
| df 余量 ≥ 20G | 100G 可用（overlay `/`） | PASS |

说明：12 位 hex 主机名本身不足以单独证明沙箱；本 lane 按任务书以租约主机正面条件（非 `hcss-ecs-47d5`、`/work`、staged 凭据、隔离目录、df）逐项核对。`/work/bridge` 本身不是 git 仓库（仅 `.pi/mcp.json`），核查在隔离目录完成。

## 1. 远端 head 与隔离克隆

- 隔离克隆：`git clone --filter=blob:none --depth 1 --single-branch --branch main https://github.com/stickland1101/bridge.git /work/bridge-image-ready-1126`，显式单分支 refspec，未 `--no-filter`、未 `--unshallow`、未全量历史比对。
- 核查开始时（03:37Z）与结束前（03:43Z）`main` 均为：
  `49b66bb8e39fb04bb943d1bd0ac8d4e7837dc640`（`Merge branch 'fix/bridge-codex-model-pin-20261215' into beta`）。
- 隔离克隆 HEAD 同为 `49b66bb8e39fb04bb943d1bd0ac8d4e7837dc640`，工作区 clean；本报告分支从该 HEAD 切出。
- 附记：`beta` 在本 lane 期间被外部从 `49b66bb` 推进到 `9cb310473c41b60102b9423924cde16ff4ac36e3`（非本 lane 操作；本 lane 只推本报告分支）。`main` 未前进，因此本次核查目标仍是 `main=49b66bb` 的 `sha-49b66bb` 镜像。

## 2. GHCR 三镜像核查（匿名 pull token + manifest/config 查询）

核查时间：2026-12-15T03:43Z。匿名 token 获取均 200，逐仓查询 `sha-49b66bb` 与 `latest`：

| 镜像 | `sha-49b66bb` | `latest` | `latest` 实际指向 | 创建时间（UTC） |
| --- | --- | --- | --- | --- |
| `ghcr.io/stickland1101/bridge-relay` | **HTTP 200**；index `sha256:876faed771341c2b5f6ab96aad4aac23bd7bce13708149512eab397fce470864`；amd64 `sha256:7a2e88b56cf4d47c7651165dcf61bf785c2bfa85c025b2e8b92153da33e8a823` | HTTP 200，与 `sha-49b66bb` **同 digest**；config 版本标签 `49b66bb` | `49b66bb` | 2026-12-15T03:19:07Z |
| `ghcr.io/stickland1101/bridge-executor` | **HTTP 200**；index `sha256:8b5bb49b218214e4a6faba72363eab23da52823f4b4807da6f51ed71d839bab6`；amd64 `sha256:017dc8854204ab14b9f4fa697ee393816089533f0006b282af8815ec611a8af1` | HTTP 200，与 `sha-49b66bb` **同 digest**；config 版本标签 `49b66bb` | `49b66bb` | 2026-12-15T03:21:03Z |
| `ghcr.io/stickland1101/bridge-control` | **HTTP 404（不存在）** | HTTP 200；index `sha256:f6a0873f69712f07d2f3a84a02a3c0d61d14cca1f1348a4420ccc6e8b56fb96e`；amd64 `sha256:d9c9b946ccbfd747939297002e6fcc2c677bc12a0c2dc00fa9ddfc152405f7d7`；config 版本标签 **`2f7a154`** | **`2f7a154`（旧头）** | 2026-12-15T01:49:35Z |

补充：`sha-2f7a154` 三仓仍为 HTTP 200、config 版本标签 `2f7a154`，与上一报告及控制面旧镜像基线一致。当前 `bridge-control:latest` 仍等同 `sha-2f7a154`，**不能用它冒充 `49b66bb` 部署**。

判定：三镜像就绪条件为 **3/3**；当前仅 **2/3**（relay、executor 就绪，control 404），故镜像未就绪。

## 3. `scripts/cred-canary-gate.sh` 复验

在隔离克隆（`main` `49b66bb`）运行，Go 1.27.5，`TMPDIR`/`GOCACHE`/`GOMODCACHE`/`GOPATH`/`GOTMPDIR` 全部位于 `/tmp/lane-bridge-image-ready-1126/`；未读写真实凭据、未触碰生产开关或运行中 broker。

退出码 `0`，stdout JSONL：

```json
{"event":"canary_check","gate":"cred-canary-gate","check":"capability_on_helper_missing","package":"./internal/credgate","test_regex":"^TestCredCanaryGateCapabilityOnHelperMissing$","result":"PASS","duration_ms":159866}
{"event":"canary_check","gate":"cred-canary-gate","check":"capability_off_staged_release","package":"./internal/credgate","test_regex":"^TestCredCanaryGateCapabilityOffAllowsStaged$","result":"PASS","duration_ms":1499}
{"event":"canary_check","gate":"cred-canary-gate","check":"empty_grants_no_silent_fallback","package":"./cmd/acp-remote","test_regex":"^TestCredCanaryGateEmptyGrants$","result":"PASS","duration_ms":29179}
{"event":"canary_verdict","gate":"cred-canary-gate","result":"PASS","checks":3,"failed":0,"branch":"main","commit":"49b66bb"}
```

结论：**PASS，3/3，failed=0**。

## 4. 部署建议

**当前判定：NOT-READY，暂不部署、不重启控制面容器。**

1. 等待 `main` 推送触发的 CNB/CI 构建补齐 `ghcr.io/stickland1101/bridge-control:sha-49b66bb`，并确认其 HTTP 200、且 `bridge-control:latest` 与 `sha-49b66bb` digest 一致。
2. 部署前复验三仓 `sha-49b66bb` 均 200 且三仓 `latest` 均指向 `49b66bb`（若期间 `main` 前进到新头，改查新头镜像）。在此之前不得拉取仍指向 `2f7a154` 的 `bridge-control:latest` 作为 `49b66bb`。
3. 达到 READY 后，supervisor 重建约束：
   - **必须带 `--env-file`**：使用 `docker compose -f deploy/docker/compose.control.yml --env-file deploy/docker/control.env up -d --build`（仅滚动 relay 时用 `... --env-file deploy/docker/control.env up -d --no-deps relay`）。缺少 `--env-file` 会使 `BRIDGE_CONTROL_IMAGE`/`BRIDGE_VERSION` 回退默认值，relay 可能继续跑旧镜像。
   - **保持 mcp-relay 默认 `BLOCKED_TOOLS`**：不要设置 `CODEG_MCP_RELAY_BLOCKED_TOOLS`；默认封禁 `workspace_bash,workspace_sync,workspace_control_bash`，`lane_notify` 有意不在封禁名单中。
   - **保持 lane_notify 的 workspace override 挂载与二进制路径不变**：`CODEG_MCP_BIN=/home/collin/.local/bin/codeg-mcp-workspace`，保留 `/home/collin/.local/bin/codeg-mcp-workspace:ro` 与 `/home/collin/bridge/deploy/codeg-mcp-workspace.py:ro`；重建前后用 `docker compose ... config` 与 `docker inspect bridge-mcp-relay` 比对。
   - 重建前记录现有容器 image digest（当前控制面容器仍为 `sha-4f78908` 未部署），重建后逐个比对并确认 `bridge version` 为 `49b66bb`；保留 `sha-4f78908` 回滚锚点。
   - 部署仍由 supervisor/人工执行，不属本只读 lane；部署后按既有 runbook 执行单租约 canary 与回测。

## 5. 边界与未做

- 未部署、未重启、未改任何配置、未触发/修改 CI、未推 `main`/`beta`。
- 未读取或回显任何凭据值；未删除 staged 凭据或任何分支。
- 未实际接触控制面宿主容器；当前容器 `sha-4f78908` 为任务基线，本 lane 仅核查镜像仓库就绪度。
- 报告仅提交到本分支 `investigate/bridge-image-ready-49b66bb-20261215`。

BRIDGE-IMAGE-READY-1126-DONE
