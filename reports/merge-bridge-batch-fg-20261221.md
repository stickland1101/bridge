# 合并批 FG：windows-exe-artifact-B + lease-watermark-verify2 合入 beta（2026-12-21）

- Lane 报告支：`fix/merge-bridge-batch-fg-20261221`
- Marker：`MERGE-BRIDGE-FG-DONE`
- 隔离目录：`/work/bridge-merge-fg-20261221023837-13260`（唯一后缀 `20261221023837-13260`）
- 会话临时目录：`/tmp/lane-merge-fg/`
- 目标分支：`beta`

## 0. Gate0 / 环境

- `hostname`：`c8b61ce42999`（不是控制面 `hcss-ecs-47d5`；`/work` 存在，未命中 BLOCKED 条件）。
- `workspace_info`：`control_host=hcss-ecs-47d5`，`remote_root=/work/bridge`，`path_map` 含 `/home/collin -> /work`。
- `df -h /work`：`overlay 108G 1.6G 107G 2% /`，可用 107G，>= 20G 门槛。
- 克隆只走 capability broker：`git clone https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git ...`；全局 `insteadOf` 已含 `https://github.com/` 与 `git@github.com:` → broker。未匿名直连 github。

## 1. 目标 beta 头

- 合并前 `origin/beta`：`db76d113364083f8fe36009d1808cd3472c55571`
- 合并后 `beta`（已推送）：`09bff67155805dfc18fc49d58a69409bb294954c`
- 推送只做一次：`db76d113..09bff671  beta -> beta`

## 2. 逐支结果

### 2.1 `fix/windows-exe-artifact-20261221b`（代码支，占名额）

- ls-remote 头：`ac085ef39a84e42e890c1ee5f3fb151daf1cfce7`（合并前复核一致）
- Marker：`WINDOWS-EXE-ARTIFACT-B-DONE`（`docs/windows-exe-artifact-20261221b.md`）
- merge-base：`f3d96344f2c4161f9efa5454f066d4bbc948657c`
- 祖先检查：不是 beta 祖先；beta 也不是其祖先；`beta...src` ahead/behind = `159 3`
- 独有提交（3）：`ac085ef3`、`0f7efe27`、`408daf5a`
- 改动面：`.cnb.yml`、`cmd/bridge/main.go`、`docs/windows-exe-artifact-20261221b.md`、`scripts/acceptance-windows-exe-version-20261221b.sh`、`scripts/build-windows.sh`
- 冲突预判：`git merge-tree --write-tree origin/beta origin/fix/windows-exe-artifact-20261221b` → rc=0（无冲突）
- 合并结果：`3fae1a3f`（`--no-ff`），成功
- 合后源支删除：成功（`- [deleted] fix/windows-exe-artifact-20261221b`，rc=0，无 403）

### 2.2 `fix/lease-watermark-verify2-20261221`（报告支，附带合，不占代码名额）

- ls-remote 头：`78958d7a2885738bee0af7ae76e009f60be89398`（合并前复核一致）
- Marker：`LEASE-WATERMARK-VERIFY2-DONE`（`reports/lease-watermark-verify2-20261221.md`）
- merge-base：`db76d113364083f8fe36009d1808cd3472c55571`（即合并前 beta 头）
- 祖先检查：beta 是其祖先，可 fast-forward；`beta...src` ahead/behind = `0 2`
- 独有提交（2）：`78958d7a`、`61cdf91e`；只新增 `reports/lease-watermark-verify2-20261221.md`（140 行）
- 冲突预判：`git merge-tree --write-tree origin/beta origin/fix/lease-watermark-verify2-20261221` → rc=0（无冲突）
- 合并结果：`09bff671`（`--no-ff`），成功
- 合后源支删除：成功（`- [deleted] fix/lease-watermark-verify2-20261221`，rc=0，无 403）

## 3. 冒烟（命令 + 结果原文）

### 3.1 `go build ./...` → rc=1（存量问题，非本次合并引入）

```
found packages server (attach_revive_test.go) and sessionclient (pump_no_progress_test.go) in /work/bridge-merge-fg-20261221023837-13260/scripts/acceptance/zombie-freeze-20261221
```

在纯净 `origin/beta@db76d113` worktree 复现同样失败：

```
found packages server (attach_revive_test.go) and sessionclient (pump_no_progress_test.go) in /tmp/lane-merge-fg/beta-baseline/scripts/acceptance/zombie-freeze-20261221
baseline_rc=1
```

该目录未被本批合并触碰（`git diff --stat origin/beta..HEAD -- scripts/acceptance/zombie-freeze-20261221` 为空）。

### 3.2 受影响包构建 → rc=0

```
$ go build ./cmd/... ./internal/...
build_rc=0
```

### 3.3 受影响包测试 → rc=0

```
$ go test ./cmd/bridge/... ./internal/credgate/... ./internal/dash/...
ok  	github.com/stickland1101/bridge/cmd/bridge	47.416s
ok  	github.com/stickland1101/bridge/internal/credgate	0.211s
ok  	github.com/stickland1101/bridge/internal/dash	17.905s
test_rc=0
```

### 3.4 版本输出（兼容格式 + commit）

```
$ bridge --version
bridge dev
$ bridge version
bridge dev
$ bridge version -full
bridge dev commit 09bff67155805dfc18fc49d58a69409bb294954c
$ bridge help | head -2
bridge dev — 通用执行端 / 分流代理
commit: 09bff67155805dfc18fc49d58a69409bb294954c
```

`--version` / `version` 仍是 `bridge <Version>` 末字段兼容格式；`-full` 才附 commit。

### 3.5 dash 接口探活（隔离 HOME，127.0.0.1:18765）

```
$ bridge dash -listen 127.0.0.1:18765 -state '' -procs 0 -agents=false
bridge dash 已启动: http://127.0.0.1:18765/  采集 10s · 历史 90 点 · 认证 关闭（仅回环）

$ curl -i http://127.0.0.1:18765/healthz
HTTP/1.1 200 OK
Cache-Control: no-store
Content-Type: application/json; charset=utf-8
Content-Length: 12

{"ok":true}

$ curl -o /tmp/lane-merge-fg/dash-state.json -w 'http=%{http_code} bytes=%{size_download}\n' http://127.0.0.1:18765/api/state
http=200 bytes=23721

$ curl -o /tmp/lane-merge-fg/dash-root.html -w 'http=%{http_code} bytes=%{size_download}\n' http://127.0.0.1:18765/
http=200 bytes=247445
```

探活后进程已 kill（rc=0）。

## 4. 新问题

- 本次合并未引入新问题。
- 存量问题（仅记录）：`scripts/acceptance/zombie-freeze-20261221/` 同一目录混有 `server`/`sessionclient`/`main` 多个 package，导致 `go build ./...` 在 beta 上本来就失败；与本批无关，已在纯净 beta 复现。
