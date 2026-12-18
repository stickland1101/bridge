# audit 真验禁假 OK（PLAN §4）— 2026-12-18

分支：`fix/audit-true-verify-20261218`
标记：`AUDIT-TRUE-VERIFY-DONE`
基线：任务书写 `b1a87c4`，实际 `origin/beta` 已前进到 `873370f`（此前 checkout 时还曾见 `8788c9d`）；本分支从 `origin/beta@873370f` 切出。
迁移说明：本 lane 中途经历两次 gateway/会话迁移，旧主机的 `/work/bridge-lane-audit-true`、`/tmp/lane-audit-true` 未提交内容无法确认保留；恢复后按磁盘零态重新 clone、重放补丁、重跑测试与冒烟。下文所有证据均来自本次迁移后的运行，不复用旧结果。此前已合入 beta 的 `internal/credtools/shimverify.go`、`server.credToolReady` 内容校验继续复用，未重复实现第二套校验器。

## 修复集（≤5 组，最小改动，单机制复用 shimverify）

1. **doctor 判 gitconfig 可读性而非「未设置」**：`internal/credtools/doctor.go` `gitConfigValue` 改为同时捕获 stdout/stderr；`git config --global --get-all` 退出码 1 **仅当 stderr 为空**才算未设置；stderr 非空（如 `~/.gitconfig` 是目录/不可读）返回错误，外部工具 stderr 扁平化为单行并 240 字符截断、经 `RedactKeyish` 脱敏。
2. **doctor broker 探活读内容**：`probeBroker` 不再 2xx 即 OK；要求响应体为 JSON 且显式 `ok:true`，并回报 `data_source`。空 body / 非 JSON / 缺 `ok` / `ok:false` 均 FAIL（`healthz HTTP ... body ...`），能力要求模式下为 fatal。
3. **doctor checkout `.git/HEAD` 真验**：新增 `checkout` 检查（`-checkout DIR` / cwd 自动探测），读取 `.git`、`.git/HEAD`，并以 `git rev-parse --verify HEAD^{commit}` 验证 HEAD 可解析到提交；空仓、缺 `.git`、HEAD 不可读均 FAIL；非 git cwd 且未显式传 `-checkout` 时跳过，不伪造 OK。
4. **doctor capability scope 真验 + 报告来源/新鲜度**：新增 `capability-scope` 检查，带 `Authorization: Bearer` 调 `/v1/capability/self`，要求 200、JSON、`id`/`repo` 非空、`status=="active"`、`grants` 非空、`id` 与 `BRIDGE_CRED_ID` 一致；报告只输出经 `RedactKeyish` 的 id/repo/grant 数，不回显 token。`DoctorReport` 增加 `data_source:"live_probe"`、`checked_at`、`checked_at_ms`、`fresh_for_s:30`。无 URL 时能力要求模式明确报 `no BRIDGE_CRED_URL; cannot verify capability scope`。
5. **health 字段标来源/新鲜度并禁假 OK**：
   - `internal/server/server.go` `/v1/health`：`cred_helper`/`cred_lease` 复用 `credtools.ReadAndVerifyCredentialTool` 读 shim 内容；新增 `cred_status`（`ok` / `missing_or_stale`）、`cred_detail`、`cred_data_source:"read_file+stat"`、`cred_checked_at`/`cred_checked_at_ms`/`cred_age_s`，顶层 `data_source:"live_probe"`、`checked_at`/`checked_at_ms`/`age_s`/`fresh_for_s:30`。已部署执行端（有 `BridgeVersion` 或 `CredGate`）凭证面缺失/过期时 `ok:false`；旧测试/遗留构造（无版本、无 CredGate）保留 liveness 语义。
   - `internal/credbroker/server.go`：data/admin `/healthz` 输出自描述 liveness（`ok:true`、`check:"liveness"`、`data_source:"broker_process"`、`checked_at`/`checked_at_ms`/`age_s`/`fresh_for_s:5`、`entries:"not-probed"`、`Cache-Control: no-store`），保持原 `"ok":true` 子串契约且仍不探测/泄露条目。
   - `internal/client/client.go` `Health` 增加对应 provenance / `cred_status` / `cred_detail` / `cred_data_source` / freshness 字段。
   - `cmd/acp-remote/cred_dispatch.go` `checkLaneCredPlane` 在非空且非 `ok` 的 `cred_status` 时拒绝 lane：`lane bridge_version %q credential plane %s (run \`bridge cred install\` on the lane)`。

## 验收对照（FAIL_TO_PASS / PASS_TO_PASS）

新增回归测试：`internal/credtools/audit_true_verify_test.go`（`TestDoctorBrokerBodyContentVerification`、`TestDoctorCapabilityScopeContentVerification`、`TestDoctorCheckoutHeadContentVerification`、`TestDoctorUnreadableGitconfigAndNoEnvFailClosed`、`TestGitConfigValueUnreadableWarningFails`），并更新 `internal/credtools/credtools_test.go`、`internal/server/health_cred_verify_test.go`、`internal/credbroker/ingress_test.go`、`cmd/acp-remote/cred_lane_env_test.go`。生产形态 fixture 覆盖：无 gitconfig（nohome）、gitconfig 不可读/为目录（badhome）、无 env、空仓、旧二进制（beta 基线）。

**FAIL_TO_PASS 实测（同一 fixture，beta 基线 vs 本分支）**：
- 空仓 cwd：基线 `bridge-beta cred doctor -json -no-broker` **RC:0, ok=True ready=True**（无 `checkout` 检查，列表 `['env','helpers','gitconfig','broker-remote','staged-pat','static-token-env','version','broker']`）；本分支同 cwd **RC:1, ok=False ready=False**，`checkout ok=False fatal=True detail="checkout HEAD has no commit (empty repo or invalid ref): fatal: Needed a single revision"`。
- 不可读 gitconfig（`~/.gitconfig` 为目录）：基线 **RC:0, ok=True ready=False mode=bootstrap**，`gitconfig ok=False detail="credential.helper unset (want !cred-git-helper)"`（把不可读误判为未设置）；本分支 **RC:1, ok=False ready=False**，`gitconfig ok=False detail="git config unreadable: warning: unable to access '/tmp/lane-audit-true/badhome/.gitconfig': Is a directory; …"`（单行、截断、去掉重复前缀）。
- 无 env + require-capability：本分支 `env` 0/7 缺失、`helpers` 缺、`gitconfig` 不可读、`broker-remote` 报 `no BRIDGE_CRED_URL; cannot verify capability scope`，RC:1。
- broker 200 空 body（旧 fixture 形状）：新测试断言 `broker ok=False detail="healthz HTTP 200 body unreadable JSON"` 且 `ok:false`，不再假 OK。

**PASS_TO_PASS**：`go test ./internal/credtools ./internal/server ./internal/credbroker ./internal/client ./internal/credgate ./cmd/acp-remote -count=1 -timeout 300s` 全绿（credtools/server/credbroker/client/credgate/acp-remote 均 ok）。spawn/lane_notify、四仓读取、insteadOf 自动注入、clone+push 路径未改动；`internal/sched/checkout.go ConfirmedDamageReason()`、`credbroker.DataHandler` 鉴权边界、`/v1/health` 免签不输出 token/主机画像前提均未破坏。

## 冒烟

所有冒烟均在 `env -i` 清洗环境下运行，产物在 `/tmp/lane-audit-true/smoke/`；未记录任何真实凭据值（仅 dummy 形状 token / 布尔 / 状态码 / 路径 / 时间戳）。

- **internal/credtools（doctor CLI 真跑）**：
  - `env -i PATH=$S/shims:/usr/bin:/bin HOME=$S/healthyhome BRIDGE_CRED_URL=https://code.stickland.top/v1/cred … $S/bin/bridge cred doctor -json -no-broker -checkout /work/bridge-lane-audit-true` → **RC:0**，`ok=True ready=True data_source="live_probe" fresh_for_s=30`；checks：`env 7/7 keys`、`helpers helper+lease present`、`gitconfig credential.helper = capability helper`、`broker-remote url.<broker>/v1/git/git/github/insteadOf -> https://github.com/ present`、`checkout checkout HEAD resolves to a commit`、`capability-scope skipped: -no-broker`。
  - 空仓：同命令 `-checkout $S/empty-repo` → **RC:1**，`checkout FAIL detail="checkout HEAD has no commit (empty repo or invalid ref): fatal: Needed a single revision"`。
  - 不可读 gitconfig：`HOME=$S/badhome` + `-capability-only -no-broker -checkout <repo>` → **RC:1**，`gitconfig FAIL fatal detail="git config unreadable: warning: unable to access '…/.gitconfig': Is a directory; …"`。
  - 无 gitconfig/无 env：`HOME=$S/nohome` + `-capability-only -require-capability` → **RC:1**，`env 0/7 keys missing=…`、`gitconfig credential.helper unset (want !cred-git-helper)`、`broker-remote no BRIDGE_CRED_URL; cannot verify capability scope`。
  - install 夹具：`env -i HOME=$S/healthyhome BRIDGE_CRED_URL=… $S/bin/bridge cred install -dir $S/shims` → **RC:0**，生成 `cred-git-helper`/`cred-lease` 及 gitconfig helper+insteadOf。
- **internal/server + internal/client（真实 HTTP 请求）**：临时 harness `server.New(Config{Name:"smoke",MaxJobs:1,BridgeVersion:"smoke-v"})` 起 `httptest` 真实 HTTP，`PATH` 分别指向 stale/valid shims；`GET /v1/health` 与 `client.New(...).Health(ctx)` 均实测：
  - stale shims → HTTP 200 `ok=false cred_status=missing_or_stale cred_detail=missing_or_stale: cred-git-helper,cred-lease cred_data_source=read_file+stat cred_helper=false cred_lease=false data_source=live_probe fresh_for_s=30`；`client.Health OK=false CredStatus="missing_or_stale" DataSource="live_probe"`。
  - valid shims → HTTP 200 `ok=true cred_status=ok cred_detail=live shim content verified cred_helper=true cred_lease=true data_source=live_probe fresh_for_s=30`；`client.Health OK=true CredStatus="ok" CredDataSource="read_file+stat"`。
  - harness 运行后已删除，不留在提交树中。
- **internal/credbroker（真实 cred-broker 进程）**：以 `{"data_addr":"127.0.0.1:18997","admin_socket":"…/admin.sock","state_dir":"…/brokerstate","entries":[]}` 启动 `cred-broker`，`env -i HOME=$S/brokerhome BRIDGE_CRED_AUDIT_JSONL=off`：
  - `GET /healthz` → **200**，body `{"age_s":0,"check":"liveness","checked_at":…,"checked_at_ms":…,"data_source":"broker_process","entries":"not-probed","fresh_for_s":5,"ok":true}`；`/v1/cred/healthz` 同 200。
  - `GET /v1/capability/self` 无 token → **401**，body `{"code":"token-missing","entry":"","hint":"no capability token presented","op":"self","scope":""}`。
- **cmd/acp-remote**：`$S/bin/acp-remote -h` → **RC:0**（启动/参数路径真实执行）；改动的 `checkLaneCredPlane` 仅运行在 dispatch 循环内、无法独立二进制直调，替代证据为 `go test ./cmd/acp-remote -run TestLaneGateMatrix -count=1` 全绿（含新增 `stale credential plane status` case），以及整包 `go test ./cmd/acp-remote` 通过。
- **beta 基线旧二进制**：构建自 `origin/beta@873370f` 的 `bridge-beta` 在空仓/不可读 gitconfig fixture 上复现上述假 OK，作为 FAIL_TO_PASS 原文记录。

## 新问题

1. **基线漂移**：任务书写基线 `b1a87c4`，实际 `origin/beta` 在两次迁移期间从 `8788c9d` 前进到 `873370f`（含多条 20261218 合并）；本轮从 `873370f` 重放并重验，无冲突。
2. **会话迁移丢失隔离目录**：两次 gateway 错误后本轮隔离 checkout `/work/bridge-lane-audit-true` 与 `/tmp/lane-audit-true` 均不存在，旧主机未提交内容不可确认；已向用户报告并按零态重放，未把旧结果冒充新证据。
3. **broker `/healthz` 仍是纯 liveness**：按原契约不探测 entries（显式 `entries:"not-probed"`），因此它只能证明 broker 进程可答，不能单独证明 entry 可签发；capability/entry 真验由 doctor `capability-scope` 与 `/v1/capability/self` 承担。
