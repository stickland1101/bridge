# bridge acp-remote 0.1.27 发布报告（build + release only）

- 日期：2026-12-07
- 分支：`release/acp-remote-0.1.27-20261207`
- 唯一合法远端（显式）：`https://github.com/stickland1101/bridge.git`（未从租约文件推断）
- 前提 main（基线）：`b82221049f1eaccafe9f37ca42d522410c45d53c`
- 上一版：`0.1.26`（FI + termdisplay + pump 宽限合车，已部署）
- 本车范围：**仅版本号与发布物**。不改守卫语义、不改启用门 / probe / spec 语义（spec 仅更新 acp-remote 版本 / sha 钉子）。控制面部署由监督在 DONE 后执行，本刀不部署。

## 0. Gate0

- 凭据：`~/.config/git/credentials` 与 `~/.git-credentials` 均 600，`credential.helper=store`。
- `GIT_TERMINAL_PROMPT=0 git ls-remote ... refs/heads/main` → rc=0，`b82221049f1eaccafe9f37ca42d522410c45d53c`（== 前提 main，无漂移）。
- `gh auth status` → 可用（账号 stickland1101，Actions 查询就绪）。

## 1. S0 骨架

- 从前提 main `b822210` 建分支 `release/acp-remote-0.1.27-20261207`。
- 骨架提交 `e653cc9`（`chore(release): acp-remote 0.1.27 skeleton`）已推。
- `git ls-remote origin refs/heads/release/acp-remote-0.1.27-20261207` 回读 = `e653cc99f031b7d6bebe5013b76cf2b750b5a938` == 本地 HEAD ✅

## 2. S1 版本钉子盘点（全仓 grep `0.1.26`）

命令：`grep -rn "0\.1\.26" . | grep -v '^./.git/'`

### 须升 0.1.27（代码钉子）

| 文件:行 | 内容 | 处置 |
| --- | --- | --- |
| `internal/agents/spec.go:116` | `Version: "0.1.26"`（RenderAntigravitySpec 渲染版本） | 升 `0.1.27` ✅ |
| `internal/agents/spec.go:219` | `out.Version = "0.1.26"`（RenderSpec 兜底版本） | 升 `0.1.27` ✅ |
| `internal/agents/driver_antigravity.go:60` | 注释「0.1.26 发布：GH run 47640382392 …」+ `antigravityACPRemoteSHA256` 常量 | 注释改指 0.1.27；sha 常量先置 64-zeros 占位，S4 回填 ✅ |

### 历史记录保留（不改）

| 文件 | 说明 | 处置 |
| --- | --- | --- |
| `reports/acp-remote-0.1.26-release-20261206.md` | 上一版发布报告（含旧 sha、旧 tag） | 保留（历史） |
| `reports/acp-stopreason-valid-20261206.md` | 提及「现役 0.1.26」「0.1.27 为下一发车」 | 保留（历史） |
| `reports/dash-producers-merge-20261206.md` | 提及「0.1.26 之后」 | 保留（历史） |
| `reports/pump-grace-merge-20261206.md` | 0.1.26 发布车后续段 | 保留（历史） |
| `reports/pump-settle-grace-20261206.md` | 0.1.26 合入顺序 | 保留（历史） |
| `reports/stopreason-seg1-inventory-20261206.md` | 提及 0.1.26 后下一发车 | 保留（历史） |

### 非钉子（不动）

| 文件:行 | 内容 | 说明 |
| --- | --- | --- |
| `cmd/acp-remote/deferred_frame_test.go:5,72` | 测试夹具 `"version": "0.1.21"` | 测试输入，非发布钉子，不动 |
| `scripts/update-remote-specs.py` | 部署期用 dist tarball sha 重渲染控制面 9 个 spec（bump_patch 逻辑） | 部署侧工具，仓内无 0.1.26 字面钉子 |

> registry / dist 清单说明：仓内无独立 registry/dist 版本清单文件；`registry` 指控制面 9 个 codeg remote spec JSON（部署侧，由 `scripts/update-remote-specs.py` 从 `dist/acp-remote.tar.gz` sha 重渲染）与 GHCR 镜像 tag，均在本刀部署清单（§7）交代，不在仓内改。仓内唯一 spec sha 钉子即 `antigravityACPRemoteSHA256`。

## 3. S2 升版与双侧自洽

升版提交 `7e1f3fd`（`chore(release): bump acp-remote pins to 0.1.27`）已推。改动仅 3 处钉子，无逻辑改动。

### 双侧对账（基线 b822210 vs 升版树 7e1f3fd）

方法：两个 git worktree（`/tmp/wt-base` @ b822210、`/tmp/wt-bump` @ 7e1f3fd），各跑 `go vet ./...` + `go test ./...`，比对失败集对称差。

- `go vet ./...`：双侧 rc=0，输出对称差为空（`VET-SYMMETRIC-EMPTY`）。
- `go test ./...`：双侧各 48 个包，全部 `ok`，**FAIL 行数双侧均 = 0**；包结果集（status+pkg）`diff` 为空（`PKG-SET-IDENTICAL`）。
- **失败集对称差 = 0**（双侧失败集均为空集）。
- `sessionclient` `-race`：升版树 `ok …12.838s` rc=0；基线 `ok …12.642s` rc=0。双侧绿。

无 flake 需证伪（双侧零失败）。

## 4. S3 合入与打标

- 合入前确认远端 main 仍 `b822210`（无漂移），本刀为唯一 main 写者。
- `git merge --no-ff release/acp-remote-0.1.27-20261207`（无 force）。
- 合入提交（新主头）：`4543168fa5094aa1c07d08feeecda9d9c43328e9`
  - 双亲：`b82221049f1eaccafe9f37ca42d522410c45d53c`（旧 main） + `cc476ee3b07a8187b4433e375b1bb0420925dde6`（release 头）
  - `git merge-base --is-ancestor b822210 HEAD` → 0（旧 main 为祖先）✅
- 推 main：`b822210..4543168`；`git ls-remote origin refs/heads/main` 回读 = `4543168fa5094aa1c07d08feeecda9d9c43328e9` ✅
- tag：`v0.1.27`（annotated，对象 `c0c56ccad5d3918b7aa4f0d08e9627c6c0757699`）→ 解引用 `4543168…`；已推远端，`ls-remote` 回读一致 ✅

### docker workflow（对新主头 4543168）

- run `47711940211`（event=push, headSha=4543168…）：`completed/success`；jobs `control` / `relay` / `executor` 均 `success`。

### GHCR 登记（只登记，不部署）

| 仓库 | tag | http | digest | rev 标签 | version 标签 |
| --- | --- | --- | --- | --- | --- |
| `ghcr.io/stickland1101/bridge-control` | `4543168` | 200 | `sha256:97824cf43a39dd5cd101652a2a79e0d2ffa134954fadcc1fe97043ec9ca559b9` | `4543168fa5094aa1c07d08feeecda9d9c43328e9` ✅ | `0.1.27` |
| `ghcr.io/stickland1101/bridge-relay` | `4543168` | 200 | `sha256:b168757381db09fd32abe3ff7ab95dedfe419470c19ca748e60f38c321319716` | `4543168fa5094aa1c07d08feeecda9d9c43328e9` ✅ | `0.1.27` |

两仓 `:4543168` manifest 均 `http=200`（OCI index，多架构），`org.opencontainers.image.revision` 标签 == 新主头 `4543168…` ✅。

> 说明：S3 主头 spec sha 仍为占位（S4 回填）。docker 镜像内编译的默认 sha 为占位值，但部署时 spec 由 `scripts/update-remote-specs.py` 从 `dist/acp-remote.tar.gz` 实 sha 重渲染（见 §7），故不影响部署自洽；仓内/main 最终头的 sha 钉子由 S4 回填为真实产物 sha。

## 5. S4 构建 acp-remote 与 sha 回填

### workflow_dispatch 构建

- workflow `.github/workflows/acp-remote-build.yml`（ref = tag `v0.1.27` → headSha `4543168…`）。
- run `47712457126`（event=workflow_dispatch）：`completed/success`。
- artifact：`acp-remote-4543168fa5094aa1c07d08feeecda9d9c43328e9`（id `16013219198`，size `3817536` bytes，`expired=false`，digest `sha256:2a434615a74dad5131826da12d7ff023e1589f06ff1bcb1c420a22869b234980`）。

### 产物 sha256（双路一致）

该 workflow 实际产出目标：**linux/amd64 单一目标**（workflow 注释与 build 步骤 `GOOS=linux GOARCH=amd64`；无多架构）。

| 项 | 值 |
| --- | --- |
| tarball 大小 | `3820276` bytes |
| workflow 声明 sha256（`acp-remote.sha256`） | `72968c13091f069df552b4db91753a61c3ad366e7753e352dee607b6cf2c6c3e` |
| 本地（租约）重算 `sha256sum acp-remote.tar.gz` | `72968c13091f069df552b4db91753a61c3ad366e7753e352dee607b6cf2c6c3e` |
| 一致性 | **一致 ✅**（artifact 内 .sha256 == 本地重算） |

解包后二进制：`acp-remote`（ELF 64-bit x86-64，statically linked，stripped），内层 `sha256sum acp-remote` = `71c89b933670c50621cc4eebe72b0ab9c4e584dfe8010a436e4c708b4499593b`。

### spec + registry 回填

- 回填提交将 `antigravityACPRemoteSHA256` 从 64-zeros 占位改为真实产物 sha `72968c13…`，注释指向 GH run `47712457126` / artifact `acp-remote-4543168…`。
- 自洽关系：**spec sha (`antigravityACPRemoteSHA256`) == 产物 tarball sha256 == registry 记录（部署侧 dist tarball sha） == `72968c13…`**。
- registry（控制面 9 个 remote spec + GHCR tag）为部署侧，由监督在部署时用 `scripts/update-remote-specs.py` 从同一 dist tarball 重渲染，保证与仓内 pin 同源。

### 回填后定向自洽校验

- `go build ./...` rc=0；`go test ./internal/agents/...` `ok`。
- 定向渲染断言（临时测试，运行后删除、未提交）：`RenderAntigravitySpec("antigravity-remote")` 解析后 `version==0.1.27`、`spec.binary.linux-x86_64.sha256==72968c13…` → PASS。
- 全仓一致性 grep：非报告 `.go` 中 `0.1.27` 仅出现在 spec.go（2 处）+ driver_antigravity.go 注释；无残留 `0.1.26`、无残留 64-zeros 占位。

## 6. 最终远端状态

- 远端 main：最后含代码的提交 = `ac0fd9c8ef014a9c7f2f067f705961a0303bda95`（含升版 + S4 回填）；其上为本报告自身的文档提交（报告无法内嵌自身 sha，以 `git ls-remote refs/heads/main` 回读为准）。
- tag `v0.1.27`：对象 `c0c56cc…` → 解引用 `4543168fa5094aa1c07d08feeecda9d9c43328e9`（S3 合入头）。
- 最终头 docker run `47712596795`（headSha=ac0fd9c）：`success`，control/relay/executor 均 success。
- 最终头 GHCR（真实 sha 镜像，推荐部署用）：

| 仓库 | tag | http | digest | rev 标签 |
| --- | --- | --- | --- | --- |
| `ghcr.io/stickland1101/bridge-control` | `ac0fd9c` | 200 | `sha256:daf79fdc88dbd2a9336e47e1fefd19235f78cec1c215b872ad00da5b700e773e` | `ac0fd9c8ef014a9c7f2f067f705961a0303bda95` ✅ |
| `ghcr.io/stickland1101/bridge-relay` | `ac0fd9c` | 200 | `sha256:20af5f6c1a5ab56e6a3e6c45b1b6cc666ebc9980654ce4ecf1298b809287b533` | `ac0fd9c8ef014a9c7f2f067f705961a0303bda95` ✅ |

> 镜像选择：`:ac0fd9c`（最终头）已将真实 sha `72968c13…` 编译入 spec 默认值；`:4543168`（S3 头）为占位 sha但部署时 spec 会由 dist tarball 重渲染。两者均可部署；**推荐 `:ac0fd9c`** 以获得仓内 pin 与镜像内默认值完全自洽。

## 7. 控制面部署清单（监督在 DONE 后执行；本刀不部署）

1. **拉 GHCR 新镜像**：`bridge-control` / `bridge-relay` 拉 `:ac0fd9c`（rev 标签 == 最终主头，真实 sha 已内置）。
2. **relay/control 重建**：`docker run` 必须带 `-e HOME=/home/bridge`；**不要使用 `compose.relay.yml`**（会覆盖 HOME）；**保留镜像 entrypoint**。
3. **acp-remote 0.1.27 dist 发布**：将 `acp-remote.tar.gz`（sha256 `72968c13…`）发布到 18766 白名单目录（`http://127.0.0.1:18766/acp-remote.tar.gz`）；用 `scripts/update-remote-specs.py` 从该 tarball 重渲染 spec（spec sha == `72968c13…`）；registry 指向 `ghcr.io/stickland1101/bridge-{relay,control}:ac0fd9c`（digest 见 §6）；**重灌 agent 缓存**（清旧 0.1.26 / 旧 sha 缓存条目）。
4. **冒烟**：真 pi 会话 `end_turn`（断言输出含 `rawInput` 与 `content`、不含 `[Terminal:` 占位）+ stopReason 守卫面（合法 stopReason 正常；非法 stopReason 被守卫拒/纠正）。
5. **第6步重试注入会话**：retry 注入不误关会话；非法 stopReason 改写面生效。
6. **删旧镜像**：清理旧 0.1.26 / 旧 sha 的 GHCR 本地镜像与缓存。

## 8. 完成判定自检

- 最终文本含 marker ✅（见文末）
- 远端 main 含升版（`7e1f3fd` 经 merge `4543168`）与回填提交（`ac0fd9c`）✅
- tag `v0.1.27` 在远端 ✅
- 报告含双侧对称差 0（§3）与产物 sha 双路一致（§5）✅

ACP-REMOTE-0127-DONE