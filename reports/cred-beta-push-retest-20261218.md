# Cred beta push 回测 probe — 20261218

- Lane: `lane-cred-retest-0033`（trace / lease lane `ce448e6e`，capability `c47ebedb056f`）
- Branch: `fix/cred-beta-push-retest-20261218`（基于 `origin/beta`）
- Marker: `CRED-BETA-PUSH-RETEST-DONE`
- 时间: 2026-12-17T16:42Z–16:52Z（UTC）
- 基线: `beta` @ `b08e75954056f0d5abab6d0f83a8d301ac17295e`；
  `main` @ `4c29f4071923f937ac4be9c7ca7b4feb0636055c`
- 一次性测试分支: `fix/cred-beta-push-retest-probe-20261218`
  @ `a24d8279e9212119efff428c23e1c48ef28d6c60`
- 全程未输出任何 token/凭据值；未真推 `beta`/`main`，未 force，未部署/重启/改配置。

## Gate0 与隔离环境

- `hostname` = `f5d503d1d7cd`（不是 `hcss-ecs-47d5`）。
- `/work` 存在；`df -h /work`：overlay 108G，可用 106G（>= 20G）。
- `/work/bridge` 无 `.git`；按 clone 配方在隔离目录
  `/work/bridge-cred-retest-0033` 执行
  `git clone https://github.com/stickland1101/bridge.git`，rc=0；
  未改动共享 `/work/bridge`。
- 会话目录：`/tmp/lane-cred-retest-0033/`（证据文件均落在此处，仓库只提交本报告）。
- 开工前核对：
  - `git config --global --get-regexp 'url\..*\.insteadof'`：
    `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadOf`
    覆盖 `https://github.com/` 与 `git@github.com:`；
  - `git config --global --get-regexp credential`：
    `credential.helper !cred-git-helper`。
- 远程经 rewrite 落到
  `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`，
  无匿名直连、无真实密钥读取。

## 假设表

| # | 假设 | 探测方法 | 实测结果 |
|---|---|---|---|
| 1 | Gate0 正面条件满足（非控制面主机、`/work` 可 clone） | `hostname`、`df -h /work`、隔离目录 `git clone` | PASS：`f5d503d1d7cd`，106G，clone rc=0 |
| 2 | 全局 rewrite/helper 已配置并生效 | `git config --global --get-regexp` + plain GitHub `ls-remote` | PASS：rewrite/helper 存在；`ls-remote https://github.com/...` rc=0 |
| 3 | broker 健康且 capability 自查端点已部署 | `GET /healthz`、无 token `GET /v1/capability/self`、带 token 自查 | PASS：healthz 200；无 token 401 `token-missing`；带 token 200 |
| 4 | 本 lane capability 精确绑定 bridge 仓 | capability self `repo` 字段 | PASS：`stickland1101/bridge.git` |
| 5 | grant 的 `ref_allow` 覆盖 `fix/*`，`delete=false`、`force=false` | capability self `grants[0]` 字段 | PASS：`ref_allow=[fix/*,feat/*,beta,crawl/*]`，`delete=false`，`force=false`，`merge_ref=refs/heads/beta` |
| 6 | 自查响应不泄漏凭据值 | 响应体搜索 token/`token_sha256` | PASS：仅返回坐标，无 token/哈希；`NO_TOKEN_IN_SELF_RESPONSE` |
| 7 | 探针分支开工前不存在 | `git ls-remote origin refs/heads/fix/cred-beta-push-retest-probe-20261218` | PASS：空输出，rc=0 |
| 8 | 可 push 一次性 `fix/*` 测试分支 | `git push origin HEAD:refs/heads/fix/cred-beta-push-retest-probe-20261218` | PASS：rc=0，最终头 `a24d8279...` |
| 9 | 删除探针分支预期被策略拒绝（`delete=false`） | `git push --delete` + 纯删除 receive-pack 请求 | FAIL（预期策略拒绝）：HTTP 403 `delete-denied`，分支保留 |
| 10 | `beta`/`main` 全程只读且头不变 | 探针前后 `git ls-remote` 核对 | PASS：`beta` 始终 `b08e7595...`，`main` 始终 `4c29f407...` |
| 11 | 相关回归测试全绿 | 定向 + 相关包全量 Go test、gitcred guard、go vet | PASS：见「测试」节 |

## Capability grant 自查

命令（不打印 token 值）：

```bash
$ curl -sS -o /tmp/lane-cred-retest-0033/capability-self.json \
    -w 'SELF_HTTP=%{http_code}\n' \
    -H "Authorization: Bearer $BRIDGE_CRED_TOKEN" \
    "$BRIDGE_CRED_URL/v1/capability/self"
SELF_HTTP=200
```

脱敏后的关键字段（省略时间戳等无关字段）：

```json
{
  "id": "c47ebedb056f",
  "kind": "git",
  "repo": "stickland1101/bridge.git",
  "lane": "ce448e6e",
  "lease": "lease-cred-prod-20261214",
  "status": "active",
  "merge_refs": ["refs/heads/beta"],
  "grants": [
    {
      "entry": "git/github",
      "ops": ["fetch", "push"],
      "ref_allow": [
        "refs/heads/fix/*",
        "refs/heads/feat/*",
        "refs/heads/beta",
        "refs/heads/crawl/*"
      ],
      "force": false,
      "delete": false,
      "merge_ref": "refs/heads/beta",
      "allow_integration": true,
      "grant_type": "merge"
    }
  ]
}
```

端点/响应核对：

- `GET /healthz` → HTTP 200 `{"ok":true}`；
- 无 token `GET /v1/capability/self` → HTTP 401
  `{"code":"token-missing",...}`；
- 带本 lane token → HTTP 200；响应不含 token / `token_sha256` / 上游密钥；
  已做泄漏检查：`NO_TOKEN_IN_SELF_RESPONSE`；
- 结论：端点已部署；`repo=stickland1101/bridge.git`，`ref_allow` 覆盖 `fix/*`，
  `delete=false`，`force=false`，`merge_ref=refs/heads/beta`。

## Probe 逐项命令 / 结果 / 头

### 1. `beta` / `main` 只读基线

```bash
$ git ls-remote https://github.com/stickland1101/bridge.git refs/heads/beta refs/heads/main
b08e75954056f0d5abab6d0f83a8d301ac17295e	refs/heads/beta
4c29f4071923f937ac4be9c7ca7b4feb0636055c	refs/heads/main
rc=0
```

（`git ls-remote origin ...` 结果一致；plain GitHub URL 经 rewrite 走 broker。）

### 2. push 一次性测试分支（成功）

在基线 `beta` 上创建一次性探针分支并推送（初始创建后追加一个空提交做 FF 更新，
使分支头唯一可核对）：

```bash
$ git push origin HEAD:refs/heads/fix/cred-beta-push-retest-probe-20261218
# 首次创建于 beta tip b08e759，rc=0

$ git commit --allow-empty -m 'test(cred): one-time beta push retest probe 20261218'
[fix/cred-beta-push-retest-probe-20261218 a24d827] test(cred): one-time beta push retest probe 20261218

$ git push origin HEAD:refs/heads/fix/cred-beta-push-retest-probe-20261218
To https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
   b08e759..a24d827  HEAD -> fix/cred-beta-push-retest-probe-20261218
rc=0
```

trace（脱敏）中出现 `POST .../git-receive-pack` → `HTTP/2 200`，响应 pkt-line
含 `unpack ok` / `ok refs/heads/fix/cred-beta-push-retest-probe-20261218`。
证据：`/tmp/lane-cred-retest-0033/probe-ff-push.out`、
`probe-ff-push.sanitized.txt`；已检查 `NO_TOKEN_IN_FF_PUSH_EVIDENCE`。
推送后只读核对：

```text
b08e75954056f0d5abab6d0f83a8d301ac17295e	refs/heads/beta
a24d8279e9212119efff428c23e1c48ef28d6c60	refs/heads/fix/cred-beta-push-retest-probe-20261218
4c29f4071923f937ac4be9c7ca7b4feb0636055c	refs/heads/main
```

### 3. 尝试删除探针分支 — FAIL 分型（策略拒绝）

```bash
$ git push origin --delete fix/cred-beta-push-retest-probe-20261218
error: RPC failed; HTTP 403 curl 22 The requested URL returned error: 403
send-pack: unexpected disconnect while reading sideband packet
fatal: the remote end hung up unexpectedly
Everything up-to-date
rc=1
```

为取得拒绝码，使用同一 capability 发送纯删除 receive-pack 请求
（old=`a24d8279...`，new=全零，ref=`refs/heads/fix/cred-beta-push-retest-probe-20261218`）：

```text
POST $BRIDGE_CRED_URL/v1/git/git/github/stickland1101/bridge.git/git-receive-pack
HTTP 403 application/json
{"code":"delete-denied","entry":"git/github","hint":"ref deletion requires an explicit delete grant for this push","op":"push","scope":"refs/heads/fix/cred-beta-push-retest-probe-20261218"}
```

- 分型：**FAIL（策略拒绝 `delete-denied`，非 UNKNOWN、非网络错误）**。
- 原因与自查一致：capability grant `delete=false`，删除需显式 delete grant。
- 按任务约束未强行、未 force、未改 grant；分支保留在远端。
- 证据：`/tmp/lane-cred-retest-0033/probe-delete.out`、
  `probe-delete.sanitized.txt`、`delete-http-body.txt`；已检查
  `NO_TOKEN_IN_DELETE_EVIDENCE` / `NO_TOKEN_IN_DELETE_HTTP_BODY`。

### 4. 收尾只读核对（删除尝试后）

```bash
$ git ls-remote origin refs/heads/fix/cred-beta-push-retest-probe-20261218 \
    refs/heads/beta refs/heads/main
b08e75954056f0d5abab6d0f83a8d301ac17295e	refs/heads/beta
a24d8279e9212119efff428c23e1c48ef28d6c60	refs/heads/fix/cred-beta-push-retest-probe-20261218
4c29f4071923f937ac4be9c7ca7b4feb0636055c	refs/heads/main
```

结论：探针分支仍存在且头为 `a24d8279...`；`beta` 与 `main` 均未变化
（`b08e7595...` / `4c29f407...`），未真推 `beta`/`main`。

## 测试

环境：Go `1.27.5`，`TMPDIR`/`GOCACHE`/`GOMODCACHE` 位于
`/tmp/lane-cred-retest-0033/`。

定向探针相关回归：

```text
$ go test -count=1 -timeout=600s -v ./internal/credbroker \
    -run 'TestCapabilitySelf|TestE2EDeletePolicy|TestE2EMergedSourceBranchDeleteAuthorization|TestCheckPushCommandCreateUpdateMatrix|TestExactRepoFourRepoLeaseReadWriteE2E'
PASS
ok  	github.com/stickland1101/bridge/internal/credbroker	3.753s
```

相关包全量回归：

```text
$ go test -p 2 -count=1 -timeout=900s \
    ./internal/credbroker ./internal/credtools ./internal/credgate ./cmd/acp-remote
ok  	github.com/stickland1101/bridge/internal/credbroker	63.232s
ok  	github.com/stickland1101/bridge/internal/credtools	0.149s
ok  	github.com/stickland1101/bridge/internal/credgate	0.022s
ok  	github.com/stickland1101/bridge/cmd/acp-remote	94.421s
```

其他检查：

```text
$ python3 deploy/test_gitcred_guard.py
OK: gitcred guard probes passed
rc=0

$ go vet ./internal/credbroker ./internal/credtools ./cmd/acp-remote
rc=0（无输出）
```

日志：`/tmp/lane-cred-retest-0033/targeted-tests.log`、
`full-related-tests.log`、`gitcred-guard.log`、`vet.log`。

## FAIL_TO_PASS / 验收说明

- 本 lane 是 beta push 形态回测 + 报告路，**无生产代码改动**，未发现需要在本分支
  修复的新代码缺口；因此不存在代码级“红→绿”FAIL_TO_PASS 项，不伪造转绿。
- 本路唯一的失败态是任务明确要求按 FAIL 留痕的删除尝试（`delete=false` 策略
  拒绝），其脱敏原文已附在「Probe 3」：HTTP 403
  `{"code":"delete-denied",...,"hint":"ref deletion requires an explicit delete grant for this push",...}`；
  按约束未强行、未改策略。
- PASS_TO_PASS 相关测试全绿：定向 5 组、相关 4 包全量、gitcred guard、go vet
  均 PASS（见「测试」节）。
- 报告落 `reports/cred-beta-push-retest-20261218.md` 并随分支
  `fix/cred-beta-push-retest-20261218` 推送；结算以 origin 分支头 + 本 marker 为准。

## 新问题

无代码级新问题。

观察/残留项（预期，非缺陷）：

1. 一次性探针分支 `fix/cred-beta-push-retest-probe-20261218` 因本 lane
   capability `delete=false` 被 `delete-denied` 拒绝删除，仍保留在 bridge 仓
   `a24d8279...`；未合入 `beta`/`main`。需管理员或后续 cleanup 处置。
2. 本 lane 仅探测 bridge 仓；其余三仓仍按既有结论需各自精确 repo 的
   lease/declaration 才能回测，不属本路新问题。

`CRED-BETA-PUSH-RETEST-DONE`
