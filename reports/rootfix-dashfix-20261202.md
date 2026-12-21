# ROOTFIX-DASHFIX：Colab 卡片 503 呈现与 relay 状态透出

日期：2026-12-02
分支：`rootfix-dashfix-20261202`（合入 `main`）
基线：`main` @ `c36dcf0`

## 现象

用户报前端 Colab 卡片恒显「画像不可用：http 503: empty body」，读成前端故障。

实证链路：dash 对每条租约的 relay 端口探 `/v1/health`；relay 在后端空载
（没有 executor 挂载）时按设计回最小 503、无 body；client 把它格式化成
`http 503: empty body`，dash 直接塞进卡片 `Err`。实际语义至少三类：

1. 租约 `starting`：executor 还没挂载（正常启动过程）；
2. 租约已回收 / 补位中：租约过期或后端正在换人；
3. 端口被别的进程占住、relay 根本绑不上（如 colab-h 的 19010 被
   nginx/Xray 占用，已人工改派 19012）——过去 relay 只写日志，
   `relay-status.json` 完全看不出来，dash 只能显示“连不上”。

## 改动

### client（`internal/client/client.go`）

- 503 空 body 映射为 `relay 503（后端空载）`，不再出现 `empty body`；
  状态码保留在 `Health.StatusCode` 供日志/上层判断。
- 新增 `Health.Failure` 失败分类：`timeout` / `refused` / `unreachable` /
  `http` / `decode`，上层不再靠匹配错误字符串区分“超时”和“端口没人听”。

### relay（`internal/relay/relay.go`）

- `listenFailure` 记下绑端口失败的错误文本；新增 `BackendStatuses()`
  输出每个后端的 `{name, addr, listen, error, failed_at, reject, reject_at}`。
- 每次 REGISTER 被拒（白名单、验签、重放、应答写失败、握手期失败）记录
  最近原因；同名后端注册成功后清掉旧记录。`LastReject()` 提供 group 级
  最近一次拒绝（握手期没有后端名）。
- 策略删除的后端同时清掉退避/失败记录，避免状态文件报一个已不存在的端口。

### relay-status 落盘（`internal/relayctl`、`cmd/bridge/relaygroups.go`）

- `GroupStatus` 增量字段：`backend_states[]`（端口级）与
  `reject/reject_name/reject_at`（group 级）。字段都是附加的，旧读取方不受影响；
  relay 进程每 5s 随现有状态刷新一起写入。

### dash（`internal/dash`）

- 卡片新增语义字段：`state`、`state_text`、`probe_err`、
  `profile_age_s`、`profile_stale`、`relay_reject`。
- `applyHealth` 失败时按租约生命周期/失败分类出人话：
  - `starting` → 执行端启动中（等待 executor 挂载 relay）
  - active + 503 → 执行端未挂载（补位中）
  - 服务器卡 + 503 → 执行端未挂载（relay 后端空载）
  - 已过期 → 租约已回收（等待补位）
  - draining → 执行端排空中（不再接新会话）
  - degraded → 执行端降级（画像暂时不可用）
  - 超时 → 探活超时（执行端无响应）；连接拒绝 → 连接被拒（端口未监听）
  - 其它 HTTP → 执行端返回 HTTP N（画像不可用）
- 画像保鲜：Collector 在内存缓存每个后端最近一次成功的 `Health`+时间
  （与 `ring/historyStore` 的趋势采样分工明确，不落盘、不进曲线）。
  探活失败时保留数值并标 `profile_stale/profile_age_s`；从未成功过才显示
  不可用。原始错误只留在详情字段。
- relay 端口绑失败 → 卡片 `state=bind_failed`，文案
  「端口被占用，relay 无法监听（127.0.0.1:19010，HH:MM:SS 起：...）」。

### 前端（`internal/dash/page.go`）

- Colab/服务器卡片的画像区统一走 `dynMetersOrNotice`：
  在线显示仪表；失败但有历史画像时继续显示仪表 +「画像为 42s 前」；
  失败且无历史时显示 `state_text`；原始 `probe_err` 折叠为详情。
- Relay 域列表展示 group 级「注册被拒」与端口级「端口被占用，relay 无法监听」。
- 主文案只来自后端字段，前端不再自己拼错误。

## 测试

```
go test ./...
```

结果：全绿（本次基线下 `TestNewRelayGroupErrors` 未复现失败）。

新增用例：

- `internal/client`：`TestHealthEmptyBody503IsReadable`、
  `TestHealthRefusedClassification`。
- `internal/relay`：`TestBackendStatusesExposeListenFailure`、
  `TestRegisterRejectRecordedInBackendStatus`。
- `internal/dash`：`TestColabProbeFailureStates`（三类状态文案）、
  `TestColabProfileFreshnessKeepsLastProfile`（画像保鲜 + 年龄）、
  `TestProbeFailureWordingTimeoutRefused`（超时/拒绝/HTTP 区分）、
  `TestColabCardRelayBindError`（bind 错误 + REGISTER 拒绝透出）。

## 三类状态文案示例

| 现场 | state | 卡片主文案 |
| --- | --- | --- |
| 租约 starting，executor 未挂载 | `starting` | 执行端启动中（等待 executor 挂载 relay） |
| active 租约，relay 空载 503 | `unmounted` | 执行端未挂载（补位中） |
| 租约过期/回收 | `recycled` | 租约已回收（等待补位） |
| 排空中 | `draining` | 执行端排空中（不再接新会话） |
| 19010 被 nginx 占用 | `bind_failed` | 端口被占用，relay 无法监听（127.0.0.1:19010，15:02:11 起：listen tcp ... address already in use） |
| 端口没人听/黑洞 | `refused` / `timeout` | 连接被拒（端口未监听） / 探活超时（执行端无响应） |

画像保鲜示例：探活失败但 42s 前成功过 → 仪表保留上次数值，附
「画像为 42s 前（探活失败，沿用上次成功数据）」。

## 影响面

- 只改 `internal/dash`、`internal/relay`、`internal/client`，以及为落实
  “relay 状态透出”必须的 `internal/relayctl` schema 增量与
  `cmd/bridge/relaygroups.go` 写盘映射。
- 未改 colab-lab，未动 sched 准入，未拉镜像、未重启容器。

ROOTFIX-DASHFIX-DONE
