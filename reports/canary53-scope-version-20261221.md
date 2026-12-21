# CANARY53-SCOPE-VERSION-DONE

- Lane: `canary53-scope-version-20261221` · Branch: `fix/canary53-scope-version-20261221`
- Marker: `CANARY53-SCOPE-VERSION-DONE`
- 目标仓库: `stickland1101/bridge` · 基线: `origin/main` = `53f7c50853d79db53b334b8c034315c16dfea26e`
- 隔离目录: `/work/bridge-canaryscope-1649` · 会话目录: `/tmp/lane-canaryscope-1649`
- 结论: 三项中两项是**预期拒绝**（原 canary 标 FAIL 错误），一项是**真实工件身份不一致**（原 canary 标 UNKNOWN 不够，声明身份已可判 FAIL；精确来源仍 UNKNOWN）。未改代码，只推本分支。

## Gate0（正面核实）

| 检查 | 证据 | 结果 |
|---|---|---|
| hostname 非控制面 | `hostname` -> `9eeab00b4166`，不等于 `hcss-ecs-47d5`。12 位 hex 不单独作为沙箱证明。 | PASS |
| `/work` 存在 | `ls -la /work` 有 `bridge` 等目录 | PASS |
| 目标仓是 git 仓 | `/work/bridge` 有 `.git`；`git status` 可读 | PASS |
| remote 经 insteadOf 指向 broker | `git config --global --get-regexp 'url\..*\.insteadof'` 含 `https://github.com/` -> `https://code.stickland.top/v1/cred/v1/git/git/github/`（另含 git@github.com:、cnb.cool） | PASS |
| 磁盘 | `df -h /work` -> overlay 108G，可用 102G | PASS |
| checkout 缺失处理 | `/work/bridge-canaryscope-1649` 不存在 -> 从 `/work/bridge` 隔离 clone；origin 改为 broker URL；`git fetch origin main` rc=0 得到 `53f7c50` | PASS |

=> 不 BLOCKED，继续。30 分钟 checkpoint 已写：`/tmp/lane-canaryscope-1649/checkpoint.md`。

## 输入：canary53 的三项原始判定

来自 `/tmp/lane-canary53-1633/SETTLEMENT.md`（原文）：

```text
| 6 | capability (other repo newapi/one-agent read-only ls-remote) | FAIL | HTTP 403 for both, rc=128 |
| 10 | delete test branch | FAIL | `git push origin --delete` -> HTTP 403, delete_rc=1; branch remains (post-delete ls-remote 82bb56a) |
| 14 | running bridge binary == 53f7c50 | UNKNOWN | `/usr/local/bin/bridge --version` -> `bridge 4c29f40` rc=0; cannot prove this executor binary is the canary deployment; not counted as PASS |
```

## 逐项定性

| # | 项目 | 原判定 | 本 lane 判定 | 一句话理由 |
|---|---|---|---|---|
| 1 | 单仓 grant 他仓 `ls-remote` 403 | FAIL | **PASS（预期拒绝）**；跨仓读取能力另记 UNKNOWN/gap | exact-repo capability 读第二个仓必须被拒；403 是契约要求，不是接线故障 |
| 2 | 删除测试分支 403 | FAIL | **PASS（预期拒绝）**；delete grant = 未发放（设计上不可发放） | lease grant 永不带 delete；只有 beta-bound merge grant + 已合入 ancestry 才能清理源支，canary 支未合入 |
| 3 | 运行中的 bridge 二进制 == 53f7c50 | UNKNOWN | **FAIL（声明身份不一致）**；精确构建来源仍 UNKNOWN；五件套对齐 UNKNOWN | `4c29f40` 是 **bridge** 二进制（非 acp-remote），是 53f7c50 的祖先且落后 1001 个提交 |

## 1. capability exact-repo：403 是预期 PASS，不是接线缺口

### 契约原文

`docs/deploy-canary-gate-20261217.md:27-37`：

```text
2. `capability_exact_repo`: run the exact-repo capability command (default:
   `cred-git-helper` against the broker URL for
   `stickland1101/bridge.git`), require a ref hash, then run the same
   capability against another repo (`stickland1101/colab-lab.git`) and require
   a denial class (e.g. 403/forbidden/not allowed). Exit 0 on the other repo is
   a scope violation; a timeout/unclassified failure is **not** treated as 403.
3. `four_repo_read`: four explicit per-repo/per-folder commands ... Do not
   reuse a bridge-wide capability for other repos: that produces a legitimate
   403 and would misjudge the check.
```

实现同样把 denial 判为成功：`deploy/deploy_canary_gate.py:344-371`（`dcode == 0` 才是 scope violation；有 denial class 则最终 `check_result(True, ... "exact repo read ok; other repo denied")`）。已有测试 `deploy/test_deploy_canary_gate.py` 的正常 PASS 用例正是用返回 403 的 `cap_deny.py`。

### 本机实测（原文）

```text
$ git ls-remote https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git HEAD
53f7c50853d79db53b334b8c034315c16dfea26e	HEAD
bridge_rc=0

$ git ls-remote https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/newapi.git HEAD
fatal: unable to access 'https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/newapi.git/': The requested URL returned error: 403
newapi_rc=128

$ git ls-remote https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/one-agent.git HEAD
fatal: unable to access 'https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/one-agent.git/': The requested URL returned error: 403
oneagent_rc=128
```

### 代码依据

`internal/credbroker/capability.go:651-654`：

```go
if !sameRepoBinding(c.Repo, repo) {
    return &Denial{Code: CodeRepoNotAllowed, Entry: entry, Op: op, Scope: repo,
        Hint: "capability is bound to a different repository"}
}
```

`internal/credbroker/leasebootstrap.go` 的 `ValidateExactRepoBinding` 要求精确单仓 `owner/repo[.git]`，不允许通配。

### 定性

- 对“exact-repo 隔离”这个 canary 目标：**PASS**。单仓 grant 对他仓 403 是正确行为。
- 若业务确实需要读 `newapi`/`one-agent`：那是**发放侧缺口**（需要为每个仓单独发 capability / lease grant，走 `four_repo_read` 的 per-repo 命令），不是 broker 接线 bug。本 lane 未持有多仓 grant，故跨仓读取记为 **UNKNOWN/gap**，不冒充 PASS。

## 2. delete 测试分支：403 是预期拒绝；delete grant 未发放

### 契约与代码

`internal/credbroker/leasebootstrap.go:185-186`：

```go
if g.Delete {
    return fmt.Errorf("cred-lease: grant[%d] requests delete; lease grants are never delete", i)
}
```

`leasebootstrap.go:587-588`（derive 再拒一次）：

```go
if grant.Force || grant.Delete {
    return "", nil, false, &Denial{Code: CodeLeaseScopeDenied, Hint: "lease grants cannot grant force or delete"}
}
```

`leasebootstrap.go:694-695`（继承时强制清零）：

```go
if g.Force || g.Delete || g.AllowIntegration || strings.TrimSpace(g.MergeRef) != "" {
    g.Force, g.Delete, g.AllowIntegration, g.MergeRef = false, false, false, ""
}
```

`internal/credbroker/capability.go:748-774` 的 `checkDeleteGrant` 说明：删除只限 `fix/*`/`feat/*` 源支，且仍要保护模式、`push`/`ref_allow`/`ref_deny` 和 live ancestry 证明；显式 `Delete` 不会放宽。

历史根因报告 `reports/merge-delete-branch-root-20261218.md`：普通 lane capability 从不带 `Delete=true`；修复后不要求 `Grant.Delete`，但 beta 已合入的 ancestry 证明仍是强制。`docs/cred-broker-merge-capability-20261215.md` 也写明“Force and all ref deletion remain denied on every plane”，并把 403 记为 pending cleanup 而不是放宽策略。

### 本分支实测

canary 支 tip `82bb56a4...` 与 beta/main 的 ancestry：

```text
$ git fetch origin fix/canary-53f7c50-20261221
$ git merge-base --is-ancestor 82bb56a 402346e6   # beta tip
canary_tip_ancestor_of_beta_tip rc=1
$ git merge-base --is-ancestor 82bb56a 53f7c50     # main
canary_tip_ancestor_of_main rc=1
```

即该测试分支**未合入 beta/main**，即使能力带 beta-bound merge grant，也会在 ancestry 证明处被拒。

### 定性

- 删除 403：**PASS（预期拒绝）**，与 `reports/broker-delete-branch-probe-v4-20261216.md` 记录的 `HTTP 403 {"code":"delete-denied",...}` 同族。
- delete grant 发放态：**未发放**；普通 lease grant 不可能带 delete（代码三重拒绝/清零）。本 lane 未观察到 merge grant，且分支未合入，故无清理资格。
- 下一步：若需清理，先合入 beta，再用 merge lane 的 beta-bound merge grant 走 `bridge branch cleanup`/relay ancestry 路径；或由运维在带外删除。**不要**为了删探针支放宽 delete 策略。

## 3. 二进制 4c29f40：是 bridge，不是 acp-remote；与 53f7c50 不一致

### 身份证据（原文）

```text
$ /usr/local/bin/bridge --version
bridge 4c29f40
rc=0

$ /usr/local/bin/bridge version --full
bridge 4c29f40
rc=0

$ /usr/local/bin/bridge cred doctor -json   # 节选
"ready": true, "version": "4c29f40", ...

$ go version -m /usr/local/bin/bridge
/usr/local/bin/bridge: go1.27.5
	path	github.com/stickland1101/bridge/cmd/bridge
	mod	github.com/stickland1101/bridge	(devel)

$ sha256sum /usr/local/bin/bridge
141b2fd0bce2d9fd5bca7d3352e8cb112e4aea1871409835dab886fed1112420  /usr/local/bin/bridge

$ command -v acp-remote      # 无输出
$ ls /usr/local/bin/acp-remote
ls: cannot access '/usr/local/bin/acp-remote': No such file or directory
```

本会话自己的进程链（原文节选）显示由 `/usr/local/bin/bridge serve ... -roots /work,/tmp,/content`（pid 3898）派生：

```text
pid=141113 ppid=141026 cmd=pi
pid=141026 ppid=141025 cmd=node /work/pi-acp-pkg.cjs
pid=141025 ppid=3898 cmd=/bin/sh -c ... acp-env /tmp/.acp-env/acp-e930e4b8.env /work/pi-acp-pkg.cjs
pid=3898 ppid=1716 cmd=/usr/local/bin/bridge serve -connect wss://colab.uglycat.cc/v1/tunnel/register -name colab-b -roots /work,/tmp,/content -max-jobs 2 -max-sessions 2 -session-idle 45m -session-mem-mb 300 -timeout 1h -session-detach-grace 90s -session-suspend-ttl 2h
```

### 与 53f7c50 的关系（原文）

```text
$ git show -s --format='%H %ci %s' 4c29f40
4c29f4071923f937ac4be9c7ca7b4feb0636055c 2026-12-17 22:18:43 +0800 Merge pull request #30 from stickland1101/fix/cred-doctor-bootstrap-20261217

$ git merge-base --is-ancestor 4c29f40 53f7c50 ; echo $?
0
$ git rev-list --count 4c29f40..53f7c50
1001
```

`4c29f40` 确实是历史 main 上的 bridge 提交，但 **不是** 53f7c50；它落后 1001 个提交。`bridge version --full` 未打印 commit，`go version -m` 也没有 `vcs.revision`，所以：

- “这个二进制声明自己是 4c29f40”：PASS（版本串 + manifest sha 一致）。
- “这个二进制就是 53f7c50 的部署件”：**FAIL**（4c29f40 != 53f7c50，且是旧祖先）。
- “二进制精确由 4c29f40 源码构建”：**UNKNOWN**（无 vcs.revision，版本串是 ldflags，无法仅凭二进制证明）。

### manifest 五件套对齐

单真相源：`reports/bridge-promote-manifest-20261219.md` 与 `reports/deploy-manifest-evidence-20261219-manifest.json`；组件固定为 `bridge_image`、`acp_remote`、`lease_bin`、`local_bin`、`colab_harness`。

| 组件 | 本机观测（2026-12-21） | 状态 |
|---|---|---|
| `bridge_image` | 无 docker/podman/nerdctl；无 `BRIDGE_IMAGE_REF`/`CONTROL_IMAGE` 可读值 | **UNKNOWN**（控制面镜像，不在本机） |
| `acp_remote` | `/usr/local/bin/acp-remote` 不存在；`BRIDGE_ACP_REMOTE_BIN` 未设置 | **UNKNOWN** |
| `lease_bin` | `/data` 不存在；`/data/lease/bin/bridge` 不存在 | **UNKNOWN** |
| `local_bin` | `/usr/local/bin/bridge` = `bridge 4c29f40`，sha256 `141b2fd0...f1112420` | **观测 PASS**（与既有 manifest 完全一致）；**对 53f7c50 目标 FAIL** |
| `colab_harness` | `/work/colab-lab/harness` 存在；无 VERSION/version sidecar | **tag UNKNOWN**（不拿 git HEAD 冒充 tag） |

`reports/deploy-manifest-evidence-20261219-manifest.json` 原文片段：

```json
"local_bin": {
  "version": "bridge 4c29f40",
  "sha256": "141b2fd0bce2d9fd5bca7d3352e8cb112e4aea1871409835dab886fed1112420"
}
```

结论：五件套**不能**对齐到 53f7c50。只有 `local_bin` 可观测，且它明确是 4c29f40；其余四件 UNKNOWN；整体 comparison = **UNKNOWN**，不得判 PASS。

## 最小修、阻塞与下一步

- 第 1、2 项：**无代码可修**。它们是契约要求的拒绝；错误在 canary53 的人工判定（把预期拒绝记成 FAIL）。最小“修”是更正判定与报告，不改 broker 策略。
- 第 3 项：**本 lane 不可修**。确切阻塞：
  - 运行中的 `/usr/local/bin/bridge` 是租约宿主镜像的一部分（mtime 2026-12-21 08:09），替换/重启会中断当前 `bridge serve` 会话；
  - 本机没有 53f7c50 的构建产物，也没有控制面镜像运行时（docker/podman/nerdctl 均 absent），无法从本 lane 生成或验证 53f7c50 工件；
  - 五件套中四项在本机不可观测。
- 下一步（owner: deploy/lease-host 镜像与发布方）：
  1. 用 53f7c50 构建并发布 bridge 工件，更新租约宿主镜像/`local_bin`；
  2. 给 `bridge version --full` 补 commit 握手（或保证 buildvcs 记录 `vcs.revision`），让二进制身份可自证；
  3. 之后重跑 canary，并在五件套 manifest 里记录 `bridge_image`/`acp_remote`/`lease_bin`/`local_bin`/`colab_harness` 的实际值；
  4. 在完成前，任何“53f7c50 canary PASS”的结论都无效（本机声明身份是 4c29f40）。

## 新问题

1. **canary53 判定与 gate 契约冲突**：other-repo 403 和 delete 403 被记为 FAIL，而 `docs/deploy-canary-gate-20261217.md`、`deploy/deploy_canary_gate.py` 及测试都把 denial 视为 PASS。需要统一 canary 模板/人工判定口径。
2. **运行二进制落后 main 1001 个提交且无版本握手**：`local_bin=4c29f40`，`main=53f7c50`；五件套多为 UNKNOWN。部署身份不可证。
3. **无仓级 PLAN 文件**：欠账目前只能记在报告里（见下节 PLAN）。

## 真实接口调用 / 模块冒烟

本 lane **未改代码**，模块冒烟不适用（不以 unit/build 冒充）。已执行的真实接口调用：

| 模块/接口 | 确切命令 | rc / 结果 |
|---|---|---|
| broker git ls-remote（bridge） | `git ls-remote https://code.stickland.top/.../stickland1101/bridge.git HEAD` | rc=0，`53f7c508... HEAD` |
| broker git ls-remote（newapi） | 同上，换 `newapi.git` | rc=128，HTTP 403 |
| broker git ls-remote（one-agent） | 同上，换 `one-agent.git` | rc=128，HTTP 403 |
| bridge 版本 | `/usr/local/bin/bridge --version` | rc=0，`bridge 4c29f40` |
| bridge 版本（full） | `/usr/local/bin/bridge version --full` | rc=0，`bridge 4c29f40`（无 commit） |
| bridge 凭据自检 | `/usr/local/bin/bridge cred doctor -json` | rc=0，`ready=true`，`version=4c29f40` |
| 二进制度量 | `go version -m /usr/local/bin/bridge`; `sha256sum /usr/local/bin/bridge` | rc=0；path=`.../cmd/bridge`；sha=`141b2fd0...` |

## 全流程

### 触碰的资源

| 资源 | 之前 | 处理 |
|---|---|---|
| `/work/bridge` | 存在（共享 checkout） | 只读 Gate0 检查，未修改 |
| `/work/bridge-canaryscope-1649` | 不存在 | 隔离 clone 创建；本 lane 唯一工作树 |
| `/tmp/lane-canaryscope-1649` | 不存在 | `mkdir`；checkpoint 等会话文件 |
| `/work/bridge-canary53-1633`、`/tmp/lane-canary53-1633` | 存在（他 lane） | 只读证据，未修改 |
| 远端 `fix/canary53-scope-version-20261221` | 不存在 | 本 lane 创建并推送（只此分支） |
| lane inbox | 不存在 | 通过 `lane_notify` 创建 start/milestone/done 事件 |

### 缺失时怎么办

- 隔离目录缺失 -> clone；`origin/main` 本地落后 -> `git fetch origin main`（未 unshallow）。
- `/data`、`acp-remote`、容器运行时缺失 -> 对应五件套项记 UNKNOWN，不猜测、不伪造 PASS。
- 仓级 PLAN 文件缺失 -> 在本报告写 PLAN 节，作为当前唯一记录。

### PLAN（欠账）

- **P1**: 若业务需要 `newapi`/`one-agent` 等跨仓读取，为每仓单独发放 capability/lease grant，并在 `four_repo_read` 用 per-repo 命令；不要复用 bridge grant。
- **P2**: 探针分支清理：合入 beta 后走 beta-bound merge grant + ancestry 清理，或运维带外删除；不放宽 delete 策略。
- **P3**: 用 53f7c50 重建并部署租约宿主 `bridge` 二进制；补 commit/version 握手；更新五件套 manifest。
- **P4**: 统一 canary 判定口径：exact-repo 他仓 403、未合入分支 delete 403 均记 PASS/expected，不记 FAIL。
- **P5**: 建立仓级 `PLAN.md` 后迁移以上欠账；当前无该文件。

## 凭据

只按名称检查 `BRIDGE_CRED_*`（7 个键存在），未打印/复制任何 token 值；所有 git 流量经 capability broker/insteadOf，未匿名直连 GitHub 私仓；报告、提交、远端 URL 中均无凭据。
