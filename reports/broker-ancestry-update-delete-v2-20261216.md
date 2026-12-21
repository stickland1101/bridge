# cred broker ancestry/capability update-delete 族根治切片（v2）— 20261216

Lane: `lane-brokeranc1433` · Branch: `fix/broker-ancestry-update-delete-v2-20261216`
Marker: `BROKER-ANCESTRY-UPDATE-DELETE-V2-DONE`
基线: `origin/beta` @ `f90ea98ed15c70d6e429592dd79eea6bd8b04186`
代码提交: `6020efea3200179dd0adaa32eda8a567e17ef0d9`（本报告提交在其上）
隔离 worktree: `/work/bridge-brokeranc1433`，会话目录 `/tmp/lane-lane-brokeranc1433/`

## Gate0

- hostname 非 `hcss-ecs-47d5`；`/work` 存在可写，`df` 可用约 107G（>20G 门）；
  origin 为 broker URL `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`，
  capability self 显示 repo=`stickland1101/bridge.git`、lease=`lease-cred-prod-20261214`。
- 本会话经历两次网关迁移、旧 worktree 随沙箱重置丢失，均按磁盘现状重建后重放
  修复（edits 见下），未从头重做审计；最终以本 worktree 的 diff 与测试为准。

## 审计结论（基于最新 origin/beta）

beta 已包含前序根治：`3d777c6`（complete mirror 复验 merge ancestry，5277）、
`3e52248`（on-demand FF 证明替代全 heads fetch，5276）、`91516c1`（显式 delete
策略与 capability-update 矩阵）、`78710bc`（合入 beta 的 fix/feat/investigate 源
分支免 Delete grant 删除）、`358b219`（thin-pack 基对象干净快照解析）。本 lane
以探针复测了 beta 上未被既有测试覆盖或在生产形状下存疑的路径：空包 FF（tip 已
在上游另一分支）、严格上游（拒 OID-want、拒 filter）、多 refspec
（create+FF、delete+FF 同推）、bundle 面 merge-commit FF（含 tip 为第二父）——
relay 主路径与 bundle 更新路径均通过。

在既有覆盖之外定位到两个仍存在的确定性缺口，本切片最小修复：

1. **relay：push-options 段导致合法 FF 被误拒为 non-fast-forward。**
   `parsePushCommands` 在命令列表 flush 处即返回 pack 偏移；当上游
   receive-pack advertise `push-options` 且客户端用 `git push -o k=v` 时，
   选项 pkt-line 段位于命令 flush 与 PACK 之间，broker 把选项行当 pack 字节
   → `index-pack` 失败 → 一律 `non-fast-forward` 403。这正是「只许新建 ref、
   已存在 ref 的更新被拒、二次 push 403」的一类触发形状（新建 ref 无 proof
   时不索引 pack，故不受影响）。已实证 git 2.43 客户端行为：协商了
   push-options 但未带 `-o` 时 PACK 紧跟命令 flush（无空选项段），带 `-o` 时
   为选项行+flush+PACK——故解析器以 `PACK` 签名判别，仅在确实存在选项段时
   跳过，畸形选项段 fail-closed。
2. **bundle 面：受控删除完全不可达。** `X-Cred-Delete` 一律
   `CodeDeleteDenied`，无凭据 lane（bundle 面）永远删不掉已合入 beta 的源
   分支，与 relay 面策略不一致（update/delete 族在该面不对称）。新增与 relay
   同策略的删除：capability scope（Authorize 照常）→ 受保护/source namespace
   门 → live tip 与 live beta tip 存在 → `X-Cred-Expect`（非零须等于 live tip、
   零与删除矛盾 → `stale-base`）→ mirror 中 `merge-base --is-ancestor` 证明
   目标 tip 已合入 beta → 审计 allow 后单 refspec 非强制删除并 ls-remote 复核。

祖先/所有权校验未放松：非 FF（改写历史）仍由 ancestry walk 拒绝；越权
（受保护 ref、ref_allow 外、错误 lane/repo/未合入/namespace 外）仍拒；
bundle 删除不读取 bundle 字节，无绕过面。

## 本分支变更

1. `internal/credbroker/gitrelay.go` — `parsePushCommands` 记录首命令能力串，
   命令 flush 后若已协商 `push-options` 且后续不是 `PACK`，跳过选项 pkt-line
   段（至下一 flush，其后即 pack；纯删除时 body 到此结束）。畸形选项段返回
   `bad-request` fail-closed。普通推送（无 `-o`）行为不变。
2. `internal/credbroker/bundle.go` — `X-Cred-Delete` 由恒拒改为受控删除入口：
   新增 `deleteRef`（namespace/protected/expect/合入 beta 证明/删除后复核）
   与 `zeroOIDFor`；请求面注释同步；ServeHTTP 在 lane 绑定与 expect 格式校验
   后分流，删除请求不读 bundle body。
3. `internal/credbroker/ancestry_update_delete_test.go`（新增）：
   `TestParsePushCommandsPushOptions`（带选项/协商无选项/纯删除带选项/畸形段）、
   `TestE2EPushOptionsFFUpdateAndNonFFDenied`、`TestE2EStrictUpstreamCreateFFDelete`
   （新建/FF更新/空包FF/合入beta后删除，严格上游）、
   `TestBundleDeleteMergedSource`、`TestBundleDeleteUnmergedDenied`、
   `TestBundleDeleteDenials`（protected main/beta、ref_allow外、stale expect、
   zero expect、absent source、正确 expect 放行）、
   `TestBundleDeleteNamespaceGate`（crawl/* 即便授权且已合入仍拒删，与 relay 对齐）。
4. `docs/merge-branch-cleanup-20261216.md` — 删除政策段落由旧「无 delete 权限」
   更新为现行策略（免 Delete grant、合入证明为门），`pending-delete-denied`
   表行同步。

## 新旧行为对照

| 场景 | 旧行为（origin/beta） | 新行为（本分支） |
|---|---|---|
| relay 新建 fix ref | 允许 | 允许（不变） |
| relay FF 更新已存在 ref（无 `-o`） | 允许 | 允许（不变） |
| relay FF 更新（上游 advertise push-options + `git push -o`） | **403 `non-fast-forward` 误拒**（pack 偏移错位） | 允许；pack 正确索引后按 ancestry 判定 |
| relay 非 FF 强推（带 `-o`） | 403（但理由是解析失败） | 403 `non-fast-forward`（ancestry walk 实证拒绝，ref 不动） |
| relay 删除已合入 beta 的 fix/feat/investigate 源分支 | 允许（78710bc） | 允许（不变） |
| relay 删除未合入/受保护/越权 ref | 403 | 403（不变） |
| bundle 新建/FF 更新 | 允许（ancestry 证明后） | 允许（不变） |
| bundle 非 FF 更新 | 403 `non-fast-forward` | 403（不变） |
| bundle 删除已合入 beta 的 fix 源分支（`X-Cred-Delete`） | **恒 403 `delete-denied`** | 200：namespace+expect+合入 beta 证明齐全后删除并复核 |
| bundle 删除未合入源分支 | 403 `delete-denied` | 403 `delete-denied`（不变，ref 不动） |
| bundle 删除受保护 ref（main/beta） | 403 `protected-ref` | 403 `protected-ref`（不变） |
| bundle 删除 ref_allow 外 ref | 403 `scope-exceeded` | 403 `scope-exceeded`（不变） |
| bundle 删除 expect 与 live tip 不符 | —（删除不可达） | 409 `stale-base`，ref 不动 |
| bundle 删除 crawl/* 源分支（grant 覆盖且已合入） | 403 `delete-denied` | 403 `delete-denied`（namespace 门不变，与 relay 对齐） |

## 负对照（旧代码证据）

临时回退 `gitrelay.go` 的 parser 修复、保留新测试跑
`TestE2EPushOptionsFFUpdateAndNonFFDenied`：

```text
--- FAIL: TestE2EPushOptionsFFUpdateAndNonFFDenied (0.65s)
    ancestry_update_delete_test.go:82: deny code=non-fast-forward scope=
    ancestry_update_delete_test.go:84: FF update with push-option refused: exit status 1
FAIL
```

即旧代码对合法 FF 返回 403 `non-fast-forward`；恢复修复后同一测试 PASS，
且非 FF 强推（`--force -o`）仍被 ancestry walk 以 `non-fast-forward` 拒绝。

## 测试与构建结果（本分支）

```text
go test ./internal/credbroker/ -run 'TestParsePushCommandsPushOptions|TestE2EPushOptionsFFUpdateAndNonFFDenied|TestE2EStrictUpstreamCreateFFDelete|TestBundleDelete|TestBundlePolicyDenials' -count=1
ok github.com/stickland1101/bridge/internal/credbroker 5.131s

go test ./internal/credbroker/ -count=1 -timeout=14m
ok github.com/stickland1101/bridge/internal/credbroker 83.331s

go vet ./internal/credbroker/   # 无输出
go build ./...                  # BUILD_OK
git diff --check                # 无输出
```

既有 `TestBundlePolicyDenials/delete attempt` 用例在新 semantics 下仍为
403 `delete-denied`（目标 ref 不存在 upstream，无法证明合入），断言不变即过。

## 推送与远端校验

- 代码提交 `6020efea3200179dd0adaa32eda8a567e17ef0d9` 普通 push 成功（未用
  force/规避参数），仅推本 fix 分支，未推 main/beta，未部署/重启/改配置。
- `ls-remote` 核实（代码提交时点）：

```text
$ git ls-remote origin refs/heads/fix/broker-ancestry-update-delete-v2-20261216
6020efea3200179dd0adaa32eda8a567e17ef0d9 refs/heads/fix/broker-ancestry-update-delete-v2-20261216
LOCAL_HEAD=6020efea3200179dd0adaa32eda8a567e17ef0d9
```

本报告提交追加在其上，推送后再次以最终 HEAD 做 ls-remote 等值核对。

## 新问题

代码层面：无新增缺陷。

环境与流程事项（非代码缺陷，供 executor 知悉）：

1. **lane_notify 工具在当前沙箱会话不可用**：本 harness 仅提供文件/shell
   工具，`lane_notify` 不在 PATH、`/usr/local/bin/bridge` 无该子命令
   （`bridge cred` 为凭据面）。现象：无法按 Gate 规则发 lane_notify
   milestone/blocked/done，故 done 以本报告 + 分支推送 + ls-remote 核实为
   凭据面证据；前序会话的 start 事件已在旧沙箱发出。影响：控制面若只认
   lane_notify 事件，本 lane 需由主会话转发本报告 marker。建议 executor：
   在派发模板中注明各后端 lane_notify 的确切入口，或由主会话代发。
2. **部署滞后仍是线上行为的决定因素**：beta 已含 78710bc 等前序修复，但
   线上 broker 以部署镜像为准；本切片按任务只推分支不部署，合入 beta 并
   部署后，push-options FF 与 bundle 删除才在线上生效。

## 验收清单

- [x] 合法 FF 更新放行、非 FF 拒绝（relay + bundle 双面测试）
- [x] 受控删除：合入 beta 的源分支可删，未合入/受保护/越权/namespace 外仍拒
- [x] 新建 ref 不受影响（严格上游用例首步）
- [x] `go test ./internal/credbroker/` 全过 + `go build ./...` 过
- [x] 报告含 marker `BROKER-ANCESTRY-UPDATE-DELETE-V2-DONE` 与新旧行为对照表
- [x] 仅推 `fix/broker-ancestry-update-delete-v2-20261216`，ls-remote 头 = 本地 HEAD
- [x] 未部署、未重启、未改配置、未直推 main/beta
