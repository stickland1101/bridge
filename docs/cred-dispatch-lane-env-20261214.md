# 凭据面最后一公里：租约执行端版本 + 单二进制 lane 环境注入

日期：2026-12-14
分支：`fix/cred-dispatch-lane-env-20261214`
标记：`CRED-DISPATCH-LANE-ENV-DONE`

## 1. 症状（现场证据）

在一台正在跑租约的 lane 容器里（`hostname 0bc417d8a2aa`，非控制面）核对：

| 检查项 | 实测 |
| --- | --- |
| `/usr/local/bin/bridge` 构建 | 早于 `31f1eb0`（部署前构建） |
| `cred-git-helper` / `cred-lease` | **PATH 上不存在**，`/usr/local/bin` 也没有 |
| `BRIDGE_CRED_*` | **0 个**（七个键全缺） |
| git global `credential.helper` | `store --file=/work/gitcred-stage/.git-credentials` |
| 暂存 PAT 文件 | `/work/gitcred-stage/.git-credentials` 与 `/root/.config/git/credentials` **都存在** |

也就是说：broker 侧的能力签发、拒绝矩阵、审计全部正常，**但 lane 根本用不上**。
派发下去的能力没有 helper 可以消费，git 会继续走宿主上那份静态 PAT——
而且全过程**没有任何报错**。典型表现是「token 明明发了，push 用的却是旧 PAT」。

`bridge cred doctor -no-broker` 在新二进制上能一行复现这个状态：

```
bridge <ver> credential plane (ready=false)
  [FAIL] env        0/7 keys missing=BRIDGE_CRED_URL,...,BRIDGE_CRED_LEASE
  [FAIL] helpers    cred-git-helper missing, cred-lease missing (run: bridge cred install)
  [FAIL] gitconfig  credential.helper still points at a credential store
  [FAIL] staged-pat static PAT still staged: /work/gitcred-stage/.git-credentials,...
```

## 2. 根因链（三环，缺一不可）

1. **产物分发**：凭据面只有 docker lane/executor 镜像才有——`deploy/docker/Dockerfile`
   的 executor 阶段把 `cred-lease`、`cred-git-helper` 装进 `/usr/local/bin`，
   `lane` 阶段 `FROM executor` 继承。**租约型 lane（Colab/Kaggle）不是这个镜像**，
   启动器只放一个 `bridge` 文件，所以那两个文件永远不存在。
2. **bootstrap 只刷一个文件**：colab-lab `harness/provider_bootstrap.py::ensure_bridge()`
   只比较 `/usr/local/bin/bridge` 的 sha 并下载替换，**从不安装** `cred-lease` /
   `cred-git-helper`。于是即使 `bridge` 刷新到最新，凭据面依旧是空的。
   同理 `harness/stage_bridge_bin.sh` 只把 `bridge` 放进 `bridge-bin` 卷。
3. **没有版本可见性**：旧执行端 `/healthz` 不报构建版本、不报凭据面能力。
   acp-remote 无从判断「这条租约是不是旧二进制」，只能照旧派发 →
   能力发了但用不上，静默回退到静态 PAT。

## 3. 本次改动（bridge 侧，全部默认关闭）

### 3.1 凭据面搬进单二进制（治分发）

`internal/credtools/` 现在承载两个命令的实现，`cmd/cred-lease` 与
`cmd/cred-git-helper` 退化为 10 行 wrapper（docker 镜像路径逐字节不变）。
`bridge` 因此单文件就够：

```
bridge cred git-helper [get|store|erase]     # 等价于 cred-git-helper 二进制
bridge cred lease  bootstrap|watch|renew|end # 等价于 cred-lease 二进制
bridge cred install [-dir /usr/local/bin]    # 写两个同名 shim（exec 本二进制）
bridge cred doctor [-json] [-strict] [-capability-only] [-no-broker] [-require-version V]
```

* shim 写法与 git/bootstap 里既有的 `!cred-git-helper` 完全兼容，
  所以**现有 colab 模板不用改**就指向了可用的实现。
* `bridge cred install` 幂等、只写 0755 脚本、不写任何凭据材料；
  未设置 `BRIDGE_CRED_URL` 时不改 git config，设置后同时在全局 gitconfig 写入
  `credential.helper = !cred-git-helper` 与 broker `insteadOf` 重写
  （`InstallBrokerRemoteRewrite`，覆盖 GitHub HTTPS/SSH 与 CNB）。
  目标位置已存在**真实**二进制时拒绝覆盖（除非 `-force`）。
* git helper 的约定不变：只读 `BRIDGE_CRED_TOKEN`，`store`/`erase` 不落盘，
  没 token 时静默返回（git 会 fail-closed 而不是弹交互提示）。

### 3.2 serve 启动自安装（治「旧租约不会自己好」）

`bridge serve` 启动时调用 `credtools.SelfInstall`：凭据面开启
（`BRIDGE_CRED_DISPATCH=on` 或 `BRIDGE_CRED_CAPABILITY_ONLY=on`）且
`cred-git-helper` / `cred-lease` 解析不到时，自动在 `/usr/local/bin`
（不可写则退回 binary 所在目录）补齐两个 shim，日志 `CRED-SELF-INSTALL ok ...`。
显式开关 `BRIDGE_CRED_SELF_INSTALL=on|off`。**不可写只记 `skip` 日志，不影响 serve**，
doctor 与派发门禁仍会拦住。这样一条只拿到新 `bridge` 的租约，升级即自动完成最后一公里，
**不依赖跨仓 bootstrap 改动**。

### 3.3 版本可见性（治「静默沿用旧二进制」）

* 执行端 `/healthz` 新增：`bridge_version`（公开构建号）、`cred_plane`
  （`["dispatch-env","git-helper","lease"]`）、`cred_helper`、`cred_lease`（布尔）。
  旧构建一律不报（空串/空数组），**不包含** token、密钥指纹或主机画像，免签端点的
  暴露面不变。
* acp-remote 在 `capability-only` 模式下、**签发之前**过闸
  `checkLaneCredPlane()`（`CRED-DISPATCH-LANE-STALE`）：
  1. `bridge_version` 为空 → 拒绝（旧构建：刷新执行端）；
  2. `BRIDGE_CRED_LANE_VERSION` 已设且不相等 → 拒绝；
  3. `cred_plane` 不含 `dispatch-env` → 拒绝；
  4. `cred_helper=false` → 拒绝（提示 `bridge cred install`）。
  拒绝时不签发、不返回 env，租约不会被静默沿用。
* 签发后自检七键契约：`credtools.MissingCredKeys(out)` 非空时
  `capability-only` 直接失败并撤回该 handle（`CRED-DISPATCH-ENV-SHORT`），
  绝不把短 env 交给 lane。

### 3.4 七个键与消费方

| 键 | 消费方 | 说明 |
| --- | --- | --- |
| `BRIDGE_CRED_URL` | git helper / doctor | broker 数据面根（`.../v1/cred` 或裸根，两者都探） |
| `BRIDGE_CRED_TOKEN` | `cred-git-helper` | 能力 token（`cbt_`），只进 env，不落盘 |
| `BRIDGE_CRED_EXPIRES` | 租约/续租 | 本次窗口到期（RFC3339） |
| `BRIDGE_CRED_MAX_EXPIRES` | 续租上限 | 续租不能越过它 |
| `BRIDGE_CRED_ID` | 审计关联 | 能力 id |
| `BRIDGE_CRED_LANE` | 审计关联 | lane 标识 |
| `BRIDGE_CRED_LEASE` | 续租/派生 | 所属租约 |

可选：acp-remote 也读 `BRIDGE_CRED_LEASE_SPEC`（与 `cred-lease` 同一份声明）。
设置后它在解析 dispatch 声明时本地校验 exact 单仓绑定和 `ref_allow`/`ref_deny`
子集，通配 repo 或越界 ref 直接报可读错误，不会先发 derive 再被 broker 拒；
不设置时仍由 broker 做最终子集校验。显式 lease 声明里的 `repo` 同样禁止通配。

## 4. 部署后 canary（主会话按 runbook 部署后执行）

前置：`<VER>` = 分支 head 短 sha；`<BASE>` = broker 数据面根（如
`https://code.stickland.top/v1/cred`）。

1. **二进制到位**
   ```
   /usr/local/bin/bridge version            # 期望 <VER>
   ls -l /usr/local/bin/cred-git-helper /usr/local/bin/cred-lease
   ```
2. **自检（lane 内，有 env 之后）**
   ```
   /usr/local/bin/bridge cred doctor -json -capability-only -require-version <VER>
   echo $?                                  # 必须 0；json 里 ready=true
   ```
   逐项应全 `ok`：`env`(7/7) `helpers` `gitconfig` `staged-pat` `version` `broker`。
3. **helper 真跑一遍**（不要打印 password；用 `sed` 脱敏）
   ```
   printf 'protocol=https\nhost=github.com\n\n' \
     | BRIDGE_CRED_TOKEN=$BRIDGE_CRED_TOKEN git -c credential.helper='!cred-git-helper' \
       credential fill | sed -E 's/^(password=).*/\1<redacted>/'
   # 期望 username=x-access-token + password=<redacted>
   ```
4. **矩阵（broker 侧，仓库内即可复跑）**
   ```
   go test ./internal/credbroker/ -run 'TestE2EDenyMatrix|TestE2ETokenExpiredAndRevoked|TestAuthorizeDimensions' -v
   ```
   | 场景 | 期望 | 断言点 |
   | --- | --- | --- |
   | 越权仓库 | deny `repo-not-allowed` | `TestAuthorizeDimensions/repo mismatch`、bundle `owner/other.git` |
   | 直推 `main`/`beta` | deny `protected-ref` | `TestE2EDenyMatrix/direct push to main|beta` |
   | 强制推送 | deny `non-fast-forward`，上游 ref 不动 | `.../force push` |
   | 过期 token | deny，且不可再用 | `TestE2ETokenExpiredAndRevoked` |
   | 已吊销 token | deny（幂等） | 同上 |
   | 删除 ref / 未知 entry | deny `delete-denied` / deny 行 | `.../ref deletion`、`.../unknown entry` |
   | 审计完整性 | 每行有 `token_id`、文件 0600、**无明文** | `assertNoSecrets`（禁 `cbt_`/`ghp_`/`github_pat_`/私钥头） |
5. **端到端 clone/push**
   ```
   git config --global --get-all credential.helper      # 期望 !cred-git-helper
   git clone "$BRIDGE_CRED_URL/..."  # 或既有 lane 的 URL 形式
   git push origin HEAD:refs/heads/fix/canary-<date>    # 期望成功
   git push origin HEAD:refs/heads/main                 # 期望 403 protected-ref
   ```
   日志里确认 `CRED-DISPATCH-ISSUE ... expires=... max_expires=...`，
   会话结束有 revoke 行；`cred doctor` 的 `staged-pat` 若仍报，按
   `docs/lane-gitcred-internal-20261214.md` 清掉暂存文件（本次未删，属运维动作）。
6. **旧租约验证（回归）**：把一条租约指回旧二进制，`capability-only` 下应
   出现 `CRED-DISPATCH-LANE-STALE ... version=""` 并**拒绝**，而不是静默成功。

## 5. 跨仓缺口（BLOCKED-PARTIAL）

bridge 侧已闭合；colab-lab 侧仍建议补一处（不改也能工作，因为 shim 兼容旧约定）：

* 文件 `harness/provider_bootstrap.py`
* 函数 `ensure_bridge()`（下载/替换 `/usr/local/bin/bridge` 的那段）
* 改动：sha 更新后追加一次 `/usr/local/bin/bridge cred install -dir /usr/local/bin`；
  或者在 ready 检查里调用 `/usr/local/bin/bridge cred doctor -capability-only -no-broker`，
  非 0 时把 lane 标成 `not-ready` 并重刷二进制。
* 附带建议：`harness/colab_templates.py::ensure_git_cred_capability` 的 helper 值
  保持 `!cred-git-helper` 即可（shim 已覆盖）；若想彻底不依赖 shim，可改成
  `!'/usr/local/bin/bridge' cred git-helper`。

## 6. 回滚

* 代码：`git revert` 本分支提交即可；所有新行为都在
  `BRIDGE_CRED_*` 开关之后，关掉 `BRIDGE_CRED_DISPATCH` 后与旧版逐字节一致。
* lane：`rm -f /usr/local/bin/cred-git-helper /usr/local/bin/cred-lease`
  （只删 shim，不影响 bridge 本身）。
* acp-remote：`BRIDGE_CRED_LANE_VERSION` 置空即取消版本钉死（仍要求上报凭据面）。

### doctor renewal-path checks (2026-12-23)

`bridge cred doctor` is read-only and now reports two additional check names:

- `renew-path`: when `BRIDGE_CRED_LEASE_BOOTSTRAP=on`, requires
  `BRIDGE_CRED_ADMIN_SOCKET` to be an existing absolute 0600 unix socket
  (missing/unsafe -> fatal). When the gate is off/absent the check is
  `skipped` (external watcher mode), preserving existing lane readiness.
  Invalid gate values fail closed without echoing the value.
- `lease-token`: when `BRIDGE_CRED_LEASE_TOKEN_FILE` is explicitly set,
  requires an existing absolute regular 0600 file (missing/loose -> fatal).
  Unset -> `skipped`. Only mode/path are inspected; content is never read.

Both checks report key names/paths/modes only and never print token values.
