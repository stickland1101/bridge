# CRED-RESIGN-REFRESH-E2E-20261218

Marker: `CRED-RESIGN-REFRESH-E2E-DONE`

- Lane: `fix/cred-resign-refresh-e2e-20261218`
- Branch: `fix/cred-resign-refresh-e2e-20261218`
- Base: bridge `origin/main` = `4c29f4071923f937ac4be9c7ca7b4feb0636055c`
- 执行主机：隔离容器 `40052c1ecfb0`（迁移后当前主机 `023f7a9cb1ff`；均不等于控制主机 `hcss-ecs-47d5`）
- 凭据：全程 capability broker，未回显/落盘任何真实 token；日志输出按 `cbt_*` 脱敏。

## 会话迁移与磁盘现状（如实记录）

本次任务在收尾前发生会话迁移（网关错误，旧租约传输中断）：

- 迁移前隔离目录 `/tmp/lane-cred-resign-refresh-e2e-20261218/` 中的本地 broker、日志、测试输出、clone 与 worktree 在迁移后已不在当前主机（`lane_dir=MISSING`）。
- 迁移前已推的 checkpoint 分支仍在远端：`fix/cred-resign-refresh-e2e-20261218@7fc5df7499921249aa976ec57d724411b9238c96`（通过 `git ls-remote` 与隔离 clone 核实）。
- 本报告中的 E2E/测试证据来自迁移前实际执行并已记录在会话中的命令/结果；不声称旧主机本地日志文件当前仍存在，也没有重跑整套 E2E 来掩盖丢失。
- 迁移后当前主机重新通过 Gate0：`hostname=023f7a9cb1ff`、`/work` 存在、`df -h /work` 可用 107G；GitHub rewrite 仍在；隔离 clone 该分支成功并用其提交本报告。

## Gate0 与 clone 配方

迁移前首次检查：

- `hostname` = `40052c1ecfb0`（≠ `hcss-ecs-47d5`）；`/work` 存在；`/work/bridge` 无 `.git`，未改共用 checkout。
- `df -h /work`：overlay 108G total，105G available（≥20G）。
- `git config --get-regexp insteadof`（已存在，无需手动补）：
  - `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof https://github.com/`
  - `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof git@github.com:`
  - `url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof https://cnb.cool/`
  - `url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof git@cnb.cool:`
- 隔离目录：`/tmp/lane-cred-resign-refresh-e2e-20261218/`；未匿名 clone 私仓，未改生产配置。
- 迁移后复检：`hostname=023f7a9cb1ff`、`/work` 存在、`df -h /work` 可用 107G，rewrite 同上。生产 broker `healthz` HTTP 200 `{"ok":true}`。

## 先核 resign 分支与 beta/main 关系

- 通过 broker rewrite `git ls-remote https://github.com/stickland1101/bridge.git refs/heads/main refs/heads/beta`：
  - `refs/heads/main` = `4c29f4071923f937ac4be9c7ca7b4feb0636055c`
  - `refs/heads/beta` = `b0a70491d83cb8017b6041ba2f5c72719a4ae202`
- bridge 仓库中不存在 `0f1696b`（`git cat-file -t 0f1696b` 非有效对象），也没有匹配 resign/refresh/expire 的 bridge 分支。
- `resign@0f1696b` 实际位于 colab-lab 仓库（已有本地对象只读核对，未改他人 checkout）：
  - `0f1696bdd0f92b1941dec74d7622683962848cbb 2026-12-17 16:27:05 +0000 fix(cred): renew/resign expired capability before refresh`
  - `origin/fix/cred-refresh-resign-20261217` = `0f1696b`；`origin/beta` = `761754c`；`git merge-base --is-ancestor 0f1696b origin/beta` rc=0；`origin/main` = `aefb18c`。
  - 改动 8 文件 +1671/-90，含 `harness/gitcred_capability.py`、`harness/executor_lease.py` 及 `tests/test_cred_refresh_resign_20261217.py` 等。
- 结论：resign 提交属于 colab-lab 侧；bridge 侧本次用 `main@4c29f40` 的 lease/bootstrap/renew 实现做真实验证。

## 隔离本地 broker 环境与限制

为避免改生产配置、避免销毁生产 lease，迁移前在隔离目录启动真实本地 broker（bridge `main@4c29f40` 构建的两个二进制）：

- 二进制：`/tmp/lane-cred-resign-refresh-e2e-20261218/bin/bridge`（`bridge dev`）与 `bin/cred-broker`。
- 本地 broker：data plane `127.0.0.1:58921`，admin unix socket 权限 `0600`，`lease_bootstrap:true`、`bundle_push:false`，entry `git/github`，upstream 为生产 broker `https://code.stickland.top/v1/cred/v1/git/git/github`。
- 本地 lease spec：repo `stickland1101/bridge.git`、ttl_s 360、max_ttl_s 720、renew_interval_s 30、max_renews 3；grant 仅 `fetch/push`、`force:false`、`delete:false`、`ref_allow refs/heads/fix/*, feat/*, beta, crawl/*`。
- **重要边界**：过期→重签是在隔离本地 broker（bridge main 实现）上真实完成的，不是生产已部署 broker 上完成；本地 entry 转发目标仓读写时复用当前生产 lease capability。本地 broker 仅监听回环、未改生产配置。
- 数据路径使用 canonical 形态：`.../v1/git/git%2Fgithub/stickland1101/bridge.git`（裸探 `BRIDGE_CRED_URL` 不是数据面路径）。

## 四项分开判定

| 项目 | 判定 | 依据/边界 |
|---|---|---|
| spawn | **PARTIAL / 完整远端 spawn UNKNOWN** | 隔离执行 `bridge cred refresh-lane` rc=0，shims/gitconfig/rewrite 均 ok；`bridge cred doctor` rc=0。未实际触发远端 colab/ACP worker spawn，故完整 spawn 不报 PASS。 |
| capability（过期→重签） | **PASS（隔离本地 broker） / UNKNOWN（生产部署）** | 过期后旧 cap `self` HTTP 401 `token-expired`；直接 renew rc=1 `status=401 code=token-expired`；colab `ensure_fresh` 实际走 `action=bootstrap`，拿到新 id/新 token/新 expiry，`self` HTTP 200。生产数据面 `capability/renew|revoke|list` 均 404（仅 admin plane），本 lane 无生产 admin socket 且不得改生产/等生产过期，因此生产部署上的过期重签未观测 → UNKNOWN。 |
| 读 | **PASS** | 新 capability 通过 broker 路径 clone 目标仓 rc=0；checkout `origin/main@4c29f40` rc=0；生产 rewrite `ls-remote` 可读 main/beta/本 lane 分支。 |
| push | **PASS（测试分支 push）；delete 按策略 403 如实记录** | 新 capability push 本 lane 分支 rc=0（`7fc5df7`）；分支已由远端 `git ls-remote` 复核存在。delete 尝试 rc=1 HTTP 403，broker audit `code=delete-denied`（grant `delete:false`），分支保留作为交付分支；不把删除成功记为 PASS。 |

## 冒烟节（模块 + 确切命令 + 脱敏原文结果）

> 以下命令均在迁移前隔离目录真实执行；本地日志文件因会话迁移丢失，结果原文取自迁移前命令输出记录。

### 1. colab-lab 0f1696b `gitcred_capability.ensure_fresh`（真实过期→重签）

环境：本地 broker lease1（id `f40f90cda683`，expires `2026-12-17T19:38:36Z`，max `19:44:36Z`），UTC 实际等到 `19:38:37Z` 过期后运行：

```bash
cd /tmp/lane-cred-resign-refresh-e2e-20261218/colab-src
python3 /tmp/lane-cred-resign-refresh-e2e-20261218/run_expired_resign.py
```

脱敏结果原文摘要：

- 旧 cap `GET /v1/capability/self`：`http=401`，body `{"code":"token-expired","entry":"","hint":"capability ttl elapsed","op":"self","scope":""}`。
- 直接 CLI renew（`bridge cred lease renew -lease lease-cred-resign-refresh-e2e-20261218 -lane lane-cred-resign-refresh-e2e-20261218`）：
  - `rc=1`
  - stderr `cred-lease: renew: cred-lease: broker refused status=401 code=token-expired hint=capability ttl elapsed`
- `ensure_fresh`（colab 0f1696b 实现，默认 margin 300s）成功：
  - `{"ok":true,"action":"bootstrap","state":"fresh","renewed":true,"updated":true,"expires":"2026-12-17T19:44:38Z","new_id":"039cdeb3df22","new_expires":"2026-12-17T19:44:38Z","new_max_expires":"2026-12-17T19:50:38Z","token_changed":true,"id_changed":true}`
- 新 cap `GET /v1/capability/self`：`http=200`，`id=039cdeb3df22`，`renew_count=0`，grants：`entry git/github, ops [fetch push], force false, delete false, ref_allow [refs/heads/fix/*, refs/heads/feat/*, refs/heads/beta, refs/heads/crawl/*]`。

### 2. bridge `cred doctor` / `cred install`（过期状态与安装 shim）

```bash
BRIDGE_CRED_ADMIN_SOCKET=.../broker/admin.sock ...
bridge cred install -dir .../doctor/bin
PATH=.../doctor/bin:$PATH bridge cred doctor -json -capability-only
```

- install：`rc=0`，`CRED-INSTALL-OK dir=.../doctor/bin bridge=.../bin/bridge`。
- 在**已过期**旧 capability 上 doctor：`rc=0`，`{"ok":true,"ready":true,"mode":"full","broker_url_host":"127.0.0.1:58921"}`；`env 7/7 keys`、`helpers helper+lease present`、`gitconfig credential.helper = capability helper`、`broker healthz HTTP 200`。
- 这暴露一个真实新问题：bridge doctor 本身不检查 expiry，过期 cap 也会报 `ok=true ready=true`（详见新问题节）。

### 3. spawn/dispatch 刷新冒烟（`bridge cred refresh-lane`）

新 capability 下，使用隔离 `HOME`/`GIT_CONFIG_GLOBAL`/`install-dir`/`staged-dir`，避免触碰生产配置：

```bash
bridge cred refresh-lane -json -bridge-path .../bin/bridge \
  -install-dir .../spawn/bin -staged-dir .../spawn/staged \
  -broker-url "$BRIDGE_CRED_URL"
bridge cred doctor -json -capability-only
```

脱敏结果原文：

- refresh-lane `rc=0`：`{"event":"","lease":"local","kind":"refresh","action":"refresh_lane","result":"ok","key_count":0,"old_running_version":"dev","disk_version":"dev","refresh_action":"refreshed","shims_ok":true,"staged_scrubbed":1,"staged_clean":true,"gitconfig_scrubbed":1,"gitconfig_ok":true,"git_remote_rewrite":1,"git_remote_rewrite_ok":true,"git_rewrite_proof":"sha256:e473213b742c00a272fd8939f312ce91f0c94e564a18842b58df81bc62ce7fde","update_mode":"atomic_replace_no_restart","serve_restart":"skipped","in_flight_preserved":true}`
- doctor `rc=0`：`ok=true, ready=true, mode=full, broker_url_host=127.0.0.1:58921`；8 项检查全 ok（env 7/7、helpers、gitconfig、broker-remote、staged-pat、static-token-env、version、broker healthz 200）。

### 4. 新 capability clone 目标仓 + push 本 lane 测试分支 + delete 403

```bash
# 用新 capability，隔离 HOME/GIT_CONFIG_GLOBAL；走 broker canonical URL
git clone --single-branch --branch main \
  http://127.0.0.1:58921/v1/git/git%2Fgithub/stickland1101/bridge.git .../e2e-clone
git checkout -b fix/cred-resign-refresh-e2e-20261218 origin/main
git commit -m "docs(report): checkpoint cred resign refresh E2E probe"
git push -u origin fix/cred-resign-refresh-e2e-20261218
git push origin --delete fix/cred-resign-refresh-e2e-20261218
```

脱敏结果原文：

- clone `rc=0`：`Cloning into '.../e2e-clone'...`
- checkout `rc=0`：`branch=fix/cred-resign-refresh-e2e-20261218 head=4c29f40`
- commit `rc=0`：`commit=7fc5df7`
- push `rc=0`：`branch 'fix/cred-resign-refresh-e2e-20261218' set up to track 'origin/fix/cred-resign-refresh-e2e-20261218'`；`* [new branch] fix/cred-resign-refresh-e2e-20261218 -> fix/cred-resign-refresh-e2e-20261218`
- delete `rc=1`：
  - `error: RPC failed; HTTP 403 curl 22 The requested URL returned error: 403`
  - `send-pack: unexpected disconnect while reading sideband packet`
  - `fatal: the remote end hung up unexpectedly`
  - 本地 broker audit：`{"actor":"lane","code":"delete-denied","decision":"deny","op":"push","ref":"refs/heads/fix/cred-resign-refresh-e2e-20261218","repo":"stickland1101/bridge.git","result":"denied","token_id":"039cdeb3df22"}`（不含 token；grant `delete:false`，403 与策略一致）。
- 复核远端（生产 rewrite）`git ls-remote`：分支存在 `7fc5df7499921249aa976ec57d724411b9238c96 refs/heads/fix/cred-resign-refresh-e2e-20261218`；main `4c29f407...`；beta `b0a70491...`。
- 迁移后当前主机隔离 clone 该分支 `rc=0`，`branch=fix/cred-resign-refresh-e2e-20261218 head=7fc5df7`，用于提交最终报告。

### 5. 相关测试

迁移前已执行（日志文件随旧主机丢失，结果如下）：

```bash
cd .../colab-src && python3 -m pytest -q tests/test_cred_refresh_resign_20261217.py
# 13 passed in 1.58s ; rc=0
cd .../work && go test ./internal/credbroker -run 'Test(Lease|Capability.*Self|StoreRenew|BrokerRefDelete)' -count=1
# ok github.com/stickland1101/bridge/internal/credbroker 0.482s ; rc=0
```

## 新问题节

1. **bridge `cred doctor` 对已过期 capability 误报 ready**：在旧 cap 已过期（`self` 401 `token-expired`、renew 401）时，`bridge cred doctor -json -capability-only` 仍 `rc=0, ok=true, ready=true`。doctor 只探 broker `/healthz` 与 7 个 env key 是否存在，不校验 `BRIDGE_CRED_EXPIRES` 或 `/v1/capability/self` 过期状态。影响：仅依赖 doctor 的 dispatch/spawn 可能把过期 lease 判为可接收；建议 doctor 增加 expiry/self 校验（或明确要求调用方先走 ensure_fresh）。colab `ensure_fresh` 可正确重签，但 bridge 单命令 doctor 证据不足。
2. **生产部署上的过期重签 E2E 仍为 UNKNOWN**：生产数据面 `/v1/capability/renew|revoke|list` 返回 404（设计为 admin-plane only），本 lane 无生产 admin socket，且不能改生产或等生产 lease 过期破坏会话。本次在隔离本地 broker（同 `main@4c29f40`）真跑通过，但不能等价宣称生产已部署路径已验证；如需生产验收，建议安排受控 staging 或带 admin socket 的短 TTL 测试窗口。
3. **会话迁移导致本地隔离产物丢失**：迁移前 `/tmp/lane-cred-resign-refresh-e2e-20261218/` 全部消失，仅远端 checkpoint 分支 `7fc5df7` 保留；本报告基于迁移前真实命令输出重建，不伪造本地仍存在的日志。建议关键证据在运行中即时落到分支或持久存储。
4. **迁移后瞬时 HTTP 522**：迁移后首次 `git ls-remote` 经 rewrite 返回 `The requested URL returned error: 522`；重试（及后续 clone）`rc=0`，生产 broker `healthz`/`self` HTTP 200。属于瞬时网关/上游现象，记录备查。
5. **delete 403 预期分支保留**：当前 grant `delete:false`，delete 测试分支按策略被拒 403；分支 `fix/cred-resign-refresh-e2e-20261218` 作为本 lane 交付分支保留，无遗留额外测试分支。
6. **隔离本地 broker 转发边界**：本地 entry 上游指向生产 broker 并使用当前生产 lease 作为上游凭据；仅用于隔离回环测试，未改生产配置。真实目标仓读写/推送经此嵌套路径到达 GitHub，但生产 lease 的过期重签并未因此被验证。

## UNKNOWN 汇总

- 生产已部署 broker 上的过期→重签 E2E：UNKNOWN（仅完成隔离本地 broker 真实 E2E）。
- 真实远端 colab/ACP worker spawn 的凭据注入全链：UNKNOWN（仅验证 `bridge cred refresh-lane` + doctor CLI 冒烟）。
- 迁移前本地原始日志/二进制/临时文件当前是否还存在旧主机：不可达，当前主机已确认丢失；以远端分支和本报告为准。
