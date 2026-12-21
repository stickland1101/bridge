# credbroker promisor / shallow deepen gzip fetch — 20261216 复验与部署缺口

Lane: `lane-promisor0733` · Branch: `fix/broker-promisor-400-20261216`
Marker: `BROKER-PROMISOR-400-0733-DONE`
Baseline: `beta` @ `ad49480697706b20f1150f2c763bb04e6232259e`
（隔离目录 `/work/bridge-promisor0733`；开工时 `ls-remote` 核对目标分支在远端不存在，
`beta` 为上述 head）

## 结论

**生产 broker 对 shallow deepen 与 promisor batch lazy fetch 仍返回 HTTP 400，
根因是生产仍运行旧镜像 `bridge-control-git:sha-37f345c-git`（`37f345c`），
beta 代码中已包含 upload-pack gzip 解码修复（`b1a91f1`、`4ea47bc`）但尚未部署。**
本分支不重复修改 beta 已有修复，补充：

1. 一条生产顺序 + 生产边缘（删除 `Content-Encoding` 的 ingress）的端到端回归测试，
   把 depth-1 clone、单 refspec 增量 depth fetch、shallow deepen、`tree:0` partial
   clone 单 blob 与 batch checkout 串在同一用例中；
2. 可直接对生产/预发 broker 运行的最小复现脚本；
3. 本报告与部署缺口记录。

生产修复动作是**重新部署包含 beta 当前修复的 broker 镜像**（由 keeper merge batch /
部署流程处理）；本分支只含测试、脚本与报告，不改变生产 relay 行为。

## Gate0 与基线核对

- 主机 `e87305091666`，非控制面 `hcss-ecs-47d5`；未仅凭 12 位 hex 主机名判定沙箱。
- 正面核验：`/work` 与 `/work/bridge` 存在；`df` 可用约 `108G`（>= 20G）。
- 隔离目录 `/work/bridge-promisor0733`；会话文件与日志均在 `/tmp/lane-promisor0733/`。
- 凭据克隆：`git -c credential.helper='!/usr/local/bin/cred-git-helper' clone --depth=1
  --single-branch --branch beta <broker-url>`，HEAD =
  `ad49480697706b20f1150f2c763bb04e6232259e`。
- `ls-remote origin refs/heads/beta refs/heads/fix/broker-promisor-400-20261216
  refs/heads/fix/broker-promisor-20261216`：只有 `beta`，无残留 5390 分支/提交可续。

## 生产复现（2026-12-15T23:45Z，修复前）

使用 broker git URL 与凭据 helper 在隔离目录实测（日志
`/tmp/lane-promisor0733/prod-probe/`、`/tmp/lane-promisor0733/repro-production.log`）：

| 步骤 | 结果 |
|---|---|
| `clone --depth=1 --single-branch --branch beta --no-checkout` | rc=0 |
| 浅克隆内单 refspec `fetch --depth=20 origin +refs/heads/fix/bridge-long-tmpdir-20261216:refs/remotes/origin/...` | rc=0 |
| 浅克隆内 deepen `fetch --depth=20 origin beta` | **rc=128** |
| `clone --filter=tree:0 --no-checkout --single-branch --branch beta` | rc=0 |
| partial clone 内 `cat-file -p HEAD:README.md`（单 blob 懒取回） | rc=0 |
| partial clone 内 `checkout -q -f beta`（batch 懒取回） | **rc=128** |

deepen 的 `GIT_TRACE_CURL` 关键行：

```text
[HTTP/2] [7] [content-encoding: gzip]
[HTTP/2] [7] [content-length: 689]
=> Send header: POST /v1/cred/v1/git/git/github/stickland1101/bridge.git/git-upload-pack HTTP/2
<= Recv header: HTTP/2 400
<= Recv header: content-length: 0
error: RPC failed; HTTP 400 curl 22 The requested URL returned error: 400
fatal: expected 'acknowledgments'
```

batch promisor checkout：

```text
error: RPC failed; HTTP 400 curl 22 The requested URL returned error: 400
fatal: expected 'packfile'
fatal: could not fetch 77bc67f24f6d52fd783e39b8c4f0e231386bbd5d from promisor remote
```

复现脚本 `scripts/repro-broker-promisor-400.sh` 对生产运行结果：

```text
PASS: incremental depth fetch
FAIL: deepen fetch
PASS: single lazy blob
FAIL: batch promisor checkout
BROKER-PROMISOR-400: FAIL (2 failing phase(s))
```

与相邻 `reports/cred-broker-multirefspec-20261216.md` 的部署核对一致：生产 broker 仍是
过渡镜像 `bridge-control-git:sha-37f345c-git`（`37f345c`），早于 beta 的 gzip 解码修复
`b1a91f1`/`4ea47bc`；ancestry 重验修复 `3d777c6` 同样在 beta 未部署。

## 根因

Git 客户端在 upload-pack POST body 超过约 1 KiB 时会压缩请求体并带
`Content-Encoding: gzip`（deepen 的 shallow/have 协商、多 refspec 的 ls-refs、promisor
批量 want 都会触发）。生产边缘会剥离该头；旧 relay 在转发前不识别 headerless gzip，
直接把压缩字节当明文转发给上游，上游把 gzip 当 pkt-line 解析后返回 HTTP 400，客户端
分别表现为 `expected 'acknowledgments'`（deepen）与 `expected 'packfile'`（promisor batch）。

beta 当前 `internal/credbroker/gitrelay.go` 已在 `decodeRequestBody` 中：

- 支持 `Content-Encoding: gzip`（含逗号列表按逆序解码）；
- 通过 gzip magic 识别被 ingress 剥离 header 的压缩 body，解码后以明文转发且不携带
  `Content-Encoding`；
- 对损坏/不支持的编码本地返回明确 HTTP 400，不盲目转发；
- `copyResponseHeaders` 保留上游响应语义（含 `Content-Encoding` passthrough），
  ancestry/fast-forward 与 capability scope 检查未改动。

因此当前 beta 代码路径本身已能正确处理上述三类请求；生产残余问题是部署版本滞后。

## 本分支变更

1. `internal/credbroker/gitrelay_promisor_400_test.go`
   - 新增 `TestE2EProductionEdgeDeepenIncrementalPromisorBatch`：bare upstream 造 30 个
     main 提交 + 25 个 `fix/second` 提交 + 1500 个文件的大 tip；通过
     `newStrippingIngress`（删除 gzip POST 的 `Content-Encoding`）复现生产边缘。
   - 依次执行 depth-1 clone、单 refspec 增量 depth-20 fetch、shallow deepen 到 depth 20、
     `tree:0` partial clone、单 blob 懒取回、checkout batch 懒取回；断言 gzip 计数确实
     经过 ingress、deepen 后旧 shallow graft 被移除且历史为 20 个提交、batch checkout
     后文件完整且工作区干净。
   - 该用例与既有 `TestUploadPackDeepenFetchGzipForwardedPlain`、
     `TestUploadPackLsRefsGzipForwardedPlain`、`TestFetchUploadPackGzipForwardedPlain`
     以及 `TestE2EPromisorTreeZeroCheckoutBatch` 互补，补齐「生产边缘 + 三步连续」覆盖。
2. `scripts/repro-broker-promisor-400.sh`
   - 生产顺序的最小复现/验收脚本；默认指向 broker URL，可用
     `BRIDGE_REPO_URL`/`BRIDGE_REF`/`BRIDGE_SECOND_REF`/`BRIDGE_DEEPEN_DEPTH` 覆盖。
   - 仅使用显式 refspec 的 depth/filter clone/fetch；不使用 `--unshallow`、`--no-filter`、
     `--find-object` 或批量 blob 对比；凭据通过 helper 提供，不落 token。
3. 本报告。

## 测试与回测

环境：`go1.27.5 linux/amd64`，`GOTOOLCHAIN=local`，`GOMODCACHE=/tmp/lane-promisor0733/gomodcache`，
`GOCACHE=/tmp/gocache`（共享暖缓存；主机 2 CPU、多 lane 并发）。

### 1. handler 级 gzip / Content-Encoding 回归

```bash
GOMODCACHE=/tmp/lane-promisor0733/gomodcache GOCACHE=/tmp/gocache GOTOOLCHAIN=local \
  /tmp/go-tool/bin/go test ./internal/credbroker \
  -run 'TestFetchUploadPackGzipForwardedPlain|TestUploadPackDeepenFetchGzipForwardedPlain|TestUploadPackLsRefsGzipForwardedPlain' \
  -count=1 -v -timeout 600s
```

结果（rc=0，`/tmp/lane-promisor0733/handler-tests.log`）：

```text
=== RUN   TestUploadPackDeepenFetchGzipForwardedPlain
--- PASS: TestUploadPackDeepenFetchGzipForwardedPlain (0.18s)
=== RUN   TestUploadPackLsRefsGzipForwardedPlain
--- PASS: TestUploadPackLsRefsGzipForwardedPlain (0.17s)
=== RUN   TestFetchUploadPackGzipForwardedPlain
--- PASS: TestFetchUploadPackGzipForwardedPlain (0.14s)
PASS
ok  	github.com/stickland1101/bridge/internal/credbroker	0.644s
```

### 2. 生产顺序 E2E（含删除 Content-Encoding 的 ingress）

```bash
GOMODCACHE=/tmp/lane-promisor0733/gomodcache GOCACHE=/tmp/gocache GOTOOLCHAIN=local \
  /tmp/go-tool/bin/go test ./internal/credbroker \
  -run 'TestE2EProductionEdgeDeepenIncrementalPromisorBatch|TestE2EDeepenFetchAfterDepth1Clone|TestE2EMultiRefspecFetchAllAfterShallowClone|TestE2EPromisorTreeZeroCheckoutBatch' \
  -count=1 -v -timeout 600s
```

结果（rc=0，`/tmp/lane-promisor0733/e2e-targeted.log`）：

```text
=== RUN   TestE2EDeepenFetchAfterDepth1Clone
--- PASS: TestE2EDeepenFetchAfterDepth1Clone (15.27s)
=== RUN   TestE2EMultiRefspecFetchAllAfterShallowClone
--- PASS: TestE2EMultiRefspecFetchAllAfterShallowClone (47.94s)
=== RUN   TestE2EProductionEdgeDeepenIncrementalPromisorBatch
--- PASS: TestE2EProductionEdgeDeepenIncrementalPromisorBatch (17.90s)
=== RUN   TestE2EPromisorTreeZeroCheckoutBatch
--- PASS: TestE2EPromisorTreeZeroCheckoutBatch (15.93s)
PASS
ok  	github.com/stickland1101/bridge/internal/credbroker	97.156s
```

### 3. 全包回归

```bash
GOMODCACHE=/tmp/lane-promisor0733/gomodcache GOCACHE=/tmp/gocache GOTOOLCHAIN=local \
  /tmp/go-tool/bin/go test ./internal/credbroker -count=1 -timeout 900s
```

结果（rc=0，日志 `/tmp/lane-promisor0733/credbroker-full.log`）：

```text
ok  	github.com/stickland1101/bridge/internal/credbroker	272.061s
```

全包 163 个测试（含 19 个 E2E）通过；`TestE2EDenyMatrix`、
`TestE2EThinPackPushAncestry`、`TestE2EShallowClonePush` 等能力/ancestry
回归项均包含在该包运行内，未出现非 FF/force/ref 删除/直推 main 的放行回归。

## 交付

- 仅推分支 `fix/broker-promisor-400-20261216`，未推 `main`/`beta`，未合入 beta。
- 分支 head 与推送后 `ls-remote` 复核见最终结算回复。
- 未执行 `--unshallow`、`--no-filter`、`--find-object` 或批量 blob 对比。

## 新问题

### 生产 broker 部署缺口（阻塞生产回测，不阻塞本分支交付）

- **现象**：生产 broker 对 deepen 与 promisor batch 仍返回 HTTP 400（`expected
  'acknowledgments'` / `expected 'packfile'`），但同一代码（beta `ad49480` + 本分支）
  在本地 E2E 中通过。
- **证据**：生产 `GIT_TRACE_CURL` 显示第二/后续 upload-pack POST 为 gzip body（带
  `content-encoding: gzip`，如 deepen `content-length: 689`）后收到 `HTTP/2 400`；
  生产镜像仍为 `bridge-control-git:sha-37f345c-git`（`37f345c`），而 beta 已含
  `b1a91f1`/`4ea47bc`；复现脚本输出 FAIL 2 个阶段。
- **影响**：生产仍无法 deepen 已有浅克隆，也无法通过 broker 批量懒取回 promisor
  blob；用户侧仍会看到 `fatal: expected 'acknowledgments'` / `fatal: expected 'packfile'`。
- **建议**：将 broker 重新部署到包含当前 beta 修复的镜像（或按 keeper merge batch
  合入后重建镜像），部署后运行 `scripts/repro-broker-promisor-400.sh` 应输出
  `BROKER-PROMISOR-400: PASS`。已通过 `lane_notify` 上报 `blocked`（seq=1）。
