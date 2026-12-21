# bridge acp-remote 0.1.26 发布报告（H 步 / 接力）

- 日期：2026-12-06
- 步骤：**H**（复核远端证据 + 写发布报告 + 推 main）。构建 / 打 tag / 部署均不在本刀范围。
- 执行后端：**pi-remote**（本会话由 pi 驱动，provider=`gptload`，model=`baidu/ernie-5.5-flash-preview:free`）
- 主机名：`2a74204256c6`（IP `172.28.0.12`）
- 唯一合法远端：`https://github.com/stickland1101/bridge.git`（未从任何租约文件或残留 checkout 推断 origin）
- 变更面：**仅新增本报告一个文件**，未改代码 / 配置 / 工作流，未发新 tag，未部署。

## 1. 结论摘要

| 项 | 结果 |
| --- | --- |
| main 旧头（基线） | `04a7e8a0192a75344415e9f09405291b24414d3b` |
| main 新头（本刀推送后） | 见 §7（由 `ls-remote` 回读给出） |
| tag `v0.1.26` | 对象 `443c2693a2091fccaf40d41758f5d8cd4c5bec2e` → 指向 `16cddaf575c1c7dffe555b9573f6077950e52953` |
| 合车 ancestry | FI `3d0fe1a` / termdisplay `0675356` / pump-grace `deaf416`（+ 报告 `67235e0`）**全部为 main 祖先** |
| GHCR 三仓 `0.1.26` | 三仓 manifest 均 `http=200`，digest 见 §4 |
| acp-remote artifact | GH run `47640382392` success，artifact `acp-remote-16cddaf…` **未过期**，tarball sha256 `7ab2a847…` 与 main 内 pin 一致 |
| 部署 | **未执行**，待办交看守（§6） |

## 2. 合车清单（逐项 ancestry 回读）

命令（工作副本 `/tmp/bridge-h`，`origin/main` = `04a7e8a`）：

```
$ for c in 3d0fe1a 0675356 deaf416 67235e0; do
    git merge-base --is-ancestor $c origin/main && echo "ANCESTOR-OK $c" || echo "NOT-ANCESTOR $c"
  done
```

原文输出：

```
ANCESTOR-OK   3d0fe1a  3d0fe1a docs(migration-fi-merge): closeout readback (main FF fdd9d2e, report 4b9d467)
ANCESTOR-OK   0675356  0675356 docs(termdisplay-merge): final merge report - bilateral symdiff 0 20261206
ANCESTOR-OK   deaf416  deaf416 merge(pump-grace): land pump settle grace layer (TurnRetrier hold/release) onto main 20261206
ANCESTOR-OK   67235e0  67235e0 docs(pump-grace-merge): final merge report - Gate0 rc=0, rebase clean, bilateral 47ok symdiff 0, race PASS 20261206
```

| 合车项 | 提交 | 说明 | 判定 |
| --- | --- | --- | --- |
| FI（migration-fi） | `3d0fe1a` | closeout readback | main 祖先 ✅ |
| termdisplay 合入 | `0675356` | final merge report，bilateral symdiff 0 | main 祖先 ✅ |
| pump-grace 合入 | `deaf416` | TurnRetrier hold/release 落 main | main 祖先 ✅ |
| pump-grace 报告 | `67235e0` | 报告提交（prompt 给定，一并核验） | main 祖先 ✅ |

关键文件在 main 树内（`git ls-tree -r --name-only origin/main`）：

```
internal/sessionclient/settlegrace_test.go
internal/sessionclient/termdisplay.go
internal/sessionclient/termdisplay_test.go
```

即 `internal/sessionclient/termdisplay.go` 与 `internal/sessionclient/settlegrace_test.go` 均存在于 main 树。✅

## 3. 远端头（ls-remote 原文）

```
$ git ls-remote https://github.com/stickland1101/bridge.git \
    refs/heads/main refs/heads/release/acp-remote-0.1.26-20261206 \
    refs/tags/v0.1.26 'refs/tags/v0.1.26^{}'
04a7e8a0192a75344415e9f09405291b24414d3b	refs/heads/main
2cc72653e21e3257ed410599a7905b9d98109e0f	refs/heads/release/acp-remote-0.1.26-20261206
443c2693a2091fccaf40d41758f5d8cd4c5bec2e	refs/tags/v0.1.26
16cddaf575c1c7dffe555b9573f6077950e52953	refs/tags/v0.1.26^{}
rc=0
```

- main 基线 `04a7e8a…` 与看守 2026-12-06 20:34 回读一致 ✅
- release 分支：进场头 `43feee69dc1d0eb7ecd0afc12ffd32958e56b3f5`（看守 20:39 回读一致，骨架尚未推送）；
  Gate0 骨架提交 `2cc7265`（`chore(release): acp-remote 0.1.26 H-step skeleton (Gate0 writability proof)`）已推上该分支，可写性得证 ✅
- tag 对象 `443c2693…`（annotated tag object）解引用后 `16cddaf…`，与看守回读一致 ✅
- `git cat-file` 侧交叉确认：`git rev-parse v0.1.26` = `443c2693…`，`git rev-parse v0.1.26^{}` = `16cddaf…`

### 推送后回读

见 §7。

## 4. GHCR digest 回读（registry manifest API）

命令（匿名 token，仓库全名 `stickland1101/<repo>`）：

```
TOK=$(curl -s "https://ghcr.io/token?scope=repository:${repo}:pull&service=ghcr.io" | jq -r .token)
curl -s -D- -o/dev/null -H "Authorization: Bearer $TOK" \
  -H 'Accept: application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json' \
  "https://ghcr.io/v2/${repo}/manifests/${tag}"
```

原文输出（`http=` 为状态码，其后为 `Docker-Content-Digest`）：

```
stickland1101/bridge-relay         0.1.26   http=200 sha256:017ef13bd3a17b7d46c8f8ddb4ec30eb66430686b5c75da7516856a17979a2a8
stickland1101/bridge-relay         04a7e8a  http=200 sha256:c7c68c0c453e8962c5653e1bf150baba7f167923dc375b80551644e90d641acd
stickland1101/bridge-control       0.1.26   http=200 sha256:3dded231c23a6115bc1fa66926f1a3e4bda4cddbe313c8ce5adfcfc095070a89
stickland1101/bridge-control       04a7e8a  http=200 sha256:67dbcd58f3408a3621b5c7b91a0c69d4868ea1fd1c2635ae8504191df0f244d7
stickland1101/bridge-executor      0.1.26   http=200 sha256:c192833fbd91c5e6efbca6cd4eecf331eb71ee86f410f95649781f93c63d7eb9
stickland1101/bridge-executor      04a7e8a  http=200 sha256:2801f00131b5ae03ab6c394ec1c67bb6bddf7feb4b0e4b25cac1ee9bb9b5d71d
```

| 仓库 | tag | digest | 与看守参考值 |
| --- | --- | --- | --- |
| bridge-relay | `0.1.26` | `sha256:017ef13bd3a17b7d46c8f8ddb4ec30eb66430686b5c75da7516856a17979a2a8` | 一致 ✅ |
| bridge-relay | `04a7e8a`（plain short-sha） | `sha256:c7c68c0c453e8962c5653e1bf150baba7f167923dc375b80551644e90d641acd` | — |
| bridge-control | `0.1.26` | `sha256:3dded231c23a6115bc1fa66926f1a3e4bda4cddbe313c8ce5adfcfc095070a89` | 一致 ✅ |
| bridge-control | `04a7e8a` | `sha256:67dbcd58f3408a3621b5c7b91a0c69d4868ea1fd1c2635ae8504191df0f244d7` | — |
| bridge-executor | `0.1.26` | `sha256:c192833fbd91c5e6efbca6cd4eecf331eb71ee86f410f95649781f93c63d7eb9` | — |
| bridge-executor | `04a7e8a` | `sha256:2801f00131b5ae03ab6c394ec1c67bb6bddf7feb4b0e4b25cac1ee9bb9b5d71d` | — |

六个 manifest 全部 `http=200`（`Content-Type: application/vnd.oci.image.index.v1+json`，即 OCI index / 多架构）。✅

旁证：`.github/workflows/docker.yml` 对 main 头 `04a7e8a` 的 run `47640659514` 为 `completed/success`，`relay` / `control` / `executor` 三个 job 均 `success`。

## 5. acp-remote 构建产物（GitHub Actions）

workflow `.github/workflows/acp-remote-build.yml`（id `442180809`）对 release sha 的成功 run：

```
$ gh api repos/stickland1101/bridge/actions/workflows/acp-remote-build.yml/runs
47640382392 16cddaf575c1c7dffe555b9573f6077950e52953 completed/success 2026-12-06T10:48:11Z acp-remote build
```

run `47640382392` 的 job：`build completed/success`。

artifact（`gh api repos/stickland1101/bridge/actions/runs/47640382392/artifacts`）：

```
id=15983523992 name=acp-remote-16cddaf575c1c7dffe555b9573f6077950e52953
size=3813399 expired=false digest=sha256:88a365aa60bf57812a43925cd948b8d953e9a13f9974d303dce62985cb026ade
created=2026-12-06T10:48:29Z
```

即 artifact **存在且未过期**（`expired=false`），无需重建、无需本地打包。

解包后内容（`/tmp/art`）：

```
acp-remote.sha256   84 bytes
acp-remote.tar.gz   3815783 bytes
```

sha256 三方对账：

```
$ cat acp-remote.sha256
7ab2a847ac64e817c44e4fb3fafb45a7f8b4be6736f3b018d118e5af57d09824  acp-remote.tar.gz
$ sha256sum acp-remote.tar.gz
7ab2a847ac64e817c44e4fb3fafb45a7f8b4be6736f3b018d118e5af57d09824  acp-remote.tar.gz
$ git show origin/main:internal/agents/driver_antigravity.go | grep antigravityACPRemoteSHA256
antigravityACPRemoteSHA256 = "7ab2a847ac64e817c44e4fb3fafb45a7f8b4be6736f3b018d118e5af57d09824"
```

→ artifact 内 `.sha256`、实测 tarball sha256、main 内 pin 三者**完全一致**。

tarball 内二进制：

```
$ tar tzf acp-remote.tar.gz
acp-remote
$ file acp-remote
ELF 64-bit LSB executable, x86-64, version 1 (SYSV), statically linked, Go BuildID=… , stripped
$ sha256sum acp-remote
84f4bc6c82c168d0af39158ea5f639c31ba1bff4dc36e765e5012123d00ca762  acp-remote
```

版本输出：该二进制**无 `--version` / `-v` 选项**，`./acp-remote --version` 打印用法后退出：

```
$ ./acp-remote --version
flag provided but not defined: -version
用法: acp-remote -backend NAME -adapter /remote/path [adapter args...] [-env K1,K2] [-set K=V]...
```

故版本以「artifact 名 + tarball sha256 + main 内 pin」三者一致作为版本判据（二进制内未内嵌可查询的版本号）。

## 6. 部署待办（看守执行；本刀明确不执行）

1. **relay 重建**：`docker build` / `docker run` 必须带 `-e HOME=/home/bridge`，**且不要使用 `compose.relay.yml`**（该 compose 会覆盖 HOME，导致 relay 读不到 `/home/bridge` 下的凭据/状态）。
2. **acp-remote 0.1.26 dist 同步**：
   - spec sha 更新为 `7ab2a847ac64e817c44e4fb3fafb45a7f8b4be6736f3b018d118e5af57d09824`（tarball sha256）；
   - registry 指向 `ghcr.io/stickland1101/bridge-{relay,control,executor}:0.1.26`（digest 见 §4）；
   - reseed agent 缓存（清掉旧 0.1.25/旧 sha 的缓存条目，避免命中旧 tarball）。
3. **冒烟断言**（bash）：断言输出同时含 `rawInput` 与 `content` 文本，且**不含** `[Terminal:` 占位符（出现该占位符即视为 termdisplay 回归，判失败）。

## 7. 推送 main 与回读

流程：`git checkout -B main-h origin/main`（起点 `04a7e8a`）→ 仅新增本报告一个文件 → 提交 → `git push origin HEAD:refs/heads/main` → `git ls-remote` 回读 `refs/heads/main`，要求回读头 == 本地 `HEAD`。

- 推送前 main：`04a7e8a0192a75344415e9f09405291b24414d3b`
- 推送后 main（= 本报告提交）：以 `git ls-remote refs/heads/main` 回读值为准（报告文件无法内嵌自身提交的 sha，故此处不写死）。
- 变更面自检：`git show --stat HEAD` 必须只含 `reports/acp-remote-0.1.26-release-20261206.md` 一个文件。

## 8. 前任失败与本会话中断说明

- **前任发布刀 conv 3926**：终局失败，回合 `stopReason=rejected`，网关报 `Stream ended without finish_reason`，重试 `8/8` 耗尽；**未写发布报告、未推 main**。本刀为接力，只补 H 步，不重做构建 / 打 tag。
- **本会话首回合**：网关 `403 inference_blocked`（凭据池轮转间歇故障），回合中断；按看守指示**续跑重掷、不换任务**，已重新逐项回读全部远端证据（未沿用上一回合记忆）。
- 本刀**未跑测试**（H 步无代码变更，无测试对象），因此不存在「以 job conclusion 单独作判据」的情形；全部结论均来自上文直接命令输出（原始 stdout / HTTP 状态码 / API 字段）。

## 附录 A：证据口径

- 所有 ancestry 判定用 `git merge-base --is-ancestor <sha> origin/main` 的退出码（0=祖先）。
- 所有 GHCR digest 取 `Docker-Content-Digest` 响应头，HTTP 状态码逐条记录。
- artifact 结论取 `expired` 字段 + 解包实测 sha256 + 仓库内 pin 三方对账，未采信任何单一 job conclusion。
- 双侧对账（日志/失败集绝对路径 + 双侧 rc + comm 对称差）：本刀不适用（未跑测试）。