# Bridge beta 合批 BF

- Lane：`fix/merge-bridge-batch-bf-20261219`
- Marker：`MERGE-BRIDGE-BATCH-BF-DONE`
- Trace / 外部身份：`9fe462fa`
- 目标：以 fresh `beta`（合前 `432c671a2573a3d6371c01b816ec3f4eda33c918`）为基，逐个语义合入 3 支指定分支；逐支做远端头/祖先/独有/冲突预判/冒烟节核验；合后真构建、关键包测试与 dash 真启动冒烟；`beta` 只推一次；源支删除仅尝试一次并如实记录。未部署、未重启生产，未直推 `main`。

## Gate0 与隔离环境

- 控制面主机：`hcss-ecs-47d5`（workspace_info 的 `control_host`）；`/work` 存在且可写（overlay），`df -hP /work` 显示 `108G` 总量、`104G` 可用（>=20G，Gate0 PASS）。
- 隔离目录：`/work/bridge-merge-bf-20261219014103-35570`（独立 full clone 于其下 `repo/`，`git rev-parse --show-toplevel` 指向该隔离目录）；未修改共享 checkout `/work/bridge`。
- 会话临时目录：`/tmp/lane-merge-bf/`；Go cache/GOPATH、构建产物、dash 冒烟 HOME、日志与测试输出均在此。
- clone 走 broker capability：`origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；全局 `/tmp/.gitconfig` 已有 `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadOf` 同时覆盖 `https://github.com/` 与 `git@github.com:`，无需手工补 rewrite；未匿名克隆。
- 凭据经 capability broker：`BRIDGE_CRED_LANE=9fe462fa`、`BRIDGE_CRED_LEASE=lease-cred-prod-20261214`（token 值未读取/未回显）。

## 合前逐支核验

- `ls-remote` 先核：任务给定 SHA 与远端头一致（`8388cdd`、`5333442`）；第三支任务未给 SHA，先 `ls-remote` 得 `e3e39b2` 再合。任务附注“6408 报告”在仓库与 `/work` 下均未找到对应文件/编号，未据此阻塞，改按支上报告核收。
- 三支均非 `beta` 祖先，均有独有提交；无“已祖先 no-op”，已合未删清单为无，不凑数。

| # | 源分支 | 合前远端头 | 祖先判定 | 独有提交数 | 冲突预判（`merge-tree --write-tree`） | 报告/冒烟节查收 | 合并提交 | 处置 |
|---|---|---|---|---|---|---|---|---|
| 1 | `fix/branch-audit-incremental3-20261219` | `8388cddc71b8101c8b6f4d656b6f78058dfafc1a` | 非祖先 | 1 | rc=0，tree=`dd271026993af0e66a5ec7541461d872a0821a0c` | `reports/branch-audit-incremental3-20261219.md` 第 7 节“冒烟”齐全 | `4e1ce4a` | 干净合入 |
| 2 | `fix/merge-bridge-batch-be-20261219` | `5333442f4780cb1030ebdb66d55f3cba59aa85b0` | 非祖先 | 1 | rc=0，tree=`919134512aca174d15e07670f43dad395900dfbe` | `reports/merge-bridge-batch-be-20261219.md` 含冒烟/判定总账 | `9ea9054` | 干净合入 |
| 3 | `fix/laneq-deploy-owner-verify-20261219` | `e3e39b2f4ee1ac8f068127726cfca26236f772fb` | 非祖先 | 2（`95040d9`、`e3e39b2`） | rc=0，tree=`83b2d92f5a4624eb0810b0e938ce9cf3edee7dd5` | `reports/laneq-deploy-owner-verify-20261219.md` 第 7 节“冒烟”齐全 | `45db7a2` | 干净合入 |

- 合入顺序即上表；全部由 `ort` 策略干净合并，无冲突、无强解、未跳过任何支。

## 相关测试与构建（合入树实跑）

- 真实构建：`go build ./...` → `BUILD_RC=0`。
- 关键包测试：`go test ./cmd/bridge ./internal/dash ./internal/laneqsink ./internal/sched ./internal/credbroker` → `TEST_RC=0`，原文：
  - `ok  github.com/stickland1101/bridge/cmd/bridge  37.215s`
  - `ok  github.com/stickland1101/bridge/internal/dash  11.090s`
  - `ok  github.com/stickland1101/bridge/internal/laneqsink  0.526s`
  - `ok  github.com/stickland1101/bridge/internal/sched  2.824s`
  - `ok  github.com/stickland1101/bridge/internal/credbroker  28.153s`
- 源支附带脚本/测试：`python3 deploy/test_laneq_deploy_owner.py` → `Ran 11 tests in 0.588s`、`OK`、`PYTEST_RC=0`；`bash -n scripts/laneq-cutover-preflight.sh` → `BASHN_RC=0`。

## 冒烟（模块 + 确切命令 + 结果原文脱敏）

- 真实构建产物：`go build -o /tmp/lane-merge-bf/bridge-bf ./cmd/bridge` → 28M；`/tmp/lane-merge-bf/bridge-bf --version` → `bridge dev`。

| 模块 | 确切命令 | 结果原文（脱敏） |
|---|---|---|
| `cmd/bridge` + `internal/dash`（dash 真启动 + 真 HTTP） | 隔离 `HOME=/tmp/lane-merge-bf/smoke/home`、`{"backends":[]}`，运行 `/tmp/lane-merge-bf/bridge-bf dash -listen 127.0.0.1:55917 -interval 2 -state /tmp/lane-merge-bf/smoke/dash-history.jsonl -queue-state '' -lane-queue '' -events-file '' -tasks '' -exec-queue '' -config /tmp/lane-merge-bf/smoke/backends.json`；随后 `curl -D - http://127.0.0.1:55917/healthz`、`curl -o state.json -w '%{http_code} %{size_download}' 'http://127.0.0.1:55917/api/state?full=1'`、`curl -o /dev/null -w '%{http_code} %{content_type}' http://127.0.0.1:55917/` | 启动日志：`bridge dash 已启动: http://127.0.0.1:55917/  采集 2s · 历史 90 点 · 认证 关闭（仅回环）`；`/healthz` → `HTTP/1.1 200 OK`、`Content-Type: application/json; charset=utf-8`、`Cache-Control: no-store`、body `{"ok":true}`；`/api/state?full=1` → `http_code=200 bytes=22443`，合法 JSON（20 个顶层键、19 条 data_sources）；其中 `provider_status` → `no_data ... 未发现 provider-status/*.json`、`provider_status.colab/kaggle` → `no_data ... 不存在（缺失=No Data，不按 0）`、`sched_adapters` → `ok ... status=ok adapters=8`；`/` → `root_http=200 content_type=text/html; charset=utf-8`；`DASH_RC=0`。 |
| `deploy` laneq owner wiring（静态/进程级回归） | `python3 deploy/test_laneq_deploy_owner.py` | `...........`、`Ran 11 tests in 0.588s`、`OK`、`PYTEST_RC=0`。 |
| `scripts/laneq-cutover-preflight.sh`（语法） | `bash -n scripts/laneq-cutover-preflight.sh` | 无输出，`BASHN_RC=0`。 |
| laneq 容器/生产运行路径 | 源支报告 7.3 的真 serve/sink/pause 冒烟需 docker daemon、systemd、生产 `laneq.env`/`backends.json` | 本沙箱无 docker daemon、无生产 systemd/laneq.env/backends.json，无法真跑；标 **UNKNOWN**，不写成 PASS（源支报告同样标 UNKNOWN）。 |

- 三态汇总：**PASS=3，UNKNOWN=1，FAIL=0**；代码合入与 dash 关键路径总判定 **PASS**（laneq 生产部署路径 UNKNOWN，留待有部署环境时验证）。

## 推送与源支删除

- `beta` 仅推一次（推送前复核远端仍为 `432c671`）：`git push origin HEAD:refs/heads/beta` → `432c671..45db7a2  HEAD -> beta`、`PUSH_RC=0`。推送后 `ls-remote`：`beta=45db7a2bd1e40aafa88adfc619fbcf3f2870cca4`。
- 未直推 `main`；同期远端 `main` 由他人推进到 `9351369`，与本批无关。
- 源支删除（三支均已合入后，一次性仅尝试一次）：`git push origin --delete fix/branch-audit-incremental3-20261219 fix/merge-bridge-batch-be-20261219 fix/laneq-deploy-owner-verify-20261219` → `DELETE_RC=0`，原文：
  - `- [deleted]         fix/branch-audit-incremental3-20261219`
  - `- [deleted]         fix/laneq-deploy-owner-verify-20261219`
  - `- [deleted]         fix/merge-bridge-batch-be-20261219`
  - 本次无 403；`ls-remote` 复核三支已不存在。保护支 `main`/`beta`/备份/live/在飞/供 PR 均未删除。
- 本结算报告提交仅推送到 lane 支 `fix/merge-bridge-batch-bf-20261219`（保持 `beta` 单次推送）。

## 新问题

- 无遗留新问题；无冲突、无 FAIL。
- 任务附注“6408 报告”无法在仓库或 `/work` 定位，已按支上报告核收；如指其他对象需补充路径。
- laneq 生产部署路径在本沙箱只能静态验证，已标 UNKNOWN。

`MERGE-BRIDGE-BATCH-BF-DONE`
