# PATH-SELFCHECK-G-20261218 · 系统性 G 通路自检定时 probe

- 分支：`fix/path-selfcheck-g-20261218`
- Marker：`PATH-SELFCHECK-G-20261218-DONE`
- 基线：`4ec3e6c`（main）
- 车道：`path-selfcheck-g-20261218`
- 范围：PLAN §4 的设计 + 只读 probe 脚本骨架。**不接定时、不改生产配置、不签发真 credential、不部署不重启。**
- 交付物：
  - `scripts/path-selfcheck-g.sh`（只读 probe 骨架，JSONL 输出）
  - `scripts/path-selfcheck-g-accept.sh`（先失败验收脚本草稿）
  - 本报告（假设表、分型、统一 DB 接口设计、probe 证据）

## 1. Gate0 与隔离

| 条件 | 实测 | 结论 |
|---|---|---|
| hostname 非控制面 `hcss-ecs-47d5` | `d1a95a89c38f` | 通过；12 位 hex 不单独判沙箱，继续看 `/work` 与 checkout |
| `/work` 存在 | 存在，含多个车道目录 | 通过 |
| 目标仓 checkout 可达 | `/work/bridge`，`git log` = `4ec3e6c` | 通过 |
| 磁盘 | `df`：108G 总，102G 可用 | 通过（>20G） |
| 隔离目录 | `/work/bridge-lane-path-selfcheck-g-20261218-37211`（worktree，唯一后缀） | 使用中 |
| 会话专属 tmp | `/tmp/lane-path-selfcheck-g/` | 使用中 |

凭据通路：`BRIDGE_CRED_*` 七键已注入，`git` 的 `insteadOf` 已把 `https://github.com/` 重写到 broker（`code.stickland.top`），因此**不需要**手动补 rewrite，也**不需要**隔离 clone 续跑。全程未读取、未回显任何真实密钥；只测长度/形状/过期时间等元数据。

## 2. 假设表

| ID | 假设 | 当前证据（只读） | probe 如何证伪 | 失败分型 |
|---|---|---|---|---|
| A1 | dispatch spawn 会把七键 `BRIDGE_CRED_*` 注入车道环境 | 本会话 7/7 键存在（仅长度） | 缺键 | `cred_missing` |
| A2 | capability 是 `cbt_` 形状且未过期 | 形状/长度/`EXPIRES` 可解析且未来 | 形状错、过期、时间不可解析 | `cred_shape` / `cred_expired` / `cred_expiry_unparseable` |
| A3 | broker 在 `BRIDGE_CRED_URL` 主机可达 | `/healthz` HTTP 200 | 非 200 / 连接失败 | `broker_unreachable` |
| A4 | `insteadOf` 把 GitHub 指到配置的 broker | 2 条 GitHub rewrite，2 条 host 匹配 | 缺失或指向别的主机 | `rewrite_missing` / `rewrite_host_mismatch` |
| A5 | 一个仓能经「plain GitHub URL → rewrite → helper → broker → upstream」读通 | `git ls-remote` rc=0，`refs/heads/main` = `4ec3e6c…` | 认证/网络/超时/ref 不存在 | `repo_unreadable:*` / `repo_timeout` / `repo_ref_missing` |
| A6 | 租约池空是**供给**问题，不是凭据问题 | 本机 `leases.json` 不存在 | 只报 warn | `lease_supply_empty`（warn） |
| A7 | 模型 503 是**模型可用性**问题，不是通路坏 | 分类 fixture | 503 不得进 fail | `model_unavailable`（warn） |
| A8 | probe 必须只读且不泄密 | 静态安全断言 + 输出扫描 | 出现写 git/发 cred/打印 token | `probe_bug` |
| A9 | 4h 定时与统一 DB 落库是后续交付 | 当前没有 timer、没有 `--sink bridgedb` | 验收 A6/A7 红 | 预期 RED |

## 3. Probe 设计

每 4h 轻量跑一轮（6 次/天），单轮只读：

| check | 读什么 | 关键命令（只读） | 通过条件 |
|---|---|---|---|
| `spawn-evidence` | 七键是否存在、token 形状/过期、dispatch ledger 新鲜度 | 环境变量长度；`~/.local/state/bridge/dispatches.jsonl` | 7/7 键、`cbt_`、未过期；ledger 缺失为跳过、>6h 为 warn |
| `cred-issuance` | capability 元数据 + broker 健康 | `curl -o /dev/null …/healthz`（**不带 token**） | HTTP 200；不调用 issue/renew/revoke |
| `insteadof-injection` | git 全局配置 | `git config --show-origin --get-regexp '^url\..*\.insteadof$'` | 有 GitHub rewrite 且 host 与 `BRIDGE_CRED_URL` 匹配 |
| `repo-read` | 一仓读通路 | `GIT_TERMINAL_PROMPT=0 git ls-remote https://github.com/<repo>.git <ref>` | rc=0 且 ref 存在；**不 clone/fetch** |
| `lease-supply` | 租约池 | 只读 `leases.json` 的 `.leases` 数量与 PID 存活 | 空/全死只报 warn，绝不报 cred |
| `model-path` | 可选模型健康 URL | `curl` 仅当 `PATHCHECK_MODEL_HEALTH_URL` 已设 | 503 → warn `model_unavailable`，不算通路坏 |

只读边界（脚本头与静态验收都固定）：

- 不写 git config；不 clone/fetch/pull/push；只 `ls-remote`。
- 不调用 `/v1/capability`（签发）、renew、revoke、lease bootstrap/end。
- 不打印环境变量值；只输出键名、长度、形状、host、rc、HTTP 状态码和固定词表原因。
- 输出 JSONL，作为未来 DB writer 的 spool 格式。

## 4. 失败分型

| 观测 | class | 级别 | 是否意味着“通路坏” |
|---|---|---|---|
| 模型端点 HTTP 503 | `model_unavailable` | warn | **否**（模型不可用） |
| 模型端点其它非 2xx | `model_unhealthy` | warn | **否** |
| 租约池 0 条 / 全死 | `lease_supply_empty` / `lease_supply_stale` | warn | **否**（供给问题） |
| broker healthz 非 200 / 连不上 | `broker_unreachable` | fail | 是（凭据跳） |
| 七键缺失 | `cred_missing` | fail | 是 |
| token 形状错 / 过期 | `cred_shape` / `cred_expired` | fail | 是 |
| 无 GitHub rewrite | `rewrite_missing` | fail | 是 |
| rewrite 指向非配置 broker | `rewrite_host_mismatch` | fail | 是 |
| ls-remote 认证失败 | `repo_unreadable:auth_denied` | fail | 是 |
| ls-remote 网络失败 | `repo_unreadable:network_unreachable` | fail | 是（可能是外部网络） |
| ls-remote 超时 | `repo_timeout` | fail | 是（可能是外部网络） |
| ref 不存在 | `repo_ref_missing` | fail | 是（配置/分支） |
| 缺 jq 等依赖 | `probe_dependency_missing` | skip | 否（探针自身） |

**硬规则**：只有路径跳（broker/cred/rewrite/repo）才计入 `fail`。模型 503 与租约池空只计 `warn`，不会把整体 verdict 误报成 `fail`。

## 5. 结果落统一 DB 的接口设计

原则来自 `docs/bridge-unified-db-design.md`：单写者、Unix socket、远端绝不 mount DB、只存 allowlist 元数据、稳定 ID 去重。

### 5.1 写入边界

```
probe（只读）→ JSONL spool（每轮追加）→ 未来 ingester/writer → bridge db owner socket
```

probe 本身**不直连 DB**。DB 不可用时保留 spool，不影响路径结论；sink 错误单独记 `sink_unavailable`，不掩盖 probe verdict。

### 5.2 记录模型

```go
type Sink interface { Record(ctx context.Context, run Run) error }

type Run struct {
    Schema     string  // "path-selfcheck/v1"
    RunID      string  // <probe>-<host>-<UTC ts>-<pid>，稳定去重键
    ProbeID    string  // "path-selfcheck-g"
    HostID     string
    LaneID     string
    StartedMS  int64
    DurationMS int64
    Verdict    string  // ok | degraded | fail
    Counts     Counts  // ok/warn/fail/skip
    Checks     []Check
}

type Check struct {
    CheckID  string // <RunID>/<check>
    Name     string // spawn-evidence, ...
    Status   string // ok | warn | fail | skip
    Class    string // 上表固定词表
    RC       *int
    HTTPCode *int
    Detail   string // 固定词表/数值，无 secret
    Evidence map[string]string // 仅 allowlist：host、repo、ref、sha12、counts、remaining_s
}
```

### 5.3 映射到统一 DB

| 目标 | 内容 |
|---|---|
| `events` | 每轮一行：`kind='path.selfcheck.run'`，`dedupe_key='pathcheck:<host>:<run_id>'`，`occurred_at_ms=StartedMS`，`source='path-selfcheck'`，可带 lane/trace；payload 为 Run 的 allowlist JSON |
| `source_observations` | `source='path-selfcheck'`：`revision`=已导入 runs，`observed_at_ms`，`row_count`=checks 数，`fingerprint=sha256(canonical Run 去掉 run_id/ts)` |
| 可选投影 | `path_selfcheck_current(check_id)` 或 `runtime_state(namespace='path-selfcheck', state_key=<check>)`，只存最新 status/class/ts，供 dash 快查 |
| 保留 | 原始 run 90 天（6/天 ≈ 540 行/季度）；按天聚合保留 1 年 |
| 禁止字段 | token、URL 中的凭据、env 值、lease resume/session token、原始 stderr、prompt/transcript |

幂等：同一 `run_id` 重放不产生重复行；`events.seq` 仅作分页游标，不作业务 ID。

## 6. 先失败验收脚本草稿

`scripts/path-selfcheck-g-accept.sh` 覆盖：

- A1 静态安全：无 clone/fetch/push、无 git config 写入、无 issue POST。
- A2 `--help` 说明只读默认与 `--sink`。
- A3 `--no-network` 真跑：六个 check + verdict 全出现，且无路径 fail。
- A4 输出无 token 形状/赋值。
- A5 分型 fixture：model 503、租约 0 等全部符合预期。
- A6 统一 DB sink（**未来交付，当前红**）。
- A7 4h systemd timer（**未来交付，当前红**）。

当前真实结果（先失败，符合设计）：

```
{"accept":"executable","result":"PASS","detail":"probe is executable"}
{"accept":"static-safety","result":"PASS","detail":"no clone/fetch/push, no git-config write, no issue POST"}
{"accept":"help","result":"PASS","detail":"help documents read-only mode and --sink"}
{"accept":"no-network-run","result":"PASS","detail":"all checks emitted; no path failure"}
{"accept":"secret-hygiene","result":"PASS","detail":"no token value or token assignment in output"}
{"accept":"classification","result":"PASS","detail":"model-503 -> model_unavailable; lease-0 -> lease_supply_empty; all fixtures pass"}
{"accept":"db-sink","result":"FAIL","detail":"EXPECTED RED: --sink bridgedb not implemented (rc=2)"}
{"accept":"schedule-4h","result":"FAIL","detail":"EXPECTED RED: deploy/systemd/path-selfcheck-g.timer (4h) not delivered by the skeleton lane"}
{"accept_verdict":"FAIL","pass":6,"fail":2,"expected_red":["db-sink","schedule-4h"]}
rc=1
```

## 7. 冒烟（真跑，只读）

修改模块：`scripts/path-selfcheck-g.sh`（新增）、`scripts/path-selfcheck-g-accept.sh`（新增）、本报告。以下均为只读命令。

### 7.1 insteadOf 注入检查

```
$ git config --show-origin --get-regexp '^url\..*\.insteadof$'
file:/tmp/.gitconfig	url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof https://github.com/
file:/tmp/.gitconfig	url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof git@github.com:
file:/tmp/.gitconfig	url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof https://cnb.cool/
file:/tmp/.gitconfig	url.https://code.stickland.top/v1/cred/v1/git/git/cnb/.insteadof git@cnb.cool:
rc=0
```

### 7.2 一仓读通路（plain GitHub URL，经 rewrite）

```
$ GIT_TERMINAL_PROMPT=0 timeout 45 git ls-remote https://github.com/stickland1101/bridge.git refs/heads/main
4ec3e6c6664f16a31b03c3b2249497ad9ffeaed8	refs/heads/main
rc=0
```

### 7.3 broker healthz（不带 token）

```
$ curl -sS -o /dev/null -w 'healthz_http=%{http_code}\n' --max-time 10 https://code.stickland.top/v1/cred/healthz
healthz_http=200
rc=0
```

### 7.4 probe 骨架真跑一轮

```
$ ./scripts/path-selfcheck-g.sh
{"schema":"path-selfcheck/v1","run_id":"20261218T040548Z-d1a95a89c38f-40320","probe":"path-selfcheck-g","host":"d1a95a89c38f","ts_ms":1797566748199,"check":"spawn-evidence","status":"ok","class":"","detail":"seven-key env present; token shape ok; remaining_s=3258; dispatch_age_s=1738","keys_present":7,"token_len":47,"remaining_s":3258,"dispatch_age_s":1738}
{"schema":"path-selfcheck/v1","run_id":"20261218T040548Z-d1a95a89c38f-40320","probe":"path-selfcheck-g","host":"d1a95a89c38f","ts_ms":1797566748567,"check":"cred-issuance","status":"ok","class":"","detail":"broker healthz HTTP 200 on code.stickland.top; capability shape ok (len=47); no token sent","rc":0,"http_status":200,"token_len":47,"broker_host":"code.stickland.top"}
{"schema":"path-selfcheck/v1","run_id":"20261218T040548Z-d1a95a89c38f-40320","probe":"path-selfcheck-g","host":"d1a95a89c38f","ts_ms":1797566748579,"check":"insteadof-injection","status":"ok","class":"","detail":"github rewrites=2; broker-host rewrites=2","rc":0,"github_rewrites":2,"host_rewrites":2}
{"schema":"path-selfcheck/v1","run_id":"20261218T040548Z-d1a95a89c38f-40320","probe":"path-selfcheck-g","host":"d1a95a89c38f","ts_ms":1797566750071,"check":"repo-read","status":"ok","class":"","detail":"ls-remote stickland1101/bridge refs/heads/main -> 4ec3e6c6664f","rc":0,"repo":"stickland1101/bridge","ref":"refs/heads/main","sha12":"4ec3e6c6664f"}
{"schema":"path-selfcheck/v1","run_id":"20261218T040548Z-d1a95a89c38f-40320","probe":"path-selfcheck-g","host":"d1a95a89c38f","ts_ms":1797566750078,"check":"lease-supply","status":"warn","class":"lease_supply_empty","detail":"leases file absent (supply signal, not a credential error)"}
{"schema":"path-selfcheck/v1","run_id":"20261218T040548Z-d1a95a89c38f-40320","probe":"path-selfcheck-g","host":"d1a95a89c38f","ts_ms":1797566750087,"check":"model-path","status":"skip","class":"model_endpoint_not_configured","detail":"set PATHCHECK_MODEL_HEALTH_URL to probe a model endpoint"}
{"schema":"path-selfcheck/v1","run_id":"20261218T040548Z-d1a95a89c38f-40320","probe":"path-selfcheck-g","host":"d1a95a89c38f","ts_ms":1797566750095,"check":"verdict","status":"degraded","counts":{"ok":4,"warn":1,"fail":0,"skip":1},"duration_ms":1933}
rc=0
```

说明：`degraded` 仅因本机租约池为空（供给信号），不是凭据或通路失败。

### 7.5 分型自测

```
$ ./scripts/path-selfcheck-g.sh --self-test | tail -1
{"schema":"path-selfcheck/v1","selftest_verdict":"PASS","cases":15,"failed":0}
rc=0
```

### 7.6 语法检查

```
$ bash -n scripts/path-selfcheck-g.sh; echo rc=$?
rc=0
$ bash -n scripts/path-selfcheck-g-accept.sh; echo rc=$?
rc=0
```

## 8. 新问题

无。探针实现过程中发现并修正了自身的 TAB 解析 bug（`git config --show-origin` 的 origin/key 以 TAB 分隔），已在本分支修复并重跑通过。租约池为空是本机供给现状，按设计只报 warn。

## 9. 结算

- 只推 `fix/path-selfcheck-g-20261218`，不推 main，不删源分支，不部署不重启。
- 定时器、生产配置、真实凭据签发均未改动。
- 后续交付（验收 A6/A7）：统一 DB sink 实现、4h systemd timer。
