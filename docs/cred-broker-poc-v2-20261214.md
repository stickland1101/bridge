# cred-broker POC v2（lane-cred-broker-poc-v2-20261214）

最小凭据经纪 POC：**能力票（capability token）+ git smart-HTTP 反代**。lane 拿不到上游
凭据，只拿到一张绑定了自己的票；broker 在每次请求上重新判权、注入上游凭据、留审计。

对应设计文档：

- `docs/cred-broker-internal-20261214.md`（内部形态、租约绑定、撤销语义）
- `docs/cred-broker-oss-20261214.md`（OSS 形态、反代而非 bundle、预授权默认拒绝）
- `docs/lane-gitcred-internal-20261214.md` / `docs/lane-gitcred-oss-20261214.md`（现状与
  staged 凭据指纹对账）

## 0. Gate0

| 项 | 结果 |
| --- | --- |
| 执行主机 | `756510241fd7`（隔离 worktree 主机，不是控制面 `hcss-ecs-47d5`） |
| `/work` | 存在，`avail 100G`（> 20G 门槛） |
| staged 凭据 | `/work/gitcred-stage/.git-credentials` 存在，`0600 root` |
| 隔离目录 | `/work/bridge-cred-broker-poc-07e80101`（从 `origin/beta` `c8d0092` 切出） |
| 临时目录 | `/tmp/lane-cred-broker-poc-v2/` |
| 生产 staged PAT | **未读取、未修改**；上游凭据一律用测试条目/占位值 |

## 1. 实现

分支 `fix/cred-broker-poc-20261214`（基于 `origin/beta`），只推送分支，不合并。

| 文件 | 作用 |
| --- | --- |
| `internal/credbroker/capability.go` | Grant/Capability 类型、拒绝码、ref 通配、protected refs、`Authorize`/`AuthorizeOp`、`newToken`、`tokenSHA256` |
| `internal/credbroker/store.go` | 能力票存储（0600 JSON，temp+rename 原子写）、签发/查询/判权/撤销/按 trace+lease 批量撤销/续期（滑动 TTL，硬上限） |
| `internal/credbroker/audit.go` | 追加式 JSONL 0600；`Sanitize` + 精确密钥擦除；写失败即失败关闭 |
| `internal/credbroker/server.go` | 数据面 mux（`/healthz`、`/v1/git/`）与 unix socket 管理面（issue/renew/revoke/list）；401 带 Basic challenge |
| `internal/credbroker/gitrelay.go` | smart-HTTP 反代：路由、上游凭据注入、ref 策略、快进校验、审计 |
| `internal/credbroker/config.go` | entry 只能引用 `token_env` / `token_file`（禁止内联值）；数据面仅回环；管理面仅 unix socket |
| `cmd/cred-broker` | 进程入口（loopback 数据面 + 0600 unix 管理面 + 信号退出） |
| `cmd/cred-git-helper` | git credential helper：只从 `BRIDGE_CRED_TOKEN` 读票，打印 `username/password`，不落盘 |
| `deploy/cred-broker.example.json` | `git/test`（占位上游）与 `git/github`（`token_file`）两个 entry |

设计要点的落地方式：

1. **票**：32 字节随机数，`cbt_` 前缀；服务端只存 `sha256(token)`（ID = 前 12 hex），
   不走 JWT，撤销即时生效。绑定 `token_id/session/trace/backend/lease/repo/entry+ops+ref 集合/expiry`。
   TTL 默认 30m，单次续期 ≤ 4h，绝对生命 ≤ 8h。
2. **预授权**：判权只查票里的 grant 集合，运行期没有审批回路；默认 grant 是
   「读全部 + 只写 `refs/heads/fix/*`、`refs/heads/feat/*`」，`main/master/beta` 是代码里
   硬编码的 protected push refs（即使 grant 写错也写不进去）。
3. **git 数据面**：反代而不是 bundle（保住 clone/fetch/partial clone 语义）。上游 Basic
   凭据只在出站请求上注入；lane 的 `Authorization` 永远不出本机；出站请求头白名单
   （`Accept/Content-Type/Git-Protocol/Accept-Language/User-Agent`），`Transport.Proxy=nil`，
   仓库路径只接受 `^owner/repo\.git$`，拒绝 `..`。
4. **push 判权**：receive-pack 请求体先缓冲再解析 pkt-line 命令表（body ≤ 256MB，
   支持 gzip）。逐条判 `protected-ref` / `ref_deny` / `ref_allow` / `delete-denied`。
5. **强制推送**：`git push --force` 时客户端发来的 `old` 就是当前上游 tip，比较 old 与 tip
   抓不到 force。因此转发 receive-pack 广告时剥掉 `thin-pack` 能力（客户端于是发自包含
   pack），broker 把 pack 在临时 bare 仓里 `index-pack`，对每个被更新 ref 以
   `--depth=1` 取上游 tip，再 `git merge-base --is-ancestor <tip> <new>` 判定；
   非快进、pack 不可解析、祖先走不通，一律失败关闭为 `non-fast-forward`。
6. **审计**：`deny` 与 `use.git allow` 都落盘，**allow 先写后转发**，审计不可用则拒绝请求。
   每行只有标量字段；token 明文、`ghp_/github_pat_/sk-`、URL userinfo、精确上游密钥
   在写入前擦除。审计里只有 `token_id`（sha256 前缀）。
7. **凭据注入的形态**：401 返回 `WWW-Authenticate: Basic`，这样普通 git 客户端会去问
   credential helper；helper 只从环境变量取票。partial clone 的惰性取 blob 是子进程，
   helper 需通过 `GIT_CONFIG_*`/repo config 提供（见 §3 限制 3）。

## 2. 逐项回测

回测有两层证据：

- `internal/credbroker/gitrelay_test.go`：真实 git 客户端 ↔ 真实 `git http-backend`，
  断言拒绝码来自 broker 自己的审计行，并校验上游 ref 未被改动。
- `/tmp/lane-cred-broker-poc-v2/demo/run-demo.sh`：用构建出来的 `cred-broker` +
  `cred-git-helper` 两个真实二进制跑同一套动作，证据落在
  `/tmp/lane-cred-broker-poc-v2/demo/evidence/`。

| # | 项 | 结果 | 证据 |
| --- | --- | --- | --- |
| 1 | lane 环境/文件/历史里没有真实 key 指纹 | PASS | staged 凭据文件 sha256 前 12 位 `93e3b1afc96b`；`env` grep 0 命中；worktree grep 0 命中；`git log --all -p` grep 0 命中；历史里只有 `ghp_0123456789abcdefghijklmnopqrstuvwx` 这类明显占位符，真实长度 PAT 形状 0 命中 |
| 2 | 未授权 entry 被拒 | PASS | demo `15-deny-entry.log`：HTTP 400 + 审计 `bad-request`；Go 测试 `TestE2EDenyMatrix/unknown_entry` |
| 3 | 越权分支被拒 | PASS | `14-deny-scope.log`：`refs/heads/release/x` → `scope-exceeded`，`14-deny-scope-state.txt` 里 `release/*` 0 条；`TestE2EDenyMatrix/branch_outside_ref_allow` |
| 4 | 直接推 `main` / `beta` 被拒 | PASS | `13-deny-main.log`、`12-deny-beta.log`：两次 `protected-ref`；`13-deny-main-state.txt` 的 `main` = `a631b25c…` 未变，`12-deny-beta-state.txt` 里 `beta` 0 条；`TestE2EDenyMatrix/direct_push_to_main`、`direct_push_to_beta` |
| 5 | 强制推送被拒 | PASS | `10-deny-force.log`：HTTP 403 + 审计 `non-fast-forward`；`10-deny-force-state.txt` 显示上游 `fix/demo` 仍为 `0c52edb2…`（快进后的 tip 没被强推改掉）；`TestE2EDenyMatrix/force_push`（先把分支 reset 到 main 再 `push --force`，old == tip，old/tip 比较抓不到，靠祖先检查拒绝） |
| 6 | 删除 ref 被拒 | PASS | `11-deny-delete.log`：`delete-denied`；`11-deny-delete-state.txt` 里 `fix/demo` 仍在；`TestE2EDenyMatrix/ref_deletion` |
| 7 | 过期票被拒 | PASS | `19-expired-before.log` `rc=0`（60s TTL 内可用）→ `20-expired.log` `rc=128`，审计 `token-expired`；`TestE2ETokenExpiredAndRevoked` |
| 8 | 撤销票被拒 | PASS | `17-revoke.json` `{"revoked":1}` → `18-deny-revoked.log` 认证失败，审计 `token-revoked`；`TestE2ETokenExpiredAndRevoked` |
| 9 | 无票被拒 | PASS | `16-deny-no-token.log`：认证失败，审计 `token-missing` |
| 10 | clone 可用 | PASS | `05-clone.log` `rc=0`，HEAD = `main` tip `a631b25c…` |
| 11 | fetch 可用 | PASS | `07-fetch.log` `rc=0`；`TestE2ECloneFetchPushPartial` 里另验证「上游在 broker 之外前进后，fetch 能看到」 |
| 12 | partial clone 可用 | PASS | `06-partial-clone.log`：`?1549b67…`（blob 缺失）→ `cat-file` 惰性取回 `demo`，`lazy-fetch-rc=0` |
| 13 | 允许的 push / 快进 push 可用 | PASS | `08-push-allowed.log`（新分支 `fix/demo`，上游 tip `2c071c45…`）、`09-push-ff.log`（快进到 `0c52edb2…`） |
| 14 | 审计完整且无密钥 | PASS | `21-audit-summary.txt`：47 行，模式 600；拒绝码分布 `bad-request 1 / delete-denied 1 / non-fast-forward 1 / protected-ref 2 / scope-exceeded 1 / token-expired 1 / token-missing 15 / token-revoked 1`；`22-leak-check.txt`：票/上游密钥/`cbt_` 在审计与 broker 日志中均 0 命中；`assertNoSecrets` 同时校验每行 JSON 与 0600 |
| 15 | `go test ./...` 绿 | PASS | `go test ./...` 全包 `ok`，无 FAIL；`go test ./internal/credbroker/ -race` 通过（修掉了 `SetClock` 与数据面并发读时钟的竞态） |

回测中发现并修掉的两个真实缺陷：

- push 的 HTTP 层没有 ref，最初用带 ref 的 `Authorize` 判权 → 所有 push 都被
  `bad-request (push without a ref)` 拒掉。改成 push 一律走 `AuthorizeOp`，ref 维度留给命令表。
- 401 没有 `WWW-Authenticate`，git 不会去问 credential helper → 带 helper 的 clone 直接
  认证失败，把票逼到 `-c http.extraHeader` 这种非常规用法。现在 401 带 Basic challenge。

## 3. 已知限制（POC 明确不做）

1. receive-pack / upload-pack 请求体整体缓冲（256MB 上限），不是流式隔离仓；
   真正落地应换 quarantine 目录 + pre-receive hook。
2. 每次 push 会为被更新 ref 做一次 `--depth=1` 的上游 tip 抓取（含该快照 blob），
   为了 `index-pack` 能补 thin delta。仓库大时这是明显开销；生产应缓存 mirror。
3. partial clone 的惰性取 blob 由 git 子进程发起，`-c credential.helper` 不会被子进程
   继承；需要把 helper 写进 repo/global config 或用 `GIT_CONFIG_*` 环境注入。
4. 只处理 branch ref；tag、notes、submodule 没有单独策略（会被 `ref_allow` 默认拒绝）。
5. 数据面明文 HTTP，只绑回环；跨机场景靠既有 tunnel/TLS 终结，POC 不做 mTLS。
6. 单进程内存态 + JSON 快照；没有 HA、没有多副本一致性。
7. 上游必须支持 partial clone/`--filter`（GitHub 支持）；不支持时 `--depth=1` 取 tip
   会退化为整快照。

## 4. 分支

- 起点：`origin/beta` = `c8d0092`
- 骨架提交：`c7e7c7a`（已推送，保留早期痕迹）
- 实现+回测提交：`150f908`
- 分支：`fix/cred-broker-poc-20261214`（仅推送，不合并；无 force push）

CRED-BROKER-POC-V2-20261214-DONE
