# cred direct flag 现网形态核查与单仓 canary 先失败验收（CRED-FLAG-CANARY-NEXT-0948-DONE）

- lane: `lane-cred-flag-canary-next-0948`
- branch: `fix/cred-flag-canary-next-0948-20261223`
- base: `beta@9008646`
- marker: `CRED-FLAG-CANARY-NEXT-0948-DONE`
- 代码检查点（本报告父提交）: `d892b18`
- 分支头: 本报告提交即分支头；权威值以 `git ls-remote <broker>/... refs/heads/fix/cred-flag-canary-next-0948-20261223` 为准
- 结论: 接线缺口已补；现网 flag 仍为 off，验收脚本现网运行**先失败**（rc=1）。生产 canary 仍是 **UNKNOWN，不是 PASS**。

## 1. 现网形态与接线缺口

### env/config 消费者

`BRIDGE_CRED_DIRECT_FETCH` 由 acp env 文件下发，但基线存在两处断点：

1. `cmd/acp-remote` 默认 `-env` 白名单没有该键，flag 不会进入 lane env 文件，也不会进入派发前
   `refresh-lane` 的 exec 环境。
2. `internal/credgate` 的 `PrepareSpawn` 只读 serving 进程的 `g.cfg.DirectFetch`，不读 child 真正
   source 的 env 文件；即使 flag 到了 env 文件，gitconfig rewrite 仍走 legacy broker。

本支修复：

- `cmd/acp-remote/main.go`: 默认 `-env` 白名单加入 `BRIDGE_CRED_DIRECT_FETCH`。
- `cmd/acp-remote/cred_refresh.go`: `refreshGitEnv` 将该 flag 传给 `refresh-lane`（非密钥，仍不转发
  `BRIDGE_CRED_*` 凭据本身）。
- `internal/credgate/gate.go`: `PrepareSpawn` 从 sourced env 文件解析有效值；显式 `0/off` 覆盖进程
  默认值，用于逃生。`RefreshLocal` 仍按 refresh 进程环境执行。
- 解析仍复用既有 `credtools.DirectFetchEnabled`（`1/true/yes/on`），没有新增口径。

### 逃生开关（部署前实测）

真实 `bridge cred install` CLI 三态实测：flag 未设置 -> legacy broker `insteadOf` 2 条、无 direct-only
键；flag=1 -> GitHub fetch `insteadOf` 移除、`pushInsteadOf` 2 条、host helper
`!cred-git-helper --direct`、`useHttpPath=true`；再 flag=0 -> legacy 2 条恢复，direct-only 键全部删除。
`TestSpawnEnvFileDirectFlagDrivesRewriteAndRollback` 用真实 git config 覆盖同一路径。

### mint / installation-token 链

- 本机一次性 broker smoke：单仓 mint 200、缓存命中 200、跨仓 403、revoke 200、revoked token 401；
  upstream `mints=1 deletes=1`，请求体仅
  `{"permissions":{"contents":"read","metadata":"read"},"repository_ids":[1463997650]}`；audit 无 token/key。
- 现网只读探测：`POST <broker>/v1/capability/direct-fetch` 与 `POST <broker>/v1/git/mint` 均返回
  **HTTP 404**。因此“8021/8057 已部署”在本 lane 无法核验，记为 **UNKNOWN**；若路由前缀/入口不同，
  需由部署 owner 给出实际 base 后再核。

## 2. 冒烟（真实命令、rc、关键输出）

1. 包测试（在本支检查点）:

```bash
go test ./internal/credgate ./internal/credtools ./internal/credbroker ./cmd/acp-remote -count=1
```

`rc=0`；四个包均 `ok`（含 `internal/credbroker`、`cmd/acp-remote`）。

2. 既有 canary gate:

```bash
bash scripts/cred-canary-gate.sh
```

`rc=0`；`{"event":"canary_verdict","gate":"cred-canary-gate","result":"PASS","checks":3,"failed":0}`。

3. 先失败验收脚本（现网形态）:

```bash
python3 scripts/cred-direct-canary-acceptance-0948.py
```

`rc=1`（符合预期：flag off 必须先失败）。关键输出：

```text
CHECK env.acp_remote_whitelist           PASS    flag present in default -env whitelist
CHECK env.credgate_sourced_flag          PASS    real-git direct+rollback test rc=0
CHECK env.install_off_legacy             PASS    install_rc=0 legacy_insteadOf=2 direct_helper=0
CHECK env.install_on_direct              PASS    install_rc=0 pushInsteadOf=2 host_helper=['!cred-git-helper', '--direct'] useHttpPath=['true']
CHECK escape.off_restores                PASS    install_rc=0 legacy_insteadOf=2 direct_keys_removed=True
CHECK prod.fetch_url_direct              FAIL    flag-off fetch resolves to broker
CHECK prod.direct_fetch_route            FAIL    route absent http=404 (flag off)
CHECK prod.mint_route                    FAIL    route absent http=404 (flag off)
CHECK mint.single_repo_smoke             PASS    disposable broker smoke rc=0
CHECK prod.traffic_rx_90                 UNKNOWN no eth0 sample log supplied
CHECK prod.nft_rate_limit                UNKNOWN no nft ruleset supplied/queryable
VERDICT=FAIL checks=11 fail=3 unknown=2 rc=1
```

4. 一次性 broker smoke 直接运行:

```bash
bash scripts/smoke-cred-direct-fetch.sh
```

`rc=0`；关键输出：

```text
smoke mint1 http_code=200
smoke mint2 cache_hit http_code=200
smoke cross_repo http_code=403
smoke revoke http_code=200
smoke revoked_token http_code=401
smoke fake_upstream mints=1 deletes=1 narrowed_body={"permissions": {"contents": "read", "metadata": "read"}, "repository_ids": [1463997650]}
smoke audit_rows=9 direct_fetch_mint=4 no_secret_values=true
SMOKE_RC=0
```

### 先失败红灯证据

在基线 `9008646` 的隔离 worktree 只复制新测试文件后运行：

```bash
go test ./internal/credgate -run '^TestSpawnEnvFileDirectFlagDrivesRewriteAndRollback$' -count=1
```

`rc=1`，关键输出：

```text
--- FAIL: TestSpawnEnvFileDirectFlagDrivesRewriteAndRollback
    directfetch_remote_test.go:101: direct flag from sourced env not loaded: audit={... DirectFetch:false ...} err=<nil>
FAIL
```

即 env 文件已带 flag、基线仍判 `DirectFetch:false`，证明这是真实接线缺口，不是事后补的口径。

## 3. 登记面清单

| 面 | 登记 | 说明 |
|---|---|---|
| registry | 无 | 未新增 broker entry、路由名、registry key 或 capability 类型；`/v1/capability/direct-fetch` 与 `/v1/git/mint` 名称不变。 |
| env | 有 | `BRIDGE_CRED_DIRECT_FETCH` 加入 acp-remote 默认 `-env` 白名单，并转发到 refresh-lane；credgate 从 sourced env 读取。仅布尔开关，不是密钥。 |
| 双写面 | 无 | gitconfig 仍单写：direct 模式移除 GitHub fetch `insteadOf`，写 `pushInsteadOf`/host helper/`useHttpPath`；回滚删除 direct-only 键并恢复 broker `insteadOf`。没有凭据双写。 |
| 冲突面 | 有 | 同名变量：lane env 文件显式值优先于 serving 进程默认值；显式 `0/off` 用于逃生。broker URL 独立，仍决定 push rewrite。 |
| schema | 无 | 无 DB schema/migration；env 文件仍是 `KEY=VALUE`；audit 结构未改（`DirectFetch` 字段已存在），无新持久字段。 |

## 4. 结算

- marker: `CRED-FLAG-CANARY-NEXT-0948-DONE`
- 分支头: 代码 `d892b18`；本报告提交为分支头，远端权威值见 `git ls-remote`
- 冒烟: 见 §2（包测试 rc=0、canary gate rc=0、验收脚本 rc=1 先失败、broker smoke rc=0）
- 登记面: 见 §3（env/冲突面有；registry/双写/schema 无）
- 凭据处理: 全程未读取、打印或写入凭据值；仅使用非密钥 broker base、`cred://`/capability 引用；smoke 使用一次性假 RSA key 与假 upstream token。
- 新问题:
  1. 现网 direct-fetch 与 git mint 路由均 404，flag 仍 off；canary 未验，不得判 PASS。
  2. nft 限速规则在本环境不可查询（`nft` 不存在，未提供 ruleset 文件），保持 UNKNOWN；缺失不等于 0。
  3. eth0 10×60s 流量证据缺失，traffic 判据保持 UNKNOWN。
  4. “8021/8057 已部署”与本次现网 404 观测不一致；需部署 owner 确认 base/路由后再核。

## 5. 环境与隔离

会话迁移后，本支从远端 `fix/cred-flag-canary-next-0948-20261223` 以
`--filter=blob:none --depth=1` 经 broker 克隆到 `/tmp/lane-0948-final` 完成最终验证；未使用共享
`/work/bridge` 的当前工作树（迁移后已回到 main，并留有 `.bridge-preserve/`）。未执行
`--no-filter`/`--unshallow`/`--find-object`，未匿名克隆。
