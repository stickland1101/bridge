# V5 双侧测试对账

| 侧 | 树 | 命令 | 退出码 | ok 包 | FAIL 包 |
| --- | --- | --- | --- | --- | --- |
| feat `feat/dash-mobile-20261205` @ 9983e22 | /work/bridge-dash-mobile-fix-20261205 | `GOCACHE=/tmp/gocache-fix GOTOOLCHAIN=local go test ./... -count=1` | EXIT=0 | 47 | 0 |
| main @ 24731042 | /work/bridge-dash-mobile-main-20261205 | `GOCACHE=/tmp/gocache-main GOTOOLCHAIN=local go test ./... -count=1` | EXIT=0 | 47 | 0 |

- 失败集对称差：**0**（feat-only=[], main-only=[]）
- 原始日志：`go-test-fix.log`、`go-test-main.log`（各自末尾带 `EXIT=` 行与 GOCACHE/sparse 记录）

## 定向复跑（-count=3）

| 用例 | feat 侧 | main 侧 | 日志 |
| --- | --- | --- | --- |
| `sessionclient.TestPumpAbnormalCloseExhaustion` | 3/3 PASS | 3/3 PASS | `targeted-rerun-fix.log` / `targeted-rerun-main.log` |
| `cmd/bridge.TestControlComposeDashTasksUsesEntrypoint` | 3/3 PASS | 3/3 PASS | 同上 |

## 此前 14 项失败簇的定性

前述 `TestControlComposePassesA2ARequiredFlags`、`TestControlImageShipsACPServerAdapter`、`TestEntrypoint*`、`TestDashTasksEntrypoint*`、`TestDashDeployScriptsDoNotInlineCredential`、`TestControlComposeDashTasksUsesEntrypoint` 的失败，
根因是本刀工作树用 sparse checkout 只取了 `cmd/internal/reports`，未取 `deploy/`；这些用例读 `../../deploy/docker/*`。
负对照 `go-test-sparse-artifact-control.log` 在同样缺 `deploy/` 的条件下复现同一失败文案（`no such file or directory`），补入 `deploy` 后全绿。
另有一次两侧同时 `[build failed]`，日志为共享 `/tmp/.cache/go-build` 中指向已删除条目的损坏索引；清理后按树隔离 GOCACHE 复跑全绿。
结论：两项均属**环境/取用假象**，不是 feat 新增失败，也不是 main 基线回归。
