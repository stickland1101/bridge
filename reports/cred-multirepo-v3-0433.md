# cred-multirepo-v3-0433 结算报告

状态：分支结算完成，`CRED-MULTIREPO-V3-0433-DONE`。只更新 `fix/cred-multirepo-v2-20261217`，不推 `main` 或 `beta`；合入、部署与部署后线上四仓回测由主会话负责。

- Gate0：executor `181f903ebe62`，正面验证 `/work` 存在；`/work` 和 `/tmp` 可用约 106 GiB。共享 `/work/bridge` 无 `.git`，未写共享目录。
- 使用会话专属隔离 checkout `/tmp/cred-multirepo-0433-01a2821c-ehsm4cvc/repo`、会话 Git 配置和限定 broker canonical Git 路由的 wrapper；认证仅走 capability broker，未读取、输出或提交密钥值。
- 实现与测试 checkpoint：`116eeac3deb5dc687b148490a1c0348f16f9ef33`（包含本报告的最终分支头以最终推送结果为准）。
- 修改范围：broker 的逐仓 exact-repo capability、grant 与 relay/bundle 删除边界、lease 派生绑定，以及对应回归测试；不改放置调度、checkout gate 或迁移调度。

## 核查结论

- `bundle.go` 的 `X-Cred-Delete` 旧 capability 删除入口在读取 bundle body 和进入串行处理前调用 `cap.checkDeleteGrant(entryName, ref)`。该 helper 要求当前 entry 的 grant 显式 `Delete=true` 且命中 `RefAllow`，并限制删除源分支为可删除 namespace；后续仍须证明源分支已合入 live beta。`gitrelay.go` 使用同一 helper。
- 默认写范围由 `DefaultLaneRefAllow()` 单一来源固定为 `refs/heads/fix/*` 和 `refs/heads/feat/*`；`DefaultGrants`、空显式 keystore policy 共用该来源。显式授权 ceiling `BridgeLeaseRefAllow()` 仅额外覆盖 beta/crawl；`investigate/*` 不属于可写范围，`main/master/beta` 不可作为普通写目标，普通 lease/dispatch 的 `delete=false`、`force=false`。
- lease 派生中，空 `grants` 继承 parent 的 grants；服务端拒绝 force/delete 和越权 grants。同 lane 仅在未收窄 grants 且未收窄 repo 时共享 lease token，否则创建 child。`AdminClient.DeriveFromLease` 与 `Lease.Derive` 均在客户端和服务端校验 admitted lane/lease/backend、kind 及 exact repo 绑定；legacy wildcard parent 不能被共享或兑换为 Git token，但可显式收窄到 exact child。
- 四仓逐仓选择、token map 选择和 fail-closed 行为已有实现：session cwd/Git origin、folder→repo map、operator pin 和 owner guard 均产出 exact 单仓；无法解析 workspace 时按配置 fail closed，legacy 单仓部署保留 declaration fallback。
- Git canonical 数据入口为 `${BRIDGE_CRED_URL%/}/v1/git/git/github/`；直接使用 `BRIDGE_CRED_URL` 基址拼接 Git 路径会得到 404，不应与授权拒绝混淆。

## 本轮修改

- `cb9f8b8e6e68c24d1e41f2d0069ed0356ce58d31`：修正 `internal/credtools` 的 full-wildcard fixture，使其独立触发 full wildcard 校验，而不是先被 integration 前置校验截断。
- `116eeac3deb5dc687b148490a1c0348f16f9ef33`：新增四仓真实 Git 端到端回归 `TestExactRepoFourRepoLeaseReadWriteE2E`，覆盖 bridge、colab-lab、one-agent、newapi 四个 exact repo 的 lease bootstrap、lane child 派生、认证 clone/fetch/push，以及跨仓访问被 `repo-not-allowed` 拒绝。

## 测试结果

执行命令：

```text
go test ./internal/credbroker/... ./internal/credtools/... ./cmd/acp-remote -count=1
```

结果（全部通过）：

```text
ok  github.com/stickland1101/bridge/internal/credbroker  71.637s
ok  github.com/stickland1101/bridge/internal/credtools    0.208s
ok  github.com/stickland1101/bridge/cmd/acp-remote        85.864s
```

定向回归亦通过：

```text
ok  github.com/stickland1101/bridge/internal/credtools  0.008s  (TestParseLeaseSpecExactRepoAndSubset / TestRunLeaseBootstrapWildcardRepoFailsBeforeBroker)
ok  github.com/stickland1101/bridge/internal/credbroker  1.407s  (TestExactRepoFourRepoLeaseReadWriteE2E)
```

## 四仓验证与环境限制

- 分支代码本地真实 Git 端到端验证通过：四个 exact repo 均完成 bootstrap 签发、派生 child、认证读（clone/fetch）和向 `refs/heads/fix/four-repo` 认证写（push）；bridge child 对另外三仓的 fetch/push 均返回 `repo-not-allowed`。
- 部署前线上凭据回测：`GET /v1/capability/self` 显示当前执行器 token 仅绑定 `stickland1101/bridge.git`。`bridge` 的 `git ls-remote` 成功返回 139 个 heads；`colab-lab`、`one-agent`、`newapi` 均返回 HTTP 403。已用 blocked 通知（seq 4）请求主会话补发三仓 exact-repo capability/lease 与受保护逐仓 token 映射；该项需部署或补发后由主会话复测。

## 新问题

- 本轮未发现新的代码缺口。既有环境问题仍为部署前线上 token 只绑定 bridge，导致其余三仓实测 403；该限制不改变分支内逐仓模型验证结果，需在主会话部署与逐仓凭据配置后完成线上最终复测。
- 历史环境问题仍建议 executor 明确提供 canonical Git 前缀/引导，避免把 `BRIDGE_CRED_URL` 基址直接当作 Git 前缀而收到 404。

`CRED-MULTIREPO-V3-0433-DONE`
