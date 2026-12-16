# Cred beta push 通路四仓复测（retest2）— 0848

- Lane: `lane-credretest0848`
- Branch: `fix/cred-beta-push-retest2-20261216`
- Marker: `CRED-BETA-PUSH-RETEST2-0848-DONE`
- 时间: 2026-12-16T01:00Z–2026-12-16T01:10Z（UTC）
- 基线: `beta` @ `3b6d51cde1eab1f1cc9f6db207b4742c554cdcca`

## 结论

1. **新 broker 已部署且 `bridge` beta push 通路放行**：
   `GET /v1/cred/healthz` = 200；带 capability 的
   `GET /v1/cred/v1/capability/self` = 200（不再是 0718 的 404）；
   `bridge` 的 receive-pack advertisement = 200，`POST /git-receive-pack`
   对 `refs/heads/beta` 返回 **HTTP 200**，上游 GitHub 返回
   `unpack ok` / `ok refs/heads/beta`。本次使用无写入的 old==new + empty pack
   等价 dry 探针，`beta` 头前后均为 `3b6d51c`，`main` 前后均为 `ad49480`。
2. **其余三仓（`colab-lab` / `one-agent` / `newapi`）均为 HTTP 403
   `repo-not-allowed`**：不是 `ref_allow`/`merge_ref` 缺失，而是当前 lane 的
   capability 精确绑定在 `stickland1101/bridge.git`。三仓的 push / fetch
   advertisement 与 push POST 都在仓库绑定层被拒，未转发上游，`beta` 内容
   不可能改变；三仓 `beta` 头无法经当前 capability 观测（ls-remote 同样 403），
   需各自精确 repo 的 lease/declaration 才能完成四仓全通回测。
3. **四仓 `beta` 内容均未改动**：未向任何远端推空提交；bridge 的探针是
   old==new 的 no-op，三仓在授权层被拒；本地临时空提交 `844c43c` 只存在于
   已删除的本地临时分支，从未 push，无需远端回退。

## Gate0 与隔离环境

- 主机名 `d2f8bf67c15b`（不是 control-plane `hcss-ecs-47d5`）；`/work` 存在；
- `/work` 可用约 106G（> 20G 门槛），uid root；
- 隔离目录 `/work/bridge-lane-credretest0848`；临时文件目录
  `/tmp/lane-credretest0848/`；
- 使用 capability 凭据经 `cred-git-helper` 克隆（无匿名私仓克隆）：
  `--filter=tree:0 --no-checkout --single-branch --branch beta`，随后显式
  单分支抓取既有 `fix/cred-beta-push-retest-20261216`（均 `--filter=tree:0`）；
  从 `origin/beta` 创建 `fix/cred-beta-push-retest2-20261216`；
- 未使用 `--no-filter`、`--unshallow`、`--find-object` 或批量 blob 比较。

## Capability 凭据与授权范围

`GET /v1/cred/v1/capability/self` = 200（证据
`/tmp/lane-credretest0848/capability-self.json`）：

```json
{
  "id": "3c0e46487e16",
  "kind": "git",
  "repo": "stickland1101/bridge.git",
  "lane": "d59c7a1a",
  "lease": "lease-cred-prod-20261214",
  "trace": "d59c7a1a",
  "backend": "pi-remote",
  "session": "sess-cred-prod",
  "status": "active",
  "issued_at": "2026-12-16T00:58:38.335047935Z",
  "expires_at": "2026-12-16T01:58:38.335047935Z",
  "max_expires_at": "2026-12-16T08:45:10.060979416Z",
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
  ],
  "merge_refs": ["refs/heads/beta"]
}
```

健康检查：`/v1/cred/healthz` = 200；无 token 的
`/v1/cred/v1/capability/self` = 401（`/tmp/lane-credretest0848/broker-health.txt`）。
`GET /info/refs` 与 `git ls-remote` 均经 capability helper，未使用静态 PAT。

## 四仓结果表

| 仓库 | push advertisement | push POST (`refs/heads/beta`) | 结果 / denial code | beta 头前 → 后 | main 头前 → 后 |
|---|---|---|---|---|---|
| `bridge` | 200（42 refs） | 200，`application/x-git-receive-pack-result`，`unpack ok` / `ok refs/heads/beta` | allow（无 denial） | `3b6d51c` → `3b6d51c`（探针窗口） | `ad49480` → `ad49480` |
| `colab-lab` | 403 | 403（未转发上游） | `repo-not-allowed`（`op=push`，scope `stickland1101/colab-lab.git`） | 不可观测（403） | 不可观测（403） |
| `one-agent` | 403 | 403（未转发上游） | `repo-not-allowed`（`op=push`，scope `stickland1101/one-agent.git`） | 不可观测（403） | 不可观测（403） |
| `newapi` | 403 | 403（未转发上游） | `repo-not-allowed`（`op=push`，scope `stickland1101/newapi.git`） | 不可观测（403） | 不可观测（403） |

证据文件（均在 `/tmp/lane-credretest0848/`）：

- `probe-results.json`：四仓 advertisement / fetch advertisement / push POST
  的 HTTP 状态与响应体；
- `push-probe-bridge.raw`：bridge 的上游 receive-pack pkt-line 响应；
- `after-lsremote.txt`：探针后 `ls-remote` 复核；
- `capability-self.json`、`broker-health.txt`。

### bridge 的等价 dry 探针（无 beta 变更）

`git push --dry-run origin HEAD:refs/heads/beta` 仅做 receive-pack
advertisement GET（HTTP 200），且按 broker 设计 dry-run 不进入
`POST /git-receive-pack` 的授权门（见 `capability_self.go` 注释）。因此本次
另发真实 smart-HTTP push 请求：

- pkt-line 命令：`<old> <new> refs/heads/beta\0report-status\n`，其中
  `old == new == 3b6d51cde1eab1f1cc9f6db207b4742c554cdcca`；
- 后接 flush 与合法空 pack（`PACK` v2, 0 objects + 校验和）；
- 经 capability Basic 认证 `POST .../bridge.git/git-receive-pack`。

结果：HTTP 200，响应体：

```text
000eunpack ok
0017ok refs/heads/beta
00000000
```

上游 GitHub request-id：`E050:164FC5:7880F4:C28C80:6B21E39A`。该请求完整经过
broker 的 `Authorize`/`checkPushCommand`（beta merge grant）与
`checkAncestry`（tip == new 的 no-op 分支），并由 broker 转发到上游
receive-pack；因为 old==new，ref 指针不移动。探针后 `ls-remote` 复核
`bridge` `beta=3b6d51c...`、`main=ad49480...`，与探针前一致；未产生任何
远端空提交或内容变化。

> 本地曾在临时分支 `tmp-dryrun-credretest` 上创建空提交
> `844c43cc242421ae2f9259ac55f15eede05a2971` 做 `--dry-run`，但从未 push，
> 该本地分支已删除（`git branch -D`），远端不受影响，无需回退。

## 三仓 403 的 grant / `ref_allow` 证据

三仓的 `GET .../info/refs?service=git-receive-pack`、`POST .../git-receive-pack`
与 fetch advertisement 均返回 403。原始响应体（逐仓）：

- `colab-lab`：
  `{"code":"repo-not-allowed","entry":"git/github","hint":"capability is bound to a different repository","op":"push","scope":"stickland1101/colab-lab.git"}`
- `one-agent`：
  `{"code":"repo-not-allowed","entry":"git/github","hint":"capability is bound to a different repository","op":"push","scope":"stickland1101/one-agent.git"}`
- `newapi`：
  `{"code":"repo-not-allowed","entry":"git/github","hint":"capability is bound to a different repository","op":"push","scope":"stickland1101/newapi.git"}`

对应 fetch advertisement 同样为 `repo-not-allowed`，仅 `op` 变为 `fetch`、
`scope` 为对应仓 `stickland1101/<repo>.git`。三仓的 push POST 使用零 OID
+ `refs/heads/beta`（即使发生错误放行也只能触发受保护/删除拒绝，不可能写入），
实际在 `Authorize` 的仓库绑定层即被拒，未到达 ref/ancestry/upstream。

授权证据对照：当前 capability 的 grant 明确含
`ops=["fetch","push"]`、`ref_allow` 含精确 `refs/heads/beta`、
`merge_ref="refs/heads/beta"`、`grant_type="merge"`、`allow_integration=true`；
但 `repo` 字段是精确的 `stickland1101/bridge.git`，与三仓不匹配。故三仓 403
**不是 `ref_allow` 或 merge_ref 缺失**，而是新 scope 规则下“一租约一精确仓”
的预期结果：需要为 `colab-lab` / `one-agent` / `newapi` 分别配置精确 repo 的
lease/declaration（见 `reports/cred-beta-push-scope-20261216.md` §2）。当前
lane 环境只下发了 bridge 的 lease capability，无法用同一 capability 访问三仓。

三仓 `beta` 头在本 lane 下不可观测（`git ls-remote` 均 rc=128、HTTP 403）；
仅作历史参考，0718 报告记录的最后已知值为：`colab-lab` `6b1c968`（窗口内被
其他 lane 推进到 `b2dfc28`）、`one-agent` `22a7974`、`newapi` `755a94e`，
不能据此推断当前头。

> **并发 beta 推进说明**：本 lane 的 bridge beta 探针在 01:04:24Z 执行并完成
> before/after 复核（`3b6d51c` → `3b6d51c`）。分支推送后 01:09:39Z 复核发现
> 另一 lane 的合并批（`MERGE-BRIDGE-BETA2-0848-DONE`，commit `86a7669`，
> 提交时间 2026-12-16T01:05:28Z）已把 bridge `beta` 推进到 `86a7669d...`；
> 该推进发生在本 lane 探针之后、分支推送之前，不是本 lane 推送。本 lane 的
> push trace 只出现 `ok refs/heads/fix/cred-beta-push-retest2-20261216`，
> 未写 `beta`；分支推送后 `beta=86a7669d...`、`main=ad49480...`。

## 测试结果

隔离环境：Go `1.27.5`，`GOPATH`/`GOMODCACHE`/`GOCACHE`/`TMPDIR` 均位于
`/tmp/lane-credretest0848/`。

```text
$ go test ./internal/credbroker ./cmd/acp-remote -count=1 -timeout=15m
ok  github.com/stickland1101/bridge/internal/credbroker  104.709s
ok  github.com/stickland1101/bridge/cmd/acp-remote       84.352s

$ go vet ./internal/credbroker ./cmd/acp-remote
（无输出，exit 0）

$ python3 deploy/test_gitcred_guard.py
（全部 PASS，末行：OK: gitcred guard probes passed，exit 0）
```

日志：`/tmp/lane-credretest0848/credbroker-tests.log`、
`/tmp/lane-credretest0848/vet.log`、
`/tmp/lane-credretest0848/gitcred-guard-test.log`。

## 分支与报告推送

- 仅推送本分支 `fix/cred-beta-push-retest2-20261216` 的报告提交；
- 不推 `beta`、不推 `main`、不 force、不改四仓 beta 内容；
- 推送后以 `git ls-remote` 核对远端分支头与本地提交一致（证据
  `/tmp/lane-credretest0848/after-push-lsremote.txt`），再发送
  `lane_notify` done（含 marker `CRED-BETA-PUSH-RETEST2-0848-DONE`）。

## 新问题

1. **四仓回测的三仓阻塞（配置面，非代码回归）**：`colab-lab`、`one-agent`、
   `newapi` 在当前 capability 下均为 403 `repo-not-allowed`，因 capability
   仅绑定 `stickland1101/bridge.git`。需控制面为三仓分别下发/派生精确 repo
   的 lease/declaration（含 `merge_ref: "refs/heads/beta"` 与 `ref_allow`
   的精确 `refs/heads/beta`），并在对应 lane 重跑 beta push 回测；本 lane
   已立即通过 `lane_notify` blocked 上报该阻塞。
2. **`check_user_feedback` 工具不可用（非本任务阻塞）**：调用返回
   `broker round-trip failed: No such file or directory (os error 2)`；不影响
   Gate0、探针、测试与分支推送。`lane_notify` 正常。
3. **bridge `beta` 在本轮窗口内被并发合并批推进（非本 lane 写入）**：探针
   后、分支推送前，其他 lane `MERGE-BRIDGE-BETA2-0848-DONE` 于
   2026-12-16T01:05:28Z 将 `beta` 从 `3b6d51c` 推进到 `86a7669d`；本 lane
   只推了 `fix/cred-beta-push-retest2-20261216`，探针窗口的 before/after
   仍为 `3b6d51c`→`3b6d51c`。合入本报告分支时如遇基线差异，按正常合并处理。
4. 既有部署滞后（0718 的 `capability/self` 404、旧 gzip/multi-refspec 400）
   本轮已不再出现：capability/self = 200，且 `--filter=tree:0` 单分支
   clone/fetch 经 broker 成功；未发现新的 broker 代码缺陷。

CRED-BETA-PUSH-RETEST2-0848-DONE
