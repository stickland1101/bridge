# Bridge beta 整提集成5（integrate5）结算报告 — 2026-12-19

- 任务分支：`fix/bridge-beta-promote-integrate5-20261219`
- Marker：`BRIDGE-BETA-PROMOTE-INTEGRATE5-DONE`
- 上下文：`PR 6525` 的 `integrate4@784c608`（已由 PR #42 合入 `main@b4596fc`）、`6535` manifest-evidence（`fix/deploy-manifest-evidence-20261219@77c3e6f`）、`6536` merge-BR 报告（`fix/merge-bridge-batch-br-20261219@9a8187f`，已在 `beta@1754564`）。
- 隔离目录：`/work/bridge-integrate5-20261219-080716-63288-29654`（唯一后缀）；会话临时目录：`/tmp/lane-integrate5-20261219-080716-63288-29654`，短路径测试 TMPDIR：`/tmp/i5-29654/tmp`。
- 性质：集成分支 + 真跑冒烟 + 证据报告；**只推本 fix 分支**，未推 `main` 或 `beta`，未部署、未运行 canary、未改共享 `/work/bridge`。
- 结算口径：**已结算待合（供主会话 PR 合 main）**；不声称已进入 `main`。
- 代码头（本报告提交前）：`93acc912bdaae3f6d56b17a435a95bc5e7ad67cf`

## 0. Gate0 与 clone 通路

```text
hostname=328d41eaae2a（12-hex 仅环境标识，未单独作为沙箱证明）
/work: present
git -C /work/bridge rev-parse --is-inside-work-tree: true
隔离目录: /work/bridge-integrate5-20261219-080716-63288-29654（唯一后缀）
会话 tmp: /tmp/lane-integrate5-20261219-080716-63288-29654（短测试 tmp: /tmp/i5-29654/tmp）
df -h /work /tmp: overlay 108G, Avail 104G（>=20G）
credential.helper=!cred-git-helper
url.*.insteadOf: https://github.com/ 与 git@github.com: -> https://code.stickland.top/v1/cred/v1/git/git/github/
                  https://cnb.cool/ 与 git@cnb.cool: -> https://code.stickland.top/v1/cred/v1/git/git/cnb/
origin: https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
```

- 隔离 clone 经 broker 能力通路完成；未匿名 clone 私仓，未打印/写入任何真实密钥或环境变量值；未以懒取回方式补历史。

## 1. 远端头、祖先方向与集成内容

推送前 `git ls-remote` 复核：

```text
b4596fcd935e416636e3f4930126cec51765e151	refs/heads/main
1754564f3576694bf6c392ea4d281f45f2907df3	refs/heads/beta
77c3e6fa0016d23801a984f62b2145c69f3547d3	refs/heads/fix/deploy-manifest-evidence-20261219
9a8187fb62e8b2e4cd63d7d927817bd419fa6d58	refs/heads/fix/merge-bridge-batch-br-20261219
```

- `origin/main = b4596fc`：PR #42 已把 `integrate4@784c608` 合入 main。
- `origin/beta = 1754564`：BR 合入后的 beta 头；`origin/main..origin/beta` 仅新增 `reports/merge-bridge-batch-bp-20261219.md` 与 `reports/merge-bridge-batch-br-20261219.md` 两个报告（201184f、351d3d4、9a8187f、1754564），无生产运行时 Go 代码增量。
- `6536` 报告 `9a8187f` 已是 beta 祖先；本次通过合并 `origin/beta` 带入，未重复 cherry-pick。
- `6535` 报告分支 `77c3e6f` 相对其基线 `ea5115e` 仅新增 3 个证据文件：`reports/deploy-manifest-evidence-20261219.md`、`...-manifest.json`、`...-pins.json`；通过 `--no-ff` 合并带入。

合前冲突预判与合后祖先核验：

```text
git merge-tree --write-tree origin/main origin/beta -> 442e2965b60e7353816b1d2c839b759298c0143a, RC=0
git merge --no-ff origin/beta -> 971f2475b0e52f9a5ed193ddcb066d2d3b926c07, RC=0（无冲突）
git merge --no-ff origin/fix/deploy-manifest-evidence-20261219 -> 93acc912bdaae3f6d56b17a435a95bc5e7ad67cf, RC=0（无冲突）
merge-base --is-ancestor origin/main HEAD -> 0
merge-base --is-ancestor origin/beta HEAD -> 0
merge-base --is-ancestor origin/fix/deploy-manifest-evidence-20261219 HEAD -> 0
```

语义判定：本次无文本冲突，未做盲目覆盖；main 侧的 integrate4/PR#41/#42 代码与 beta 的两个报告、6535 的 manifest 证据文件均保留。

### 1.1 推送后 beta 外部推进与 resync

首次推送本分支（`fc6ec89`）成功后复核 `ls-remote` 发现 `beta` 由 `1754564` 外部推进到 `e2e808c8badb0ab56d7e6fa2767ea824d221df8c`（`merge(beta): batch BS 6535 fix/deploy-manifest-evidence-20261219`，即把本支已合并的 `77c3e6f` 合入 beta）。

- 复核 `git log 1754564..origin/beta` 仅 `e2e808c` + `77c3e6f`（无新增代码/配置增量）。
- `git merge-tree --write-tree HEAD origin/beta` → `b7b411615476f75b0d0a8a3943087e8b72a96136`（与合并前 HEAD tree 相同），`RC=0`。
- 执行 `git merge --no-ff origin/beta` → `39e0edb4ef1c816974a9c3f97b98b3476cf296b2`，`RESYNC_RC=0`，无冲突、树零差异（`TREE_CHANGED=NO`）；`origin/beta` 成为 HEAD 祖先，`main` 与 `77c3e6f` 仍为祖先。
- 仅以 fast-forward 追加推送同一 fix 分支，未 force、未推 `main`/`beta`。

## 2. 冒烟（模块 + 真实命令 + 脱敏结果与 rc）

环境：隔离 checkout `@93acc91`，`HOME`/`TMPDIR` 指向会话临时目录；未触生产状态/凭据。

### 2.1 构建与关键包测试

```text
$ go build ./...
GO_BUILD_ALL_RC=0
$ go build -o <tmp>/bin/bridge ./cmd/bridge
BUILD_BRIDGE_RC=0
$ go build -o <tmp>/bin/deploy-manifest ./cmd/deploy-manifest
BUILD_DM_RC=0

# 首次使用长 TMPDIR 时测试夹具 Unix socket 触发路径长度上限（bind: invalid argument），改用短会话 TMPDIR 重跑：
$ TMPDIR=/tmp/i5-29654/tmp go test -count=1 ./internal/deploymanifest ./internal/dashcollect ./internal/dash ./internal/sched ./internal/lanequeue ./internal/relay ./cmd/deploy-manifest
ok  	github.com/stickland1101/bridge/internal/deploymanifest	0.647s
ok  	github.com/stickland1101/bridge/internal/dashcollect	1.636s
ok  	github.com/stickland1101/bridge/internal/dash	22.846s
ok  	github.com/stickland1101/bridge/internal/sched	6.827s
ok  	github.com/stickland1101/bridge/internal/lanequeue	23.200s
ok  	github.com/stickland1101/bridge/internal/relay	3.239s
?   	github.com/stickland1101/bridge/cmd/deploy-manifest	[no test files]
GO_TEST_KEY_RERUN_RC=0
```

### 2.2 Python deploy 测试

```text
$ python3 -m unittest deploy/test_deploy_manifest.py deploy/test_deploy_atomic.py deploy/test_manifest_compare.py deploy/test_promote_manifest_check.py
Ran 46 tests in 20.824s
OK (skipped=1)
PY_UNITTEST_RC=0
```

### 2.3 dash 真启动 / healthz 冒烟

模块：`cmd/bridge` + `internal/dash`，回环端口 `127.0.0.1:18965`，最小 `{"backends":[]}` 配置，隔离 HOME/state。

```text
$ HOME=<tmp>/dash-home TMPDIR=/tmp/i5-29654/tmp ./bin/bridge dash -listen 127.0.0.1:18965 -interval 1 -history 5 -config <tmp>/backends.json -state <tmp>/dash-state/history.jsonl -queue-state <tmp>/dash-state/no-queue.json -agents=false
bridge dash 已启动: http://127.0.0.1:18965/  采集 1s · 历史 5 点 · 认证 关闭（仅回环）
$ curl -fsS http://127.0.0.1:18965/healthz
{"ok":true}  (HEALTHZ_RC=0)
$ curl -sS -o <tmp>/root.out -w '%{http_code}' http://127.0.0.1:18965/
200  (ROOT_RC=0 ROOT_BYTES=247445)
$ ./bin/bridge version
bridge dev  (VERSION_RC=0)
DASH_STOPPED=1
```

### 2.4 冒烟判定

**PASS**：全仓构建、关键包测试、Python 测试、dash 真启动、`/healthz` 200 JSON、首页 200 均通过。首次测试失败已定位为长 TMPDIR 下 Unix socket 路径长度环境问题，短路径重跑全部通过，非合并语义缺陷。

## 3. Manifest 五件套与部署判定（不得假 PASS）

证据 manifest：`reports/deploy-manifest-evidence-20261219-manifest.json`（sha256 `235b048de47830e4fbc98fcf7730219d0e5cab03825d96480f47614d39f42e0e`，release_id `integrate4-784c608-evidence-20261219`）。

```text
$ deploy-manifest validate --manifest reports/deploy-manifest-evidence-20261219-manifest.json
MANIFEST_VALID release_id=integrate4-784c608-evidence-20261219  (VALIDATE_RC=0)

$ deploy-manifest precheck --manifest reports/deploy-manifest-evidence-20261219-manifest.json --observe-dir <empty>
PRECHECK UNKNOWN release_id=integrate4-784c608-evidence-20261219
UNKNOWN bridge_image expected=UNKNOWN@UNKNOWN reason=component artifact missing
UNKNOWN acp_remote expected=UNKNOWN@UNKNOWN reason=component artifact missing
UNKNOWN lease_bin expected=UNKNOWN@UNKNOWN reason=component artifact missing
PASS local_bin expected=bridge 4c29f40@141b2f... actual=bridge 4c29f40@141b2f... probe=file:/usr/local/bin/bridge
UNKNOWN colab_harness expected=UNKNOWN@5dd381... probe=file:/work/colab-lab/harness reason=pin probe unavailable: version/tag unverifiable (observed sha256=d8ef86...)
PRECHECK_RC=2

$ python3 deploy/deploy-atomic.py preflight --manifest reports/deploy-manifest-evidence-20261219-manifest.json --json
status=UNKNOWN; reason 列出 bridge_image tag/sha、acp_remote version/sha、lease_bin version/sha、colab_harness tag 缺失或 UNKNOWN; readback=null; drift=null
PREFLIGHT_RC=2
```

逐项点名：

| 组件 | 状态 | 说明 / owner |
|---|---|---|
| `bridge_image` | **UNKNOWN** | 容器运行时/镜像 inspect 缺失；需控制面/宿主机 deploy owner 提供 image ref+digest |
| `acp_remote` | **UNKNOWN** | 生产缓存/version sidecar 未取得；本地源码构建不得冒充生产制品；需 codeg 缓存/宿主 owner 提供版本+sha256 |
| `lease_bin` | **UNKNOWN** | 无 `/data/lease/bin/bridge` 或租约卷制品；需租约卷/宿主运维提供 version+sha256 |
| `local_bin` | **显式源 PASS / 默认部署目标 UNKNOWN** | 仅 `/usr/local/bin/bridge` 显式 pin probe PASS；默认 `~/.local/bin/bridge` 未确认，不能当作可部署 PASS；需服务账号/宿主部署方确认实际 `ExecStart` 路径 |
| `colab_harness` | **UNKNOWN** | 无正式 release tag/sidecar；且 6535 已报告 Go/Python 目录哈希顺序不一致（Python `5dd381...` vs Go `d8ef86...`）；需发布 owner 提供 tag 并统一哈希算法 |
| 附加缺口 | `config.keys=[]`、`known_good=null`、`rollback={}` | 未闭合；需控制面 deploy owner 补齐只含哈希/引用的证据 |

**部署/提升判定：NO-GO / HOLD**。五件套未补齐且 preflight 为 UNKNOWN（rc=2），不执行 canary/正式部署，不将 UNKNOWN 改写为 PASS。

## 4. 新问题

1. 继承未决（非本次合并引入）：`colab_harness` 的 Go/Python 目录哈希算法顺序不一致（详见 6535 报告），在补 tag 后仍会导致 precheck sha mismatch；owner：deploy-manifest code owner + colab-harness 发布 owner。
2. 环境问题（已绕过）：长 `TMPDIR`（会话目录路径）使部分测试夹具的 Unix domain socket 超过 `sun_path` 上限，出现 `bind: invalid argument`；改用短会话目录 `/tmp/i5-29654/tmp` 后同一测试全部 PASS。非代码回归。
3. 本次无新增文本/语义冲突；`6535`/`6536` 及 beta 增量均按各自语义合入。

## 5. 结算与推送

- 仅推送本分支 `fix/bridge-beta-promote-integrate5-20261219`；不推 `main`/`beta`，不部署、不运行 canary、不删远端分支。
- 首次推送后因观测到 `beta` 外部推进，按 §1.1 追加零树差异 resync 合并并 fast-forward 补推同一分支；未 force。
- 推送后自核远端分支头。供主会话起 PR 合入 `main`。
- 判定：**集成 PASS（无冲突）、冒烟 PASS、部署 NO-GO/HOLD（五件套 UNKNOWN 缺口）；已结算待合，不是已完成合入 main。**

`BRIDGE-BETA-PROMOTE-INTEGRATE5-DONE`
