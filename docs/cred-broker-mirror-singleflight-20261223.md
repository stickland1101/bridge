# cred broker mirror + singleflight（broker 面流量根因第 1 处补强）

- 分支：`feat/cred-broker-mirror-singleflight-20261223`
- Marker：`CRED-MIRROR-SINGLEFLIGHT-20261223`
- 基线：`main@880dd98`
- 复用：colab-lab `cred-traffic-s2-mirror-gate-20261223`（B- 待合批）的
  freshness / 单仓隔离 / 撤销不可读 / 流量对账四门契约与 marker schema；
  该 checkpoint 未改生产代码，故本路在 bridge broker 内落地 Go 实现。

## 实现

1. `internal/credbroker/gitmirror.go`：per-repo bare mirror（五仓封闭集
   bridge/colab-lab/okx/newapi/one-agent，按 repo basename 匹配，entry 无关）。
   - `TTL`（默认 5m）内直接服务；过期/缺失时 per-repo singleflight：
     首个请求成为 leader 拉取，其余等待同一结果；等待者
     `upstream_bytes` 记 0（不重复归因一次拉取的字节）。
   - 拉取 = `git fetch --prune --no-tags --no-write-fetch-head upstream
     +refs/heads/*:refs/heads/* +refs/tags/*:refs/tags/*`，只读 upstream，
     mirror 不接收 push。
   - 磁盘门：mirror 根目录总量上限（默认 4 GiB）+ retention（默认 7d，
     按目录 mtime 清理）+ 超限告警日志；超限时该仓请求降级直代理，不爆盘。
   - 状态：`MirrorStatus()` 暴露 each repo 的 last fetch/stale/error/bytes。
2. `GitRelay` 接线：`upload-pack`/`info-refs` 先查 mirror；info/refs 用
   `git upload-pack --advertise-refs`（v0 加 service 前导，v2 原样）；
   upload-pack 先缓冲首块，子进程失败可无痕回源。filter/promisor 或
   mirror 不能满足的 want（`WantsMissing`）回源代理，不返回裸 400。
3. `receive-pack` 不变：仍走上游 + ref 策略。转发前把 mirror 标 stale（并发
   clone 不会继续拿旧头），收到成功回执后再标一次并后台 write-through；
   失败保持 stale 下次回源，push 回执从不等 mirror。
4. flag `CRED_MIRROR=off|shadow|on`（默认 off，`0/false/observe/1/true`
   归一化）；`cmd/cred-broker` 读取，配置 `mirror` 为启动默认值。
   shadow 只刷新与计量（`would_save_bytes`），仍代理上游。

## 五仓 mirror 体积预估

- GitHub API `GET https://api.github.com/repos/stickland1101/<repo>` 对五仓
  均返回 `Not Found`（未认证/私有）→ **size = UNKNOWN**，无法据此估算。
- 本机 bridge 浅克隆对象库约 34 MiB，只能作为下界，不代表五仓全量。
- 因此采用策略默认值兜底：`mirror_max_bytes=4 GiB`、`mirror_retention=7d`，
  超限自动降级直代理；实际值由 dash 观测后调整。**未做控制面五仓 clone。**

## Shadow 出口

- 观察至 **2026-12-30**。出口条件：shadow 对账中热仓
  `would_save_bytes / 下行总量 ≥ 80%`、`upstream_bytes / 下行总量 ≤ 20%`、
  无 502/裸 400 回归、无 mirror 导致的 push 失败；满足后把
  `CRED_MIRROR` 切到 `on`。未满足则保持 shadow 并在该日期重新评估。

## Fail-first 验收（`go test ./internal/credbroker/ -run TestE2EMirror -count=1 -v`）

| 门 | 结果 |
|---|---|
| 10 路并发同仓 clone，上游 fetch 次数 | 改造前 **control=10**；改造后 **mirror=1**（≤2） |
| 热仓 upstream_bytes/总下行 | **198 / 5405 = 3.7%**（≥80% 降幅） |
| push 后立即 ls-remote / clone | 均为新头（stale 等待 refresh，非旧头） |
| mirror 损坏（objects 删）/ 目录缺失 | clone 成功，回源代理，无 502 |
| `--filter=blob:none` + 懒 blob | 成功，无裸 400 |
| shadow 计量 | 记录 `mirror=shadow_hit` 与 `would_save_bytes>0` |
| flag off | 不挂 mirror，既有代理路径不变 |
| 整包回归 | `go test ./internal/credbroker/ -count=1` → ok（83.7s） |
| build/vet | `go build ./...` rc=0；`go vet ./...` rc=0 |

单元门另含：singleflight 折叠（10 goroutine → 1 次 fetch）、TTL 过期重取、
磁盘超限降级、sanitized repo 目录、失败共享后可重试。

## 冒烟（broker 真启动 + 真 git）

```
build rc=0
broker start rc=0 (mirror on)
capability issue rc=0
rc=0 cmd=git -c http.extraHeader=Authorization: Bearer <capability> clone -q http://127.0.0.1:29196/v1/git/git%2Ftest/owner/demo.git .../clone1
rc=0 cmd=git rev-parse --verify HEAD
rc=0 cmd=git -c http.extraHeader=Authorization: Bearer <capability> fetch -q origin feature
rc=0 cmd=git rev-parse --verify origin/feature
rc=0 cmd=git checkout -q -b fix/smoke
rc=0 cmd=git -c http.extraHeader=Authorization: Bearer <capability> push -q origin HEAD:refs/heads/fix/smoke
post-push ls-remote rc=0 head=f8c00c99...
post-push clone sees head rc=0
audit mirror=hit rows: 10
      9 mirror=hit cache_hit=true upstream_bytes=0
      1 mirror=hit cache_hit=true upstream_bytes=187
broker restart rc=0 (mirror off)
rc=0 cmd=git -c http.extraHeader=Authorization: Bearer <capability> clone -q http://127.0.0.1:29196/v1/git/git%2Ftest/owner/demo.git .../clone3
rc=0 cmd=git rev-parse --verify HEAD
mirror rows after off clone (cumulative): 10
188K    mirror/
SMOKE_DONE
```

冒烟脚本：`/tmp/cred-mirror-smoke.sh` + 本地 `git http-backend` CGI 上游；
mirror on/off 两形态都跑通，capability 已脱敏。

## 新问题 / 边界

1. TTL 窗口内非 push 的上游变化最多旧 TTL（默认 5m）；push 会立即失效。
2. `setHEAD` 每次 mirror 创建多做一次 `git ls-remote --symref`（一个
   ls-refs POST，不是 fetch）；可后续持久化 advertisement 的 HEAD 省掉。
3. objects 被删但 refs 完好时，advertise 仍成功，POST 由 `WantsMissing`
   回源；mirror 要等 TTL/目录缺失才自愈，未做 fsck 级修复。
4. mirror 按仓拉全部 heads+tags，超大仓可能触上限；降级直代理是兜底，
   上限值需 dash 观测后调整。
5. 本环境全局 `insteadOf` 把 github.com 重写到 broker；隔离 clone 因此走
   broker 取源。生产不使用该重写作为 fetch 源（按任务约束）。
