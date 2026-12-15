# Cred beta push 通路四仓回测 — 0718

Lane: `lane-credbetaretest0718`
Branch: `fix/cred-beta-push-retest-20261216`
Marker: `CRED-BETA-PUSH-RETEST-0718-DONE`
时间: 2026-12-15T23:21Z–2026-12-15T23:45Z（UTC）

## Gate0 与隔离环境

- 主机名 `1e45011c6950`（不是 `hcss-ecs-47d5`），`/work` 存在；
- 租约证据：`BRIDGE_CRED_LEASE=lease-cred-prod-20261214`、
  `BRIDGE_CRED_ID=862ec525414f`、`BRIDGE_CRED_LANE=8e4b7141`、
  `BRIDGE_CRED_EXPIRES=2026-12-16T00:15:55Z`（开跑时有效）；
- 磁盘 `/work` 可用 104G（>=20G）；隔离目录
  `/work/bridge-credbetaretest0718-1e45011c`；
- 会话目录 `/tmp/lane-lane-credbetaretest0718/`；
- 四仓均经 `cred-git-helper` capability clone（无匿名私仓克隆）。
  `bridge cred doctor -json`：`ok=true, ready=true, env 7/7 keys`。

## 四仓结果表

仅推送自有分支 `refs/heads/fix/cred-beta-push-retest-20261216`，
未推 `main`、未推/改 `beta`。每仓一次 fast-forward update push：

| 仓库 | 分支基线 tip | 首轮推送 commit | HTTP / 结果 | denial code | beta 基线→复核 | main 基线→复核 |
|---|---|---|---|---|---|---|
| bridge | d44771e | 229c1b0 | 200 / unpack ok | 无（allow） | ad49480→ad49480 | ad49480→ad49480 |
| colab-lab | 376b054 | cdfa47f | 200 / unpack ok | 无（allow） | 6b1c968→b2dfc28* | 6b1c968→6b1c968 |
| one-agent | c9a999d | c620ab1 | 200 / unpack ok | 无（allow） | 22a7974→22a7974 | 666b198→666b198 |
| newapi | 6ef3f88 | ee1d377 | 200 / unpack ok | 无（allow） | 755a94e→755a94e | c0b357a→c0b357a |

证据（`GIT_TRACE_CURL=1` 原始输出，无凭据值）：
`/tmp/lane-lane-credbetaretest0718/push1/{bridge,colab-lab,one-agent,newapi}.out`。
四仓均出现 `HTTP/2 200`、`unpack ok`、`ok refs/heads/fix/cred-beta-push-retest-20261216`；
`git ls-remote` 复核分支头与本地 commit 一致；除下项并发外部合并外，`beta`/`main` 未变化。
`*` colab-lab `beta` 在回测窗口内由其他 lane（commit `b2dfc28` /
`a65717e`，信息 `MERGE-COLAB-BETA-0718-DONE`，提交时间 23:20:59Z）外部推进，
不是本 lane 推送；本 lane 的推流仅写 `refs/heads/fix/cred-beta-push-retest-20261216`
（见 `push1`/`push2` 原始 trace 的 `ok refs/heads/fix/...`）。

## 403 分类与现状

- **未观察到任何 live HTTP 403**，四仓 fix 分支 create/update 通路均放行，
  `denial_code` 均为空（allow）。本次未尝试直推 `main`/`beta`（按约束禁推），
  保护分支拒绝码 `protected-ref` 由单测覆盖。
- **已知部署滞后仍在**（非新根因）：
  `GET https://code.stickland.top/v1/cred/healthz` = 200，
  `GET .../v1/capability/self` = 404（旧镜像尚无该路由），
  与 `reports/cred-beta-push-scope-20261216.md` 中「修复已入 beta 待部署」
  的结论一致。
- 默认 protocol v2 全量/浅克隆在 bridge/colab-lab/newapi 复现
  `HTTP 400 ... fatal: expected 'packfile'`（请求带 `Content-Encoding: gzip`，
  被旧 relay 丢弃编码头），与已入 beta 待部署的 gzip 解码修复
  `b1a91f1`/`4ea47bc` 同源，属已知部署滞后；本次改用
  `protocol.version=0` 单分支浅克隆/抓取完成回测，不是新问题。

## 测试

- bridge `go test ./internal/credbroker -run`（push 矩阵、第二父 merge FF、
  delete 策略、lease derive repo 收窄/跨仓拒绝、clone/fetch/push partial 等
  11 项）：**PASS**，`ok ... 27.883s`；
- bridge `go vet ./internal/credbroker`：**PASS**；
- bridge `python3 deploy/test_gitcred_guard.py`：**PASS**；
- colab-lab `python3 -m pytest tests/test_gitcred_capability.py
  tests/test_colab_cred_helper_install_20261215.py -q`：**45 passed**；
- newapi `node tools/scan-credentials.mjs --quiet`：rc=0（探针文件无凭据形态）；
- one-agent：无 cred 专属单测，探针为纯文档变更。

## 新问题

无。仅确认既有部署滞后（旧 broker 镜像 `capability/self` 404 与
gzip/多 refspec 400）仍待 keeper 部署；本次未发现新的 403 根因或代码缺口，
故无代码修复，只推送各仓探针分支与报告。
