# 分发端安全加固 lane（bridge + colab 部署配置）— 2026-12-02 重派版

> 状态：#1/#2/#4/#5 完成并已提交分支；#3 核实完成（宿主单行改动待控制面执行）；#6 待控制面逐字节同步。控制面 MCP `codeg-mcp` 执行期间持续断连，故 #3 宿主改动、#6 仓库同步、backends.json 数据写入暂 BLOCKED，详见文末"阻断"。

背景：2026-12-02 主代理已完成主机层加固；首派 lane（conv 2148）死于模型网关重试耗尽、无产出，本次为重派。本 lane 只在代码 + compose 层面加固，合入 main 并推远端；部署由 rootfix 监督轮在 L5R5 序列统一执行。

分支：`sec-hardening-20261202`

## 进度

- [x] 1. 删除 SSH 反向隧道 tunnel 服务
- [x] 2. compose.control.yml .ssh 挂载只读化
- [~] 3. colab 容器 .ssh 挂载核实（核实结论：不使用 → 删除；宿主单行改动待控制面）
- [x] 4. local 后端 allowed_roots 白名单收紧
- [x] 5. relay 注册绑定租约
- [~] 6. config-guard 仓库同步（方案就绪；逐字节同步待控制面 MCP 恢复）

---

## 1. 删除 SSH 反向隧道 tunnel 服务

**改动文件**：`deploy/docker/compose.control.yml`

- 整段删除 `tunnel` service（原 autossh `-R` 到 `root@8.219.203.228` 的 18991/18996 反向转发，含其 healthcheck）。
- 删除 `path-mirror` 的 `depends_on: tunnel`。
- 更新文件头注释：说明 tunnel 于 2026-12-02 因执行端下线而删除。

**验证证据**：
- `python3 yaml.safe_load` 解析通过。
- 结构校验：`services` 现为 `[a2a-server, dash, dash-tasks, mcp-bridge, mcp-relay, path-mirror, relay, transcript-sync, ui-proxy]`，无 `tunnel`；无任何 service 的 `depends_on` 指向 `tunnel` → PASS。
- 全文件 grep `tunnel` 仅剩：头注释（描述删除）与 `mcp-bridge` 的 “Cloudflare tunnel” 转发注释（与服务名无关），无残留引用。
- 说明：执行端无 docker CLI，无法跑 `docker compose config`；以上 YAML 解析 + 结构断言为等价验证。合并后由监督轮在具备 docker 的宿主执行 `docker compose -f deploy/docker/compose.control.yml config` 复核。

---

## 2. compose.control.yml .ssh 挂载只读化

**改动文件**：`deploy/docker/compose.control.yml`

- `transcript-sync` 与 `path-mirror` 的 `/home/collin/.ssh:/home/bridge/.ssh:rw` → `:ro`。
- 两者各新增单文件挂载：`/home/collin/.ssh/known_hosts:/home/bridge/.ssh/known_hosts:rw`（Docker 更具体路径挂载覆盖目录挂载，故 known_hosts 可写、其余只读）。

**脚本 ssh 用法核实**：
- `deploy/claude-transcript-sync.py`：`SSH_BASE` 用 `StrictHostKeyChecking=accept-new`，未指定 `UserKnownHostsFile`（默认 `$HOME/.ssh/known_hosts`，即 rw 单文件）；ControlPath 为 `/tmp/claude-transcript-sync-%r@%h:%p`（tmpfs，可写）。除 known_hosts 外无其他 .ssh 写行为 → **无需改脚本**。
- `deploy/docker/entrypoint-path-mirror.sh`：`ensure_known_hosts` 只写 `$HOME/.ssh/known_hosts`（`touch` + `chmod` + `cat >>`，均在 rw 单文件上原地进行）；`ssh -o UserKnownHostsFile=$KNOWN_HOSTS` 读同一文件。已 pin 时该函数提前返回 no-op。除 known_hosts 外无其他 .ssh 写行为 → **无需改脚本**。

**inode 问题验证（关键）**：用本机 OpenSSH 9.6 实测 accept-new 写 known_hosts 的方式——
预置 `/tmp/kh_test`（inode=5021432），`ssh -o StrictHostKeyChecking=accept-new -o UserKnownHostsFile=/tmp/kh_test git@github.com` 后：inode 仍为 5021432（未变）、links=1、内容为原地追加。**证明 ssh 客户端以 O_APPEND 原地追加更新 known_hosts，不做 rename**。因此单文件 rw bind mount 的 inode 不会失联，选定**单文件方案**（未采用独立的 known_hosts 目录方案）。

**验证证据**：
- `python3 yaml.safe_load` 解析通过。
- 结构断言：transcript-sync / path-mirror 的 `.ssh` 目录挂载均为 `:ro`，known_hosts 均为 `:rw` → PASS；全文件已无 `:rw` 的 `.ssh` 目录挂载。

**部署前提（监督轮执行时确认）**：docker 宿主 `/home/collin/.ssh/known_hosts` 必须是**已存在的普通文件**（否则 Docker 会按目录创建导致挂载异常）。宿主 known_hosts 早已 pin 住执行端 key，正常为 no-op。

**遗留风险**：若将来某组件在宿主侧以外的方式（如编辑器原子替换）重写 known_hosts 会换 inode，使容器内单文件挂载指向旧 inode——当前容器内唯一写入方是我们自己的 ssh/ensure_known_hosts（append），无此风险。

---

## 4. local 后端 allowed_roots 收紧

**allowed_roots 的生成源**（核实结论）：
- 数据结构：`internal/router/router.go` 的 `Config.AllowedRoots map[string][]string`，JSON 键 `allowed_roots`（后端名 -> 该后端允许的 cwd/adapter 前缀）。未配置（null / 无键）时 fail-open，不做检查。
- 两个写回路径**都会保留**该字段：
  - dash `saveBackends`（`internal/dash/settings.go`）：把整个文件反序列化进 `router.Config`（`disk`），改 `Backends`/`MaxLoadPerCPU` 后整体 `MarshalIndent` 写回，`AllowedRoots` 是结构体字段，原样保留。
  - `executor apply`（`internal/executor/apply.go`）：以 `map[string]any` 读写 backends.json，未知/其它顶层键（含 `allowed_roots`）原样保留。
- 真正的"本地引擎文件操作不限制"根因：本地执行走 `cmd/bridge/exec.go` 的 `runLocalExec`，直接 `cmd.Dir = cwd` 且无任何 roots 校验（远端后端由执行端 `serve -roots` + resolvePath 兜底，本地没有任何兜底）。

**改动文件**：
- `internal/router/router.go`：新增 `(*Router).CwdFits(b, cwd) bool`，复用与 `AdapterFits` 同一套 `resolveExistingPath` + `pathWithin` 前缀语义（未配置 roots fail-open）。
- `cmd/bridge/exec.go`：本地分支在执行前调用 `s.rt.CwdFits(b, s.localCwd)`，白名单外打印拒绝原因、记结束态任务并以退出码 1 拒绝；白名单内/未配置照旧执行。远程后端分支不变。
- `internal/router/cwd_test.go`（新增）：`TestCwdFitsLocalBackend`（白名单内放行/外拒绝/空 cwd fail-open/远端未配置 fail-open）、`TestCwdFitsProductionWhitelist`（用线上 7 条白名单字面值验证，含 `/home/collin/bridgex` 字符串前缀陷阱拒绝）。
- `internal/dash/settings_test.go`：新增 `TestSettingsSaveBackendsPreservesAllowedRoots`，证明保存 backends 后 `allowed_roots` 未被清掉且热重载后仍在。

**线上 backends.json 目标值（本地后端白名单）**：
```json
"allowed_roots": {
  "local": [
    "/home/collin/bridge",
    "/home/collin/colab-lab",
    "/home/collin/newapi",
    "/home/collin/okx",
    "/home/collin/one-agent",
    "/home/collin/management",
    "/tmp"
  ]
}
```
（colab/agent 两个远端后端的 roots 不动，保持原状；未配置则继续 fail-open 由执行端 serve -roots 兜底。）

**验证证据**：
- `gofmt -l` 对改动文件无输出（干净）；`go vet ./internal/router/ ./internal/dash/ ./cmd/bridge/` 通过。
- `go test ./internal/router/ -run CwdFits -v`：两个用例 PASS。
- `go test ./internal/dash/ -run SaveBackends -v`：`PreservesAllowedRoots` 与既有 `KeepsTokenAndReloads` 均 PASS。
- `go test ./cmd/bridge/ ./internal/router/ ./internal/dash/`：全部 ok（25.1s / 7.7s / 6.8s）。

**部署说明**：线上 `~/.config/bridge/backends.json` 需按上面目标值写入 `allowed_roots.local`（data 改动，非重启；`bridge exec` 每次新建 Router 读文件，即时生效；dash 长驻 Router 走 Reload 生效）。由监督轮在部署窗口统一写入并备份，见文末部署清单。

---

## 5. relay 注册绑定租约

**现状核实**：注册协议 `registerMsg{Name, TS, Nonce, Sig, Mux}` 只有共享 token 的 HMAC 验签（`auth.Sign/Verify`），**无租约标识字段**。colab 组与 agent 组共用同一套 token 校验，无法区分"某 backend 名的注册是否对应一条真实在跑的 colab 租约"。租约文件 `colab-lease.json` 由 `internal/sched` 维护（`ColabLease{Backend, Account, ID, Status, Role, Relay, ExpiresAt}`，`ID` 即 lease_id）。

**最小协议扩展**（不破坏旧兼容）：在 `registerMsg` 增加可选字段 `Lease string`（JSON `lease,omitempty`）。签名 `auth.Sign/Verify` 的入参**不变**（lease 不进 HMAC），故旧 relay 收到新执行端带 lease 的注册会忽略该字段照常工作；反向兼容窗口内新旧互通。

**执行端（本仓库）改动**：
- `internal/relay/dial.go`：`Dial` 改为 `DialWithLease(..., lease="")` 的薄封装，新增 `DialWithLease` 把 lease 填入 `registerMsg.Lease`；lease 为空时与旧行为完全一致。
- `cmd/bridge/serve.go`：新增 `-lease-id`（env `BRIDGE_LEASE_ID`，**缺省回落到 `BRIDGE_RUNTIME_ID`**）。回落是关键：colab bootstrap 早已设置 `BRIDGE_RUNTIME_ID = lease_id`（见下），因此**无需改 colab-lab** 即可带上租约标识；agent 执行端两变量都不设 → lease 空 → 不触发租约校验。
- `cmd/bridge/relaygroups.go`：按策略 `IsColab()` 决定 `GroupKind`，并透传 `LeaseFile`、`RequireLease=IsColab()`、`LeaseGrace=(env BRIDGE_RELAY_LEASE_GRACE==1)` 进 `relay.Config`。

**relay 侧校验**（`internal/relay/relay.go`）：
- `Config` 新增 `GroupKind / LeaseFile / RequireLease / LeaseGrace`。
- `handleRegister` 在既有 replay 防护之后、签发 OK 之前：`RequireLease` 为真时调 `verifyLease(name, lease)`，返回拒绝原因就 `noteReject` + 记日志 + 关连接。
- `verifyLease`：lease 为空 → grace 模式下放行并告警、否则"缺少 lease 标识"；无现役租约→"无活跃租约"；有活跃租约但 backend/ID 不匹配→"lease 标识与活跃租约不符"。`leaseActive` 接受 `Status` 为空/`active`/`running` 且未过期（与 sched 的 HOLDING/active 语义对齐）。
- agent 组（18880，执行端本应已下线）：仅验 token，但注册成功打 `WARN REGISTER agent 组注册成功 ...`，便于发现误配/伪造。

**colab-lab bootstrap 注入点**（**无需改动**，说明如下）：`harness/colab_templates.py:start_bridge` 已设置 `env["BRIDGE_RUNTIME_ID"] = str(RUNTIME_ID or "")`，而 `executor_lease.py:build_bootstrap` 传入 `RUNTIME_ID = lease_id`（`executor_lease.py:582`）。本仓库 serve 的回落在新执行端二进制生效后，即自动把 lease_id 带到注册里。若未来希望显式解耦，可在 `colab_templates.py:start_bridge` 追加一行 `env["BRIDGE_LEASE_ID"] = str(RUNTIME_ID or "")`（colab-lab 非 git，随其自身发布流程处理，不在本仓库提交范围）。

**测试**（`internal/relay/relay_lease_test.go`，全部 PASS）：
- `TestRegisterLeaseAcceptsActiveLease`：有效活跃租约放行。
- `TestRegisterLeaseRejectsMissingLease`：无 lease 被拒。
- `TestRegisterLeaseRejectsMismatch`：ID 不匹配被拒。
- `TestRegisterLeaseRejectsNoActiveLease`：无活跃租约被拒。
- `TestRegisterLeaseRejectsExpired`：过期租约被拒。
- `TestRegisterLeaseGrace`：`LeaseGrace` 下缺省放行。
- `TestRegisterAgentGroupWarns`：agent 组注册成功后打 WARN。
- 另：`go build ./...` rc=0；`go vet ./internal/relay/ ./cmd/bridge/` 通过；`go test ./internal/relay/`、`go test ./cmd/bridge/` 均 ok。

**向后兼容 / 部署顺序（关键）**：
- **旧 relay + 新执行端**：旧 relay 忽略 `lease` 字段，照常接受 → 安全。
- **新 relay（colab 组 RequireLease）+ 旧执行端**：旧执行端不带 lease → 被拒。因此上线顺序必须是**先部署执行端（colab 镜像/二进制，携带 lease），再滚动 relay**；否则 colab 组会在 relay 先升级时短暂拒绝注册。
- 逃生口：relay 进程设 `BRIDGE_RELAY_LEASE_GRACE=1` 可临时放过"无活跃租约"的注册（仍记日志），用于执行端尚未就绪的过渡窗口；确认执行端全量带 lease 后应关闭。
- agent 组不受 RequireLease 影响，仅有 WARN 告警，无兼容风险。

---

## 3. colab 容器 .ssh 挂载核实（`~/colab/docker-compose.yml`，非 git）

**核实方法**：读控制面宿主 `~/colab/docker-compose.yml`（第 16 行 `/home/collin/.ssh:/home/colab/.ssh`），并在整个 colab-lab harness 中 grep `/home/colab`、`/home/hatch`、`.ssh`、`ssh` 的引用。

**核实结论：colab 容器运行期不使用 `/home/collin/.ssh`（容器内 `/home/colab/.ssh`），应整行删除（不改成 ro 无意义）。**
- 执行端注册走 `bridge serve -connect` 的 WSS 反向连接，不依赖 ssh：`harness/executor_lease.py:402` 明确注释"不再 ssh 到执行端：那台机器已下线"。
- harness 全部在 `$HOME`（控制面 collin）下运行；grep 无任何 `/home/colab/.ssh` 引用。
- 唯一 ssh 使用方 `harness/colab_412_watch.py` 用的是 `/home/hatch/.ssh`（另一套 HOME，与控制面 `~/.ssh` 无关，且是 host 侧工具向外 ssh），不属于被删除的挂载。

**宿主改动**：删除 `~/colab/docker-compose.yml` 第 16 行 `/home/collin/.ssh:/home/colab/.ssh`。
**生效方式**：colab 容器需 `docker compose up -d` 触发 recreate 才生效；本轮**不重启**，由监督轮在部署窗口执行（见文末部署清单）。**注意**：该文件在控制面宿主、不在 git，故本仓库不含此改动，仅在此登记。

---

## 6. config-guard 仓库同步（2026-12-02 配置漂移事件）

**背景**：2026-12-02 主代理直接在宿主更新了两个文件——
- `/usr/local/bin/config-guard`（即 `deploy/watchdog/config-guard.sh` 的部署副本）
- `/opt/canonical/code.stickland.top`（黄金 nginx 副本）

**改动内容（宿主为准）**：
- nginx code vhost 的 443 入口由 `listen 443 ssl;` 改为 `listen 127.0.0.1:1443 ssl proxy_protocol;`（443 由 stream 层持有，http 层只能监听 1443 并解 proxy_protocol）。
- config-guard 的校验串由 `listen 443 ssl` 改为 `listen 127.0.0.1:1443 ssl proxy_protocol`。

**仓库同步要求**：把 `deploy/watchdog/canonical/code.stickland.top` 与 `deploy/watchdog/config-guard.sh` 同步为**与宿主逐字节一致**（含注释）。**http 层严禁 `listen 443 ssl`**（stream 占用 443），canonical 必须保留这条告警注释。

**三方一致性检查方法**（写入文档备查）：
1. 仓库黄金副本：`bridge/deploy/watchdog/canonical/code.stickland.top`
2. 宿主黄金副本：`/opt/canonical/code.stickland.top`
3. 宿主生效配置：`/etc/nginx/sites-available/code.stickland.top`
- 校验：`cmp -s deploy/watchdog/canonical/code.stickland.top /opt/canonical/code.stickland.top && cmp -s /opt/canonical/code.stickland.top /etc/nginx/sites-available/code.stickland.top`；三者一致才无漂移。config-guard.sh 同理比对仓库版与 `/usr/local/bin/config-guard`。
- config-guard 运行时逻辑：校验 `/etc/nginx/sites-available/code.stickland.top` 含 `listen 127.0.0.1:1443 ssl proxy_protocol` 与 `/v1/tunnel/register`，缺失则从 `/opt/canonical` 恢复并 `nginx -t` 后 reload。

> **状态**：宿主改动已完成（主代理）；仓库侧逐字节同步待控制面恢复后执行（见文末"阻断"），本项尚未落库。

---

## 部署清单（监督轮 L5R5；本 lane 不部署、不重启）

镜像由 GitHub Actions 从 main 构建，本机不打包。**顺序关键：先执行端后 relay**，避免 relay 先上导致 colab 组在租约校验窗口拒绝注册。

1. **构建**：GH Actions 从 main 构建 bridge（control/relay）镜像 + colab 执行端镜像。
2. **colab 执行端先上**：拉取重建 colab 容器（新二进制；`BRIDGE_RUNTIME_ID` 已=lease_id，注册自动带 lease）。同一次 recreate 顺带应用宿主 `~/colab/docker-compose.yml` 第 16 行删除（.ssh 挂载）。
3. **relay 后滚**：重建/滚动 relay 组（`bridge-relay` / 控制面 relay group）。执行端未全量带 lease 的过渡期可临时设 `BRIDGE_RELAY_LEASE_GRACE=1`，确认后移除。
4. **bridge-control compose 服务 recreate**：`transcript-sync`、`path-mirror` 因 volume 变更必须 `docker compose up -d --force-recreate`（仅 restart 不应用新挂载）。
5. **data**：备份后写 `~/.config/bridge/backends.json` 的 `allowed_roots.local`（第 4 节目标值），非重启、即时生效。
6. **config-guard**：部署**同步后**的 `config-guard.sh` → `/usr/local/bin/config-guard`、`canonical/code.stickland.top` → `/opt/canonical/`，重载 config-guard 定时器。
   - **安全红线**：在 #6 仓库同步完成前，**禁止**从仓库部署 config-guard/canonical 到宿主。仓库现仍是旧的 `listen 443 ssl` 版本，若据此部署会覆盖宿主已修好的 1443 proxy_protocol 配置，并把正确的 1443 配置判为漂移→回滚→冲掉 443 隧道入口（正是 2026-12-02 事故的回归路径）。宿主 `/usr/local/bin/config-guard` 与 `/opt/canonical/` 保持主代理已更新的版本不变。

需要重建的容器：`bridge-relay`（或控制面 relay 组）、`bridge-control` 下的 `transcript-sync`/`path-mirror`、`colab`。顺序：colab 执行端 → relay → control compose 服务。

## 残留风险

- **known_hosts 单文件挂载**：仅当宿主侧以原子替换（rename）方式重写 known_hosts 才换 inode；当前唯一写入方是容器内 ssh/ensure_known_hosts（append），无此风险。
- **租约 grace 窗口**：`BRIDGE_RELAY_LEASE_GRACE=1` 期间无租约注册被放行（仅记日志），应尽快关闭。
- **allowed_roots 落盘前 fail-open**：`allowed_roots.local` 写入前本地 cwd 不限制（与改动前一致），写入后即时收紧。
- **agent 组仅告警**：18880 agent 组本应无执行端，仍仅 token 校验 + WARN；如需硬性拒绝需另行评估。
- **colab .ssh 挂载**：需 colab 容器 recreate 才移除；未 recreate 前该只读面仍在（但已确认无使用方）。

## 阻断（BLOCKED，待控制面恢复）

- 宿主侧改动（`~/colab/docker-compose.yml` 第 16 行、`/usr/local/bin/config-guard`、`/opt/canonical/code.stickland.top`、`~/.config/bridge/backends.json`）依赖控制面 MCP `codeg-mcp` 的 `workspace_control_bash`。执行期间该 server 持续断连（`MCP server 'codeg-mcp' is not connected`，约 30 分钟内 ~20 次重试均失败）。恢复后按第 6 节"三方一致性检查方法"逐字节同步并应用。#3 的宿主单行删除与 #6 的仓库同步完成后再合并 main。

**恢复后待执行的精确步骤（供下一会话/监督轮照做）**：

1) #3 删除 colab .ssh 挂载（控制面宿主，非 git）：
```bash
cp ~/colab/docker-compose.yml ~/colab/docker-compose.yml.bak
# 删除仅含 /home/collin/.ssh:/home/colab/.ssh 的行（第 16 行）
sed -i '\#/home/collin/\.ssh:/home/colab/\.ssh#d' ~/colab/docker-compose.yml
grep -n "\.ssh" ~/colab/docker-compose.yml || echo "no .ssh mount left"
# 语法自检（宿主具备 docker 时）
(cd ~/colab && docker compose config >/dev/null && echo "compose OK")
```

2) #6 逐字节同步仓库（宿主为准）：
```bash
cp /opt/canonical/code.stickland.top        /work/bridge-clone/deploy/watchdog/canonical/code.stickland.top
cp /usr/local/bin/config-guard             /work/bridge-clone/deploy/watchdog/config-guard.sh
cmp -s /opt/canonical/code.stickland.top   /work/bridge-clone/deploy/watchdog/canonical/code.stickland.top && echo "canonical byte-identical"
cmp -s /usr/local/bin/config-guard         /work/bridge-clone/deploy/watchdog/config-guard.sh && echo "guard byte-identical"
grep -q 'listen 127.0.0.1:1443 ssl proxy_protocol' /work/bridge-clone/deploy/watchdog/canonical/code.stickland.top && echo "1443 ok"
grep -q 'listen 443 ssl' /work/bridge-clone/deploy/watchdog/canonical/code.stickland.top && echo "WARN: stray 443 ssl" || echo "no 443 ssl (good)"
```

3) backends.json 写白名单（第 4 节目标值；先备份）：
```bash
cp ~/.config/bridge/backends.json ~/.config/bridge/backends.json.bak.$(date +%s)
python3 - <<'PY'
import json,os
p=os.path.expanduser("~/.config/bridge/backends.json")
d=json.load(open(p))
d.setdefault("allowed_roots",{})["local"]=[
 "/home/collin/bridge","/home/collin/colab-lab","/home/collin/newapi",
 "/home/collin/okx","/home/collin/one-agent","/home/collin/management","/tmp"]
json.dump(d,open(p,"w"),ensure_ascii=False,indent=2)
print("allowed_roots.local written")
PY
```

完成后：`gofmt -l`/`go vet ./...`/`go test ./...` 全绿 → 合并 `sec-hardening-20261202` 到 main → `git push origin main`。
