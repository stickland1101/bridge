# pi-acp dist 同步残留核查（2026-12-20）

- 分支：`fix/pi-acp-dist-pin-20261220`
- 基线：`beta a560ccf5c390724e9f40a2e642711389aedfffec`（2026-12-20T10:09:18Z）
- 隔离目录：`/work/bridge-piacp1818`；会话临时目录：`/tmp/lane-piacp1818/`
- 标记：`PI-ACP-DIST-PIN-DONE`
- 范围：**只读调查 + 报告**。未改代码、未部署、未重启、未动生产 pin，只推本分支。

## Gate0

- `hostname` = `39f07d766136`：12 位 hex，**不是** `hcss-ecs-47d5`；按 gate 要求，12 位 hex 本身不算沙箱证明。
- 正面核：`/work` 存在；`/work/bridge` 是 git 仓（`main 426434b`）；broker `insteadOf` rewrite 已存在（`https://github.com/` → `https://code.stickland.top/v1/cred/v1/git/git/github/`）；隔离 clone 经 broker 成功（未匿名克隆私仓）。
- 磁盘：`overlay 108G, avail 101G`（≥20G，可做本次只读核查）。
- 结论：**非 BLOCKED**，继续只读核查。

### 环境事件（会话迁移）

本 lane 中途网关错误/会话迁移（快照时间 `2026-12-20T10:35:50Z`），`/work/bridge-piacp1818` 与 beta worktree 被重置，`/tmp/lane-piacp1818/beta-wt` 仅剩 `.bridge-preserve`。按“以磁盘现状为准”重建隔离 clone 并重抓 beta，后续命令输出均落盘 `/tmp/lane-piacp1818/probes.txt`。

## 假设表

| # | 假设 | 依据 | 若不成立的影響 |
|---|---|---|---|
| 1 | `PLAN§1` 即任务摘要：beta 含 dist、BRIDGE_LANE 注入冒烟 rc0、缺五件套 pin、线上 bundle 旧待 publish | 任务原文；磁盘上未找到名为 PLAN 的相关文件（`/work`、`/tmp` 仅找到 colab 的无关 PLAN） | 核查范围可能偏差；本报告已分别覆盖 dist、BRIDGE_LANE、运行五件套、bundle/publish |
| 2 | “五件套”= `bridge_image`、`acp_remote`、`lease_bin`、`local_bin`、`colab_harness` | beta `reports/deploy-manifest-fivepiece-20261219.md` | 若是另一组五件套，需按该定义重核 |
| 3 | “线上 bundle”= `https://raw.githubusercontent.com/stickland1101/bridge-artifacts/main/pi-acp-pkg.cjs`，并与 `/work/pi-acp-pkg.cjs` 同字节 | 实测 URL 200、615756 B、sha256 `1477fc…`，与本地文件一致 | 若线上另有 CDN/缓存，需重取 |
| 4 | beta 是移动目标；本报告结论只对 `a560ccf5` 成立 | 本 lane 内 beta 从 `85afde47` 前进到 `a560ccf5` | 合并/复查前必须重新 pin commit |
| 5 | publish 目标是 `bridge-artifacts` main | `deploy/pi-acp-dist-sync.json` 的 `publish` 字段 | 若目标变更，publish 步骤需重写 |

## 1. beta 头是否含 dist

在 `a560ccf5` 上：

```text
$ git show origin/beta:deploy/docker/pi-acp-mcp-patched-dist.js | wc -c
122159
$ ... | sha256sum
63afc889e56889e5b3f7a2f39410e7a65e61f3578ddf90e68cde452106fc1a06  -
```

- `deploy/docker/pi-acp-mcp-patched-dist.js` **存在**，sha256 与 `deploy/pi-acp-dist-sync.json` 的 `dist.sha256 = 63afc889…fc1a06` 一致。
- manifest 声明 `pi_acp_version = 0.0.35`，但 dist 字节中 `0.0.35` 命中数为 **0**：版本只是 manifest 声明，**不能从 dist 字节独立验证（UNKNOWN）**。
- 标记计数（dist）：`mcp.json=1`、`--approve=1`、`turnLength=5`、`max_tokens=4`，满足 manifest 的 markers 与 `min_max_tokens=4`。
- beta 与 main 的 dist/manifest 文件当前**完全相同**（`git diff --quiet origin/main origin/beta -- <files>` → rc=0）。

## 2. BRIDGE_LANE 注入

- dist 中字面量 `BRIDGE_LANE` 命中数 = **0**；dist 只负责把 MCP server 的 `env` 合并写入 `.pi/mcp.json`（`mcpConfigPath` / `writeProjectMcpConfig`），不注入 lane。
- 注入实现在 `cmd/acp-remote`：`main.go` 4 处（默认 `-env` 白名单含 `BRIDGE_LANE`、`cfg.lane = os.Getenv("BRIDGE_LANE")` 等）；`main_split_test.go` 的 `TestLaneAndEstDeclarationProductionInjection` 覆盖“派发侧进程 env 注入 → 白名单 → cfg.lane/estMB → collectAcpEnv”。
- 真执行（GOPROXY=off，依赖已缓存）：

```text
$ go test ./cmd/acp-remote -run '^TestLaneAndEstDeclarationProductionInjection$' -count=1
ok  	github.com/stickland1101/bridge/cmd/acp-remote	0.094s
go_test_rc=0
```

结论：**BRIDGE_LANE 注入有代码与测试证据，rc0**；但注入点在 acp-remote，不在 dist。

## 3. 五件套运行 pin（version + sha256 可核范围）

定义来源：beta `reports/deploy-manifest-fivepiece-20261219.md`。探针环境：`HOME=/tmp`，无容器运行时。

| 组件 | 期望 pin 来源 | 本机 probe（原文摘要） | version | sha256 | 结论 |
|---|---|---|---|---|---|
| `bridge_image` | 容器 image ref/ID 或发布台账 | `docker_bin=absent`、`podman_bin=absent`；`BRIDGE_IMAGE_REF=unset`、`CONTROL_IMAGE=unset` | UNKNOWN | UNKNOWN | **UNKNOWN**（无运行时，无法 inspect） |
| `acp_remote` | codeg 缓存 `~/.local/share/codeg/acp-binaries/pi-remote` 或 `BRIDGE_ACP_REMOTE_BIN` | `/tmp/.local/share/codeg/acp-binaries/pi-remote` No such file；`BRIDGE_ACP_REMOTE_BIN=unset`、`CODEG_ACP_BINARIES=unset` | UNKNOWN | UNKNOWN | **UNKNOWN**（缓存不在此容器） |
| `lease_bin` | `/data/lease/bin/bridge` 或租约卷环境 | `/data/lease/bin/bridge`、`/data/lease` 均 No such file；`BRIDGE_LEASE_BIN=unset`、`BRIDGE_LEASE_VOLUME=unset` | UNKNOWN | UNKNOWN | **UNKNOWN**（未挂租约卷） |
| `local_bin` | 服务账号 `~/.local/bin/bridge` | `/tmp/.local/bin/bridge` No such file；`BRIDGE_LOCAL_BIN=unset`。旁证：`/usr/local/bin/bridge` 存在，`bridge 4c29f40`（rc=0），sha256 `141b2fd0…12420` | pin 路径 UNKNOWN；旁证 binary `4c29f40` | pin 路径 UNKNOWN；旁证 `141b2fd0…` | **UNKNOWN**（旁证不是 pin 路径的 PASS） |
| `colab_harness` | `/work/colab-lab/harness` 目录 pin | 目录存在；`VERSION`/`version`/`harness.version` 均 No such file；`COLAB_HARNESS_PATH=unset` | **UNKNOWN**（无 sidecar） | 按 beta `probe.go:hashDir` 算法复算（107 files）= `ee2d5e4427ea5ab9c2964df382322390ec21d30b5719028131aa738937a6c619` | **UNKNOWN**（sha 可算但无权威 version；且与 2026-12-19 报告的 `eb09081d…5a970f` 不一致） |

补充：`/work/.executor/units/pi-acp-pkg.sha256 = a353fd72…` 是 executor unit 描述符 digest，不是 bundle sha，不能当第二份 pin（与 2026-12-18 报告一致）。

## 4. pi-acp 五处 consumer pin（与“运行五件套”不同）

manifest 期望 bundle `58ab67b0812c0a5e4e168844d7dfb0316ece837ec7a36bf33e4edc06b6068153`，实测全部仍是旧 `1477fc…`：

```text
$ python3 scripts/sync_pi_acp_dist.py check-consumers --bridge-root . --colab-root /work/colab-lab --artifacts-root /work/.colab-lab
PASS source: dist_sha256=63afc889… max_tokens=4 five_pins=5
FAIL bridge-agents: internal/artifact/agents.json sha=1477fc… != bundle=58ab67b…
FAIL colab-artifacts: /work/colab-lab/harness/artifacts-colab.json sha=1477fc… != bundle=58ab67b…
FAIL colab-executor-manifest: …/executor/manifests/artifacts/pi-acp-pkg.json sha=1477fc… != bundle=58ab67b…   (顶层/health_check/artifact 共 3 条)
FAIL colab-modelscope: /work/colab-lab/harness/modelscope_lease.py sha=1477fc… != bundle=58ab67b…
FAIL artifacts-sidecar: missing /work/.colab-lab/pi-acp-pkg.cjs.sha256
FAIL artifacts bundle missing: /work/.colab-lab/pi-acp-pkg.cjs
consumers_rc=1
```

注意：`/work/.colab-lab/pi-acp-pkg.sha256`（无 `.cjs`）内容也是 `1477fc…`；该目录是否就是 artifacts root 尚未证明（UNKNOWN），故 sidecar 缺失项按原文记录，不判 PASS。

## 5. 线上 bundle 与 beta dist 差异

两者是不同层（dist 是源 JS，bundle 是 esbuild 产物），但可由标记判断 bundle 不可能来自当前 dist：

| 指标 | beta dist (`a560ccf5`) | 线上 bundle |
|---|---|---|
| bytes | 122159 | 615756 |
| sha256 | `63afc889…fc1a06` | `1477fc85…c3f549` |
| `turnLength` | 5 | **0** |
| `max_tokens` | 4 | **2** |
| `mcp.json` | 1 | 1 |
| `--approve` | 1 | 1 |

- 线上 URL 实测：`curl` → `curl_http=200 size=615756`，落盘 sha256 = `1477fc…`（与 `/work/pi-acp-pkg.cjs` 一致）。
- 权威校验：

```text
$ python3 scripts/sync_pi_acp_dist.py check-published
FAIL published bundle stale: expected=58ab67b0812c0a5e4e168844d7dfb0316ece837ec7a36bf33e4edc06b6068153 actual=1477fc8511ebbb9c8f2277b2ba2d49f8b7b0d370392edf99383676e5e4c3f549 source=https://raw.githubusercontent.com/stickland1101/bridge-artifacts/main/pi-acp-pkg.cjs
FAIL published sidecar stale: expected=58ab67b… actual=1477fc… source=…/pi-acp-pkg.cjs.sha256
FAIL published bundle missing markers ['turnLength'] source=…/pi-acp-pkg.cjs
check_published_rc=1
```

- `58ab67b…`（613815 B，见 2026-12-18 报告）本 lane **未重建**，可复现性 **UNKNOWN**；只读核查不重跑构建。

## 6. publish 缺什么

- **写权限**：经 broker 读 `bridge-artifacts` 即 403：

```text
$ git ls-remote https://github.com/stickland1101/bridge-artifacts.git
fatal: unable to access 'https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge-artifacts.git/': The requested URL returned error: 403
ls_remote_rc=128
```

- 读路径可用（raw URL 200），所以 publish 后**可以**在线校验。
- 本机未找到 `bridge-artifacts` checkout（`find /work /tmp -maxdepth 4 -type d -name 'bridge-artifacts*'` 为空）。
- 因此 publish 缺：① 有 `bridge-artifacts` main 推送权限的凭据/执行者；② 把 `58ab67b…` bundle + sidecar 推到 main；③ `check-published` 转 rc0；④ 之后才能 `sync` 五处 consumer pin。
- 即使 consumer pin 全部同步，运行五件套（容器/缓存/租约卷/local bin/colab harness）仍需各自 owner 提供可核 artifact，属另一条线。

## 冒烟 / probe 证据（真执行）

| 命令 | 原文结果 | rc |
|---|---|---|
| `/usr/local/bin/bridge --version` | `bridge 4c29f40` | 0 |
| `python3 scripts/sync_pi_acp_dist.py check` | `PASS source: dist_sha256=63afc889… max_tokens=4 five_pins=5` | 0 |
| `go test ./cmd/acp-remote -run '^TestLaneAndEstDeclarationProductionInjection$'` | `ok github.com/stickland1101/bridge/cmd/acp-remote 0.094s` | 0 |
| `python3 scripts/sync_pi_acp_dist.py check-published` | `FAIL published bundle stale: expected=58ab67b… actual=1477fc…` | 1 |
| `python3 scripts/sync_pi_acp_dist.py check-consumers …` | 五处 `FAIL … != bundle=58ab67b…` | 1 |
| `git ls-remote …/bridge-artifacts.git` | `The requested URL returned error: 403` | 128 |
| `curl …/bridge-artifacts/main/pi-acp-pkg.cjs` | `curl_http=200 size=615756`，sha `1477fc…` | 0 |

本 lane 为纯调查，无代码冒烟；以上为版本/门禁/访问探活证据。完整原始输出：`/tmp/lane-piacp1818/probes.txt`、`/tmp/lane-piacp1818/gotest2.log`。

## UNKNOWN 逐条（不当作 PASS）

1. dist 字节内嵌的 pi-acp 版本（manifest 声明 0.0.35，dist 无该字符串）。
2. manifest bundle `58ab67b…` 在本机的可复现性（未重建）。
3. `bridge_image` 的 tag/ID 与 sha256（无容器运行时）。
4. `acp_remote` 缓存二进制的 version/sha256（本容器无缓存）。
5. `lease_bin` 的 version/sha256（无租约卷）。
6. `~/.local/bin/bridge` 的 version/sha256（路径不存在；`/usr/local/bin/bridge` 只是旁证）。
7. `colab_harness` 的权威 version；目录 sha 与旧报告不一致，需发布 owner 的 sidecar。
8. beta 头是否仍是 `a560ccf5`（移动目标）。
9. `/work/.colab-lab` 是否为 artifacts sidecar 的正式根（文件名 `pi-acp-pkg.sha256` vs manifest 期望 `pi-acp-pkg.cjs.sha256`）。
10. publish 后的运行态验证（本 lane 无写权限，无法 publish）。

## 下一步可执行项

1. 由有 `bridge-artifacts` 写权限的 owner：
   ```bash
   git clone https://github.com/stickland1101/bridge-artifacts.git /tmp/bridge-artifacts-publish
   cd <bridge-checkout-with-beta>
   python3 scripts/sync_pi_acp_dist.py publish --artifacts-root /tmp/bridge-artifacts-publish --push --remote origin --branch main
   python3 scripts/sync_pi_acp_dist.py check-published   # 必须 rc=0
   ```
2. publish rc0 后再同步五处 pin：
   ```bash
   python3 scripts/sync_pi_acp_dist.py sync \
     --bridge-root <bridge> --colab-root <colab-lab> --artifacts-root <bridge-artifacts> \
     --require-published
   ```
3. 五件套 owner 提供：容器 image ref+ID、`acp_remote` 缓存路径+version+sha256、租约卷挂载+artifact、服务账号 `~/.local/bin/bridge`、`colab_harness` 的 VERSION sidecar；再用 `--pin-file` 跑 `deploy-manifest precheck`。
4. 合并/复查前重新 `git fetch origin beta && git rev-parse origin/beta`，并复核 dist sha 仍为 `63afc889…`。

## 新问题

1. **会话迁移重置隔离工作区**：网关错误后 `/work/bridge-piacp1818` 丢失、beta worktree 只剩 `.bridge-preserve`；已重建，但说明长任务需要落盘证据（本 lane 已改为 `probes.txt`）。
2. **`bridge-artifacts` git 403**：publish 被写权限阻塞（读 URL 正常）。
3. **beta 头在 lane 内移动**：`85afde47` → `a560ccf5`，任何结论都必须绑定 commit。
4. **colab harness 目录 sha 漂移**：本次 `ee2d5e44…`，2026-12-19 报告 `eb09081d…`；`colab-lab` HEAD=`3442365`（2026-12-20T04:25:52Z）。无 VERSION sidecar 时不能把目录 sha 当 release pin。
5. **artifacts sidecar 命名不一致**：`/work/.colab-lab/pi-acp-pkg.sha256` 与 manifest 期望的 `pi-acp-pkg.cjs.sha256` 不同名，需确认 artifacts root。
6. **线上 bundle 仍旧**：`1477fc…` ≠ manifest `58ab67b…`，`check-published` rc=1；`turnLength` 缺失会使 `stopReason=length` 退化为 `end_turn`。

PI-ACP-DIST-PIN-DONE
