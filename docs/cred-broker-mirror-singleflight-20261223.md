# cred broker mirror + singleflight（broker 面流量根因第 1 处补强）

- 分支：`feat/cred-broker-mirror-singleflight-20261223`
- Marker：`CRED-MIRROR-SINGLEFLIGHT-20261223`
- 基线：`main@880dd98`
- 复用：colab-lab `cred-traffic-s2-mirror-gate-20261223`（B- 待合批）的
  freshness / 单仓隔离 / 撤销不可读 / 流量对账四门契约与 marker schema；
  该 checkpoint 未改生产代码，故本路在 bridge broker 内落地 Go 实现。

## 计划

1. `internal/credbroker/gitmirror.go`：per-repo bare mirror（五仓封闭集），
   TTL freshness、per-repo singleflight、push 失效、磁盘上限/retention、
   shadow 计量、状态可观测。
2. `GitRelay` 接线：upload-pack/info-refs 先查 mirror；filter/promisor 或
   mirror 不能满足时回源代理；receive-pack 保持上游 + ref 策略。
3. flag `CRED_MIRROR`（`off|shadow|on`，默认 off）；配置/环境双入口。
4. fail-first：同仓 10 路并发 clone 的 upstream 请求计数（改造前 N 次，
   改造后 <=2），热仓 upstream/total 降幅，push 后一致性，损坏回源，
   filter/promisor 不裸 400，flag off 不回归。
5. 冒烟：broker 真启动 + 真 git clone/fetch/push（mirror 与回源两形态）。

## 边界

- 只推本分支；不直推 `main`。
- 不读取/打印/落盘 token；mirror fetch 复用 entry 的既有凭据注入方式。
- 控制面不做五仓 clone 估体积；用本机浅克隆对象库作下界，并以上限降级兜底。
