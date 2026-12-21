# dash vet structtag 重复标签修复 合入报告（merge only，不部署）

- 任务：把 `fix/dash-vet-generation-tag-20261207` fresh rebase 到当前 main 实头后合入 main，推远端，写合入报告；只合入不部署。
- 远端（显式，未从租约文件推断、未认租约上任何残留仓库）：`https://github.com/stickland1101/bridge.git`
- Gate0 凭据自查：`mkdir -p ~/.config/git && cp /work/credstage/.git-credentials ~/.config/git/credentials && chmod 0600 ~/.config/git/credentials`（已落盘，0600）
- Gate0 远端自证：`git ls-remote https://github.com/stickland1101/bridge.git main` → `082fd28d2e94e87d16a21274ea969d2e09126794 refs/heads/main`，rc=0，与派发实头一致
- 实际后端/hostname/模型：后端 `pi-remote`（pi 优先，qoder 已移除）；hostname `b00beff71849`；`PI_PROVIDER=gptload`，`PI_MODEL=baidu/ernie-5.5-flash-preview:free`
- 执行环境：租约内自备 Go `/usr/local/go/bin/go`，`go1.27.0 linux/amd64`；全程无控制面构建、无本地打包、无部署、未动任何容器
- 被合入对象：`fix/dash-vet-generation-tag-20261207` 头 `3afb0d222e2d2d304dd5b9afaefbf88788ead839`（修复 lane conv 3980，DASH-VET-TAG-FIX-DONE，报告 `reports/dash-vet-generation-tag-fix-20261207.md`）
- 复验依据：第6步独立复验 PASS（conv 3982，DASH-VET-TAG-STEP6-PASS，`verify/dash-vet-tag-step6-20261207` 头 `9994ab553cde8e675b47e58077e6ebb9325b071a`，报告 `reports/dash-vet-tag-step6-20261207.md`）；本轮全部 fresh rebase 重做，未沿用复验租约的任何候选提交
- 缺陷：`leaseRow` 内嵌 `sched.ColabLease`（`internal/sched/colab.go:66` `Generation int64`）与 `leaseExtra`（`internal/dash/sentinel.go:227` `Generation int`）同 json 标签 `generation` → vet structtag 重复，且 json 同深度同名冲突使 generation 静默丢失

---

## 0. 骨架检查点先行（push 通路自证）

- 从 `origin/main`（`082fd28`）切 `merge/dash-vet-tag-20261207`（工作树 `/work/bridge/work/merge-vet-tag-20261207`）
- 骨架空提交：`f51daea chore(merge): skeleton checkpoint for dash vet structtag merge (push path proof, no code)`
- push 结果：`* [new branch] merge/dash-vet-tag-20261207 -> merge/dash-vet-tag-20261207`，rc=0 → **PASS**

---

## 1. Fresh rebase 与冲突裁决

命令（在 `/work/bridge/work/merge-vet-tag-20261207`）：

```
git checkout -b rebase-tmp-20261207 082fd28
git rebase --onto merge/dash-vet-tag-20261207 c063c11 origin/fix/dash-vet-generation-tag-20261207
```

原文：

```
Successfully rebased and updated detached HEAD.
rc=0
```

- **冲突：无**。rebase 全程零冲突，无需逐行裁决。
- 原因：修复面仅 `internal/dash/sentinel.go`（删字段 + 防回退注释）与新增 `internal/dash/lease_generation_test.go`（另含修复报告）；producers 合入（`082fd28`）动的是 `cmd/acp-remote/*`、`cmd/bridge/dash.go`、`internal/dash/page.go`、`internal/dash/leaseparams_writer.go`、`internal/sched/leaseparams.go` 等，与修复面无文件交集，producers 的 lease-params 生产者改动**完整保留、零丢失**。
- 重放后提交：`cea8ff0`（fix 分支骨架 `46b9ccf` 重放）、`204048d`（修复提交 `3afb0d2` 重放）
- 候选头：`204048dee427e14e62e03cf04e1953b48e2eb05f`

修复面不变核对（`git diff --stat`）：

```
=== rebased diff stat vs main 082fd28 ===
 internal/dash/lease_generation_test.go          |  60 ++++++++++++++
 internal/dash/sentinel.go                       |   5 +-
 reports/dash-vet-generation-tag-fix-20261207.md | 100 +++++++++++++++++++++++
 3 files changed, 164 insertions(+), 1 deletion(-)

=== original fix diff stat vs c063c11 ===
 internal/dash/lease_generation_test.go          |  60 ++++++++++++++
 internal/dash/sentinel.go                       |   5 +-
 reports/dash-vet-generation-tag-fix-20261207.md | 100 +++++++++++++++++++++++
 3 files changed, 164 insertions(+), 1 deletion(-)
```

patch-id 一致性（证明重放内容与原始修复逐字节等价）：

```
986f32b115c0ca44004e249f42c3b9158afe9329 3afb0d222e2d2d304dd5b9afaefbf88788ead839
986f32b115c0ca44004e249f42c3b9158afe9329 204048dee427e14e62e03cf04e1953b48e2eb05f
```

`internal/dash/sentinel.go` 修复面（候选 vs main）：

```diff
@@ -224,7 +224,10 @@ type leaseExtra struct {
 	LastProbeAt   int64  `json:"last_probe_at,omitempty"`
 	LastError     string `json:"last_error,omitempty"`
 	QueueLatencyS int64  `json:"queue_latency_s,omitempty"`
-	Generation    int    `json:"generation,omitempty"`
+	// 注意：generation 不在这里。租约代次由内嵌的 sched.ColabLease.Generation
+	// （json:"generation,omitempty"）唯一携带；leaseExtra 再声明一次会让 go vet
+	// structtag 报重复标签，且按 encoding/json 同深度同名冲突规则把 generation
+	// 在 marshal/unmarshal 时双双丢弃（dash 读租约文件时代次静默丢失）。
 }
```

---

## 2. 双侧对账（候选 `204048d` vs 基线 main `082fd28`）

工作树：候选 `/work/bridge/work/merge-vet-tag-20261207`；基线 `/work/bridge/work/merge-main-base-20261207`（detached `082fd28`）。
日志目录（绝对路径）：`/work/bridge/work/merge-logs/`

### 2.1 `go vet ./...`

| 侧 | 头 | rc | 输出 |
|---|---|---|---|
| 基线 | `082fd28` | 1 | 1 条 structtag |
| 候选 | `204048d` | 0 | 0 字节（零输出） |

原文（`/work/bridge/work/merge-logs/vet-base.out`）：

```
internal/dash/three_pool.go:423:2: struct field Generation repeats json tag "generation" also at ../sched/colab.go:66
```

原文（`/work/bridge/work/merge-logs/vet-cand.out`，byte count 0）：

```
=== output (byte count: 0) ===
=== end output ===
```

失败集对称差（`/work/bridge/work/merge-logs/symdiff.txt`）：

```
--- base set ---
internal/dash/three_pool.go:423:2: struct field Generation repeats json tag "generation" also at ../sched/colab.go:66
--- cand set ---
--- symdiff (base ^ cand) ---
internal/dash/three_pool.go:423:2: struct field Generation repeats json tag "generation" also at ../sched/colab.go:66
--- symdiff count ---
1
```

→ vet 失败集对称差**恰为本缺陷一条**（基线独有，候选已清零）。

### 2.2 `go test ./internal/dash/...`

| 侧 | rc | 输出 |
|---|---|---|
| 基线 `082fd28` | 0 | `ok github.com/stickland1101/bridge/internal/dash 6.542s` |
| 候选 `204048d` | 0 | `ok github.com/stickland1101/bridge/internal/dash 6.576s` |

对称差：

```
base rc=rc=0 cand rc=rc=0
--- symdiff ---
--- symdiff count ---
0
```

新增回归测试在候选上的定向复跑（`/work/bridge/work/merge-logs/test-leaseref-cand.out`，rc=0）：

```
=== RUN   TestLeaseRowGenerationJSON
--- PASS: TestLeaseRowGenerationJSON (0.00s)
=== RUN   TestLeaseRowGenerationMissingIsZero
--- PASS: TestLeaseRowGenerationMissingIsZero (0.00s)
=== RUN   TestLeaseFileGenerationJSON
--- PASS: TestLeaseFileGenerationJSON (0.00s)
PASS
ok  	github.com/stickland1101/bridge/internal/dash	0.010s
```

### 2.3 `go test ./...`（全仓，双侧）

| 侧 | rc | 失败集 |
|---|---|---|
| 基线 `082fd28` | 0 | 空 |
| 候选 `204048d`（首跑） | 1 | `--- FAIL: TestReplacedTunnelDoesNotMarkDead (0.01s)` |
| 候选 `204048d`（重跑） | 0 | 空 |

首跑失败原文（`/work/bridge/work/merge-logs/test-all-cand.out`）：

```
--- FAIL: TestReplacedTunnelDoesNotMarkDead (0.01s)
    testing.go:1617: TempDir RemoveAll cleanup: unlinkat /tmp/TestReplacedTunnelDoesNotMarkDead320325455/001: directory not empty
```

判定：**与本修复无关的 TempDir 清理 flake**（失败点在 `testing.go` 的 `TempDir RemoveAll cleanup`，非断言失败；`internal/relay` 与 dash generation 无耦合）。定向复跑双侧各 3 次：`cand run1/2/3 rc=0`、`base run1/2/3 rc=0`（0/6 复现）；候选全仓重跑 rc=0、失败集空。

对称差原文：

```
base rc=rc=0 cand(1st) rc=rc=1 cand(rerun) rc=rc=0
--- base set ---
--- cand 1st set ---
--- FAIL: TestReplacedTunnelDoesNotMarkDead (0.01s)
--- cand rerun set ---
--- symdiff base ^ cand(1st) ---
	--- FAIL: TestReplacedTunnelDoesNotMarkDead (0.01s)
--- symdiff base ^ cand(rerun) ---
```

→ 全仓 `go test ./...` 失败集对称差（重跑后）**0**；首跑那 1 条为环境 flake，已双侧各 3 次定向复跑证伪。

---

## 3. 合入与远端核对

- 合入方式：在 main 基线 `082fd28` 上以 `git merge --no-ff` 生成 merge commit（本报告随合并提交进入 main）。
- 合入前 main 实头：`082fd28d2e94e87d16a21274ea969d2e09126794`
- 合入后新 main 头（merge commit，push 后 `git ls-remote` 实测）：`e5a63e23b13166c1960bb08467cd6b4d810a6a75`（双亲 `082fd28d2e94e87d16a21274ea969d2e09126794` + `96b821a7a7eaa32dd5e1a22c78804680acc9ee36`）；本回填提交落地后 main 实头见任务终稿。
- 只合入不部署：未执行任何镜像构建/部署，未动容器；GitHub Actions/GHCR 仅核对状态不干预（部署归看守）。

### 3.1 Actions / GHCR 状态核对（只核对，不部署）

- Docker images workflow run id `47684219494`，head sha `e5a63e2`，`completed / success`（control / relay / executor 三 job 全 success）。
- 已出新 main 镜像标签（`docker/metadata-action` 输出，取自 run 47684219494 job 日志）：
  - `ghcr.io/stickland1101/bridge-control:latest`、`ghcr.io/stickland1101/bridge-control:e5a63e2`
  - `ghcr.io/stickland1101/bridge-relay:latest`、`ghcr.io/stickland1101/bridge-relay:e5a63e2`
  - `ghcr.io/stickland1101/bridge-executor:latest`、`ghcr.io/stickland1101/bridge-executor:e5a63e2`
- 未部署任何容器。

## 4. 对 executor-link 分支的影响（必读）

`feat/generic-executor-link-20261206` 此前以 `9b0b58f` 收窄其 gate（绕过本 vet 缺陷）。本修复合入 main 后，**该收窄理由消失**：该分支下次合入时应**恢复完整 `go vet ./...` + `go test ./...` gate**，不得再沿用 `9b0b58f` 的绕过。

## 5. 生效路径

`internal/dash/sentinel.go` 的 `leaseExtra` 字段删除随 **bridge-control 镜像下次构建/部署**生效（dash 进程重启后加载新代码）；本次只合入不部署，线上行为不变。JSON 线上格式未变（键仍为 `generation`，缺省 0），无写出路径受影响。

DASH-VET-TAG-MERGE-DONE