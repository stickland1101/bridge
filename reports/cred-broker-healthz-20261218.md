# Cred broker healthz JSON liveness + doctor content check (2026-12-18)

- 任务：`fix/cred-broker-healthz-20261218` / Marker：`CRED-BROKER-HEALTHZ-DONE`
- 基线：`beta` @ `c46b0ce75927663b4f2e11351170de2f578a732d`
- 分支：仅推 `fix/cred-broker-healthz-20261218`；未推 `beta`/`main`，未 force，未部署生产
- Gate0：`hostname=a7b07e09727e`，`/work` 存在且目标仓 checkout 已核验；
  `/work/bridge` 未改动；隔离仓 `/work/bridge-cred-healthz-20537`，会话临时目录
  `/tmp/lane-cred-healthz-22566/`。

## 根因与路由定位

- `internal/credtools/doctor.go` 的 `brokerHealthURLs` 会先探 `base + "/healthz"`，
  再探 `base + "/v1/cred/healthz"`；`probeBroker` 原先只看 HTTP 2xx。
- `deploy/watchdog/canonical/code.stickland.top` 的 `location /` 指向 3080 的 SPA；
  当 `BRIDGE_CRED_URL` 提供的是 host 根（或任何 SPA 兜底命中 `/healthz`）时，
  裸 `/healthz` 返回 SPA HTML 200，doctor 误判 broker 健康并短路，不再探真正
  JSON 的 `/v1/cred/healthz`。
- `internal/dash` 的 SPA 兜底对后缀 `/` 返回 HTML 200，`/healthz/` 也会被当作
  页面；本次一并把 dash 的 healthz 固定为 JSON liveness。

## 修改

1. `internal/credtools/doctor.go`：`probeBroker` 读取响应体并校验 JSON 对象
   的布尔字段 `ok:true`；HTML/空体/缺 `ok`/`ok:false`/非布尔均不健康，且继续
   尝试下一个 broker 路径（裸路径 SPA 不再短路前缀路径）。
2. `internal/credbroker/server.go`：数据面与管理面共用 `handleHealthz`，统一
   `Content-Type: application/json`、`Cache-Control: no-store` 与 `{"ok":true}`。
3. `internal/dash/dash.go`：在 SPA 兜底前显式匹配 `/healthz`（含尾斜杠及挂载
   前缀），返回 JSON liveness，不再由 SPA 返回 HTML 200。
4. `deploy/watchdog/canonical/code.stickland.top`：`:80` 与 `:1443` 两个 block
   均增加 `location = /healthz`，原样反代 `127.0.0.1:18996`，不重写
   Authorization；`deploy/test_cred_ingress_config.py` 静态契约同步检查并带变异检测。
5. 回归测试：
   - `internal/credtools/credtools_test.go`：SPA HTML 200 不得判 healthy；
     裸路径 SPA 后仍能接受前缀 JSON；空体/HTML/缺 ok/ok:false/ok 非布尔均拒绝。
   - `internal/dash/healthz_test.go`：`/healthz`、`/healthz/`、`/dash/healthz`
     为 JSON，根 `/` 仍为 SPA HTML。
   - `internal/credbroker/healthz_test.go`：数据面裸/前缀与管理面 healthz 均为
     JSON，`/healthz/` 为 404 非 HTML。

## 先失败（修前原文脱敏）

- `go test ./internal/credtools -run 'TestDoctorBroker' -count=1` → `RC=1`：
  `SPA HTML 200 was graded healthy: {Name:broker OK:true ... Detail:healthz HTTP 200}`；
  `probe paths = [/healthz], want bare SPA then prefixed JSON`；
  empty/html/missing ok/ok=false/ok string 子例均被误判 healthy。
- `go test ./internal/dash -run 'TestDashHealthzIsJSONNotSPA' -count=1` → `RC=1`：
  `/healthz = HTTP 404 "404 page not found\n", want 200`（修前无显式路由，
  SPA 兜底路径 `/healthz/` 会返回 HTML 200）。
- `python3 deploy/test_cred_ingress_config.py` → `RC=1`：
  `:80 block has no /healthz broker liveness location`、
  `:1443 block has no /healthz broker liveness location`、broker location 计数不符。

## 修后测试（真跑）

```text
$ go test ./internal/credtools -run 'TestDoctorBroker' -count=1
ok  github.com/stickland1101/bridge/internal/credtools  0.041s   RC=0

$ go test ./internal/dash -run 'TestDashHealthzIsJSONNotSPA' -count=1
ok  github.com/stickland1101/bridge/internal/dash  0.013s   RC=0

$ go test ./internal/credbroker -run 'TestHealthzJSONLiveness|TestDataPlaneIngressPrefix' -count=1
ok  github.com/stickland1101/bridge/internal/credbroker  0.150s   RC=0

$ python3 deploy/test_cred_ingress_config.py
Ran 6 tests ... OK   RC=0

$ go test ./internal/credtools ./internal/dash ./internal/credbroker -count=1
ok  github.com/stickland1101/bridge/internal/credtools  11.082s
ok  github.com/stickland1101/bridge/internal/dash  12.911s
ok  github.com/stickland1101/bridge/internal/credbroker  30.352s
RC=0

$ go vet ./internal/credtools ./internal/dash ./internal/credbroker
VET_RC=0
```

## 冒烟（2026-12-18，真构建 / 真启动 / curl 原文脱敏）

在临时目录构建真实二进制并启动：
- `go build -o $SM/bin/bridge ./cmd/bridge`（rc=0）
- `go build -o $SM/bin/cred-broker ./cmd/cred-broker`（rc=0）
- 临时配置 `entries:[]`、loopback 随机端口、临时 HOME/state；broker 日志显示
  `data plane on 127.0.0.1:40625 (entries=0)` 与 `admin plane on unix:.../admin.sock (0600)`。
- dash 以临时 HOME/backends 启动，日志显示
  `bridge dash 已启动: http://127.0.0.1:55153/ ... 认证 关闭（仅回环）`。
- 全部进程测后 kill，`BROKER_STOP_RC=0`，未触碰生产配置或真实凭据。

curl 原始输出节选：

```text
BROKER_PORT=40625 DASH_PORT=55153
--- broker GET /healthz ---
HTTP/1.1 200 OK
Cache-Control: no-store
Content-Type: application/json
{"ok":true}

--- broker GET /v1/cred/healthz ---
HTTP/1.1 200 OK
Cache-Control: no-store
Content-Type: application/json
{"ok":true}

--- dash GET /healthz ---
HTTP/1.1 200 OK
Cache-Control: no-store
Content-Type: application/json; charset=utf-8
{"ok":true}

--- dash GET /healthz/ ---
HTTP/1.1 200 OK
Cache-Control: no-store
Content-Type: application/json; charset=utf-8
{"ok":true}

--- dash GET / (SPA html marker only) ---
HTTP=200 CONTENT_TYPE=text/html; charset=utf-8 BYTES=247289
<!doctype html>
```

## 复验（2026-12-18 下午，当前 beta）

本轮是同一 lane 的复验检查点，不改生产代码：代码检查点 `e30d841` 已由
`1addbad` 合入 `beta`。隔离目录 `/work/bridge-healthz-2203`（从
`fix/cred-broker-healthz-20261218` 隔离 clone），会话临时目录
`/tmp/lane-cred-broker-healthz-20261218/`。

- Gate0：`hostname=52c533a5e6d0`、`/work` 存在、`df /work` 可用 107G；
  `git config --get-regexp insteadOf` 有 github→broker rewrite，
  `credential.helper=!cred-git-helper`；基线回读
  `beta=37b364c290434238fbce668fdea54fafb5844bd0`、
  `main=b4ce14235c4ccf5d55d7bc975c3ad3aa5505afb0`；隔离 clone rc=0。
- 起点分支头：`4741bb96558cc7f2ac37be532a901eea78f23847`。

### 先失败（c46b0ce 代码 + e30d841 的断言，原文脱敏）

```text
$ go test ./internal/credtools -run 'TestDoctorBroker' -count=1   # RC=1
--- FAIL: TestDoctorBrokerRejectsSPA200
    credtools_test.go:346: SPA HTML 200 was graded healthy: {Name:broker OK:true Fatal:false Skipped:false Detail:healthz HTTP 200}
--- FAIL: TestDoctorBrokerSkipsSPAThenAcceptsJSON
    credtools_test.go:379: probe paths = [/healthz], want bare SPA then prefixed JSON
--- FAIL: TestDoctorBrokerRequiresJSONOK（empty_200/html_200/json_missing_ok/json_ok_false/json_ok_string 均报 was graded healthy）
FAIL	github.com/stickland1101/bridge/internal/credtools

$ go test ./internal/dash -run 'TestDashHealthzIsJSONNotSPA' -count=1   # RC=1
--- FAIL: TestDashHealthzIsJSONNotSPA
    healthz_test.go:19: /healthz = HTTP 404 "404 page not found\n", want 200
FAIL	github.com/stickland1101/bridge/internal/dash

$ python3 deploy/test_cred_ingress_config.py   # RC=1
- []
+ [':80 block has no /healthz broker liveness location',
+  ':1443 block has no /healthz broker liveness location',
+  'broker must appear exactly in the data-plane + healthz locations']
FAILED (failures=2)
```

### 修后（4741bb9，真跑）

```text
$ go test ./internal/credtools -run 'TestDoctorBroker' -count=1
ok  github.com/stickland1101/bridge/internal/credtools  0.016s   RC=0

$ go test ./internal/dash -run 'TestDashHealthzIsJSONNotSPA' -count=1
ok  github.com/stickland1101/bridge/internal/dash  0.012s   RC=0

$ go test ./internal/credbroker -run 'TestHealthzJSONLiveness|TestDataPlaneIngressPrefix' -count=1
ok  github.com/stickland1101/bridge/internal/credbroker  0.097s   RC=0

$ python3 deploy/test_cred_ingress_config.py
Ran 6 tests in 0.022s ... OK   RC=0

$ go test ./internal/credtools ./internal/dash ./internal/credbroker -count=1
ok  github.com/stickland1101/bridge/internal/credtools  14.596s
ok  github.com/stickland1101/bridge/internal/dash  14.433s
ok  github.com/stickland1101/bridge/internal/credbroker  41.281s
RC=0

$ go vet ./internal/credtools ./internal/dash ./internal/credbroker
VET_RC=0
```

### 冒烟（真构建 / 真启动 / 真调用，原文脱敏）

- 构建：`go build -o $SM/bin/bridge ./cmd/bridge` rc=0；
  `go build -o $SM/bin/cred-broker ./cmd/cred-broker` rc=0。
- broker：临时 `entries:[]` 配置 + 临时 HOME/state，日志
  `data plane on 127.0.0.1:49995 (entries=0)`、
  `admin plane on unix:.../admin.sock (0600)`。
- dash：临时 HOME/backends（`{"backends":[]}`），日志
  `bridge dash 已启动: http://127.0.0.1:33837/ ... 认证 关闭（仅回环）`。

```text
--- broker GET /healthz ---
HTTP/1.1 200 OK
Cache-Control: no-store
Content-Type: application/json
{"ok":true}

--- broker GET /v1/cred/healthz ---
HTTP/1.1 200 OK
Content-Type: application/json
{"ok":true}

--- broker GET /healthz/ ---
HTTP/1.1 404 Not Found
Content-Type: text/plain; charset=utf-8
404 page not found

--- dash GET /healthz | /healthz/ | /dash/healthz ---
HTTP/1.1 200 OK
Content-Type: application/json; charset=utf-8
{"ok":true}

--- dash GET /（仅 SPA 标记）---
HTTP/1.1 200 OK
Content-Type: text/html; charset=utf-8
BYTES=247289
```

```text
--- doctor 真调用（BRIDGE_CRED_URL=http://127.0.0.1:49995，临时 HOME）---
DOCTOR_RC=0  ok=True ready=True mode=bootstrap
  helpers        ok=True  helper+lease present
  gitconfig      ok=True  credential.helper = capability helper
  broker-remote  ok=True  url.<broker>/v1/git/git/github/insteadOf -> https://github.com/ present
  broker         ok=True  healthz HTTP 200 JSON ok=true

--- doctor 对真 SPA mock（所有路径 200 text/html）---
旧二进制（c46b0ce）：{'name': 'broker', 'ok': True,  'detail': 'healthz HTTP 200'}          # 误导
新二进制（4741bb9）：{'name': 'broker', 'ok': False, 'detail': 'healthz HTTP 200 body is not JSON {ok:true}'}
```

全部进程测后 kill，`STOP_RC=0`；未触碰生产配置或真实凭据。

## 推送与结算

- 代码检查点已推送：`e30d84185f3907c23825bc23182ce62bb2aa9dca`
  （`git ls-remote origin refs/heads/fix/cred-broker-healthz-20261218` 回读一致）。
- 本报告随后提交并推送同一分支；最终头以结算回执的 `ls-remote` 回读为准。
- 2026-12-18 复验报告同样只推 `fix/cred-broker-healthz-20261218`（不推 `beta`/`main`，不 force）。
- 未部署生产；canonical nginx 的 `/healthz` 路由需按既有控制面部署流程同步生效。

## 新问题

无。

CRED-BROKER-HEALTHZ-DONE
