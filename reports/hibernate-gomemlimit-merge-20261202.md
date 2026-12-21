# HIB-GOMEMLIMIT 合并报告（r1，2026-12-02）

- 任务：HIB-GOMEMLIMIT-MERGE（休眠-唤醒调度 Phase 2 第 6 步合并 lane）
- 实际落点后端：Colab 租约 `pi-remote`（远程执行；租约 hostname=`62af78334bad`，executor root=`/work/bridge`）
- 合并 lane：bridge 合并 lane；被合对象 `feat/hibernate-gomemlimit-20261202`
- 验证依据：`reports/hibernate-gomemlimit-verify-20261202.md`（HIB-GOMEMLIMIT-VERIFY-R2 @ b45a280a，总 verdict PASS）
- 实现依据：`reports/hibernate-gomemlimit-20261202.md`（feat @ 83a3118）§5 部署顺序、§6 回滚

## 0. 开工自证（ls-remote 实测）

```
$ git config --global --get credential.helper
store --file /work/gitcred-stage/.git-credentials        # 存在，凭据从进程环境读，未写入任何文件

$ git ls-remote https://github.com/stickland1101/bridge.git refs/heads/main refs/heads/feat/hibernate-gomemlimit-20261202 refs/heads/verify/hibernate-gomemlimit-20261202
83a3118d1153181d81eeb03d2bd0268a8de1396a	refs/heads/feat/hibernate-gomemlimit-20261202
2c837bf311dca0ce472aab9a8bdace03122f63cb	refs/heads/main
b45a280a8f9f436f425bed6ff76d53315b2380d9	refs/heads/verify/hibernate-gomemlimit-20261202
```

- 三项与任务给定值逐一一致：feat=83a3118、verify=b45a280a、main=2c837bf。
- 独占 clone：`git clone --filter=tree:0 --no-checkout` → `/work/wt-2121/bridge-merge-2121`（路径含本 conv id 2121），只 fetch main/feat/verify 三个分支，未触碰 `data/**`。
- 工具链：本租约无 Go，按 go1.27.4 官方 tarball 自装到 `/tmp/go`（`go version go1.27.4 linux/amd64`），`GOPATH=/tmp/gopath`、`GOCACHE=/tmp/gocache`、`GOMODCACHE=/tmp/gopath/pkg/mod`。

## 1. 合入前 main 基线

- 推前复核 `git fetch` 远端 main = `2c837bf`（与派发一致；FIX2105 合并刀**尚未落地**，本刀执行期间 main 未并发前进）。
- 变更文件面（feat 相对 merge-base 34fec3e）：

```
internal/agents/spec.go
internal/agents/spec_test.go
reports/hibernate-gomemlimit-20261202.md
scripts/update-remote-specs.py
```

- 与 FIX2105 的 `cmd/acp-remote` 改动面交集为空；与 `internal/relay/**` 交集 = 0（`grep -c relay` = 0）。

### 1.1 合入前基线测试（main @ 2c837bf，同法）

```
$ go build ./...                                    → BUILD_EXIT=0
$ go test ./... -count=1                            → EXIT=1，47 包中 46 ok / 1 FAIL
FAIL: TestRelayDisconnectLogsLiveStreams (3.01s)
    relay_test.go:889: 集群断开日志不全：REPLACED=1 DISCONNECT=1 STREAM-DROP=0
复跑同法（第 2 遍）：46 ok / 1 FAIL（同一用例）
隔离跑 `go test ./internal/relay/ -run TestRelayDisconnectLogsLiveStreams -count=3` / 整包 `-count=1`：ok
```

→ 该失败为并行负载下的**存量时序 flaky**（隔离与整包均可过），与本分支无关。验证报告 §5.3 另记录同源 flaky `TestNewRelayGroupErrors`，结论一致。

## 2. 合入

```
$ git -c user.name="oa-verify" -c user.email="agent@local" merge --no-ff origin/feat-hgml
Merge made by the 'ort' strategy.
 internal/agents/spec.go                  |  29 +++++-
 internal/agents/spec_test.go             | 102 +++++++++++++++++++++
 reports/hibernate-gomemlimit-20261202.md | 152 +++++++++++++++++++++++++++++++
 scripts/update-remote-specs.py           |  45 ++++++++-
 4 files changed, 321 insertions(+), 7 deletions(-)
```

- 合并提交：`5e778a3fe876bd5c21f94d9d540516dfe7919588`，**无冲突**。
- 身份用命令级 `-c user.name/-c user.email` 注入，未改全局 git config。

### 2.1 合入后测试（main @ 5e778a3）

```
$ go build ./...                                    → BUILD_OK
$ go test ./... -count=1  （第 1 遍）                → EXIT=1，46 ok / 1 FAIL
FAIL: TestLifecycleObservableEndToEnd (4.11s)
    lifecycle_test.go:115: 会话 life 未进入 EXITED，当前 (absent)
隔离 `-run TestLifecycleObservableEndToEnd -count=3`：ok（0.263s）
$ go test ./... -count=1  （第 2 遍）                → EXIT=0，47 ok / 0 FAIL
$ go vet ./...                                       → VET_EXIT=0（干净）
$ go test ./internal/agents/ -run GOMEMLimit -count=1 -v
--- PASS: TestRenderSpecInjectsGOMEMLimit
--- PASS: TestRenderSpecKeepsExplicitGOMEMLimit
--- PASS: TestRenderSpecDriverEnvOverridesGOMEMLimit
--- PASS: TestRenderAntigravitySpecInjectsGOMEMLimit
--- PASS: TestApplyAcpRemoteGOMEMLimitNil
PASS   ok  github.com/stickland1101/bridge/internal/agents
```

失败集归因（逐条）：

| 失败用例 | 合入前 main 基线 | 合入后 | 归因 |
|---|---|---|---|
| `internal/relay/TestRelayDisconnectLogsLiveStreams` | 全量 2/2 遍 FAIL；隔离/整包 PASS | 两遍均 PASS | 存量并行负载 flaky，本分支与 `internal/relay/**` 零交集 |
| `internal/server/TestLifecycleObservableEndToEnd` | 未触发 | 第 1 遍 FAIL，隔离 PASS，第 2 遍全量 PASS | 验证报告 §5.3 已记录的存量时序 flaky（`absent` 态），与本分支无关 |

→ 合入后第 2 遍全量 **47 包 ok / 0 FAIL / EXIT=0**，与验证报告 §5.2「feat/base 两侧均 47 ok / 0 FAIL」完全对齐。无新增失败。

## 3. 推远端 main

```
$ git fetch https://github.com/stickland1101/bridge.git main → FETCH_HEAD=2c837bf（未漂移）
$ git push https://github.com/stickland1101/bridge.git HEAD:main
   2c837bf..5e778a3  HEAD -> main            # 快进，PUSH_RC=0，未用 force
$ git ls-remote ... refs/heads/main
5e778a3fe876bd5c21f94d9d540516dfe7919588	refs/heads/main
```

- main 头：合入前 `2c837bf` → 合入后 `5e778a3`。
- 推前 fetch 复核，无并发漂移，快进推送；FIX2105 若后续落地需自行 rebase 到 5e778a3。

## 4. 部署步（§5 顺序）——能力边界核实结果

租约能力实测（关键约束）：

```
$ ls /var/run/docker.sock        → No such file or directory
$ which docker dockerd podman    → 均不存在
$ gh auth status                 → not logged into any GitHub hosts
$ curl api.github.com/repos/stickland1101/bridge/actions/runs → 404（私有仓库，无 token）
$ find / -name 'custom-agent-*.json' → 0 个（租约无生产 spec 目录）
$ bridge agent list  → 未找到 CODEG_TOKEN；bridge status → backends.json 不存在
$ ss -ltnp → 无 18766（dash 不在此租约）；8765 未监听
```

判定：**本租约是执行端（executor），不是控制面/镜像宿主**。§5 的「等 Actions 构建完成 / GHCR 拉取 / :18766 上架 tarball / 装 9 agent 缓存 / 同步系统 PATH / codeg 刷新」依赖 Docker 守护进程 + GitHub 认证 + codeg 控制面，三者在本租约全部缺失，**属能力边界外，本刀不做，写明卡点与剩余步骤**。

### 4.1 能力边界内已完成的部署前置核实

**(a) `make dist` 构建（不依赖 Docker）**

```
$ make dist
CGO_ENABLED=0 go build -trimpath -o dist/acp-remote ./cmd/acp-remote
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.Version=1.0.0" -o dist/bridge ./cmd/bridge
dist: sha256=25e16a69a05a81f303340b1e190ebedc49125d5e7aa95b13b91bccab981ab100
dist: tarball=7096408 B b64=9461880 B
DIST_RC=0
```

**(b) `make specs` 在 9-spec fixture 上实测（生产 spec 目录在本租约不存在，禁止凭空写盘，故用 fixture 同法验证脚本行为）**

fixture：9 个 `custom-agent-<id>.json`（version 0.1.5、sha 全 0、2 个业务 env 键；`qoder-cn-remote` 预置显式 `GOMEMLIMIT=48MiB`）。

```
$ python3 scripts/update-remote-specs.py --dist dist --spec-dir <fixture>
update    antigravity-remote     version=0.1.5->0.1.6  sha=000000000000->25e16a69a05a
...（9 行同形）
OK specs=9/9 changed=9 sha256=25e16a69a05a... gomemlimit=64MiB      RC=0

写盘后逐项核实（9/9 带键）：
antigravity-remote     ver=0.1.6  sha=25e16a69a05a GOMEMLIMIT=64MiB
claude-remote          ver=0.1.6  sha=25e16a69a05a GOMEMLIMIT=64MiB
codebuddy-remote       ver=0.1.6  sha=25e16a69a05a GOMEMLIMIT=64MiB
codex-remote           ver=0.1.6  sha=25e16a69a05a GOMEMLIMIT=64MiB
command-code-remote    ver=0.1.6  sha=25e16a69a05a GOMEMLIMIT=64MiB
opencode-remote        ver=0.1.6  sha=25e16a69a05a GOMEMLIMIT=64MiB
pi-remote              ver=0.1.6  sha=25e16a69a05a GOMEMLIMIT=64MiB
qoder-cn-remote        ver=0.1.6  sha=25e16a69a05a GOMEMLIMIT=48MiB   # 显式值保留，未覆盖
qoder-remote           ver=0.1.6  sha=25e16a69a05a GOMEMLIMIT=64MiB

幂等复跑：  OK specs=9/9 changed=0 ... gomemlimit=64MiB          RC=0
--check ：  OK specs=9/9 changed=0 ... gomemlimit=64MiB          CHECK_RC=0
```

**(c) 验证报告观察 5 复核（env-only 变更不自动 bump version）——本刀实测定性**

构造「sha 与 version 均不变、仅缺 GOMEMLIMIT」：删掉 pi-remote 的 GOMEMLIMIT 后重跑：

```
env       pi-remote   version=0.1.6->0.1.6  sha=25e16a69a05a->25e16a69a05a
OK specs=9/9 changed=1 ... gomemlimit=64MiB
after:  ver= 0.1.6  GM= 64MiB
```

→ **确认观察 5 成立**：env-only 写入时脚本只补 env、不 bump version。因此部署时必须**人工 bump spec version 并重新注册**，否则以 version 判定刷新的 codeg 会认为「已最新」而不重下。本刀在能力边界内无法对生产 spec 做这一步（无生产 spec 目录/无 codeg 控制面），列入剩余步骤。

### 4.2 部署剩余步骤清单（须在控制面/镜像宿主执行）

1. 等 GitHub Actions `Docker images` 工作流（push main 触发，tags `latest` + `sha-5e778a3`；`relay`/`executor`/`control` 三 target）跑绿。**本租约无 token，无法查 run，本刀未核实 run 状态**。
2. 从 GHCR 拉取 `ghcr.io/stickland1101/*:sha-5e778a3`（禁止本地打包）。
3. 在生产控制面跑 `make specs SPEC_DIR=<生产 spec 目录>`（或等价的 `scripts/update-remote-specs.py`），确认 9/9 带 `GOMEMLIMIT`、`qoder-cn-remote` 保留显式 48MiB。
4. **人工 bump 9 个 spec version 并重新注册**（观察 5：env-only 不自动 bump）。
5. `:18766` 上架 `dist/acp-remote.tar.gz`（sha256=25e16a69a05a…）。
6. 装进 9 个 agent 缓存；同步系统 PATH 上的 acp-remote 二进制。
7. 部署后验证：`bridge spec` 渲染 env 含 `GOMEMLIMIT=64MiB`；起生产适配器观 HWM ~70MiB / 平台期 ~64MiB；sched 记账参数联动按实现报告 §7（`policy.go:313` default 100→64）另行落地。

### 4.3 sched / dash 核实（本租约可观测部分）

```
$ bridge sched status
mode:        observe
policy:      /tmp/.config/bridge/sched.json
leases:      /tmp/.local/state/bridge/leases.json
memory:      current=9927MB working=2589MB high=max max=11600MB headroom=9011MB
local procs: agents=10(1183MB) adapters=0(0MB)
leases live: 0
colab:       enabled=true require_lease=true ...
SCHED_RC=0        → 正常（observe 模式，无异常）
```

- dash：本租约无 18766 监听（`curl http://127.0.0.1:18766/` → 000），dash 在生产控制面，**本租约无法直接观测「无裸 503」**；无裸 503 的核实需在控制面执行（列入剩余步骤）。
- 本刀未改动 relay、未重建（符合纪律），未动 dash。

## 5. 清理

```
- docker builder prune / docker image prune / 旧 Docker 镜像：docker 未安装、无 /var/run/docker.sock → 无可清理对象（N/A）
- 旧二进制：/usr/local/bin/bridge（34fec3e，租约自带执行端二进制）保留，未删（非本刀产物、可能被租约任务使用）
- 已删：/tmp/go1.27.4.tar.gz（68M）、/tmp/gocache（431M）、/tmp/specdry-deploy fixture
- 保留：/tmp/go（go1.27.4 工具链，供后续步骤复跑）、/tmp/gopath（模块缓存）；clone /work/wt-2121/bridge-merge-2121
- dist/ 在 .gitignore（`/dist/`），未入库
```

**回滚 tag 核实（重要更正）**：

- `44ae92a`（`dash: 租约画像端口回退到 relay backend_states`）存在，且是 main 祖先 → 回滚用 `git revert 5e778a3` 或 `git reset` 到 `2c837bf`（合入前 main）均可。
- **`a8c0176` 在本仓库不存在**：`git cat-file -t a8c0176` → fatal: Not a valid object name；`git ls-remote` 按该 ref 拉取 → `couldn't find remote ref a8c0176`；`git rev-list --all` 前缀搜索 0 命中。任务给的「44ae92a/a8c0176 一系」中的 a8c0176 疑为笔误或他仓提交，本刀以实测为准，记录为更正。
- 远端无任何 tag（`git ls-remote --tags` 为空），故「上一生产 tag」不存在，回滚基准取合入前 main `2c837bf`。

## 6. 缺陷与卡点

无阻断性缺陷。卡点 1 项、更正 2 项：

1. **[部署卡点，能力边界外]** 本租约无 Docker 守护进程、无 GitHub token（gh 未登录、私有仓库 API 404）、无 codeg 控制面 / 生产 spec 目录，§4.2 的 1–7 步全部无法在本租约执行。已推 main 保留，**不回滚**（回滚口径见实现报告 §6：清 env/设 `off` + 人工 bump）。部署需在控制面/镜像宿主另派刀。
2. **[更正]** `a8c0176` 在本仓库不存在（实测三法皆否），回滚基准改用 `2c837bf`（合入前 main）/ `44ae92a`（可达祖先）。
3. **[复核观察 5]** env-only 变更不自动 bump version，实测确认，已写入 §4.2 第 4 步的人工 bump 要求。

## 7. 结论

| 步骤 | 结果 |
|---|---|
| 开工自证（ls-remote 三 ref 一致、独占 clone、未碰 data/**） | ✅ |
| feat merge → main（无冲突，5e778a3） | ✅ |
| go build / go test 全量（对齐基线，47 ok / 0 FAIL 第 2 遍）/ go vet 干净 | ✅ |
| 推远端 main（2c837bf→5e778a3 快进，未 force） | ✅ |
| 部署（Actions/GHCR/make specs 生产写盘/bump/注册/sched/dash） | ⛔ 能力边界外（本租约无 Docker/token/控制面）；前置 `make dist` + 9-spec fixture 全量核实已完成 |
| 清理（docker N/A，临时产物已删，回滚基准核实） | ✅（含 a8c0176 不存在更正） |
| 报告落 main | 本文件 |

主线合并目标已完成并推送；部署步因租约能力边界未执行，剩余步骤清单见 §4.2。按纪律「部署核实失败：停部署步、保留已推 main、报告写明卡点以 FAIL marker 收尾」。

HIB-GOMEMLIMIT-MERGE-FAIL
