# Bridge Relay Lease Kaggle 4:1 — 合入报告

lane: bridge 合入 lane（pi-remote / Colab 租约）；只合入，不部署、不重启任何服务、不动控制器。
远端（显式）：https://github.com/stickland1101/bridge.git
前提 main：19e635ccfc02edc3a7455453b29842e6d7c87986
候选：fix/relay-lease-kaggle-4to1-20261208 @1a707121fec06163ec4186bcfacb0bc57745f4fa
verify：verify/relay-lease-kaggle-4to1-step6-20261208 @5d37516439f18d2ae8789fa69406eb0c1bf5cccc
合入分支：merge/relay-lease-kaggle-4to1-20261208
报告：reports/relay-lease-kaggle-4to1-merge-20261208.md

## Gate0 证据（先做，不过即 BLOCKED）

- `mkdir -p ~/.config/git`；`/work/credstage/.git-credentials` → `~/.config/git/credentials` 与 `~/.git-credentials`；`chmod 600`；`git config --global credential.helper store`。
- `ls -l`：两文件均 `-rw------- 1 root root 397 ...`（权限 600，内容不录报告）；`git config --global --get credential.helper` -> `store`。
- `git ls-remote https://github.com/stickland1101/bridge.git HEAD` 原文：`19e635ccfc02edc3a7455453b29842e6d7c87986	HEAD`；`ls-remote rc=0`。
- 克隆 `/work/bridge-merge-4to1` rc=0；关键 ref 原文（`git for-each-ref ... refs/remotes/origin`）：
  - `19e635ccfc02edc3a7455453b29842e6d7c87986 refs/remotes/origin/main`
  - `1a707121fec06163ec4186bcfacb0bc57745f4fa refs/remotes/origin/fix/relay-lease-kaggle-4to1-20261208`
  - `5d37516439f18d2ae8789fa69406eb0c1bf5cccc refs/remotes/origin/verify/relay-lease-kaggle-4to1-step6-20261208`
- 哈希核验：main MATCH（19e635c）/ candidate MATCH（1a707121）/ verify MATCH（5d375164），三项精确一致。
- 环境观察：`go` 不在当前 PATH（非 Gate0 阻断），测试前补装并显式记录版本/路径。

Gate0 结论：PASS（凭据、ls-remote、三哈希全部 rc=0 且匹配）。

## M1 试合入（合入分支上 git merge / ort）

环境补证：`/usr/local/go/bin/go version` 原文 `go version go1.27.0 linux/amd64`（显式 `PATH=/usr/local/go/bin:$PATH`）。
命令：`git merge --no-ff -s ort -m 'merge: candidate fix/relay-lease-kaggle-4to1-20261208 @1a707121 into merge lane' 1a707121fec06163ec4186bcfacb0bc57745f4fa`
`merge rc=0`；stdout 原文：
```
Merge made by the 'ort' strategy.
 cmd/bridge/relay_lease_4to1_test.go         | 183 ++++++++++++++++++++++++++++
 cmd/bridge/relaygroups.go                   |  33 +++--
 internal/relay/relay.go                     |  38 +++++-
 reports/relay-lease-kaggle-4to1-20261208.md | 119 ++++++++++++++++++
 4 files changed, 358 insertions(+), 15 deletions(-)
 create mode 100644 cmd/bridge/relay_lease_4to1_test.go
 create mode 100644 reports/relay-lease-kaggle-4to1-20261208.md
```
stderr 0 行；`git diff --name-only --diff-filter=U` 0 行 → 冲突面 0（无冲突标记）。
合入头/双亲 `git rev-list --parents -n1 HEAD` 原文：`018580c9c41cd58ba5f4943681834a1176471a41 83ec09a235a4dade11b277aa8cd44ecde63790d7 1a707121fec06163ec4186bcfacb0bc57745f4fa`。
合入树定向测试：`go test ./cmd/bridge -run TestRelayGroupLease -count=1 -v`，`rc=0`，关键原文逐字：
```
--- PASS: TestRelayGroupLease4to1AcceptsSlotBackend (0.04s)
--- PASS: TestRelayGroupLeaseValidationMatrix (0.03s)
    --- PASS: TestRelayGroupLeaseValidationMatrix/4to1-正例 (0.01s)
    --- PASS: TestRelayGroupLeaseValidationMatrix/错误ID (0.00s)
    --- PASS: TestRelayGroupLeaseValidationMatrix/过期条目 (0.01s)
    --- PASS: TestRelayGroupLeaseValidationMatrix/跨文件ID (0.00s)
    --- PASS: TestRelayGroupLeaseValidationMatrix/空lease (0.00s)
    --- PASS: TestRelayGroupLeaseValidationMatrix/MS-1to1-正例 (0.00s)
    --- PASS: TestRelayGroupLeaseValidationMatrix/Colab-1to1-正例 (0.00s)
PASS
ok  	github.com/stickland1101/bridge/cmd/bridge	0.079s
```
计数：1 顶层 + 7 子测试 = 8/8 PASS。

M1 结论：PASS（ort rc=0、冲突面 0、合入树定向 8/8 PASS rc=0）。

## M2 双侧全量对账（detached 写日志 + 轮询）
前提树：`git worktree add --detach /tmp/m2-premise 19e635c` + 候选测试 blob（仅 untracked，`git status --porcelain` = `?? cmd/bridge/relay_lease_4to1_test.go`，tracked diff 0 行）；tree `48e65835104130053a8f83c04d075262f1536301`。
合入树：`git worktree add --detach /tmp/m2-merge 018580c9c41cd58ba5f4943681834a1176471a41`（清工作区）。
四任务 `setsid sh -c "cd <tree> && PATH=/usr/local/go/bin:$PATH <cmd> > /tmp/<name>.log 2>&1; echo $? > /tmp/<name>.rc"` 后台启动，仅轮询 rc 文件；每树单次运行，无 retry / 无 sleep 埋点 / 无 Skip / 未改断言。
命令逐字：`go vet ./...`、`go test ./... -count=1`。rc 原文：
```
m2-premise-vet.rc=0
m2-premise-test.rc=1
m2-merge-vet.rc=0
m2-merge-test.rc=0
```
两侧 vet 日志仅 `go: downloading ...`（前提 9 行 / 合入 10 行），无 vet 诊断；`grep -nE "build failed|\[build failed\]|panic:|signal: killed|cannot find|undefined:"` 四日志均 0 命中。
前提侧 test 失败集原文（`grep -E "^(--- FAIL:|    --- FAIL:|FAIL[[:space:]]+github\.com/)"`）：
```
--- FAIL: TestNewRelayGroupRefreshLoop (0.00s)
--- FAIL: TestRelayGroupLease4to1AcceptsSlotBackend (0.00s)
--- FAIL: TestRelayGroupLeaseValidationMatrix (0.01s)
    --- FAIL: TestRelayGroupLeaseValidationMatrix/4to1-正例 (0.00s)
    --- FAIL: TestRelayGroupLeaseValidationMatrix/过期条目 (0.00s)
FAIL	github.com/stickland1101/bridge/cmd/bridge	25.090s
--- FAIL: TestRunRecordsTombstoneOnExit (4.07s)
FAIL	github.com/stickland1101/bridge/internal/server	29.478s
```
合入侧 test 失败集原文：空（0 行）。

### M2 失败集对称差（原始输出逐字）
`comm -3 /tmp/m2-premise-fails.sorted /tmp/m2-merge-fails.sorted` 原文：
```
    --- FAIL: TestRelayGroupLeaseValidationMatrix/4to1-正例 (0.00s)
    --- FAIL: TestRelayGroupLeaseValidationMatrix/过期条目 (0.00s)
--- FAIL: TestNewRelayGroupRefreshLoop (0.00s)
--- FAIL: TestRelayGroupLease4to1AcceptsSlotBackend (0.00s)
--- FAIL: TestRelayGroupLeaseValidationMatrix (0.01s)
--- FAIL: TestRunRecordsTombstoneOnExit (4.07s)
FAIL	github.com/stickland1101/bridge/cmd/bridge	25.090s
FAIL	github.com/stickland1101/bridge/internal/server	29.478s
```
`diff -u /tmp/m2-premise-fails.sorted /tmp/m2-merge-fails.sorted` 原文：
```
--- /tmp/m2-premise-fails.sorted	2026-12-07 19:18:24.088710912 +0000
+++ /tmp/m2-merge-fails.sorted	2026-12-07 19:18:24.089710986 +0000
@@ -1,8 +0,0 @@
-    --- FAIL: TestRelayGroupLeaseValidationMatrix/4to1-正例 (0.00s)
-    --- FAIL: TestRelayGroupLeaseValidationMatrix/过期条目 (0.00s)
---- FAIL: TestNewRelayGroupRefreshLoop (0.00s)
---- FAIL: TestRelayGroupLease4to1AcceptsSlotBackend (0.00s)
---- FAIL: TestRelayGroupLeaseValidationMatrix (0.01s)
---- FAIL: TestRunRecordsTombstoneOnExit (4.07s)
-FAIL	github.com/stickland1101/bridge/cmd/bridge	25.090s
-FAIL	github.com/stickland1101/bridge/internal/server	29.478s
```
前提侧 4 条新测试预期红（单独标注，不计 symdiff）：
1. `TestRelayGroupLease4to1AcceptsSlotBackend`
2. `TestRelayGroupLeaseValidationMatrix/4to1-正例`
3. `TestRelayGroupLeaseValidationMatrix/过期条目`
4. `TestRelayGroupLeaseValidationMatrix`（父用例因子用例失败而红）
包级 `FAIL github.com/stickland1101/bridge/cmd/bridge 25.090s` 为上述 4 条汇总行，同属预期，不是额外失败。

### M2 额外 symdiff：同 blob 隔离复跑证伪（贴原文）
剩余 3 行（`TestNewRelayGroupRefreshLoop`、`TestRunRecordsTombstoneOnExit`、包级 `.../internal/server`）用同一 blob 隔离复跑：新 detached worktree `/tmp/m2-premise-iso` @19e635c，tree `48e65835104130053a8f83c04d075262f1536301`，`git status --porcelain` = `?? cmd/bridge/relay_lease_4to1_test.go`（与前提树同 blob）。
命令（单次，-count=1，未改测试）：
```
go test ./cmd/bridge -run '^TestNewRelayGroupRefreshLoop$' -count=1 -v
go test ./internal/server -run '^TestRunRecordsTombstoneOnExit$' -count=1 -v
m2-iso-refresh.rc=0
m2-iso-tombstone.rc=0
```
refresh 原文：
```
=== RUN   TestNewRelayGroupRefreshLoop
2026/12/07 19:18:49 relay[18992] relay backend agent -> 127.0.0.1:19092（热加载）
2026/12/07 19:18:49 relay[18992] 初始同步: +[agent] -[]
2026/12/07 19:18:49 relay[18992] group 就绪 listen=127.0.0.1:18992 backends=[agent] enabled=true
2026/12/07 19:18:49 relay[18992] relay backend agent -> 127.0.0.1:19092（热加载）
2026/12/07 19:18:49 relay[18992] 策略热加载: +[agent] -[]
--- PASS: TestNewRelayGroupRefreshLoop (0.07s)
PASS
ok  	github.com/stickland1101/bridge/cmd/bridge	0.075s
```
tombstone 原文：
```
=== RUN   TestRunRecordsTombstoneOnExit
2026/12/07 19:18:40 session start backend=t pid=34467 id=741989be84935d5c1ee1d11605f80414 resumable=true cwd=/tmp/TestRunRecordsTombstoneOnExit3892618172/001 trace=
2026/12/07 19:18:44 session end backend=t pid=34467 code=137 cwd=/tmp/TestRunRecordsTombstoneOnExit3892618172/001 id=741989be84935d5c1ee1d11605f80414 reason="exit delivered" attaches=1 age=4s trace=
--- PASS: TestRunRecordsTombstoneOnExit (4.12s)
PASS
ok  	github.com/stickland1101/bridge/internal/server	4.129s
```

剔除 4 条预期红（含包级汇总）与 3 条同 blob 隔离证伪红后，最终 symdiff 原文：
```
comm -3 final: ''
diff -u final: ''
```
即 `comm -3` 与 `diff -u` 输出均 0 字节 / 0 行。
红项分类：`script-error` 0（四份 vet/test 日志无 build failed / panic / SIGKILL / undefined 标记）；`test-failure` 全部——4 条预期红为 `relay_lease_4to1_test.go:109/146/154` 的断言失败；`TestNewRelayGroupRefreshLoop` 为端口占用（`bind: address already in use`），`TestRunRecordsTombstoneOnExit` 为时序断言（`orphan_test.go:424`），二者同 blob 隔离复跑 rc=0/PASS，已证伪，非候选引入。
合入侧新增 8 条定向测试 PASS 单独标注：M1 合入树定向 `TestRelayGroupLease` 1 顶层 + 7 子 = 8/8 PASS（rc=0，原文见 M1）；M2 合入侧全量 `go test ./... -count=1` rc=0、失败集 0 行，未产生新增红。
纪律：全程单次运行；无 sleep/retry 注入测试、无 Skip、无放宽断言；隔离复跑仅为 symdiff 证伪，不改任何代码。

M2 结论：PASS（vet 0/0；test 1/0；4 条预期红 + 3 条同 blob 隔离证伪红剔除后 symdiff 空）。

## M3 审计复核（廉价复核，不重做复验）
合入 diff 文件清单原文（`git diff --name-status 19e635c HEAD`，含本 lane skeleton 报告）：
```
A	cmd/bridge/relay_lease_4to1_test.go
M	cmd/bridge/relaygroups.go
M	internal/relay/relay.go
A	reports/relay-lease-kaggle-4to1-20261208.md
A	reports/relay-lease-kaggle-4to1-merge-20261208.md
```
改动生产文件 = `cmd/bridge/relaygroups.go`、`internal/relay/relay.go`。其 added lines 中含 kaggle 的原文（`git diff -U0 ... | grep "^+" | grep -i kaggle`）：
```
+	// 注册名 -> 该执行端策略绑定的租约文件。Kaggle 的隧道名与租约槽位名是
+	// 4:1（kaggle-probe 对 kaggle-balsercamps{,-2,-3,-4}），校验必须按
+	// Backend 是租约槽位身份，可与隧道名 4:1（如 kaggle-probe 对
+	// kaggle-balsercamps{,-2,-3,-4}）。为空时逐字回退 LeaseFiles/LeaseFile 旧语义。
```
对应合入树行号（均注释）：`cmd/bridge/relaygroups.go:96-97`；`internal/relay/relay.go:74-75`。
不加白名单的精确行号证据（原文）：
```
cmd/bridge/relaygroups.go:96:	// 注册名 -> 该执行端策略绑定的租约文件。Kaggle 的隧道名与租约槽位名是
cmd/bridge/relaygroups.go:97:	// 4:1（kaggle-probe 对 kaggle-balsercamps{,-2,-3,-4}），校验必须按
internal/relay/relay.go:74:	// Backend 是租约槽位身份，可与隧道名 4:1（如 kaggle-probe 对
internal/relay/relay.go:75:	// kaggle-balsercamps{,-2,-3,-4}）。为空时逐字回退 LeaseFiles/LeaseFile 旧语义。
```

分支谓词 grep（`git diff -U0 ... | grep "^+" | grep -nE '== *"kaggle"|case *"kaggle"|KindKaggle|LeaseKindKaggle'`，原文）：
```
NO kaggle predicate/branch in added production lines
```
说明：合入树 `internal/relay/relay.go:816: case "colab", "kaggle", "modelscope", "leased":` 为前提存量（前提树 `19e635c:internal/relay/relay.go:790` 同句，diff 未改），不是本次新增分支谓词。
空映射回退 `requireBackend=true` 在位，行号原文：
```
internal/relay/relay.go:544://   - LeaseFilesByName 为空：回退旧语义（LeaseFiles/LeaseFile + backend==name + id==lease）。
internal/relay/relay.go:568:	return s.verifyLeaseInFiles(name, lease, files, true)
internal/relay/relay.go:575:func (s *Server) verifyLeaseInFiles(name, lease string, files []string, requireBackend bool) string {
internal/relay/relay.go:591:			if requireBackend {
internal/relay/relay.go:592:				if l.Backend != name {
```
语义：映射非空只查 `name` 绑定文件且不要求 `Backend==name`；映射为空逐字回退旧语义（`backend==name + id==lease`），`requireBackend=true` 位于 568 行调用点。

M3 结论：PASS（4 文件候选 + 1 文件 skeleton 报告；新增生产行 kaggle 仅 4 行注释、无分支谓词；空映射回退在位）。

## M4 合入 main
M1-M3 全绿后复核 `git ls-remote https://github.com/stickland1101/bridge.git refs/heads/main` 原文：`19e635ccfc02edc3a7455453b29842e6d7c87986	refs/heads/main`，rc=0（未移动）。
命令：`git checkout main`；`git merge --no-ff -s ort -m "merge: relay lease kaggle 4:1 fix via merge/relay-lease-kaggle-4to1-20261208" merge/relay-lease-kaggle-4to1-20261208`。
`main merge rc=0`；stdout 原文：
```
Merge made by the 'ort' strategy.
 cmd/bridge/relay_lease_4to1_test.go               | 183 ++++++++++++++++++++
 cmd/bridge/relaygroups.go                         |  33 +++-
 internal/relay/relay.go                           |  38 +++-
 reports/relay-lease-kaggle-4to1-20261208.md       | 119 +++++++++++++
 reports/relay-lease-kaggle-4to1-merge-20261208.md | 201 ++++++++++++++++++++++
 5 files changed, 559 insertions(+), 15 deletions(-)
 create mode 100644 cmd/bridge/relay_lease_4to1_test.go
 create mode 100644 reports/relay-lease-kaggle-4to1-20261208.md
 create mode 100644 reports/relay-lease-kaggle-4to1-merge-20261208.md
```
stderr 0 行；`git rev-list --parents -n1 HEAD` 原文：
```
742a2a8313add9c26768c427c593f829303334f0 19e635ccfc02edc3a7455453b29842e6d7c87986 11cd154af5ede5ba87873eae9881712c2071cb79
```
报告已在合入分支写完（M1-M3 分段 push 至 `11cd154`），随该 merge 一并落 main（文件清单见上 stdout 含 `reports/relay-lease-kaggle-4to1-merge-20261208.md`）。
`git push origin main` rc=0；push stderr 原文：
```
To https://github.com/stickland1101/bridge.git
   19e635c..742a2a8  main -> main
```
push 后 `git ls-remote https://github.com/stickland1101/bridge.git refs/heads/main` 原文：
```
742a2a8313add9c26768c427c593f829303334f0	refs/heads/main
```
`ls-remote rc=0`，与 merge 新头 `742a2a8313add9c26768c427c593f829303334f0` 精确一致。

## M5 报告与收尾
证据覆盖：Gate0 / M1 / M2 / M3 / M4 均已在报告内分段逐字 push；合入分支末 `11cd154`，M4 合入点 `742a2a8`（双亲 `19e635c` / `11cd154`）。
落点后端（自证）：pi-remote 租约名 `colab-a`（候选报告落点，且定向用例 `Colab-1to1-正例` backend=`colab-a`）；本 lane `hostname` 原文：`ee55b8551b56`（与候选实现报告的并行 lane hostname 不同，属本租约容器自证）。
双侧全量对账：`go vet ./...` 前提 rc=0 / 合入 rc=0；`go test ./... -count=1` 前提 rc=1 / 合入 rc=0；合入侧新增 8 条定向测试 M1 单独 8/8 PASS（rc=0）。
失败集对称差：4 条新测试预期红 + 3 条同 blob 隔离证伪红剔除后 `comm -3` / `diff -u` 均 0 行；无脚本错误，无 Skip / 放宽断言。
新 main 头（M4 合入点）：`742a2a8313add9c26768c427c593f829303334f0`；push 后 `ls-remote` rc=0 原文见 M4，精确匹配。M4 之后仅本报告证据追加提交落 main，不再改代码。
Secret 扫描：对报告全文按凭据键值、`bearer` 授权头、`http(s) 带密码 URL` 三类模式扫描均 0 命中；长 hex 24 处 / 9 唯一值，全部为 git 提交/树哈希与 1 个测试会话 id (`741989be84935d5c1ee1d11605f80414`，来自 `session start ... id=` 原文，出现 2 次：隔离复跑原文与此处说明)，无 token/nonce/密钥明文；凭据文件内容从未写入报告。
纪律：只合入不部署——未拉镜像、未重启容器、未碰 Kaggle 控制器与任何 spec；GHCR car 由 pool 在 DONE 后执行。
终稿：租约校验 Kaggle 4:1 修复已按 ort 合入 main，报告随合入落 main；vetted/tested 双侧对账通过，symdiff 空。

BRIDGE-RELAY-LEASE-4TO1-MERGE-DONE
