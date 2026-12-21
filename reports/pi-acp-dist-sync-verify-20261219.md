# pi-acp dist 同步与 BRIDGE_LANE 注入核验（PLAN §2）

- 分支：`fix/pi-acp-dist-sync-verify-20261219`（基线 `origin/beta@be3fa80`；核验期间 beta 继续前进到 `a2abe93`，已在 `a2abe93` 复核关键结论不变；只读核验，未合 beta）
- 标记：`PI-ACP-DIST-SYNC-VERIFY-DONE`
- 隔离工作区：`/tmp/lane-pi-acp-dist-0433/bridge`（`--filter=blob:none` 隔离 clone，未改共享 `/work/bridge`）
- 结论：**beta 源头 dist/manifest/BRIDGE_LANE 注入路径均已具备；无需代码小修。**
  真正缺口在部署同步：五个消费者 pin 与线上 bundle 仍是旧 `1477fc…`，需按下方清单发布/同步。

## Gate0

- `hostname` = `b962a90fc880`（非 `hcss-ecs-47d5`）；`/work` 存在且可写。
- 正面核验（不以 12 位 hex 单独证明沙箱）：
  - `/work/bridge`：`git rev-parse --is-inside-work-tree` → `true`。
  - `origin` = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`。
  - `insteadOf` 原文：
    - `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof https://github.com/`
    - `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof git@github.com:`
    - `url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof https://cnb.cool/`
    - `url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof git@cnb.cool:`
  - `credential.helper` = `!cred-git-helper`，`/usr/local/bin/cred-git-helper` 存在（`which` rc=0）。
- 磁盘：`overlay 108G 1.6G used 107G avail 2%`（> 20G）。
- 未回显任何 token；未推 main/beta，只推本支。

## ls-remote 与祖先核

核验时远程头（`git ls-remote`）：

```text
386e417df37fcc33963c5a8ef20610584a6f6cc7	refs/heads/beta          # 核验开始
be3fa80d8bd410bc3c05abdd82df0094cd5e174c	refs/heads/beta          # fetch 期间前进，主体核验按此头
7d80b3e09d0cbaac732ce4af0a2f5d51ea41911a	refs/heads/main
6c18f47b38b2c228a89d4f0545d7198305d01f9d	refs/heads/fix/pi-acp-dist-sync-20261218
# fix/pi-acp-dist-sync-verify-20261219 当时不存在

# 收尾复核时（见 Head self-verify）：beta 已到 a2abe93；
# a2abe93 上 dist=63afc889、turnLength=5、max_tokens=4、manifest bundle=58ab67b、
# 6c18f47 仍非祖先（rc=1），与本报告结论一致。
```

- `git merge-base --is-ancestor 6c18f47 origin/beta` → rc=1（**不是**祖先）；
- 同命令对 `origin/main` → rc=1；
- 但 patch-id 相同，内容是已合的（不同 commit 身份）：

```text
a3e8596 0b746b0cf86399d541a7ef6a8785beb64b97fd0e a3e859697b2e944e2a34f7ad479785d1742a5857
6c18f47 0b746b0cf86399d541a7ef6a8785beb64b97fd0e 6c18f47b38b2c228a89d4f0545d7198305d01f9d
```

- `a3e8596`（beta 内）与 `6c18f47`（dist-sync 支头）subject 相同、patch-id 相同，
  且 `git branch -r --contains a3e8596` 含 `origin/beta` 与 `origin/main`。
- `5afbbb5`（initialize 冒烟 + lane 注入门）也已在 beta 内。
- 结论：`dist-sync@6c18f47` 的原 UNKNOWN 可结为 **content-merged（patch 等价）**；
  若流程要求 commit 身份，则仍需 cherry-pick，但这不产生代码差异。
  任务书中的 `6081/6135` 在仓库与 lane 状态目录中没有可检索映射，本报告不臆测其对应关系。

## beta 现含 dist 版本与 max_tokens 映射（核验通过）

对 `origin/beta@be3fa80`：

```text
$ git show origin/beta:deploy/docker/pi-acp-mcp-patched-dist.js | sha256sum
63afc889e56889e5b3f7a2f39410e7a65e61f3578ddf90e68cde452106fc1a06  -
$ git show origin/beta:deploy/docker/pi-acp-mcp-patched-dist.js | rg -c turnLength
5
$ git show origin/beta:deploy/docker/pi-acp-mcp-patched-dist.js | rg -c max_tokens
4
```

- `deploy/pi-acp-dist-sync.json` 的 `dist.sha256` 同上，`markers` 含 `turnLength`/`max_tokens`，
  `min_max_tokens=4`；`bundle.sha256=58ab67b0812c0a5e4e168844d7dfb0316ece837ec7a36bf33e4edc06b6068153`。
- `deploy/docker/Dockerfile` 已有 `ARG PI_ACP_PATCHED_DIST_SHA256=63afc889…`、
  `sha256sum -c -` 与 `turnLength`/`max_tokens` grep 门禁（Dockerfile:187-195）。
- `origin/beta` 与 `origin/fix/pi-acp-dist-sync-20261218` 对
  `deploy/docker/pi-acp-mcp-patched-dist.js`、`deploy/pi-acp-dist-sync.json`、
  `deploy/docker/Dockerfile`、`internal/artifact/agents.json` 的 diff 为空。
- beta 的 `scripts/sync_pi_acp_dist.py` 比 6c18f47 多 173 行（来自 `5afbbb5` 的真 initialize
  smoke / package-layout 检查），是超集，不是缺失。

## BRIDGE_LANE 生产注入路径（beta 核验）

仓库内没有写 `os.Setenv("BRIDGE_LANE")` 的生产代码；`BRIDGE_LANE` 由派发侧/keeper
在进程 env 注入，仓库内是“读取 + 转发 + 消费”链路：

| 角色 | 文件:行 | 行为 |
|---|---|---|
| bridge 调度读取 | `cmd/bridge/exec.go:167` | `s.lane = os.Getenv("BRIDGE_LANE")` → `preflight.Options{... Lane: s.lane}`（exec.go:171） |
| 转发白名单定义 | `internal/agents/spec.go:374` | `driverEnvWhitelist()`：`add("BRIDGE_LANE")`（与 `BRIDGE_EST_MB` 同组） |
| antigravity 调用方 | `internal/agents/spec.go:94` | `"-env", driverEnvWhitelist(d)` |
| RenderSpec 调用方 | `internal/agents/spec.go:279`、`:315` | 覆盖/补齐 `-env` 白名单 |
| acp-remote 默认白名单 | `cmd/acp-remote/main.go:1541` | 默认 `-env` 末尾含 `BRIDGE_EST_MB,BRIDGE_LANE` |
| acp-remote 消费 | `cmd/acp-remote/main.go:1737` | `cfg.lane = os.Getenv("BRIDGE_LANE")` → preflight 准入画像 |
| 远端环境收集 | `cmd/acp-remote/main.go:1757` | `collectEnvPairs(strings.Split(f.envKeys, ","), ...)` |

单元证据（真跑）：

```text
$ go test ./cmd/acp-remote -run 'TestLaneAndEstDeclarationProductionInjection' -count=1 -v
=== RUN   TestLaneAndEstDeclarationProductionInjection
--- PASS: TestLaneAndEstDeclarationProductionInjection (0.01s)
PASS
ok  	github.com/stickland1101/bridge/cmd/acp-remote	0.018s
```

## 冒烟：ACP initialize 真调用（beta 源）

模块：pi-acp dist + bundle（`scripts/sync_pi_acp_dist.py smoke`，真实 npm package layout、
真实 stdio NDJSON initialize、真实 `pi-acp` adapter 进程；非 unit/build/vet）。

```text
$ cd /tmp/lane-pi-acp-dist-0433/bridge
$ python3 scripts/sync_pi_acp_dist.py smoke
PASS source: dist_sha256=63afc889e56889e5b3f7a2f39410e7a65e61f3578ddf90e68cde452106fc1a06 max_tokens=4 five_pins=5
PASS package-deps: @agentclientprotocol/sdk importable from npm pi-acp@0.0.35 layout
INITIALIZE-SMOKE label=production-package-layout(pi-acp@0.0.35) adapter=/tmp/.../node_modules/pi-acp/dist/index.js rc=0 response={"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentInfo":{"name":"pi-acp","title":"pi ACP adapter","version":"0.0.35"},"authMethods":[{"id":"pi_terminal_login","name":"Launch pi in the terminal","description":"Start pi in an interactive terminal to configure API keys or login","type":"terminal","args":["--terminal-login"],"env":{}}],"agentCapabilities":{"loadSession":true,"mcpCapabilities":{"http":false,"sse":false},"promptCapabilities":{"image":true,"audio":false,"embeddedContext":false},"sessionCapabilities":{"list":{},"delete":{}}}}}
INITIALIZE-SMOKE label=built-bundle(pi-acp-pkg.cjs) adapter=/tmp/.../pi-acp-pkg.cjs rc=0 response={"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentInfo":{"name":"pi-acp","title":"pi ACP adapter","version":"0.0.0"},"authMethods":[{"id":"pi_terminal_login","name":"Launch pi in the terminal","description":"Start pi in an interactive terminal to configure API keys or login","type":"terminal","args":["--terminal-login"],"env":{}}],"agentCapabilities":{"loadSession":true,"mcpCapabilities":{"http":false,"sse":false},"promptCapabilities":{"image":true,"audio":false,"embeddedContext":false},"sessionCapabilities":{"list":{},"delete":{}}}}}
PASS initialize smoke (production package layout + built bundle)
rc=0
```

其它真跑：

```text
$ python3 scripts/sync_pi_acp_dist.py check
PASS source: dist_sha256=63afc889e56889e5b3f7a2f39410e7a65e61f3578ddf90e68cde452106fc1a06 max_tokens=4 five_pins=5
rc=0

$ python3 scripts/test_pi_acp_dist_sync.py
PASS test_pi_acp_dist_sync (7 scenarios)
rc=0

$ go test ./internal/artifact/... ./internal/agents/... -count=1
ok  	github.com/stickland1101/bridge/internal/artifact	1.009s
ok  	github.com/stickland1101/bridge/internal/agents	0.081s
rc=0
```

## 新问题 / 部署同步清单（确凿证据）

**问题**：同步机制已进 beta，但没有任何消费者真正指向新 bundle；线上 artifacts URL 仍是旧包。
旧包缺 `turnLength` 映射，JS 层会把 `stopReason=length` 洗成 `end_turn`。

证据（bundle 重建 `58ab67b…` 后逐消费者核验）：

```text
$ bash scripts/build-pi-acp-pkg.sh /tmp/lane-pi-acp-dist-0433/artifacts
    bundle sha256: 58ab67b0812c0a5e4e168844d7dfb0316ece837ec7a36bf33e4edc06b6068153
$ python3 scripts/sync_pi_acp_dist.py check-consumers \
    --bridge-root . --colab-root /work/colab-lab --artifacts-root /tmp/lane-pi-acp-dist-0433/artifacts
PASS source: dist_sha256=63afc889e56889e5b3f7a2f39410e7a65e61f3578ddf90e68cde452106fc1a06 max_tokens=4 five_pins=5
FAIL bridge-agents: internal/artifact/agents.json sha=1477fc8511ebbb9c8f2277b2ba2d49f8b7b0d370392edf99383676e5e4c3f549 != bundle=58ab67b0812c0a5e4e168844d7dfb0316ece837ec7a36bf33e4edc06b6068153
FAIL colab-artifacts: /work/colab-lab/harness/artifacts-colab.json sha=1477fc85… != bundle=58ab67b0…
FAIL colab-executor-manifest: /work/colab-lab/harness/executor/manifests/artifacts/pi-acp-pkg.json sha=1477fc85… != bundle=58ab67b0…   (顶层/health_check/artifact 三处)
FAIL colab-modelscope: /work/colab-lab/harness/modelscope_lease.py sha=1477fc85… != bundle=58ab67b0…
rc=1
```

线上 artifacts（本次实际下载）：

```text
$ curl -fsSL https://raw.githubusercontent.com/stickland1101/bridge-artifacts/main/pi-acp-pkg.cjs | sha256sum
1477fc8511ebbb9c8f2277b2ba2d49f8b7b0d370392edf99383676e5e4c3f549  -
$ curl -fsSL https://raw.githubusercontent.com/stickland1101/bridge-artifacts/main/pi-acp-pkg.cjs.sha256
1477fc8511ebbb9c8f2277b2ba2d49f8b7b0d370392edf99383676e5e4c3f549  pi-acp-pkg.cjs
```

容器/运行时 bundle：`/work/pi-acp-pkg.cjs` = `1477fc…`（615756 B），
`turnLength` 计数 0、`stopReason === "length"` 计数 0、`max_tokens` 计数 2 → 旧 dist，确认无 length 映射。

部署同步清单（按顺序，全部在部署/发布权限环境执行）：

1. 发布新 bundle `58ab67b0812c0a5e4e168844d7dfb0316ece837ec7a36bf33e4edc06b6068153`
   （613815 B，可由 beta 源重建）到 `bridge-artifacts` main 的 `pi-acp-pkg.cjs`，
   并更新 `pi-acp-pkg.cjs.sha256`。
2. 在 beta 的 checkout 执行：
   `python3 scripts/sync_pi_acp_dist.py sync --bridge-root <bridge> --colab-root <colab-lab> --artifacts-root <bridge-artifacts>`，
   更新五件套 pin（bridge agents / colab artifacts / colab executor manifest / colab modelscope / sidecar）。
3. 重建并部署执行端镜像，确保 `/opt/bridge/pi-acp-pkg/dist/index.js` = `63afc889…`
   （Dockerfile ARG + sha256sum + turnLength/max_tokens grep 门禁）。
4. 更新运行时 `/work/pi-acp-pkg.cjs`（现在 = `1477fc…`）到新 bundle。
5. 同步后再跑：
   `python3 scripts/sync_pi_acp_dist.py check-consumers --bridge-root … --colab-root … --artifacts-root …`
   应为 `PASS consumers: five_pins=5 bundle_sha256=58ab67b…`；
   `sha256sum /work/pi-acp-pkg.cjs` 应为 `58ab67b…` 且 `rg -c turnLength` ≥ 1。

建议：把 `check-consumers`（而不是只有 `check`）接进发布门禁，否则 pin 全旧也能 `check` PASS。

## 真 length 观察判据（部署后）

1. **先证 adapter 版本**：`sha256sum /work/pi-acp-pkg.cjs` = `58ab67b…`（或 manifest 值），
   且 `rg -c 'turnLength' /work/pi-acp-pkg.cjs` ≥ 1、`rg -c 'stopReason === "length"'` ≥ 1。
   旧 `1477fc…` 三项分别为 0/0 → 观察不到真 length，只会看到 `end_turn`。
2. **Pi 会话文件是 ground truth**（独立于 ACP 映射）：最后一条 assistant
   `message.stopReason` ∈ {`length`,`max_tokens`}，且 `usage.output` 接近输出上限。
   `internal/sessionfile/tail.go:76` 即按这两个值判截断。
3. **ACP 侧应显形**：新 dist 下该 turn 的 ACP `stopReason` 应为 `max_tokens`（不再是 `end_turn`）。
   若会话文件为 length 而 ACP 仍 `end_turn` 且无实质文本 → 仍是 silent length。
4. **bridge 日志**：`TURN-RETRY-VISIBLE-ERROR code=silent_length_end_turn`（连续两次确认）
   或 `TURN-RETRY-UNKNOWN rule=end_turn_silent_length_tail_unknown`（读不到尾部，UNKNOWN 不算正常）；
   lane inbox blocked 的 detail 带 `output_tokens`/`stopReason=length`。
   `internal/sessionclient/turnretry.go:1392`、`:1629-1654` 为判定实现。
5. **排除上下文溢出**：tail 的 `stopReason=length` 才是输出上限；错误文本命中
   `context window/length` 等由 `turnretry.go:265` 的 veto 单独归类，不要混为 silent length。

## 新问题节

- 已确认的新问题：五件套 pin 与线上 bundle 全部停留在旧 `1477fc…`，而 beta 的 manifest/源头
  已是 `58ab67b…`；`check` 单独运行仍 PASS，容易误判为已同步。影响：6081/6135 类 silent
  length 修复即使代码已合，运行时仍不生效。建议：按上节 1-5 执行，并把 `check-consumers`
  加入发布门禁。
- 非问题：`6c18f47` 非 beta 祖先，但 patch-id 与 beta 内 `a3e8596` 相同，属等价合入。
- 未发现需要在本支改代码的“确凿小修”；本支为核验报告。

## Head self-verify

本支 checkpoint 推送后（`c171d74`）的 `git ls-remote` 原文：

```text
a2abe93a5c522a1b676f9022c884cc1c831a1227	refs/heads/beta
6c18f47b38b2c228a89d4f0545d7198305d01f9d	refs/heads/fix/pi-acp-dist-sync-20261218
c171d7434c599efeb39f4a99917a881c0711eda2	refs/heads/fix/pi-acp-dist-sync-verify-20261219
7d80b3e09d0cbaac732ce4af0a2f5d51ea41911a	refs/heads/main
```

本回填 commit 推送后的最终支头在 lane done 事件里附最新 `ls-remote` 自核；
beta 在核验期间由 `386e417 → be3fa80 → a2abe93` 前进，未合入本支。
