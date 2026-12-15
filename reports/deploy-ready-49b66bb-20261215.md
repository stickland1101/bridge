# BRIDGE-DEPLOY-READY-49B66BB-DONE

分支：`investigate/bridge-deploy-ready-49b66bb-20261215`（从 `beta` `49b66bb` 切出，只推本分支，**不合入 beta/main**）
lane：`bridge-deploy-ready-1046b`｜核查时间：2026-12-15T03:02–03:18Z（UTC）
结论：**READY**（核查时点 `beta` `49b66bb` 可提升到 `main`；提升后由 CNB 构建镜像，待 `sha-49b66bb` 三镜像可拉取后再由 supervisor 部署）
时点说明：本 lane 开始时 `main=2f7a154`；03:19Z 复查发现 `main` 已被**外部**推进到 `49b66bb`（非本 lane 操作，本 lane 未合入任何分支）。详见 §8 附记。
性质：只读核查。未合入、未部署、未重启容器、未读取/修改/删除任何凭据值；**不是 cutover 记录**。

## 0. Gate0（正面通过）

| 条件 | 实测 | 结果 |
| --- | --- | --- |
| hostname 为租约主机（非 `hcss-ecs-47d5`） | `55a79afdfda1` | PASS |
| `/work` 存在 | `/work`（含 staged creds `/work/gitcred-stage/.git-credentials`，0600） | PASS |
| staged 凭据可读远端 | 核查开始时 `git ls-remote https://github.com/stickland1101/bridge`：`main=2f7a15475d8279a64f2ae88a2cd78a570f1939cd`，`beta=49b66bb8e39fb04bb943d1bd0ac8d4e7837dc640`（03:19Z main 已变为 49b66bb，见 §8） | PASS |
| 隔离目录可建 | `/work/bridge-deploy-ready-1046b`（新建；内含 `src` clean 克隆） | PASS |
| 临时文件只写 `/tmp/lane-bridge-deploy-ready-1046b/` | Go 工具链、GOCACHE/GOMODCACHE、日志均在此 | PASS |
| df 余量 ≥ 20G | 102G 可用（overlay `/`） | PASS |

说明：`/work/bridge` 本身不是 git 仓库（只有 `.pi/mcp.json`）；核查在隔离目录完成。
因测试 unix socket 路径长度限制，canary 复跑时曾临时建 `/tmp/b1046b -> /tmp/lane-bridge-deploy-ready-1046b`
符号链接作为短 `TMPDIR`；所有测试文件物理路径仍在 `/tmp/lane-bridge-deploy-ready-1046b/` 下，链接已删除。
未触碰 staged 凭据文件内容，未删除 staged 凭据。

## 1. ① beta 相对 main（核查开始时的 main=`2f7a154`）的提交

祖先关系：`origin/main`（`2f7a154`）是 `origin/beta`（`49b66bb`）的祖先；
`git rev-list --left-right --count origin/main...origin/beta` = `0 6`（main 无独有提交，beta 领先 6 个提交）。

| 提交 | 全 SHA | 主题 |
| --- | --- | --- |
| `3b601c2` | `3b601c23ba6bb55a8affa5b952d3c19d13d3f27f` | test(cred): add executable canary gate for cutover anti-recurrence |
| `6c54db7` | `6c54db7621ad4d06aa83c3e2a269ea37bd863058` | relay: 空载转发快速拒绝并聚合 FENCE/STREAM-DROP 噪音（#48） |
| `c457989` | `c4579895192b3e352d82ee4effef6db40b8426a0` | Merge 'fix/cred-canary-gate-20261215' into beta |
| `ea1df3d` | `ea1df3d65bb0c64b98550748ede121a32b0e74fc` | Merge 'fix/relay-fence-noise-20261215' into beta（BRIDGE-BATCH-MERGE-1026） |
| `de55eca` | `de55ecabe8535128bacb7e1efa9ac6987e6d4cf3` | codex: make model default env-configurable |
| `49b66bb` | `49b66bb8e39fb04bb943d1bd0ac8d4e7837dc640` | Merge 'fix/bridge-codex-model-pin-20261215' into beta（HEAD） |

`git diff --stat main..beta`：12 个文件，+883 / -37。
新增/修改要点：
- 新增 `scripts/cred-canary-gate.sh`（100 行，mode 100755，blob `79454b0919296c3bff38d6d2e65b3c0c849effeb`，sha256 `e4973d48166688eab7da8d8616262446c612b2752adab63664c49896b61e8afd`）。
- 新增回归测试：`internal/credgate/canary_gate_test.go`、`cmd/acp-remote/cred_canary_empty_grants_test.go`、`internal/relay/relay_fence_noise_test.go`，以及报告 `reports/relay-fence-noise-20261215.md`。
- 修改：`internal/agents/{config.go,config_test.go,driver_codex.go}`、`internal/config/{config.go,config_test.go}`、`internal/relay/{fencing.go,relay.go}`。
- 不包含 dash/enroll 等 `2f7a154` 基线之外的新迁移；`2f7a154` 已有改动均保留。

## 2. ② `scripts/cred-canary-gate.sh` 存在性与用法

脚本存在且可执行；在仓库根目录或任意目录运行：

```bash
CRED_CANARY_GO=/path/to/go \
TMPDIR=/tmp/cg GOCACHE=... GOMODCACHE=... \
./scripts/cred-canary-gate.sh
```

- 可选环境：`TMPDIR`（临时/缓存根）、`GOCACHE`、`GOMODCACHE`、`CRED_CANARY_GO`（默认 `go`，回退 `/usr/local/go/bin/go` 与 `/tmp/lane-cred-canary-gate-0946/go/bin/go`）。
- 退出码：`0` 全部 PASS，`1` 任一 FAIL，`2` setup error；stdout 为 JSONL（逐项 `canary_check` + 最终 `canary_verdict`），测试输出只走 stderr。
- 脚本只跑进程内测试 broker，不读/写真实凭据、不改生产 capability 开关、不碰运行中的 broker。
- 三个检查：`capability_on_helper_missing`（`./internal/credgate`）、`capability_off_staged_release`（`./internal/credgate`）、`empty_grants_no_silent_fallback`（`./cmd/acp-remote`）。

本 lane 实测（Go 1.27.1；`go.mod` 要求 `go 1.27`）：

- 第一次运行（`TMPDIR=/tmp/lane-bridge-deploy-ready-1046b/tmp`）**FAIL**：`empty_grants_no_silent_fallback` 中 unix socket 路径超过 Linux 108 字节上限，`bind: invalid argument`（环境路径问题，非代码失败）。
- 第二次运行（短 `TMPDIR` 别名）**PASS**：
  ```
  {"event":"canary_verdict","gate":"cred-canary-gate","result":"PASS","checks":3,"failed":0,"branch":"beta","commit":"49b66bb"}
  ```
  三项分别 PASS（`capability_on_helper_missing`、`capability_off_staged_release`、`empty_grants_no_silent_fallback`）。
- 复跑注意：`TMPDIR` 必须是足够短的真实路径（如 `/tmp/cg`）；仅用符号链接缩短虽可让 socket 检查通过，但会让 `internal/credtools` 的 `EvalSymlinks` 断言与测试期望路径不一致（见 §3）。

## 3. ③ 相关包测试复跑

环境：Go 1.27.1；`GOCACHE/GOMODCACHE/GOPATH/TMPDIR` 全在 `/tmp/lane-bridge-deploy-ready-1046b/` 下。

```bash
go test -count=1 ./internal/agents ./internal/config ./internal/credgate \
  ./internal/relay ./internal/credbroker ./internal/credtools ./cmd/acp-remote
```

| 包 | 结果 | 说明 |
| --- | --- | --- |
| `internal/agents` | **ok** | codex 默认模型/`BRIDGE_CODEX_MODEL`/非法值 fail-closed |
| `internal/config` | **ok** | 默认值、覆盖、非法模型 id 校验 |
| `internal/credgate` | **ok** | capability on/off、空载荷、staged 放行、审计无值 |
| `internal/relay` | **ok** | 空载快速 503、FENCE/STREAM-DROP 聚合、真 stale 仍拒绝 |
| `internal/credbroker` | **ok** | 25.252s |
| `cmd/acp-remote` | **ok** | 80.243s；含 `TestCredCanaryGateEmptyGrants` |
| `internal/credtools` | **ok**（重跑） | 首次在符号链接 `TMPDIR` 下 `TestSelfInstallGatingAndFallback` 失败：`EvalSymlinks` 把 shim 中 bridge 路径解析为真实路径，而测试期望符号链接路径；改用真实 `TMPDIR=/tmp/lane-bridge-deploy-ready-1046b/tmp` 重跑 `ok 0.100s` — 环境产物，非 beta 回归 |

补充：
- `go build ./...`：**exit 0**（全仓可编译）。
- 部署静态契约测试：`python3 deploy/test_dockerfile_control_cred_image.py`（8 tests OK）、`python3 deploy/test_cred_ingress_config.py`（5 tests OK）、`python3 deploy/test_gitcred_guard.py`（全部 PASS）。
- 未跑全量 `./...`：已知 `internal/archive`/`internal/client` 等存在同类长 TMPDIR unix socket 限制，与本 beta 改动无关；本 lane 只对部署相关包背书。

## 4. ④ GHCR 镜像现状（如实记录：`sha-49b66bb` 尚不存在）

核查时间 2026-12-15T03:15Z，匿名 token 逐仓 HEAD/GET manifest：

| 镜像 | `sha-49b66bb` | `sha-2f7a154`（当前 main） | `latest` | `sha-4f78908`（回滚锚点） |
| --- | --- | --- | --- | --- |
| `bridge-relay` | **HTTP 404（不存在）** | 200 / index `sha256:8756e65b12b9a41cb5a491e9bc2f24f0fb7d0b791ad3135972b882fa640c2f5d` / amd64 `sha256:27e6185d6318805af6ae1978f5d907be336568695c4e2d2ce9008126e23955d8` | 200，与 `sha-2f7a154` 同 digest；config 版本标签 `2f7a154` | 200 / index `sha256:39cb7e33fa708c61f2ccbd35eea6eea571530a338c75c50d6397018d0869da7e` / amd64 `sha256:8d50a5de9821853aa772e58ac80aa7a98c36664eab126fc9761eedc1820d1907` |
| `bridge-executor` | **HTTP 404（不存在）** | 200 / index `sha256:8d2923154eccb3cba5c013abd2d7c6d469052d5f0cd3ba3031cdefd33e864cfb` / amd64 `sha256:34c8cd05786db5ae380453d17dea5f4b49f9588a2f77914641ea235932d32fa1` | 200，与 `sha-2f7a154` 同 digest；config 版本标签 `2f7a154` | 200 / index `sha256:6b6a7e700e457a50525d5bf7cc81e0916b6986c7b1542f827aae3192d99365a7` / amd64 `sha256:47e0507cedf67ea955b2d14daa6c434fcc636f3903cf71b8c4af46208f4d8759` |
| `bridge-control` | **HTTP 404（不存在）** | 200 / index `sha256:f6a0873f69712f07d2f3a84a02a3c0d61d14cca1f1348a4420ccc6e8b56fb96e` / amd64 `sha256:d9c9b946ccbfd747939297002e6fcc2c677bc12a0c2dc00fa9ddfc152405f7d7` | 200，与 `sha-2f7a154` 同 digest；config 版本标签 `2f7a154` | 200 / index `sha256:497f98a08097bf269c6c4837fa413646edffcea1a18c52e7a5b94ce5aba2fa3a` / amd64 `sha256:71862688fbc78b549aea415389000c5881fbc48ba33781023fe9e1c40964cd98` |

结论与规则：
- `sha-49b66bb` 三镜像均 **404 属预期**：`.cnb.yml`（以及 `.github/workflows/docker.yml`）只在 push 到 `main`（或 `v*` tag）时构建并推送 `relay/executor/control`，标签为 `latest` 与 `sha-<7位短SHA>`；beta 分支推送不产生镜像。
- 因此**提升后必须等待 CNB main 流水线成功**，确认三仓 `sha-49b66bb` 可拉取且 `latest` 指向同一 digest 后再部署；在那之前不能直接拉仍指向 `2f7a154` 的 `latest` 充当 `49b66bb`。
- `sha-4f78908` 三仓仍在，可作回滚锚点。

## 5. 单租约 canary A–E 前置与「关 capability 放行 spawn 门」验证步骤

说明：仓库内没有独立命名为「canary A–E」的文档；以下把既有
`docs/cred-broker-control-image-20261214.md` §7/§8、`docs/cred-dispatch-lane-env-20261214.md` §4
以及上一版 `2f7a154` deploy-ready 清单，映射成单一租约的 A–E，避免口径漂移。**以下均未在本只读 lane 执行，部署后由主会话按序做。**

### A. 部署/单租约前置
1. `main` 已推进到 `49b66bb`，CNB 流水线完成；`ghcr.io/stickland1101/bridge-{relay,executor,control}:sha-49b66bb` 均 200，且 `latest` 与 `sha-49b66bb` digest 一致（否则停）。
2. 控制面八容器重建前记录各容器当前 image digest；重建后逐个比对，出现 digest 漂移即停。旧版 `sha-4f78908` 保留。
3. broker 配置默认关闭，仅显式 profile 启动；canary 需 `keystore=true`、`lease_bootstrap=true`、`capability_only=true`、`bundle_push=false`；`data_addr=127.0.0.1:18996` 保持 loopback；`admin_socket`/`keys.json`/`master.key` 0600，且 admin socket/master key/keys.json 绝不进 lane。
4. lane 侧可达 broker base `$BRIDGE_CRED_URL`（远程 lane 走反向隧道/CF，不在 lane 上误用自身 loopback）；从 lane `curl -fsS "$BRIDGE_CRED_URL/healthz"` 期望 200。
5. 只建**一个** canary 租约声明（0600，无密钥）：如 `lease=lease-cred-canary-20261214`、`lane=lane-cred-canary`、`repo=stickland1101/bridge`、`ttl_s=900`、`max_ttl_s=3600`、`renew_interval_s=300`、`max_renews=8`、`grants=[{entry:"git/github",ops:["fetch","push"],ref_allow:["refs/heads/fix/*"]}]`。不要同时开多条租约做 canary。
6. 凭据保管前置：master key 已离线备份并验证可恢复；staged PAT 路径已审计且未在本次 lane 删除；lane 上无 `.git-credentials`/`git-credentials` 残留（清理由运维动作执行，本 lane 未删）。

### B. 单租约 bootstrap 与七键自检
1. 在控制面一次性执行 `cred-lease bootstrap`（真实租约由 `watch` 托管），必须带 `BRIDGE_CRED_LEASE_BOOTSTRAP=on`、`BRIDGE_CRED_CAPABILITY_ONLY=on`、`BRIDGE_CRED_ADMIN_SOCKET=.../admin.sock`；stdout 只应出现 `id/lease/lane/repo/expiry/env-file`，**不得出现 token**。
2. 产物 `lane.env` 必须 0600 且恰好七个 `BRIDGE_CRED_{URL,TOKEN,EXPIRES,MAX_EXPIRES,ID,LANE,LEASE}`；按 runbook 提取单 token `lease.token`（0600）后删除 `lane.env`，不把 token 放进 argv、长驻 shell env 或日志。
3. lane 内运行：
   ```
   /usr/local/bin/bridge cred doctor -json -capability-only -require-version 49b66bb
   ```
   期望退出码 0、`ready=true`、`env` 7/7，`helpers`、`gitconfig`、`staged-pat`、`version`、`broker` 全 `ok`。
4. 起服务时凭据面开启且 shim 缺失应自动补齐（`CRED-SELF-INSTALL ok`）；若目录不可写则 `skip` 日志但 doctor/门禁仍 fail-closed，必须人工 `bridge cred install -dir /usr/local/bin` 后再继续。

### C. 数据面 allow/deny、helper 与审计
1. helper 真跑（脱敏 password）：`printf 'protocol=https\nhost=github.com\n\n' | git -c credential.helper='!cred-git-helper' credential fill | sed -E 's/^(password=).*/\1<redacted>/'`，期望 `username=x-access-token` + password 已脱敏。
2. 通过 `$BRIDGE_CRED_URL/v1/git/git%2Fgithub/stickland1101/bridge.git` clone 到临时目录；本地 helper 指向 `!/usr/local/bin/cred-git-helper`。
3. 矩阵：push `refs/heads/fix/cred-canary` 允许；push `main`/`beta` 拒绝 `protected-ref`；`release/x` 拒绝 `scope-exceeded`；`--force` 拒绝 `non-fast-forward` 且上游 ref 不动；delete 拒绝 `delete-denied`；未知 entry 拒绝；缺 token 拒绝 `token-missing`；过期与 `cred-lease end` 吊销后再次 fetch 均拒绝。
4. 控制面审计 `$STATE/audit.jsonl` 非空且无明文（禁 `ghp_`/`github_pat_`/`cbt_`/私钥头/Bearer/Basic）；能看到 `cap.bootstrap`、`use.git` allow/deny、`cap.end`、`key.use`。
5. 在 lane 上用路径检查确认无 staged PAT 文件、无 master key/admin socket；只暴露七个凭据面变量名。

### D. 分发 lease derive 与 anti-recurrence gate
1. 先跑 `./scripts/cred-canary-gate.sh`（短真实 `TMPDIR`），必须 `result=PASS checks=3 failed=0`；三个契约分别覆盖 capability ON + helper 缺失（修 shim 或 fail closed）、capability OFF（放行 staged/static）、空 grants（从父租约派生或明确拒绝，绝不静默回退）。
2. acp-remote lease 模式：`BRIDGE_CRED_DISPATCH=on`、`BRIDGE_CRED_DISPATCH_MODE=lease`、`BRIDGE_CRED_CAPABILITY_ONLY=on`、admin socket 路径、broker base、声明文件、`lease.token` 文件；用空 grants（继承父租约）声明 dispatch。
3. 起一次 dispatch 会话，日志必须出现 `CRED-DISPATCH-ENABLED` 后紧接 `CRED-DISPATCH-LEASE ... derived_from=<父租约>`；不得出现 `CRED-DISPATCH-SKIP ... reason=dispatch-<空/nil>` 或 `CRED-DISPATCH-CONFIG-ERR`；会话结束有 revoke 行。
4. 回归：将一条租约指回旧二进制，capability-only 下必须出现 `CRED-DISPATCH-LANE-STALE` 并拒绝，不得静默成功。

### E. 关 capability 放行 spawn 门与回滚
1. 回滚顺序（必须是「先撤 capability_only，再撤 dispatch」）：
   - 从 acp-remote 配置去除 `BRIDGE_CRED_CAPABILITY_ONLY`，再去除 `BRIDGE_CRED_DISPATCH`，保留 model key 等普通 env；重启 acp-remote。
   - 仅撤 dispatch 而保留 capability_only 属启动错误（按设计 fail-closed），不要这样做。
2. 关闭后普通 acp env 文件（仍带模型 key）必须能 spawn，不因缺少 `BRIDGE_CRED_*` 被拒。
3. 需要回滚整个凭据面时：按序 `cred-lease end`（或 SIGTERM `cred-lease watch`，确认 audit `cap.end`）、停 broker profile、保留 `$STATE`（master key/keys.json/capabilities.json/audit.jsonl，不删）；必要时回滚镜像到 `sha-4f78908`。
4. 详细验证步骤见下一小节。

### 关 capability 放行 spawn 门验证步骤（spawn gate rollback contract）

代码契约（`internal/credgate`）：
- `NewFromEnv`：`BRIDGE_CRED_SPAWN_GATE` 未设，且 `BRIDGE_CRED_CAPABILITY_ONLY`、`BRIDGE_CRED_DISPATCH` 均为 off 时，`AutoDisabled=true`，门禁休眠。
- `PrepareSpawn`：休眠态即使 argv 里带 `/tmp/.acp-env/...` env 文件也返回 `result=skip`、`reason=cred_plane_disabled`、`key_count=0`，不注入任何凭据，不检查 `missing_cred_env`，spawn 放行。
- 显式 `BRIDGE_CRED_SPAWN_GATE=off` 是 kill switch：直接返回空结果/无审计拒绝（`PrepareSpawn` 早退），spawn 同样放行。
- 反向收紧仍须存在：仅 `BRIDGE_CRED_CAPABILITY_ONLY=on` 时，缺少凭据 env 的 spawn 必须被拒（`missing_cred_env` / `CRED-DISPATCH-CAPABILITY-ONLY-REFUSE`），不能把「关闭放行」误做成永久失效。

已在本 lane 的 hermetic 证据：
- `./scripts/cred-canary-gate.sh` 的 `capability_off_staged_release` **PASS**（`TestCredCanaryGateCapabilityOffAllowsStaged`）。
- `go test ./internal/credgate -count=1` **ok**，含 `TestNewFromEnvRollbackAllowsStaged`（覆盖 `plane off auto dormant` 与 `explicit spawn gate off` 两种用例，普通 acp env 文件不被 `missing_cred_env` 拒绝，且注入 0 个凭据）。
- `go test ./cmd/acp-remote -count=1` **ok**，含 `TestCredCanaryGateEmptyGrants`。

部署后线上验证（未执行）：
1. 记录 acp-remote 当前配置与运行容器 digest；撤掉 `BRIDGE_CRED_CAPABILITY_ONLY` 再撤 `BRIDGE_CRED_DISPATCH`，重启 acp-remote（不要改 env 文件里的模型 key）。
2. 用只带模型 key 的 0600 acp env 文件触发一次 session/exec spawn：
   - 期望 spawn 成功启动；
   - 期望日志 `CRED-SPAWN-AUDIT` JSON 包含 `"result":"skip","reason":"cred_plane_disabled","key_count":0`；
   - 期望**没有** `missing_cred_env`、没有 `CRED-DISPATCH-CAPABILITY-ONLY-REFUSE`；
   - 在子进程/租约内查 `BRIDGE_CRED_*` 数量为 0（只有模型变量），且容器/宿主机无新增凭据文件。
3. 反向对照：临时只开 `BRIDGE_CRED_CAPABILITY_ONLY=on`（不提供七个凭据 env），发起同类 spawn，必须被拒绝并记录 `missing_cred_env` / capability-only refuse；验证后恢复关闭态。
4. 若命中 `BRIDGE_CRED_SPAWN_GATE=off` 显式开关，期望同样放行且无凭据注入（注意此路径无 `cred_plane_disabled` 审计行）；生产回滚优先使用「两个 plane 开关都 off」的自动休眠路径，便于审计。

## 6. 部署后回测清单（未执行前不得称线上可用 / 不得称 cut over）

1. **镜像与版本**：确认 `sha-49b66bb` 三镜像 200、`latest` 同 digest；部署后逐容器核对 `bridge version` = `49b66bb`，记录 8 容器 digest；保留 `sha-4f78908` 回滚锚点。
2. **脚本与包测试**：在部署 checkout 复跑 `./scripts/cred-canary-gate.sh`（3/3 PASS）与 §3 包测试/`go build ./...`；`TMPDIR` 使用短真实路径。
3. **单租约 canary A–E**：按 §5 完成 A–E，记录命令输出、审计行、脱敏 helper 结果与 deny 矩阵；特别验证 `capability_off_staged_release` 与「关 capability 放行 spawn 门」线上步骤。
4. **relay 噪音回归（`6c54db7`）**：空载后端探活应快速 503，日志无 `FENCE-REJECT`、无 `RELAY-STREAM-DROP` 计数；`BACKEND ... 空载` 按 backend 5 分钟窗口首条+汇总；真 stale（有持有者 + 非零旧凭证不匹配）仍 503 且 `FENCE-REJECT`；真异常 `RELAY-STREAM-DROP err!=nil` 仍逐条可见。可复跑 `go test ./internal/relay -run 'TestEmptyBackendProbesDoNotLookLikeFenceRejects|TestEmptyLogAggregatesCountPerBackend|TestZeroFenceAdoptsCurrentHolder|TestStaleForwardStillFenceRejected|TestEmptyWithStaleSnapshotStillFastRejects' -v`。
5. **codex 模型配置回归（`de55eca`）**：未设 `BRIDGE_CODEX_MODEL` 时渲染 `config.toml` 的 `model` 为 `deepseek-v4.1-flash`，校验精确匹配；设合法 `BRIDGE_CODEX_MODEL` 时渲染与校验均使用覆盖值；非法值（空白/换行/引号/反斜杠/控制字符）渲染与校验均 fail-closed；command-code 不受该 env 影响（仍用网关默认模型）。可复跑 `go test ./internal/agents ./internal/config -count=1`。
6. **告警/日志观察**：部署后观察 relay FENCE/STREAM-DROP/BACKEND 空载日志量级下降且真错误仍可见；确认无新增 `CRED-DISPATCH-CONFIG-ERR` / `CRED-DISPATCH-LANE-STALE` 异常。

## 7. 遗留 / 核不到

- `sha-49b66bb` 镜像当前不存在（三仓 404），属提升后 CNB 构建产物；本 lane 无法触发或验证构建结果。
- 本机无 docker/containerd socket，无法核实线上容器当前 image digest，也无法执行部署/重启；需 supervisor 在部署宿主完成。
- 未找到独立命名的「canary A–E」仓库文档，§5 是现有 runbook 的映射；未执行任何 A–E 线上步骤。
- 未读/写/删任何真实凭据值；未删除 `/work/gitcred-stage/.git-credentials`；未合入 beta/main，未部署。
- `internal/credtools` 的首次失败源于符号链接 `TMPDIR`（`EvalSymlinks` 解析）而非代码；真实路径重跑通过。canary gate 首次失败源于 TMPDIR 过长导致 unix socket 路径 >108 字节；短真实路径重跑通过。

**判定：READY（可提升）** —— 祖先关系、6 个提交、脚本/测试/编译证据一致；
部署前置是提升后等待 CNB 生成并核实 `sha-49b66bb` 三镜像，随后按 §5 单租约 canary A–E 与 §6 回测执行。

## 8. 附记：核查窗口内 main 被外部推进（03:19Z 复查）

03:19:22Z 复查 `git ls-remote origin refs/heads/main refs/heads/beta refs/heads/investigate/bridge-deploy-ready-49b66bb-20261215`：

```
49b66bb8e39fb04bb943d1bd0ac8d4e7837dc640	refs/heads/beta
49b66bb8e39fb04bb943d1bd0ac8d4e7837dc640	refs/heads/main
88f8d2d18c137b09f6605251e7f7f8cfaadd19c3	refs/heads/investigate/bridge-deploy-ready-49b66bb-20261215
```

- `main` 已从核查开始时的 `2f7a154` 变为 `49b66bb`；本 lane 没有执行 merge/push main（只推了本报告分支），属于外部推进。
- 因而**当前** `main..beta` 为 0 个提交（`main` 与 `beta` 同指 `49b66bb`）；§1 的 6 个提交是相对核查开始时 `main=2f7a154` 的差异清单。
- 同时点 GHCR 复查：`sha-49b66bb` 在 `bridge-relay`/`bridge-executor`/`bridge-control` 仍全部 **HTTP 404**；三仓 `latest` 仍指向 `sha-2f7a154` 的 digest。
- 因此当前状态：**main 已提升，但镜像尚未由 CNB 构建完成，暂不可按 `49b66bb` 部署**（不能拉旧 `latest` 冒充新版本）；需等 CNB main 流水线产出 `sha-49b66bb` 三镜像并核对 `latest` digest 后，再由 supervisor 按 §5/§6 执行部署与回测。
