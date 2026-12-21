# bridge acp-remote 0.1.28 发布报告（build + release only）

- 日期：2026-12-07
- 分支：`release/acp-remote-0.1.28-20261207`
- 唯一合法远端（显式）：`https://github.com/stickland1101/bridge`（未从租约文件推断）
- 前提 main（派发/开工实读一致）：`e9d269a0554f5d9192934a7459725ad9eea5dda4`
- 上一版：`0.1.27`（发布车 `reports/acp-remote-0127-release-20261207.md`）
- 本车范围：仅升版 + 构建 + 发布 + 报告；携带已合入 main 的错误路径假关修复（merge `c19f4870c6b5c1071a7a8c457e069046c4c7324a`，候选 `6e18641a2b096d205c7800f6e4ad8a1e06a0b46b`，第6步复验 PASS `838ab2f65b801ec91c5ac9a3412e6461f41b29ab`）。不改守卫语义/启用门/probe/spec 语义；控制面部署与冒烟由监督在 DONE 后执行，本刀不部署、不重启生产容器。

## 0. Gate0

- 凭据：`mkdir -p ~/.config/git` → `cp /work/credstage/.git-credentials ~/.config/git/credentials` → `chmod 600`；`credential.helper=store`。
- `GIT_TERMINAL_PROMPT=0 git ls-remote https://github.com/stickland1101/bridge refs/heads/main` → rc=0，`e9d269a0554f5d9192934a7459725ad9eea5dda4`（== 派发前提 main，无漂移）。
- `gh auth status`（使用 credential token，仅报状态）→ rc=0，`github.com` / 账号 `stickland1101` / `GH_TOKEN` / Active account=true；未打印 token 值。

## 1. S0 骨架

- 从开工实读 main `e9d269a` 建分支 `release/acp-remote-0.1.28-20261207`（worktree `/work/bridge-release-0128`）。
- 骨架报告先行提交并推送；回读结果见下方“骨架回读”追加段。

## 2. S1 钉子盘点（基线 `e9d269a`）

命令：`git grep -n '0\.1\.27' -- .`（排除本报告）；`git grep -n -i -E 'antigravityACPRemoteSHA256|acp-remote.*sha|sha256.*acp-remote|ACPRemoteSHA' -- .`；`git grep -n -E 'pi-acp-pkg|1477fc85' -- .`。合计 `0.1.27` 命中 29 行：3 行 code-pin、26 行历史报告/文档；无测试夹具含 `0.1.27`（`cmd/acp-remote/deferred_frame_test.go:5,72` 的夹具为 `0.1.21`，非发布钉子）。

### 2.1 须随本车升版/回填的 code-pin（实查 3 处）

| 文件:行 | 基线内容 | 本车处置 |
| --- | --- | --- |
| `internal/agents/spec.go:116` | `Version: "0.1.27"`（RenderAntigravitySpec 渲染版本） | 升 `0.1.28` |
| `internal/agents/spec.go:219` | `out.Version = "0.1.27"`（RenderSpec 兜底版本） | 升 `0.1.28` |
| `internal/agents/driver_antigravity.go:59-62` | 注释「0.1.27 发布：GH run 47712457126 …」+ `antigravityACPRemoteSHA256 = "72968c13…c6c3e"` | 注释改指 0.1.28；sha 常量先置 64-zeros 占位，S4 用真实 artifact sha 回填 |

> sha 相关钉子全仓仅 `antigravityACPRemoteSHA256` 一处 code-pin（被 `spec.go:138` 与 `driver_test.go:95` 引用）；其余命中均为历史报告或 workflow/Makefile 的构建期 sha 计算逻辑，非版本钉子。

### 2.2 历史引用（保留不动）

`reports/acp-remote-0127-release-20261207.md`（多行，含上一版 sha/tag/部署清单）、`reports/acp-stopreason-merge-20261207.md:67`、`reports/acp-stopreason-valid-20261206.md:97,101,187`、`reports/transcript-sync-genericize-merge-20261207.md:6`；以及各历史报告中的旧 acp-remote sha（0.1.20/0.1.24/0.1.26 等）均为历史事实，保留不改。

### 2.3 pi-acp bundle 三 pin 回读核验（本修复未触 bundle，三 pin 保持不变）

| pin | 远端/文件 | 实读值 | 结论 |
| --- | --- | --- | --- |
| colab pin | `stickland1101/colab-lab@main`（`f68aff00…`）`harness/artifacts-colab.json:27-32` | `pi-acp-pkg` sha256=`1477fc8511ebbb9c8f2277b2ba2d49f8b7b0d370392edf99383676e5e4c3f549`，`required=true` | 未漂移 ✅（只读核验，未写 colab-lab） |
| modelscope pin | 同上 `harness/modelscope_lease.py:635-636` | `PI_ACP_PKG_SHA256 = "1477fc85…f549"` | 未漂移 ✅ |
| bridge pin | `internal/artifact/agents.json:25-31` | `pi-acp-pkg` sha256=`1477fc8511ebbb9c8f2277b2ba2d49f8b7b0d370392edf99383676e5e4c3f549`，`required=true`，url/dest 不变 | 未漂移 ✅ |

三 pin 全为 `1477fc85…f549` 且与任务书一致；未发现漂移，未做任何改动。

## 3. S2 升版与双侧对账

升版提交 `602891e84331961200c6c1e84106d84cabd39d4f`（`chore(release): bump acp-remote pins to 0.1.28 (sha placeholder)`）已推；改动仅 S1 的 3 处 code-pin（version×2、sha→64-zeros 占位），无逻辑改动。

方法：隔离 worktree `/work/acp128-base`@`e9d269a`（基线树）与 `/work/acp128-cand`@`602891e`（升版树）；两侧各跑 `go vet ./...`、`go test -count=1 ./...`、`go test -count=1 -race ./internal/sessionclient`、定向 `TestErrorPath` 三例。失败集按 `sort` 后 `comm -3` 输出原文。

### 3.1 首轮（发现 1 个 flake，已证伪）

| 侧 | vet rc | test rc | race rc | errpath rc | 结果 |
| --- | --- | --- | --- | --- | --- |
| base | 0 | 0 | 0 | 0 | 48 ok / 0 FAIL |
| cand | 0 | **1** | 0 | 0 | 47 ok / `internal/relay` FAIL |

首轮 test 失败集对称差原文（`comm -3 base.fail cand.fail`）：

```
	--- FAIL: TestRelayDisconnectLogsLiveStreams (3.01s)
	FAIL
	FAIL
	FAIL	github.com/stickland1101/bridge/internal/relay	3.480s
```

分类：**test-failure**（非 script-error）；断言「集群断开日志不全：REPLACED=1 DISCONNECT=1 STREAM-DROP=1」。同 blob 证伪：`git diff base..cand -- internal/relay` 为空，`relay_test.go` blob 两侧同为 `0bc09f2c80f9311ef3d3a0fff6aa6320b61fe4fe`；双侧隔离重跑完整 `internal/relay` 包均 `ok`（base 0.302s / cand 0.255s，rc=0），失败用例 `-count=5` 双侧各 **5/5 PASS**（rc=0）。据此判定该候选树唯一失败为 flake，非升版回归。

### 3.2 最终隔离复跑（对账基线）

| 侧 | vet rc | test rc | 包结果 | 失败集 |
| --- | --- | --- | --- | --- |
| base | 0 | 0 | 48 ok / 0 FAIL | 空 |
| cand | 0 | 0 | 48 ok / 0 FAIL | 空 |

- `comm -3` 对称差原文：VET `VET_SYMDIFF_LINES=0`（空）；TEST-FAIL `TEST_SYMDIFF_LINES=0`（空）；PKG-SET `PKG_SYMDIFF_LINES=0`（空）。**失败集对称差 = 0** ✅
- `sessionclient -race`：base `ok …15.527s` rc=0；cand `ok …13.866s` rc=0。双侧绿。
- 定向 `TestErrorPath` 三例：base 3/3 PASS、cand 3/3 PASS（rc=0）：`TestErrorPathFalseCloseRetryExhaustedThenFinalEndTurn`、`TestErrorPathFalseCloseProviderFreeblockContinues`、`TestErrorPathTrueTerminalStillSettlesLegalError`。
- 无未证伪 flake；测试仅在租约 worktree 执行，长测试 detached（`nohup setsid`，短轮询），未在控制面构建。

## 4. S3 合入与打标

- 推送前 `git ls-remote origin refs/heads/main` = `e9d269a0554f5d9192934a7459725ad9eea5dda4`（== 派发/开工前提，无漂移），本刀为唯一 main 写者。
- `git merge --no-ff release/acp-remote-0.1.28-20261207`（无 force）；合入提交（当时新主头）：**`dd8335e7a34f717609e41f15217f20fc73bdd7ef`**。
- 双亲：`e9d269a0554f5d9192934a7459725ad9eea5dda4` + `b6bb5bb9240fdea90c96048d7794b03a13d63886`；`git merge-base --is-ancestor e9d269a HEAD` → rc=0 ✅。
- 推 main：`e9d269a..dd8335e`，`ls-remote` 回读 = `dd8335e7a34f717609e41f15217f20fc73bdd7ef` ✅。
- tag `v0.1.28`（annotated，对象 `ca3506fc50e73ea1a3d8351bc9d5daa16a73796c`）→ 解引用 `dd8335e7…`；已推，`ls-remote refs/tags/v0.1.28` 回读一致 ✅。

### docker workflow（合入头 `dd8335e…`）

| run | 触发 | headSha | status/conclusion | jobs |
| --- | --- | --- | --- | --- |
| `47813573753` | push | `dd8335e…` | `completed/success` | control / relay / executor 均 success |
| `47813578494` | push（tag v0.1.28） | `dd8335e…` | `completed/success` | control / relay / executor 均 success |

### GHCR 登记（合入头；只登记，不部署）

| 仓库 | tag | http | index digest | rev label | version label |
| --- | --- | --- | --- | --- | --- |
| `ghcr.io/stickland1101/bridge-control` | `0.1.28` | 200 | `sha256:e7c9fcd83ae862ae5e28846e10e0c01d6256809700144f63ecd0003fcfe07149` | `dd8335e7…` ✅ | `0.1.28` |
| `ghcr.io/stickland1101/bridge-control` | `dd8335e` | 200 | `sha256:e7c9fcd83ae862ae5e28846e10e0c01d6256809700144f63ecd0003fcfe07149` | `dd8335e7…` ✅ | `0.1.28` |
| `ghcr.io/stickland1101/bridge-relay` | `0.1.28` | 200 | `sha256:d12535d0d602fa8af975740073160b56dad9767a15d62cff53ae9738eee8d842` | `dd8335e7…` ✅ | `0.1.28` |
| `ghcr.io/stickland1101/bridge-relay` | `dd8335e` | 200 | `sha256:670c0e10f4ea592643a5439492e64750be00ea8904cbc62d31dcb69705d4c033` | `dd8335e7…` ✅ | `latest` |

四组 manifest 均为 OCI index（2 manifests，含 linux/amd64），`org.opencontainers.image.revision` == 合入头 `dd8335e…` ✅。合入头 spec sha 仍为 64-zeros 占位；最终推荐镜像以 S4 回填头为准。

## 5. S4 构建、双路 sha 与回填

- `gh workflow run acp-remote-build.yml --ref v0.1.28` → run `47814215725`（workflow_dispatch，headSha `dd8335e…`）：`completed/success`，build job success。
- artifact：`acp-remote-dd8335e7a34f717609e41f15217f20fc73bdd7ef`（id `16057203180`，size `3821110` bytes，`expired=false`，artifact digest `sha256:ddcbbdd74222b2f329fd01134e37c83870666981d2084021381fa4f68c1aeb0a`）。workflow 仅 `GOOS=linux GOARCH=amd64` 单一目标；tarball 仅含 `acp-remote` 一项。

| 项 | 值 |
| --- | --- |
| workflow 声明 sha256（`acp-remote.sha256`） | `1920ff57d523565f080fccb4a9a8db2d897c11e007d62dc4247276f6d6eda655` |
| 本地（租约）重算 `sha256sum acp-remote.tar.gz` | `1920ff57d523565f080fccb4a9a8db2d897c11e007d62dc4247276f6d6eda655` |
| 双路一致性 | **一致 ✅**（`SHA-TWO-WAY-MATCH=YES`） |
| 内层二进制 sha256 | `13479a1a15ba9823f95028ad8ea0059708a267a40b1654608ed6cd656c3693e8`（ELF 64-bit x86-64，statically linked，stripped） |

- 回填提交 `0b441f898e98ebf1c6f5d1a44ed1c306ae088185`（`chore(release): backfill acp-remote 0.1.28 tarball sha256`）：`antigravityACPRemoteSHA256` 由 64-zeros 改为 `1920ff57…`，注释指向 GH run `47814215725` / artifact `acp-remote-dd8335e…`；推前 main 实读 `3e16ccb…`（无漂移），推后 `ls-remote` 回读 = `0b441f8…` ✅。
- 回填后定向核验：`go build ./...` rc=0；`go test -count=1 ./internal/agents/...` rc=0；临时渲染断言（运行后删除、未提交）输出 `version=0.1.28 sha=1920ff57…` → PASS；`git grep '0\.1\.27' -- '*.go'` rc=1（无残留 code-pin）；`git grep '0000…0000' -- .` rc=1（无残留占位）。

### 最终头 docker workflow 与推荐部署镜像

- run `47814389862`（headSha `0b441f898e98ebf1c6f5d1a44ed1c306ae088185`）：`completed/success`，control / relay / executor 均 success。

| 仓库 | tag | http | index digest | rev label |
| --- | --- | --- | --- | --- |
| `ghcr.io/stickland1101/bridge-control` | `0b441f8` | 200 | `sha256:f0f0f07662b39ca9bdc6d9717abf746a46eed9c272ce39d44ded8c250c4eb8e0` | `0b441f8…` ✅ |
| `ghcr.io/stickland1101/bridge-relay` | `0b441f8` | 200 | `sha256:3daebe5e19db41913eea029aaa3b2ca2548ae91181ef82d3df36e856464ef960` | `0b441f8…` ✅ |

> **推荐部署镜像**：`ghcr.io/stickland1101/bridge-control:0b441f8` 与 `ghcr.io/stickland1101/bridge-relay:0b441f8`（回填头，rev label == `0b441f898e…`，真实 tarball sha 已编译入 spec 默认值）。tag `v0.1.28` / 合入头 `dd8335e` 镜像为占位 sha，仅作发布留痕；部署请用 `:0b441f8`。

## 6. 最终远端状态（代码头 / tag / 推荐镜像）

- 最后代码提交：`0b441f898e98ebf1c6f5d1a44ed1c306ae088185`（sha 回填）；其上为报告文档提交。最终 main 头以收尾消息 / `git ls-remote origin refs/heads/main` 回读为准（报告无法内嵌自身提交 sha）。
- tag `v0.1.28`：对象 `ca3506fc50e73ea1a3d8351bc9d5daa16a73796c` → 解引用合入头 `dd8335e7a34f717609e41f15217f20fc73bdd7ef`（远端已回读）。
- 推荐部署镜像：`ghcr.io/stickland1101/bridge-control:0b441f8` + `ghcr.io/stickland1101/bridge-relay:0b441f8`，rev label == `0b441f898e…`，digest 见 §5。

## 7. 控制面部署清单（监督在 DONE 后执行；本刀未部署、未重启任何生产容器）

1. **发布前锁定**：记录当前在服版本/镜像 digest/tarball sha；确认 rollback 目标为 0.1.27（旧 tarball+`.sha256`、旧 sha `72968c13…`、旧镜像 tag `ac0fd9c` 均保留）。
2. **dist 发布（acp-remote-dist / 18766 白名单）**：先把现役 0.1.27 的 `acp-remote.tar.gz` + `acp-remote.sha256` 归档到 `rollback-0.1.27/`；再将本车 artifact 的 `acp-remote.tar.gz`（3,821,110 B）与 `acp-remote.sha256`（`1920ff57d523565f080fccb4a9a8db2d897c11e007d62dc4247276f6d6eda655  acp-remote.tar.gz`）写入 dist 目录；发布后 `sha256sum -c acp-remote.sha256` 与 `curl http://127.0.0.1:18766/acp-remote.tar.gz | sha256sum` 双证一致。`rollback-0.1.27` 不得删除。
3. **spec / registry 重渲染**：用 `scripts/update-remote-specs.py` 从同一 tarball 重渲染控制面 9 个 codeg remote spec，逐份断言 `version=0.1.28` 且 `spec.binary.linux-x86_64.sha256=1920ff57…`；registry 指向 §5/§6 的 `bridge-control:0b441f8` / `bridge-relay:0b441f8` 与对应 digest。
4. **agent 缓存重灌（三处同步）**：对每台执行端清除旧 0.1.27 / 旧 sha `72968c13…` 的 agent 缓存条目，按新 spec 重新拉取；逐台回读 **spec sha、registry 记录、本地缓存 sha** 三者均 == `1920ff57…`。同时防 PATH 旧二进制回退：核实实际执行路径来自新 spec 解包目录，或将 PATH 上残留的旧 0.1.27 `acp-remote` 移走/覆盖；不得出现 cwd/PATH 旧二进制优先于 spec 的情况。
5. **镜像切换与重启顺序**：只拉 GHCR `:0b441f8`（不在本地/控制面构建 Docker）；先重建/重启 **relay**，确认隧道与-health 正常，再重建/重启 **control**（executor 如随车则置于 relay 后、control 前）。`docker run` 必须带 `-e HOME=/home/bridge`、不要使用 `compose.relay.yml`、保留镜像 entrypoint。回滚顺序相反：先 control 回到 `rollback-0.1.27`，再 relay 回到旧 tag。
6. **冒烟 A（基础）**：真 pi 会话 `end_turn` 输出含 `rawInput` 与 `content`、不含 `[Terminal:` 占位；stopReason 守卫面合法值正常、非法值被拒/纠正。
7. **冒烟 B（本车核心：真会话错误路径注入）**：在真 pi 会话中强制一次 LLM 终局错误后恢复续跑，断言会话状态保持 `in_progress`、prompt 只结算一次、转录中无 `rejected` 提前结算；另覆盖 `provider_freeblock` 类序列，并在**单会话内 ≥2 次终局错误注入**后仍满足同一组断言（对应单元测试 `TestErrorPathFalseCloseRetryExhaustedThenFinalEndTurn` / `TestErrorPathFalseCloseProviderFreeblockContinues` / `TestErrorPathTrueTerminalStillSettlesLegalError` 的真会话语义）。
8. **收尾**：清理旧 0.1.27 / 旧 sha 本地镜像与缓存；保留 `rollback-0.1.27` 与旧 GHCR tag 至少到冒烟通过后再按监督指令处理。

## 8. 完成判定自检

- 最终文本含 marker ✅（见文末）。
- 远端 main 含升版 `602891e`（经 merge `dd8335e`）与 sha 回填 `0b441f8`；其上为本报告文档提交（最终头以 `ls-remote` 回读/收尾消息为准）✅。
- tag `v0.1.28` 在远端，解引用合入头 `dd8335e…` ✅。
- §2 三 pin 回读无漂移；§3 双侧 rc 与失败集对称差 0（含 flake 同 blob 证伪）；§4 合入头/tag/GHCR rev 核验；§5 artifact sha 双路一致与回填头；§6 推荐部署镜像与 §7 完整部署清单齐备 ✅。
- 本刀未部署、未重启任何生产容器；本地未构建 Docker 镜像（仅 GitHub Actions 构建、租约下载 artifact 验 sha）；未在控制面构建/测试 ✅。
- 未记录或打印任何 token/凭据值；未强推 main 或 tag ✅。

ACP-REMOTE-0128-DONE
