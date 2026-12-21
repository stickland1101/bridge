# 执行器 /work 目标仓 checkout 缺失根因核验

- 状态：settled（纯报告，无生产代码改动）
- 日期：2026-12-18（UTC）/ 2026-12-19（CST）
- marker：`EXECUTOR-CHECKOUT-MISSING-VERIFY-DONE`
- 分支：`fix/executor-checkout-missing-verify-20261219`（基于 `main`）
- 任务：`fix/executor-checkout-missing-verify`（repo workdir=`/work/bridge`）
- 背景：okx lane 6314/6320/6326 Gate0 `/work/okx` 非 git 仓 checkout 缺失 blocked
  零写；6315/6319 同仓可跑；insteadOf/cred 正常。

## 0. 结论摘要

1. **根因是 `/work/okx` 没有 checkout，不是 insteadOf/cred 失败。**
   `/work/okx` 在本执行器上只有一个 `.pi/mcp.json`（agent 元数据），既没有
   `.git`，也没有 HEAD/origin（§2、§4 H1）。真实 probe（直接取自
   `cmd/acp-remote/main.go:3586` 的 `checkoutProbeScript`）只输出 `exists=1`。
2. **okx 被四仓 bootstrap 有意排除，okx checkout 的受支持路径只有
   `okx_hygiene.clone_lane()` 建到 `/work/.okx-lanes/okx-<lane>`。**
   `/work/.colab-lab/workspace-provision.json` 的 `provisioned/ok` 只有
   bridge/colab-lab/newapi/one-agent；`harness/workspace_provision.py:36-37`
   明确“okx 体积大且有独立只读镜像/硬链接机制，不在这条四仓 bootstrap
   路径里重复克隆”；`docs/PROVISIONING-4REPO-20261217.md:19` 写“okx 不并入
   四仓：继续走 `okx_hygiene.clone_lane()`”。
3. **bridge/acp-remote 没有创建 checkout 的能力。** 全目录没有 `git clone`；
   checkout 就绪门的“修复”只是 workspace 同步，而同步恒排除 `.git`
   （`internal/archive/tar.go:21,183`）。因此对“缺 `.git`”的目录重推不可能
   修成 checkout（§4 H4）。
4. **“同仓有的能跑”与 checkout 是否真的存在一致，不是同一 checkout 的随机
   成功。** 使用 `/work/.okx-lanes/okx-<lane>` 隔离 clone 的 lane 有 `.git`；
   以 `/work/okx` 为 session cwd 的 lane 没有。具体 lane 的 cwd 需 lane 日志
   核实：`UNKNOWN[已标注: 原因=本机无法读取 6314/6315/6319/6320/6326 的 lane
   日志; 证据/补测=/home/collin/.local/state/bridge/lane-inbox 控制面原文或
   codeg 会话记录; 负责人=keeper]`。
5. **bridge 侧有两个可复现的放大机制**（不是根因，但会让“缺 checkout”变成
   “连续 blocked”）：
   - 空工作区降级放行（`main.go:3821,3860`）：probe 对 `/work/okx` 判
     `EmptyWorkspace()` → `ALLOW-EMPTY` → lane 落进非 checkout，随后被任务书
     自己的 Gate0 挡死（“落空仓白死”）。
   - 缺 `.git` 的“修复”失败后写 30 分钟隔离（`internal/sched/colab.go:95`），
     TTL 到期只读复探仍缺 `.git` 时又续期（`checkout.go:406`），形成僵尸隔离。

## 1. 目标与边界

- 目标：核对 `/work` 目标仓 checkout 缺失的根因、checkout 何时建立、绑定哪个
  仓、失败如何降级，并给出修复路径与验收脚本草稿。
- 边界：本支只新增本报告；不改派发/credential/checkout 生产代码，不部署，
  不动 `main`/`beta`，不删分支。
- 结论落点：根因修复在 colab-lab 的 okx provisioning/派发路径（或派发把 okx
  lane 指向隔离 clone），bridge 侧只建议加固；本支不跨仓改动。

## 2. Gate0（正面核验）

```console
$ hostname
b962a90fc880
$ test -d /work/bridge/.git && echo /work/bridge=git
/work/bridge=git
$ git -C /work/bridge status -sb | head -1
## fix/executor-checkout-missing-verify-20261219
$ git config --get-regexp 'url\..*\.insteadof'
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof https://github.com/
url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof git@github.com:
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof https://cnb.cool/
url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof git@cnb.cool:
$ git config --get credential.helper
!cred-git-helper
$ df -h /work | tail -1
overlay         108G  8.3G  100G   8% /
$ ls -la /work/okx
total 12
drwxr-xr-x  3 root root 4096 Dec 18 20:42 .
drwxr-xr-x 16 root root 4096 Dec 18 21:05 ..
drwxr-xr-x  2 root root 4096 Dec 18 20:42 .pi
$ git -C /work/okx status >/dev/null 2>&1; echo rc=$?
rc=128
```

- 12 位 hex hostname 未单独作为沙箱证据；`/work/bridge` 正面核为 git 仓。
- 磁盘可用 100G ≥ 20G。
- insteadOf rewrite 指向 broker `code.stickland.top`，credential helper 存在。
- `/work/okx` 不是 git 仓（`rc=128`），这是本任务的核心事实。

## 3. 隔离目录与工作方式

- 本任务是 bridge 仓内的调查报告，直接使用任务工作区 `/work/bridge`，未额外
  克隆其他仓；未在 `/work/okx` 写入任何文件。
- 会话临时目录：`/tmp/lane-checkout-verify-0448`。
- 未调用 `okx_hygiene.clone_lane()`：本任务不需要 okx checkout，也不对
  `/work/okx` 做任何写操作（只读 probe）。

## 4. 假设表

| 假设 | probe 命令 | 结果 |
| --- | --- | --- |
| H1: `/work/okx` 不是 checkout，只是 legacy 数据目录 | `ls -la /work/okx; git -C /work/okx status; sh probe.sh /work/okx` | **已证实**：只有 `.pi/mcp.json`；`git status` → `fatal: not a git repository` rc=128；probe 仅 `exists=1`（`EmptyWorkspace`） |
| H2: okx 不在四仓 bootstrap 清单 | `python3 -c 'import json;d=json.load(open("/work/.colab-lab/workspace-provision.json"));print(d["provisioned"],d["ok"])'` | **已证实**：`['bridge','colab-lab','newapi','one-agent']`，无 okx；`harness/workspace_provision.py:36-37` 注释说明有意排除 |
| H3: okx checkout 唯一受支持路径是 `clone_lane()` 到 `/work/.okx-lanes/okx-<lane>` | `rg -n 'DEFAULT_LANE_ROOT|def clone_lane' /work/colab-lab/harness/okx_hygiene.py; sed -n '1,30p' /work/colab-lab/docs/OKX-LANE-CHECKOUT.md` | **已证实**：`DEFAULT_LANE_ROOT="/work/.okx-lanes"`；文档强制“OKX lane 只允许通过 `clone_lane()` 建立隔离工作区”，结束 `finish_lane()` |
| H4: bridge 没有 clone/provision，checkout 门修复不能创建 `.git` | `rg -n '"git"' cmd/acp-remote/*.go \| grep -v _test; rg -n 'SkipDirs' internal/archive/tar.go` | **已证实**：acp-remote 只有 `git config/rev-parse/status` 等只读调用，无 clone；`tar.go:21` 的 `SkipDirs` 含 `.git`，`tar.go:183` 打包/清单恒跳过 `.git` |
| H5: 空工作区被降级放行，lane 可落进非 checkout | `sh probe.sh /work/okx`；`rg -n 'ALLOW-EMPTY' cmd/acp-remote/main.go` | **已证实**：probe 无 `gitdir/entries/head/origin` → `EmptyWorkspace()`；`main.go:3821` 与 `:3860` 均 `ALLOW-EMPTY` 返回 nil；`checkout_gate_test.go:129` 固定了该行为 |
| H6: insteadOf/cred 不是原因 | `git config --get-regexp 'url\..*\.insteadof'; git config --get credential.helper; ls /tmp/lane-okx-integrate2-0433` | **已证实**：rewrite 指向 broker、helper 存在；同机 `/tmp/lane-okx-integrate2-0433/mirror-clone.log` 显示 20:44-21:01 一次经 broker 的 okx mirror clone 成功建立（`/work/ref/okx.git` 存在） |
| H7: 迁移/takeover 目标租约补不出 checkout | `rg -n '现网 /work/okx' cmd/acp-remote/migrate_preserve_source.go; sed -n '827,859p' cmd/acp-remote/migrate_preserve_source.go` | **部分证实**：`migrate_preserve_source.go:833` 明确把 `/work/okx` 作为显式保留目录；保留只搬运现有内容，源目录没有 `.git` 时目标也不会有 checkout。具体 6314/6320/6326 是否走迁移：`UNKNOWN[已标注: 原因=无 lane 日志; 证据/补测=lane inbox blocked 原文; 负责人=keeper]` |
| H8: “同仓有时能跑”= 使用了隔离 clone/另一租约 | `ls -d /tmp/lane-okx-*; ls /work/.okx-lanes 2>&1; ls /work/ref` | **未证实到单 lane**：本机存在 okx mirror/克隆活动（`/work/ref/okx.git`、`/tmp/lane-okx-integrate2-0433`），说明 okx lane 确实走隔离 clone 路径；6315/6319 的具体 cwd `UNKNOWN[已标注: 原因=无 lane 日志; 证据/补测=codeg 会话记录/lane inbox; 负责人=keeper]` |

## 5. 不变式清单

- [x] INV-1：本支只新增报告，不改 `cmd/acp-remote`、`internal/sched`、
      `internal/archive` 的生产逻辑。
- [x] INV-2：未对 `/work/okx` 做任何写操作；未手写 clone 到 `/work/okx-merge-*`。
- [x] INV-3：凭据只核 `insteadOf`/`credential.helper` 键与 helper 路径，未读取、
      未回显、未落盘任何凭据值或指纹。
- [x] INV-4：不直推 `main`/`beta`，不删分支。

## 6. 现网原文包

| 项 | 现网原文 / 证据 |
| --- | --- |
| 目标仓 probe | `exists=1`（`/work/okx`，无 gitdir/entries/head/origin） |
| 对照 probe | `/work/bridge`：`exists=1 gitdir=1 entries=1 head=1 origin=https://github.com/stickland1101/bridge.git`；`/work/colab-lab` 同形 |
| 非 git 证据 | `git -C /work/okx status` → `fatal: not a git repository (or any of the parent directories): .git`，rc=128 |
| provision 清单 | `provisioned=['bridge','colab-lab','newapi','one-agent']`，`ok` 同值，`existing=[]` |
| okx checkout 约束 | `/work/colab-lab/docs/OKX-LANE-CHECKOUT.md:5-7`：“OKX lane 只允许通过 `harness/okx_hygiene.py::clone_lane()` 建立隔离工作区……禁止手写 `git clone ... /work/okx-merge-<name>`” |
| 共享 mirror | `/work/ref/okx.git` 为 bare mirror（`rev-parse --is-bare-repository` → `true`），origin=`https://github.com/stickland1101/okx.git` |
| bridge 同步排除 | `internal/archive/tar.go:21` `".git": {}`；`:183` `if _, skip := SkipDirs[info.Name()]; skip && !(opt.IncludeGit && info.Name() == ".git")` |

## 7. 调用方环境表

| 调用方 | 环境（OS/用户/HOME/cwd/凭据/版本） | 证据 |
| --- | --- | --- |
| acp-remote（执行端） | Linux/root；cwd 由 codeg `-cwd` 与会话 cwd 决定；凭据由 broker `insteadOf` + `cred-git-helper` 注入；版本随 `/work/bridge` 头 | §2；`main.go:3671` `checkoutGateTargets` 会话 cwd 优先 |
| okx lane（任务书） | workdir 常为 `/work/okx`（codeg folder 62，控制面拼写 `/home/collin/okx`）；无 checkout 时 Gate0 直接 blocked 零写 | §2；背景任务书；`cred_repo_binding.go` folder→repo 映射 |
| colab-lab bootstrap | 新租约只 provision 四仓；okx 走 `okx_hygiene.clone_lane()` | `workspace_provision.py:36-37`；`PROVISIONING-4REPO-20261217.md:19,82-83` |

## 8. 失败模式表

| 失败模式 | 触发条件 | 现象/错误原文（脱敏，含 rc） | 影响 | 防线/验收 |
| --- | --- | --- | --- | --- |
| M1: okx lane 落 `/work/okx` 空目录 | 租约未建 `/work/okx` checkout，session cwd=`/work/okx` | 任务书 Gate0：`/work/okx` 非 git 仓 → blocked 零写 | lane 白死；连续多路 blocked | 派发把 okx lane 指向 `/work/.okx-lanes/okx-<lane>`；验收脚本 §10 |
| M2: 空工作区被 bridge 放行 | probe `EmptyWorkspace()` | `DISPATCH-CHECKOUT-ALLOW-EMPTY ...（空工作区缺 .git，降级放行）` | 把 M1 从“probe 拦截”变成“落空仓后死” | 对已绑定 repo 的空工作区不再 ALLOW-EMPTY（建议） |
| M3: 缺 `.git` 修复后仍坏 → 隔离 | 目录有内容、无 `.git`、本地源可用 | `DISPATCH-CHECKOUT-QUARANTINE ... reason=缺 .git（不是 git checkout）`；后续 `checkout_not_ready` | 30min 隔离，TTL 后只读复探仍缺 `.git` 则续期（僵尸） | 修复只走 provisioning；隔离对结构性损坏不无限续期（建议） |
| M4: 迁移目标无 checkout | 源 `/work/okx` 无 `.git`，迁移只保留内容 | 迁移 preserve 日志（无 `.git` 可搬） | takeover 后仍 blocked | 迁移后按目标仓补 checkout；派发前 probe 拦截并换租约 |

## 9. 修复路径（建议，未在本支实现）

| 顺序 | 步骤/变更 | 仓/owner | 前置条件 | 校验/回滚 |
| --- | --- | --- | --- | --- |
| 1 | okx lane 的 workdir/session cwd 改为 `okx_hygiene.clone_lane()` 产出的 `/work/.okx-lanes/okx-<lane>`；任务书 Gate0 检查该路径而非 `/work/okx` | colab-lab / 派发（keeper） | 现有 clone_lane/finish_lane 可用 | §10 验收脚本对 lane 路径 PASS；失败则回到原派发 |
| 2 | 若必须保留 `/work/okx` 作为 folder 62 的 cwd：在租约 bootstrap/迁移目标显式补 okx checkout（或明确不支持并拒绝派发） | colab-lab / bridge 迁移路径 | 确认 okx 体积与磁盘门 | 新租约 probe `gitdir=1 head=1 origin=…/okx.git` |
| 3 | bridge 加固：对有 repo 绑定的空工作区不再 `ALLOW-EMPTY`，改为隔离并换租约；对“同步不可能修复”的结构性缺 `.git` 不无限续期 | bridge | 先写失败验收（见 §10） | `go test ./cmd/acp-remote -run TestCheckoutGate...` + 真派发冒烟 |
| 4 | canary：派 1 路 okx lane，验证不再以 `/work/okx` 为 cwd、checkout 存在、clone/push 通 | keeper/主会话 | 1-3 合入 | blocked 率归零；报告附 lane id 与日志原文 |

## 10. 验收脚本草稿

只读脚本（不写目标路径；任一项失败即非零退出）：

```bash
#!/usr/bin/env bash
# verify-checkout-path.sh <path> [expected-owner/repo]
# 只读：path 必须是 git checkout，HEAD 可解析，origin 非空且（可选）匹配期望仓。
set -u
p=${1:?usage: $0 <path> [expected-owner/repo]}; want=${2:-}
[ -d "$p" ] || { echo "FAIL exists=0 path=$p"; exit 2; }
[ -e "$p/.git" ] || { echo "FAIL gitdir=0 path=$p（非 git checkout）"; exit 3; }
git -C "$p" rev-parse --verify HEAD >/dev/null 2>&1 || { echo "FAIL head=0 path=$p"; exit 4; }
origin=$(git -C "$p" config --local --get remote.origin.url 2>/dev/null || true)
[ -n "$origin" ] || { echo "FAIL origin=empty path=$p"; exit 5; }
echo "OK path=$p head=$(git -C "$p" rev-parse --short HEAD) origin=$origin"
if [ -n "$want" ]; then
  case "$origin" in *"$want"*) ;; *) echo "FAIL origin-mismatch want=$want got=$origin"; exit 6;; esac
fi
exit 0
```

本机只读预跑（修复前应有的失败态 + 对照通过态）：

```console
$ verify-checkout-path.sh /work/okx stickland1101/okx.git
FAIL gitdir=0 path=/work/okx（非 git checkout）
rc=3
$ verify-checkout-path.sh /work/bridge stickland1101/bridge.git
OK path=/work/bridge head=7d80b3e origin=https://github.com/stickland1101/bridge.git
rc=0
$ verify-checkout-path.sh /work/colab-lab stickland1101/colab-lab.git
OK path=/work/colab-lab head=d61da98 origin=https://github.com/stickland1101/colab-lab.git
rc=0
```

- 该脚本就是“先失败验收”的现网形态：`/work/okx` 现在 rc=3；修复后（lane 使用隔离 clone 或补 checkout）同一命令必须 rc=0。
- bridge 加固的 Go 失败验收草稿：`TestCheckoutGateBlocksEmptyMappedRepo`
  （folder map 命中 `/home/collin/okx` → okx.git，session cwd `/work/okx`，
  probe 仅 `exists=1`，断言返回 `errCheckoutQuarantined` 且健康面写入
  `(instance,/work/okx)` 隔离）与 `TestCheckoutGateDoesNotRenewStructuralQuarantine`
  （TTL 到期、probe 仍缺 `.git`，断言不续期）。本支未实现，故未运行。

## 11. PASS_TO_PASS

| 用例 | 命令 | 真跑结果（含 rc） |
| --- | --- | --- |
| sched checkout/quarantine 单测 | `go test ./internal/sched -run 'Checkout\|Quarantine' -count=1` | `ok github.com/stickland1101/bridge/internal/sched 0.295s`，rc=0 |
| acp-remote checkout 门单测 | `go test ./cmd/acp-remote -run 'TestCheckoutGate\|TestSpawnShapeRemote\|TestResolveWorkspaceSyncSource' -count=1` | `ok github.com/stickland1101/bridge/cmd/acp-remote 0.328s`，rc=0 |

## 12. 冒烟

纯报告，无代码改动，**无冒烟**。已真跑的是 §10 的只读路径核验与 §11 的既有测试；
不是启动/关键路径/接口冒烟。若后续实施 §9 第 1-3 步，冒烟应为：真派发 1 路 okx
lane（或夹具租约）验证 session cwd 与 checkout，而不是只跑 unit。

## 13. 新问题

- **N1（中）：空工作区降级放行让 lane 落进非 checkout。**
  现象：`/work/okx` probe 仅 `exists=1` 时 `ALLOW-EMPTY` 放行。
  证据：`main.go:3821,3860`；`checkout_gate_test.go:129`。
  影响：任务书 Gate0 白死，且消耗租约/派发。
  建议：对已绑定 repo 的路径改为拦截+换租约；空目录语义需与“新工作区”区分。
- **N2（中）：缺 `.git` 的隔离可被无限续期。**
  现象：TTL 到期只读复探，仍缺 `.git` 就 `RenewCheckoutQuarantineFor`。
  证据：`internal/sched/checkout.go:406`；`main.go` REPROBE-RENEWED 分支。
  影响：健康租约被结构性损坏长期占用，后续 lane 连续 blocked。
  建议：结构性损坏（同步不可能修复）不续期；到期清隔离并要求 provisioning。
- **N3（低）：放置门用路由行名查隔离，准入门用具体租约名合并。**
  现象：`ensureCheckoutReadyFor(ctx, c, b.Name, ...)` 的 `b.Name` 可能是通用
  “colab”行，而隔离写入/读取在准入侧按 `lease.Backend` 合并。
  证据：`internal/preflight/preflight.go:1000,1078`（Target.Backend 为路由行、
  Lease.Backend 为具体租约）；`internal/sched/decide.go` 准入合并逻辑。
  影响：同一隔离在放置门可能看不见，造成重复修复/推送与不一致日志。
  建议：放置门使用 `target.Lease.Backend` 或做同样的合并。
- okx checkout 的根因修复本身在 colab-lab/派发，不在 bridge；本支不跨仓改动。

## 14. 结算

- 分支@头：见 `git ls-remote origin refs/heads/fix/executor-checkout-missing-verify-20261219` 自核。
- marker：`EXECUTOR-CHECKOUT-MISSING-VERIFY-DONE`
- 改动：仅本报告。
- 测试：§11 两条 PASS；验收脚本 §10 已真跑（`/work/okx` rc=3，`/work/bridge`、`/work/colab-lab` rc=0）。
- 冒烟：无（纯报告）。
- 新问题：N1-N3（§13）。
