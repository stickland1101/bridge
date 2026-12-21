# MERGE-BRIDGE-EK-DONE（7235 EJ 报告已附带 no-op / 7228 DS 结算不合跳过 / 7219 okx spawn probe 合入 beta）

- lane: `fix/merge-bridge-batch-ek-20261221`
- repo: bridge
- 隔离 clone: `/work/bridge-merge-ek-0218`（唯一后缀 0218，未用共享 checkout）
- 会话临时目录: `/tmp/bridge-ek-0218`
- marker: `MERGE-BRIDGE-EK-DONE`
- 目标: `beta`（只推分支并合 beta，不直推 `main`，不部署）
- date: 2026-12-20 UTC（分支名窗口 20261221）

## 1. Gate0 与环境

| 检查 | 结果 |
|---|---|
| hostname | `fcfbb337914d`：12 位 hex，**不单独作为沙箱证据** |
| /work + checkout | PASS：`/work` 存在；`/work/bridge` 是 git 仓；隔离 clone `/work/bridge-merge-ek-0218` 独立创建 |
| isolation | PASS：唯一后缀 `0218`；会话临时目录 `/tmp/bridge-ek-0218` |
| remote | PASS：`origin` = `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（broker，非匿名直连） |
| insteadOf | PASS：`github`/`cnb` 两组 rewrite 已配置（`url.https://code.stickland.top/.../.insteadOf`），无需手补 |
| 磁盘 | PASS：`df -h /work` = `overlay 108G 1.7G used 107G avail 2%`（>= 20G） |

结论：Gate0 PASS，未 BLOCKED。

## 2. 源支核验（先 ls-remote，再祖先核）

基线 `origin/beta` = `35f54f942a0da601e52f87661ab10874d3ff97cf`（MERGE-BRIDGE-EJ 结算）。

| 批号 / 源支 | ls-remote | 祖先核 | 处置 |
|---|---|---|---|
| 7235 `fix/merge-bridge-batch-ej-20261221` | **远端不存在**（已合并后删除） | EJ 结算 `35f54f9` 即 beta 头（`--is-ancestor` = YES） | **no-op 跳过**；EJ 报告已附带于 beta `reports/merge-bridge-batch-ej-20261221.md`，无支可合、无支可删 |
| 7228 `fix/deploy-drain-requeue-20261221` | 存在 `3facf473164531f8318078492bfe65a01c9667ea` | not-ancestor（与 beta 分叉） | **不合并**：派发标注 `DS结算4.79MB核冒烟缺冒烟不合`；按指令跳过，不删支 |
| 7219 `fix/okx-spawn-probe-20261221` | 存在 `6d2c58607d14174e4805e02c8cab1761d45f4ba4` | not-ancestor；merge-base `d7847e4`（main），独有 4 提交，beta 领先 59 提交 | **合并** |

7219 源报告 `reports/okx-spawn-probe-20261221.md` 含 §5 模块单测与 §6 真实二进制冒烟（修复支 PASS / 基线 FAIL），E2E 判定 `UNKNOWN`（未部署）已在其 §7/§8 披露。`git merge-tree --write-tree` 预演：rc=0，无冲突。

## 3. 合并

在 `/work/bridge-merge-ek-0218`（工作支 `merge/ek-0218`，基线 `origin/beta`=`35f54f9`）：

```text
git merge --no-ff --no-edit origin/fix/okx-spawn-probe-20261221
# Merge made by the 'ort' strategy.  MERGE_RC=0
```

- 合并头：`d65ad676111e3aa47386c7f4dd58894bc569577d`
- 无冲突、无跳过（7228 按指令未合，7235 no-op）。

## 4. 冒烟（模块 + 确切命令 + 结果原文）

受影响生产模块：`cmd/cred-lease`、`cmd/cred-broker`、`internal/credbroker`、`internal/credtools`（7219 改动）。

| 模块 | 确切命令 | 结果原文（脱敏） |
|---|---|---|
| 受影响包构建 | `go build ./cmd/cred-lease ./cmd/cred-broker ./internal/credbroker ./internal/credtools` | `BUILD_RC=0` |
| `cmd/cred-lease` + `cmd/cred-broker`（真实二进制关键路径） | `TMPDIR=/tmp/bridge-ek-0218/smoke GOCACHE=/tmp/.cache/go-build GOMODCACHE=/tmp/go/pkg/mod ./scripts/acceptance-okx-spawn-probe-20261221.sh` | `SCRIPT_RC=0`，原文见下 |
| `cmd/cred-lease` / `internal/credtools` / `internal/credbroker` 单测 | `env -u BRIDGE_SESSION_TMP go test ./cmd/cred-lease ./internal/credtools ./internal/credbroker -count=1` | `ok cmd/cred-lease 1.320s`、`ok internal/credtools 43.373s`、`ok internal/credbroker 74.899s`，`TEST_RC=0` |
| `cmd/acp-remote` 租约/凭据子集（PASS_TO_PASS） | `env -u BRIDGE_SESSION_TMP go test ./cmd/acp-remote -run 'TestLeaseEnd\|TestCred\|TestHeartbeat\|TestLaneCred' -count=1` | `ok github.com/stickland1101/bridge/cmd/acp-remote 0.241s`，`SUBSET_RC=0` |

真实验收原文（`/tmp/bridge-ek-0218/okx-acceptance.log`，无 token 值）：

```text
== build modified binaries (cmd/cred-broker, cmd/cred-lease) ==
build rc=0
== start private cred-broker (loopback data plane + 0600 admin unix socket) ==
broker socket ready mode=600
== start real owner: cred-lease watch ==
owner ready pid=20685 env_mode=600 token_mode=600
== start cross-host duplicate: cred-lease watch with copied spec and pre-seeded shared output paths ==
  rival: cred-lease: duplicate watcher for lease=lease-okx-smoke lane=lane-okx-smoke already owns it on broker; retry_after=0s (lease kept, MaxRenews protected)
  rival: cred-lease: duplicate watcher for lease=lease-okx-smoke lane=lane-okx-smoke already owns this lease/lane; exiting without touching its env/token files
pre-seeded owner destination files preserved byte-for-byte (env=9597fce8a3b0cc0c78668783f675da4c210e3ab66eaf304f4070be5da8288f53 token=584dfec64d56e9b9f0f78cedf3c64a55961adaa834271d0bb213f28485807a89)
owner files preserved byte-for-byte (env sha256=279c5378a8f6128311881280849a49b7d84e1fe20c5f7d1e6cb3a46884210c65 token sha256=6627c1fe982aa535198284b39a62f4ecf304628c1af58c8038f099a595ce53b7)
PASS audit: cap.bootstrap=2 cap.revoke(duplicate-watcher)=1 token_id=93e72d6f46a6 cap.end=0
== stop owner cleanly (SIGTERM) and verify lease-end cleanup ==
owner exit rc=0
PASS acceptance-okx-spawn-probe-20261221: duplicate watcher preserved live owner files, revoked only rival token, owner clean shutdown
```

判定：**PASS**。验收不是纯单测：脚本真实构建并启动 `cred-broker`/`cred-lease`，走 broker watcher claim → duplicate → 只撤销 rival token → owner 文件逐字节保留 → owner 干净退出。纯单测表仅作补充，不单独作为冒烟依据。

## 5. 推送、beta 头与源支删除尝试

- 推送本 lane 分支：`git push origin HEAD:refs/heads/fix/merge-bridge-batch-ek-20261221`。
- 推 beta 前再次 fetch：`origin/beta` 仍为 `35f54f9`，fast-forward = YES；**只 push beta 一次**：`git push origin HEAD:beta`。
- push 后 `ls-remote` 自核 beta 头：见本次结算回复 / lane_notify `MERGE-BRIDGE-EK-DONE`（报告提交后头，不写死避免自引用）。
- 未直推 `main`，未部署。
- 源支删除尝试：
  - `fix/okx-spawn-probe-20261221`（已合）：`git push origin --delete fix/okx-spawn-probe-20261221`，结果见结算回复。
  - `fix/deploy-drain-requeue-20261221`：**未删**（未合并）。
  - `fix/merge-bridge-batch-ej-20261221`：远端本就不存在，无可删。

## 6. 新问题

- **N1（高，继承自 7219，仍未关闭）**：okx checkout provisioning 失败 `auth_or_403`、`/work/okx` 缺失；okx 被四仓 bootstrap 排除且派发未统一指向 `okx_hygiene.clone_lane()`。证据见 `reports/okx-spawn-probe-20261221.md` §8。
- **N2（低，继承自 7219）**：duplicate-watcher 的 broker audit 未记录 rival 的 peer/owner/spec 标识，跨容器重复 watcher 难以定位。
- **N3（7219 E2E 状态）**：修复支生产 E2E = `UNKNOWN`（未部署；且 N1 仍在）。本批合入 beta 不等于生产验收 PASS，部署后需补 E2E。
- 本 lane 自身无新增代码问题；7228 按 DS 结算跳过、7235 为已合删支 no-op，均非本 lane 新问题。

## 7. 结算

- 远端写入：本 lane 分支一次 push；beta 一次 push（`35f54f9..<merge+report>`）；7219 源支删除尝试一次。
- 合并内容：仅 7219 `fix/okx-spawn-probe-20261221`（6 文件，+614/-61）；7228 未合、7235 no-op。
- 冒烟：真实二进制验收 PASS（上表原文），单测 PASS，acp-remote 子集 PASS。
- marker：`MERGE-BRIDGE-EK-DONE`。
