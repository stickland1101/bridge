# BRIDGE-BETA-READY-1246 — bridge beta dba1e135 提升就绪核查

- 报告分支：`investigate/bridge-beta-ready-dba1e135-20261215`（基于被核查提交 `dba1e135797274f6afe69a2a63db2ce0bea053d1`，只提交本报告）
- Marker：`BRIDGE-BETA-READY-1246-DONE`
- Lane / trace：`2a2f4257`（`BRIDGE_TRACE_ID=2a2f4257`）
- 隔离目录：`/tmp/lane-betaready/repo`；临时目录：`/tmp/lane-betaready/`；短 TMPDIR：`/tmp/lbt`（测试后清理）
- 被核查头：`beta/dba1e135797274f6afe69a2a63db2ce0bea053d1`（tree `7b46974e9c60c497354d0f369c0f36b44057e4d3`）
- `ls-remote` 时间线：
  - 核查开始：`main=49b66bb8e39fb04bb943d1bd0ac8d4e7837dc640`，`beta=6e3c366013fb35ae85cf3a8b534da1e691c54e2f`（任务指定审计 `dba1e135`；live beta 已在其上多 2 提交）；
  - 报告分支 push 前/后复核：**`main=6e3c366013fb35ae85cf3a8b534da1e691c54e2f`、`beta=6e3c366013fb35ae85cf3a8b534da1e691c54e2f`**（`main` 在核查窗口内由 `49b66bb` 前进到 `6e3c366`，已将 beta 提升）。
- 边界：未合入 main/beta、未部署、未重启、未删分支；只推本报告分支；未读取或回显任何凭据值。

## 结论

**READY（针对 `dba1e135`；且 `dba1e135` 已被当前 main 包含）** — 证据：

1. 相对核查开始时 `main=49b66bb`，其为 `dba1e135` 的直接祖先，`main..dba1e135=4`、`dba1e135..main=0`，无冲突/无 main 独有提交。复核时 main 已前进到 `6e3c366`：`git merge-base --is-ancestor dba1e135 origin/main` rc=0，`main..dba1e135=0`、`dba1e135..main=2`（即 `dba1e135` 已随 beta 提升进入当前 main，紧接其后的 2 个提交为 `b6c6ffe`/`6e3c366`）。
2. `control-image` 修复分支已合入：`2cd80f9`（`fix/bridge-control-image-build-20261215`）经 merge `dba1e13` 包含在 `dba1e135` 内（也在当前 main `6e3c366` 内）；`.cnb.yml` 5 处共享 registry cache 引用全部指向 `bridge-control:buildcache`，旧 `bridge:buildcache` 引用 0 处。
3. 构建与测试全绿：`go build ./...` rc=0；`TMPDIR=/tmp/lbt go test -count=1 -timeout=10m ./...` rc=0（全包通过，含 CI 范围的 `./internal/executorlink/...`）；control/lane/install/cred-ingress 静态测试全部 rc=0。

**漂移/当前状态提示**：任务指定的 `beta dba1e135` 已不是远端 tip；核查期间 `beta` 为 `6e3c366`（含 `b6c6ffe fix/cred-repo-wildcard-20261215`），且 push 前复核 `main` 也已从 `49b66bb` 前进到 `6e3c366`，即当前 `main == beta == 6e3c366`，已包含本次审计的 `dba1e135` 与 control-image 修复。未发现阻断 `dba1e135` 或当前 main 的代码/测试问题。

## 0. Gate0

| 条件 | 实测 | 判定 |
| --- | --- | --- |
| hostname 非 `hcss-ecs-47d5` | `9bba4e84493d` | PASS |
| `/work` 存在 | 存在 | PASS |
| 隔离目录可建 | `/tmp/lane-betaready/repo` 创建成功；磁盘余量约 107G（>=20G） | PASS |
| staged 凭据可 clone | 使用 0600 staged PAT 文件 + 隔离 `GIT_CONFIG_GLOBAL=/tmp/lane-betaready/gitconfig`，`git clone`/`ls-remote` rc=0（未回显 token） | PASS |

凭据路径补充：`bridge cred doctor -json` 为 `ok=true/ready=true`、broker `/healthz` 200，但 live broker 的 capability 对 `stickland1101/bridge.git` 仍返回 `403 {"code":"repo-not-allowed","entry":"git/github","hint":"capability is bound to a different repository","op":"fetch","scope":"stickland1101/bridge.git"}`（即 `b6c6ffe` 修复尚未部署）；因此本次按 staged PAT 文件在隔离配置下执行 clone/fetch，不修改全局 gitconfig。核查结束已删除隔离目录中的 `.git-credentials` 副本。

## 1. beta/main 关系与提交清单

- 核查开始时（`main=49b66bb`）：`git merge-base --is-ancestor main dba1e135` rc=0（YES）；`main..dba1e135 = 4` 个提交。
- push 后抓取远端（`main=6e3c366`）：`git merge-base --is-ancestor dba1e135 origin/main` rc=0（YES）；`main..dba1e135=0`、`dba1e135..main=2`（`b6c6ffe`、`6e3c366`）。
- 审计开始时 `main..dba1e135` 的 4 个提交（旧→新，已包含在后续 `6e3c366` 中）：

```text
3e8f6bd test(cred): make self-install shim assertion symlink-safe
9cb3104 Merge branch 'fix/credtools-selfinstall-test-20261215' into beta (CREDTOOLS-MERGE-1126-DONE)
2cd80f9 ci(cnb): point shared registry cache at bridge-control package
dba1e13 Merge remote-tracking branch 'origin/fix/bridge-control-image-build-20261215' into beta
```

- 相对核查开始时的 `main=49b66bb`：`dba1e135..main = 0`，`git diff --stat main..dba1e135` 仅 3 个文件：
  - `.cnb.yml`（17 行变更）
  - `internal/credtools/credtools_test.go`（+85 附近）
  - `reports/credtools-selfinstall-test-20261215.md`（+66）
- 漂移/当前远端：核查中 `origin/beta` 与 push 后 `origin/main` 均为 `6e3c366`；`git log --oneline dba1e13..origin/main` = `6e3c366 Merge branch 'fix/cred-repo-wildcard-20261215' into beta (MERGE-CRED-REPO-WILDCARD-DONE)`、`b6c6ffe credbroker: support wildcard repo binding`。

## 2. control-image 修复在内验证

- `git merge-base --is-ancestor 2cd80f9 dba1e135` → rc=0（YES）；修复分支 `origin/fix/bridge-control-image-build-20261215` 即 `2cd80f9`。
- `dba1e13` 是 `2cd80f9` 合入 beta 的 merge commit，diff 与 `2cd80f9` 相同，只改 `.cnb.yml`。
- `.cnb.yml` 核查：
  - 旧引用 `ghcr.io/stickland1101/bridge:buildcache`：**0** 处；
  - 新引用 `ghcr.io/stickland1101/bridge-control:buildcache`：**5** 处（line 67 main `--cache-to`、81 main `--cache-from`、191 PR `--cache-from`、258 tag `--cache-to`、268 tag `--cache-from`；另 line 255 注释）；
  - YAML 解析成功（5 个顶层事件段）；全部 **27** 段 shell `script` 经 `bash -n`：**0 失败**。
- 控制面镜像静态门禁：
  - `python3 deploy/test_dockerfile_control_cred_image.py` → **8/8 OK** rc=0（含 control target 契约、compose cred-broker/cred-lease profile、mutation 检测）；
  - `python3 deploy/test_dockerfile_install.py` → **2/2 OK** rc=0；
  - `python3 deploy/test_dockerfile_lane_image.py` → **6/6 OK** rc=0；
  - `python3 deploy/test_cred_ingress_config.py` → **5/5 OK** rc=0。
- 说明：本机无 Docker daemon/CNB 控制台权限，未做真实镜像构建或 CNB 日志复核；以上为代码树内包含关系与静态门禁证据。

## 3. Go 构建与测试证据

环境：Go `go1.27.5 linux/amd64`（`GOTOOLCHAIN=local`），所有缓存/模块置于 `/tmp/lane-betaready/`，未写仓库外共享目录。

| 门禁 | 结果 |
| --- | --- |
| `go build ./...` | **rc=0** |
| `TMPDIR=/tmp/lbt go test -count=1 -timeout=10m ./...` | **rc=0**（全部包通过；含 `internal/executorlink` 0.124s、`internal/credtools` 0.047s、`internal/credbroker` 51.938s、`cmd/acp-remote` 86.797s、`internal/server` 36.652s、`test/a2a` 30.024s） |
| CI 范围（`.github/workflows/go-test.yml` / `.cnb.yml`） | `go build ./...` + `go test ./internal/executorlink/...` 均通过 |

环境说明：首次用默认 harness `TMPDIR=/tmp/.pi/agent/sessions/tmp` 跑全量时，只有 `internal/client` 的 unix socket 测试因路径超过 108 字节报 `bind: invalid argument`；改用短 `TMPDIR=/tmp/lbt` 后同套全量 `go test ./...` 全绿，确认是运行环境路径长度而非代码缺陷。

其他脚本回归（均为 rc=0）：`deploy/test_gitcred_guard.py`、`deploy/test_lane_notify_inbox.py`（14 tests OK）、`deploy/test_codeg_mcp_workspace_socket.py`（10 tests OK）、`deploy/test_codeg_mcp_relay_filter.py`、`deploy/test_executor_target.py`（18 tests OK）。

## 4. 给 supervisor 的清单

1. 结论：`dba1e135` 已 READY，且 push 后实测当前 `main == beta == 6e3c366`，`dba1e135` 已被 main 包含（`dba1e135..main=2`）；无需再单独提升 `dba1e135`。
2. 若需确认提升动作：当前 main `6e3c366` 已含 `dba1e135` + `b6c6ffe`/`6e3c366`（cred-broker wildcard repo 绑定修复），且 `2cd80f9` control-image 修复也在其中。
3. `control-image` 修复（`2cd80f9`）已在 `dba1e135` 及当前 main `6e3c366` 内；需核对 CNB 对 main 头 `6e3c366` 的 main push 是否成功产出 `bridge-control:sha-6e3c366` / `latest`（本 lane 不部署/不触发）。
4. 本 lane 只提交/推送本报告分支；未合入 main/beta、未部署、未删分支。

BRIDGE-BETA-READY-1246-DONE
