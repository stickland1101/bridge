# Bridge merge lane DZ 结算（7131 collect-cron-solidify -> beta）

- Lane：`fix/merge-bridge-batch-dz-20261220`；Marker：`MERGE-BRIDGE-DZ-DONE`
- Repo：`bridge`；隔离目录：`/work/bridge-merge-dz-2203`（唯一后缀）；会话临时目录：`/tmp/merge-dz-2203`
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（经 `insteadOf` 指向 broker；凭据由 capability broker 提供，凭据值未入日志/报告）
- 任务：合 7131 代码支；7130 merge-DY 报告附带不占名额；逐支祖先核对；只 push beta 一次；合后真构建/关键包测试/受影响模块冒烟；源支删除尝试如实记录；7137 watermark-wiring 在飞勿碰。

## 1. Gate0

- 主机名 `7510cb211245` 为 12 位 hex，未单独作为沙箱证明；结合 `/work` 存在、隔离 clone、会话专属 `/tmp/merge-dz-2203` 作业。
- `/work` 存在；`/work/bridge` 是 git 仓（`git rev-parse --is-inside-work-tree` = `true`）。
- `/work/bridge` remote：`origin https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（fetch/push 同）；`git config --get-regexp 'url\..*\.insteadof'`（`file:/tmp/.gitconfig`）确认 `https://github.com/`、`git@github.com:`、`https://cnb.cool/`、`git@cnb.cool:` 均 rewrite 到 broker。未匿名直连 GitHub 私仓。
- `df -h /work`：overlay size `108G`，avail `101G`（>= 20G）。
- 隔离 clone：`git clone https://github.com/stickland1101/bridge.git /work/bridge-merge-dz-2203` -> rc=0；未使用/修改共享 checkout。

## 2. 源支核对（合并前）

派发前 `git ls-remote origin` 核源支均存在：

```text
b96ce1f7bd5cd7ff77260958dbe87d330bbb2dbb  refs/heads/beta
9c1db8db98a473477c99a3734103bb7c4c11e766  refs/heads/fix/collect-cron-solidify-20261220
```

| 源支 | 头 / 祖先核对 | 独有内容 | 冒烟节 | 处置 |
|---|---|---|---|---|
| `fix/collect-cron-solidify-20261220`（7131） | 头 `9c1db8db98a473477c99a3734103bb7c4c11e766`；merge-base `25b119ae9a6d43730492929e2a746216f261787d`；`git merge-base --is-ancestor <源支> origin/beta` rc=1（非祖先），反向 rc=1 | 独有 1 提交：`9c1db8d fix(collect-cron): add dry-run and temp crontab smoke`；diff 5 文件（+458/-22）：`deploy/collect-dash-cron/install.sh`、`deploy/cron/bridge-collect-dash.cron`、`deploy/test_collect_dash_cron_install.py`、`reports/collect-cron-solidify-20261220.md`、`scripts/acceptance-collect-cron-solidify-20261220.sh` | 有：报告 §冒烟测试 记录 install.sh dry-run/临时 crontab 两遍安装/diff、真实 `collect-dash` 与 dash 进程验收 | **合入**（无冲突） |

- 已祖先 no-op 清理清单：无（7131 非 beta 祖先）。
- 冲突跳过：无。
- **7130 merge-DY 报告（附带，不占名额）**：`reports/merge-bridge-batch-dy-20261220.md` @ `origin/fix/merge-bridge-batch-dx-20261220`（头 `178d3df`）。该报告记载 DY 批 7111 + 7100 已合入 beta（`b96ce1f`）并只 push beta 一次；本批仅附带引用，不重复合并、不计入合并名额。
- 7137 watermark-wiring：在飞，未触碰（未 checkout/merge/delete）。

## 3. 合并

合前 `beta` 头：`b96ce1f7bd5cd7ff77260958dbe87d330bbb2dbb`。

```bash
git checkout -B beta origin/beta
git merge --no-ff -m "merge(beta): batch DZ 7131 fix/collect-cron-solidify-20261220 (MERGE-BRIDGE-DZ)" origin/fix/collect-cron-solidify-20261220
```

结果原文（脱敏）：

```text
Merge made by the 'ort' strategy.
 deploy/collect-dash-cron/install.sh                | 113 +++++++++---
 deploy/cron/bridge-collect-dash.cron               |   4 +
 deploy/test_collect_dash_cron_install.py           | 149 ++++++++++++++++++++
 reports/collect-cron-solidify-20261220.md          | 191 +++++++++++++++++++++
 .../acceptance-collect-cron-solidify-20261220.sh   |  23 ++-
 5 files changed, 458 insertions(+), 22 deletions(-)
MERGE_RC=0
```

合后目标头：`9b3bc6128f2f069a55da172b324c50f83747a88a`。

## 4. 合后验证（目标头 `9b3bc61`，真实执行）

| 模块 | 确切命令 | 结果原文（脱敏） | 判定 |
|---|---|---|---|
| 全仓构建 | `go build ./...` | 无错误输出；`BUILD_RC=0`（real 2m46.227s） | PASS |
| Go 关键包 | `env -u BRIDGE_SESSION_TMP TMPDIR=/tmp/merge-dz-2203 go test -count=1 ./internal/dash ./internal/dashcollect ./cmd/bridge` | `ok  github.com/stickland1101/bridge/internal/dash  27.051s`；`ok  github.com/stickland1101/bridge/internal/dashcollect  1.576s`；`ok  github.com/stickland1101/bridge/cmd/bridge  46.513s`；`GO_TEST_RC=0` | PASS |
| deploy Python 单测 | `env -u BRIDGE_SESSION_TMP TMPDIR=/tmp/merge-dz-2203 python3 deploy/test_collect_dash_cron_install.py -v` | 5 tests `... ok`；`Ran 5 tests in 0.183s` / `OK`；`PY_TEST_RC=0` | PASS |
| collect-dash cron 安装器（受影响模块，真 CLI） | `bash deploy/collect-dash-cron/install.sh --enable --dry-run --cron-file /tmp/merge-dz-2203/smoke/tmp-crontab --log /tmp/merge-dz-2203/smoke/collect-dash.cron.log`；再 `--enable` 两遍；`diff -u pass1.cron tmp-crontab`；`--uninstall --dry-run`；`--uninstall` | `dry_run_rc=0`（未创建目标/日志）；`install1_rc=0`（`已安装（幂等覆盖，不会重复）`）；`install2_rc=0`（`已安装（无变化，幂等）`）；`diff_pass1_pass2_rc=0`；调度行 `grep -c '^\* \* \* \* \*'` = `1`；两文件 sha256 同为 `9d515e0017f5f012d58ad0cef738513b3e15c88f51bd61a5cf17be973d0e5505`；`uninstall_dry_rc=0 exists_after_dry=yes`；`uninstall_rc=0 exists_after_uninstall=no log_kept=yes` | PASS |
| 验收脚本（真 bridge 二进制 + 真 dash 进程） | `env -u BRIDGE_SESSION_TMP TMPDIR=/tmp/merge-dz-2203 bash scripts/acceptance-collect-cron-solidify-20261220.sh` | `PASS: collect-dash leases=5 including CN and AI ModelScope`；`PASS: lease_reconcile ok; colab=2/2 kaggle=1/1 modelscope=2/2`；`PASS: mismatch detected per pool (colab legacy=3 db=2), kaggle stays ok`；`ALL PASS`；`ACCEPTANCE_RC=0` | PASS |

冒烟综合判定：**PASS**（真实构建、真实 Go/Python 测试、真实 install.sh CLI 幂等/卸载、真实 bridge collect-dash 与 dash HTTP 进程验收；非仅 unit/build）。

## 5. 只 push beta 一次

push 前自核：

```text
$ git ls-remote origin refs/heads/beta
b96ce1f7bd5cd7ff77260958dbe87d330bbb2dbb  refs/heads/beta
```

```text
$ git push origin beta
To https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
   b96ce1f..9b3bc61  beta -> beta
PUSH_BETA_RC=0
```

push 后自核：`9b3bc6128f2f069a55da172b324c50f83747a88a  refs/heads/beta`（`git ls-remote origin refs/heads/beta`）。

## 6. 源支删除尝试与清理清单

```text
$ git push origin --delete fix/collect-cron-solidify-20261220
To https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
 - [deleted]         fix/collect-cron-solidify-20261220
DELETE_SRC_RC=0
```

- 删除尝试结果：**成功（rc=0，非 403）**；`git ls-remote origin refs/heads/fix/collect-cron-solidify-20261220` 删除后无输出。
- 403 清单：无（本次未遇 403）。
- 已祖先 no-op 清理清单：无。

## 7. 新问题

无。

## 8. 结论

- 7131 已无冲突合入 beta；7130 merge-DY 报告仅附带引用不占名额；7137 未触碰。
- beta 只 push 一次：`b96ce1f..9b3bc61`。
- 合后目标头真构建、关键包测试、受影响模块冒烟与验收均为 PASS。

MERGE-BRIDGE-DZ-DONE
