# Dockerfile executor_target 安装修复 — 合入报告（第7步 merge lane）

- 合入 lane：本仓唯一 main 写者；只合入不部署（GHCR 车由监督在合入后执行）。
- 被合对象：修复分支 `fix/dockerfile-executor-target-20261207` @`1770ba05cd0972b87908efd2d5e23e2ee4e79f87`
- 前提 main：`5e91eb96e9d6ff52971bf32c2ba2972a199423a5`
- 显式远端：`https://github.com/stickland1101/bridge.git`（唯一使用；未从租约推断）
- 合入分支：`merge/dockerfile-executor-target-20261207`（从前提 main 切出）
- 克隆租约：`/work/bridge/merge-dockerfile-20261207`
- Go 工具链：`/work/bridge/toolchain/go`（go1.27.4 linux/amd64，租约内，未做控制面构建）

## Gate0 v3 自证（PASS）

1. `mkdir -p ~/.config/git` 完成（HOME=/tmp）。
2. 凭据落盘 `~/.config/git/credentials` 与 `~/.git-credentials`，仅 stat 验 mode：
   ```
   600 /tmp/.config/git/credentials
   600 /tmp/.git-credentials
   ```
   （未打印任何凭据内容）
3. `git config --global credential.helper` = `store`。
4. `GIT_TERMINAL_PROMPT=0 git ls-remote https://github.com/stickland1101/bridge.git refs/heads/main refs/heads/fix/dockerfile-executor-target-20261207`：
   ```
   1770ba05cd0972b87908efd2d5e23e2ee4e79f87	refs/heads/fix/dockerfile-executor-target-20261207
   5e91eb96e9d6ff52971bf32c2ba2972a199423a5	refs/heads/main
   rc=0
   ```
   main==5e91eb96 ✓，修复分支==1770ba05 ✓，rc=0 ✓。main 未移动，无需 rebase。
5. Go 已在租约 `/work/bridge/toolchain/go` 存在（go1.27.4），无需安装；未做控制面构建。

## M1 试合入（PASS）

- `git merge-tree <base> main origin/fix/...`：rc=0，输出 227 行，**无冲突标记**（无 `<<<<<<<`/`=======`/`>>>>>>>`/`changed in both`/`CONFLICT`）。
- 临时 `git merge --no-ff --no-commit origin/fix/...`：`Automatic merge went well`，rc=0，`git diff --diff-filter=U` 空（无未合并文件），随后 `git merge --abort` 复原。
- 合入后树上静态审计（control 阶段 `FROM alpine:3.22 AS control` 起于第 215 行）：
  ```
  238:COPY deploy/codeg-mcp-relay.py /usr/local/bin/codeg-mcp-relay
  239:COPY deploy/claude-transcript-sync.py /usr/local/bin/claude-transcript-sync
  243:COPY deploy/executor_target.py /usr/local/bin/executor_target.py
  ```
  executor_target.py 与两脚本同装 `/usr/local/bin`（脚本以该目录运行，sys.path 含脚本目录，模块同目录可被 import）。

## M2 双侧对账（PASS）

前提侧 = worktree @main(5e91eb9)；合入侧 = 合入分支树 @dc70427。共享 GOCACHE/GOPATH。

### go vet ./...
- 前提 main：rc=0
- 合入后：rc=0

### go test ./...（失败集对称差）
- 前提 main：rc=0，失败集 = 空。
- 合入后首跑：rc=1，失败集 = `{ internal/server: TestOrphanScanSkipsFrozenSession }`
  - 失败原文：`orphan_test.go:450: 冻结后进程应为 stopped(T)，实际 'R'`（SIGSTOP 后进程状态检查在满载并行下未及收敛的时序抖动；修复仅动 Dockerfile+deploy 测试，未触任何 Go 代码）。
- 抖动证伪（禁止 sleep/retry/Skip/放宽断言，仅隔离重跑）：
  - 前提 main 隔离重跑 `TestOrphanScanSkipsFrozenSession` ×5：rc=0 ×5（ok）。
  - 合入侧隔离重跑 ×5：rc=0 ×5（ok）。
  - 合入侧整包 `go test ./internal/server/`：rc=0（ok 27.7s）。
  - 合入侧 `go test ./...` 全量重跑：rc=0，失败集 = 空。
- 对称差：前提失败集 ∅ vs 合入（重跑后）失败集 ∅ → **对称差 = 0**。

### python3 -m unittest discover -s deploy -p 'test_*.py'
- 前提 main：`Ran 28 tests ... OK`
- 合入后：`Ran 30 tests ... OK`
- 差异 +2：新增回归测试 `deploy/test_dockerfile_install.py`（2 个用例：`test_control_stage_installs_expected_scripts`、`test_imported_local_modules_are_installed`），为本次修复引入，符合预期。

## M3 安装布局真跑（PASS，补 daemon 腿）

临时 bin `/tmp/m3-bin` 按镜像 control 布局放 `codeg-mcp-relay`、`claude-transcript-sync`、`executor_target.py`；`env -u BRIDGE_EXECUTOR -u BRIDGE_EXECUTOR_LINK`、临时 HOME=/tmp/m3-home（无 `~/.config/bridge/executor-link.yaml`）。

- **T1 claude-transcript-sync --check**：rc=1，stdout=`null`，stderr 无 `ModuleNotFoundError` → PASS。
- **T2 daemon 前台 timeout 5s**：rc=124（timeout 预期）；日志 `~/.local/state/bridge/claude-transcript-sync.log`：
  ```
  2026-12-07T02:42:40 start pid=83591 targets=0
  2026-12-07T02:42:40 no executor target configured; idle (not connecting)
  ```
  见 `targets=0` + `idle (not connecting)`，无 `ModuleNotFoundError` → PASS。
- **T3 codeg-mcp-relay**：日志 `listening 127.0.0.1:18991 (mcp=...)`，无 `ModuleNotFoundError` → PASS。
- **T4 负对照**（删 `executor_target.py` 后 --check）：rc=1，stderr 复现
  `ModuleNotFoundError: No module named 'executor_target'` → PASS（前提侧缺陷可复现）。

## M4 合入执行（PASS）

- M1-M3 全 PASS 后将修复分支合入 main：merge commit `dc70427` 保留双亲 `[7717bc1, 1770ba0]`（第一亲为主线 main+骨架报告，第二亲为修复分支 tip 1770ba0），随后报告提交 `27223b5`。
- 推远端 main：`5e91eb9..27223b5  main -> main`，rc=0。
- ls-remote 回读 main 头：
  ```
  27223b59435c48c6c3c1c29f2e45cef4e465999e	refs/heads/main
  rc=0
  ```
- 合入后 main 头：`27223b59435c48c6c3c1c29f2e45cef4e465999e`
- 合入后树 diff 相对前提 main（5e91eb9）name-status：
  ```
  M	deploy/docker/Dockerfile
  A	deploy/test_dockerfile_install.py
  A	reports/dockerfile-executor-target-fix-20261207.md
  A	reports/dockerfile-executor-target-merge-20261207.md
  ```
  即 Dockerfile +1 COPY（含 3 行注释）、新增回归测试、实现报告三件，外加本合入报告提交，符合预期；Dockerfile 改动仅为新增 `COPY deploy/executor_target.py /usr/local/bin/executor_target.py` 及其上方 3 行注释。

## 结论

- Gate0 v3：PASS
- M1 试合入：PASS
- M2 双侧对账：PASS（go vet 双侧 rc=0；go test 失败集对称差 0，唯一抖动 TestOrphanScanSkipsFrozenSession 已隔离重跑证伪；python 28→30）
- M3 安装布局真跑：PASS（含 daemon 腿 targets=0 + idle (not connecting)；负对照复现 ModuleNotFoundError）
- M4 合入执行：PASS（main 头 27223b5，双亲保留）
- 未部署、未拉 GHCR 镜像、未改修复分支内容、未本地打包镜像。

DOCKERFILE-EXECUTOR-TARGET-MERGE-DONE