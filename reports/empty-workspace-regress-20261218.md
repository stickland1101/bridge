# 新租约空工作区回归调查（2026-12-18）

- lane：`fix/empty-workspace-regress-20261218`
- 结算 marker：`EMPTY-WS-REGRESS-20261218-DONE`
- 主机：`023f7a9cb1ff`（Colab VM，`HOME=/tmp`，cwd `/work/bridge`）
- 基线：`beta` @ `094f6461c632f807bdaf3f7b7530860981edff1b`
- 隔离 checkout：`/work/bridge-emptyws-20261218-a7f3c9`
- 会话临时目录：`/tmp/lane-emptyws-regress-20261218-a7f3c9`
- 变更范围：仅新增本调查报告；**未改运行时代码**（纯调查）

## 结论（分类：injection / lease bootstrap）

**根因 = 新租约 bootstrap 注入缺失（部署/合并缺口），不是 `insteadOf` 注入回归，也不是 broker 读能力故障。**

1. 当前租约 bootstrap 落盘目录 `/work/.colab-lab` 只有 `harness/okx_hygiene.py`，没有
   `/work/.colab-lab/workspace-provision.json`；`/work/bridge` 只有 `.pi/`，四个仓库
   `/work/{bridge,colab-lab,newapi,one-agent}` 都没有 `.git`。
2. `colab-lab` 的四仓 bootstrap provisioning 修复 `af5361d`
   (`fix(provisioning): lease-bootstrap shallow clone for four repos with per-repo degrade`)
   于 `2026-12-17 15:55:03 UTC` 提交，`6d1c959` 于 `18:04:44 UTC` 合入 `beta`；但本机
   `colab-lab` 克隆（19:53 UTC 前拉取）的 `main` 是
   `aefb18c 2026-12-17 22:19:25 +0800`（`14:19:25 UTC`），**`main` 不含 `af5361d`**，
   `harness/colab_templates.py` / `harness/provider_bootstrap.py` 在 `main` 均无
   `run_workspace_provision` 调用，`beta` 才有。
3. 执行端 `/usr/local/bin/bridge` 自报 `bridge 4c29f40`，与 bridge `main`
   (`4c29f407...`) 一致，而 bridge `beta` 已到 `094f646`。本租约 `/work` 目录创建于
   `19:28 UTC`（晚于 colab-lab 修复合入 beta 的 `18:04 UTC`），但完全没有
   provisioning 状态文件，说明 admin/bootstrap 侧跑的是未含该修复的 `main` 构建，
   且未重建镜像/滚动重启 admin。四仓 canary 的通过结果没有覆盖到当前部署版本。
4. 次要约束（不是本次空工作区直接原因，但会影响部署后四仓验收）：当前在线
   capability 是 exact-repo，仅允许 `stickland1101/bridge`；对 `colab-lab` 的
   `git ls-remote` 返回 403。即使把 provisioning 部署到新租约，若 bootstrap 没有逐仓
   capability/lease token map，其余三个仓仍会按单仓降级为 `auth_or_403`。

### 为什么表现为新租约 Gate0 BLOCKED

bridge `main`（`4c29f40`）已含 `c2ef67a`（`2026-12-17 08:11 UTC`，
`fix(checkout-gate): skip unsafe roots, allow empty workspaces, self-heal bad quarantine`）：
`cmd/acp-remote/main.go` 对“空工作区缺 `.git`”打印
`DISPATCH-CHECKOUT-ALLOW-EMPTY` 并降级放行，测试
`TestCheckoutGateAllowsEmptyWorkspace` 明确要求空工作区不重推、不隔离。该策略的前置
假设是“租约 provisioning/cred clone 会准备 `/work/<repo>`”；当 colab-lab 部署的
`main` 还缺 `af5361d` 时，空租约不再被 `checkout_not_ready` 隔离，而是被派发给
lane，随后 lane 在 Gate0 发现 `/work/<repo>` 无 `.git` 并结算 BLOCKED。

因此本 lane 不能从 bridge 仓修根因：修复代码在 `stickland1101/colab-lab`，本 lane
capability 对 `colab-lab` 403，且按约束不直推 `main`、只推自己的 fix 分支。
在 bridge 侧重新收紧空工作区门会回退 `c2ef67a` 的既有设计与测试，且仍无法凭空
产生 `.git` checkout。应在 colab-lab 侧合并 `beta` 到 `main`（含
`af5361d`/`6d1c959`）并重建/重启 admin 镜像，同时配置四仓逐仓 capability。

## 假设表（probe 证据）

| 假设 | 证据 | 判定 |
| --- | --- | --- |
| H1 `insteadOf`/credential helper 注入回归 | `/tmp/.gitconfig` 281B 存在，`credential.helper=!cred-git-helper`，GitHub/CNB 两组 `url.*.insteadOf` 均存在；`git ls-remote --get-url` 得到 broker 重写 URL；`bridge cred doctor -json -capability-only` 返回 `ready=true`、`broker healthz HTTP 200` | **排除** |
| H2 租约 bootstrap 未执行四仓 provisioning（部署缺口） | `/work/.colab-lab/workspace-provision.json` 缺失；`/work/{colab-lab,newapi,one-agent}` 不存在；colab-lab `main` 无 `run_workspace_provision`，`beta` 有；主机 bridge 版本等于 `main`；目录时间晚于 beta 合入时间 | **确认（根因）** |
| H3 broker 读路径/写能力整体坏了 | 认证 `git ls-remote` bridge 成功（HEAD `4c29f40`、beta `094f646`）；`git clone --depth 1 --branch beta` rc=0；向 `fix/*` 测试分支 push rc=0；仅删除 ref 返回 403（策略禁止 delete） | **排除为本次根因**；存在 exact-repo 跨仓 403 限制 |
| H4 provisioning 跑了但四仓全部失败 | 没有任何 `workspace-provision.json` 状态文件、没有 `/work` 下四仓目标；部署侧 `main` 模板根本没有调用入口 | **排除** |

## Gate0 与有序证据（逐字、已脱敏）

### 1) 正面的工作区检查

```text
$ hostname
023f7a9cb1ff
$ pwd
/work/bridge
$ ls -la /work
total 636
drwxr-xr-x  8 root root   4096 Dec 17 19:45 .
drwxr-xr-x  1 root root   4096 Dec 17 19:28 ..
drwxr-xr-x  3 root root   4096 Dec 17 19:28 .cache
drwxr-xr-x  3 root root   4096 Dec 17 19:28 .colab-lab
drwxr-xr-x  4 root root   4096 Dec 17 19:28 .executor
drwxr-xr-x  3 root root   4096 Dec 17 19:35 bridge
drwxr-xr-x  3 root root   4096 Dec 17 19:28 codexacp
drwxr-xr-x 16 root root   4096 Dec 17 19:53 colab-lab-kaggle-shaping-conflict-20261218
-rwxr-xr-x  1 root root 615756 Dec 17 19:28 pi-acp-pkg.cjs
$ ls -la /work/bridge
total 12
drwxr-xr-x 3 root root 4096 Dec 17 19:35 .
drwxr-xr-x 8 root root 4096 Dec 17 19:45 ..
drwxr-xr-x 2 root root 4096 Dec 17 19:47 .pi
$ for r in bridge colab-lab newapi one-agent; do test -d /work/$r/.git && echo "$r .git=dir" || echo "$r .git=missing"; done
bridge .git=missing
colab-lab .git=missing
newapi .git=missing
one-agent .git=missing
$ find /work -maxdepth 3 -name .git
/work/colab-lab-kaggle-shaping-conflict-20261218/.git
$ df -Pk /work /tmp
Filesystem     1024-blocks    Used Available Capacity Mounted on
overlay          112947452 3777004 109154064       4% /
overlay          112947452 3777004 109154064       4% /
# 109154064 KiB ≈ 104.1 GiB 可用（>= 20 GiB，Gate0 通过）
```

### 2) 环境键名（仅键名，无值）、HOME/cwd、Git 配置（已脱敏）

```text
HOME=/tmp
PWD=/work/bridge
$ env | cut -d= -f1 | grep -E '^(BRIDGE_CRED_|BRIDGE_TASK_ID$|BRIDGE_TRACE_ID$|CAPAB)' | sort
BRIDGE_CRED_EXPIRES
BRIDGE_CRED_ID
BRIDGE_CRED_LANE
BRIDGE_CRED_LEASE
BRIDGE_CRED_MAX_EXPIRES
BRIDGE_CRED_TOKEN
BRIDGE_CRED_URL
BRIDGE_TASK_ID
BRIDGE_TRACE_ID
$ ls -l /tmp/.gitconfig /root/.gitconfig
-rw-r--r-- 1 root root 281 Dec 17 19:44 /root/.gitconfig
-rw-r--r-- 1 root root 281 Dec 17 19:47 /tmp/.gitconfig
$ git config --global --list
credential.helper=!cred-git-helper
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof=https://github.com/
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof=git@github.com:
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof=https://cnb.cool/
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof=git@cnb.cool:
$ git ls-remote --get-url https://github.com/stickland1101/bridge.git
https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
$ /usr/local/bin/bridge cred doctor -json -capability-only
# 摘要（无 token）：ok=true ready=true mode=full version=4c29f40 features=dispatch-env,git-helper,lease；
# checks: env 7/7 keys, helpers helper+lease present, gitconfig credential.helper=capability helper,
# broker-remote insteadOf present, staged-pat no staged PAT on disk, static-token-env none, broker healthz HTTP 200
```

### 3) provisioning 状态与部署版本证据

```text
$ ls -la /work/.colab-lab /work/.colab-lab/harness
total 16
drwxr-xr-x 3 root root 4096 Dec 17 19:28 .
drwxr-xr-x 3 root root 4096 Dec 17 19:28 ..
drwxr-xr-x 2 root root 4096 Dec 17 19:28 harness
-rw------- 1 root root   65 Dec 17 19:28 pi-acp-pkg.sha256
/work/.colab-lab/harness:
total 40
drwxr-xr-x 2 root root 4096 Dec 17 19:28 .
drwxr-xr-x 3 root root 4096 Dec 17 19:28 ..
-rw-r--r-- 1 root root 30889 Dec 17 19:28 okx_hygiene.py
$ test -e /work/.colab-lab/workspace-provision.json; echo rc=$?
rc=1
$ /usr/local/bin/bridge version
bridge 4c29f40
$ git ls-remote https://github.com/stickland1101/bridge.git refs/heads/main refs/heads/beta
094f6461c632f807bdaf3f7b7530860981edff1b	refs/heads/beta
4c29f4071923f937ac4be9c7ca7b4feb0636055c	refs/heads/main
```

colab-lab 本地克隆快照（拉取于本租约 19:53 UTC 前，之后当前 capability 对 colab-lab
返回 403，无法刷新远端）：

```text
main aefb18c 2026-12-17 22:19:25 +0800 Merge pull request #2 from stickland1101/fix/cred-doctor-output-20261217
beta 761754c 2026-12-17 19:12:31 +0000 Merge fix/kaggle-stagger-backtest-20261218 (a3afa50) into beta
af5361d ancestry:
refs/heads/main has_af5361d=no
refs/remotes/origin/beta has_af5361d=yes
beta provision symbols:
refs/remotes/origin/beta:harness/colab_templates.py:828:def run_workspace_provision(work_root="/work", **kwargs):
refs/remotes/origin/beta:harness/colab_templates.py:2313:workspace_provision_state = run_workspace_provision(work_root="/work")
refs/remotes/origin/beta:harness/provider_bootstrap.py:1515:    workspace_provision_state = run_workspace_provision(work_root="/work")
main provision symbols:
absent_on_main
```

### 4) 手工替代路径验证（只读 + 写分支 + 删除 403）

```text
$ git ls-remote https://github.com/stickland1101/bridge.git HEAD refs/heads/beta
4c29f4071923f937ac4be9c7ca7b4feb0636055c	HEAD
094f6461c632f807bdaf3f7b7530860981edff1b	refs/heads/beta
$ git clone --depth 1 --branch beta https://github.com/stickland1101/bridge.git /tmp/lane-emptyws-probe/bridge
Cloning into '/tmp/lane-emptyws-probe/bridge'...
rc=0
# 初始 beta 克隆 HEAD: b0a7049 docs(report): settle MERGE-BRIDGE-BATCH-F-DONE
# 隔离 checkout 再次 clone:
$ git clone --depth 1 --branch beta https://github.com/stickland1101/bridge.git /work/bridge-emptyws-20261218-a7f3c9
rc=0
$ git -C /work/bridge-emptyws-20261218-a7f3c9 rev-parse HEAD
094f6461c632f807bdaf3f7b7530860981edff1b
$ git -C /tmp/lane-emptyws-probe/bridge log --oneline -2
a0376d2 probe: empty workspace write check 20261218
b0a7049 docs(report): settle MERGE-BRIDGE-BATCH-F-DONE
$ git push origin HEAD:refs/heads/fix/emptyws-writecheck-20261218
# rc=0
To https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
 * [new branch]      HEAD -> fix/emptyws-writecheck-20261218
$ git ls-remote origin refs/heads/fix/emptyws-writecheck-20261218
a0376d27ee3f973512f3eae9db74f182ea1e24fd	refs/heads/fix/emptyws-writecheck-20261218
$ git push origin :refs/heads/fix/emptyws-writecheck-20261218
error: RPC failed; HTTP 403 curl 22 The requested URL returned error: 403
send-pack: unexpected disconnect while reading sideband packet
fatal: the remote end hung up unexpectedly
rc=1
$ git push origin HEAD:refs/heads/probe/emptyws-writecheck-20261218
error: RPC failed; HTTP 403 curl 22 The requested URL returned error: 403
send-pack: unexpected disconnect while reading sideband packet
fatal: the remote end hung up unexpectedly
rc=1
# 说明：默认 ref policy 允许 fix/feat 分支写，拒绝 probe/* 和 ref 删除；测试分支
# fix/emptyws-writecheck-20261218 因 delete=403 留在远端，需集成侧清理。
$ git ls-remote https://github.com/stickland1101/colab-lab.git HEAD
fatal: unable to access 'https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/colab-lab.git/': The requested URL returned error: 403
rc=128
```

## Smoke

**pure investigation, no smoke**

本 lane 未修改运行时代码，仅新增调查报告。真实接口 probe 证据见上节：
`bridge cred doctor` rc=0 / `ready=true` / broker healthz HTTP 200；
认证 `git ls-remote` rc=0；`git clone --branch beta` rc=0（两次）；
`git push` 到 `fix/*` rc=0；`:delete` rc=1（HTTP 403）；
`git ls-remote` colab-lab rc=128（HTTP 403）。

## 修复/部署建议（根因不在本仓）

1. **colab-lab 仓**：把 `beta`（含 `af5361d`、`6d1c959`）合入 `main`；重建并推送
   `ghcr.io/stickland1101/colab-lab:<new-tag>`，滚动重启 admin 容器。
2. **验证新 lease**：重启后等新 lease 启动，检查
   `/work/.colab-lab/workspace-provision.json` 存在且
   `__BRIDGE_WORKSPACE_PROVISION__` 日志出现；逐仓检查
   `/work/{bridge,colab-lab,newapi,one-agent}/.git` 和 HEAD。
3. **四仓 capability**：按 `docs/PROVISIONING-4REPO-20261217.md` 与
   `reports/cred-beta-push-scope-20261216.md`，给四个 exact repo 分别签发 lease/
   declaration（或配置 `BRIDGE_CRED_LEASE_TOKEN_MAP` / `BRIDGE_CRED_FOLDER_REPO_MAP`），
   否则 bootstrap 虽运行，除当前 capability 对应仓外仍会降级 `auth_or_403`。
4. **不要**用 wildcard capability 或复用单一 repo token 来“假绿”四仓验收；canary 的
   `capability_exact_repo` 检查必须仍验证跨仓 403。

## 新问题（New issues）

1. **在线 capability exact-repo 限制导致跨仓 403**：当前 token 仅绑定
   `stickland1101/bridge.git`，`git ls-remote .../colab-lab.git` 返回 403；即使修复
   provisioning 部署上线，没有四仓逐仓 capability 时只能成功克隆 bridge，其余三仓
   会降级。已通过 `lane_notify`（milestone seq=1）上报。
2. **测试分支无法删除，遗留远端**：写能力探测分支
   `fix/emptyws-writecheck-20261218` @ `a0376d2` 已成功推送；删除请求返回 HTTP 403
   （broker 默认 `delete=false` / ref policy），需要集成侧清理。已如实记录，不做绕过。
3. **部署版本漂移**：本机 `/usr/local/bin/bridge` 为 `main` 的 `4c29f40`，而 bridge
   `beta` 已到 `094f646`；colab-lab admin 也同样停在未含 provisioning 的 `main`。
   本次已通过手工隔离 checkout 完成证据收集，但新租约四仓 bootstrap 需先修复部署漂移。
