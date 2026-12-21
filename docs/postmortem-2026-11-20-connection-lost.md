# 复盘：前端 "Connection lost" —— 三类断链（隧道 / 运维 / 会话）

> 日期：2026-11-20　影响：codeg Web UI 无法连接执行端，当日三次、累计约 30 分钟
> 定位耗时：~20 分钟（含端口可达性交叉验证）
> 关键词：reverse tunnel / relay / wss / idle-stop / 假默认服务器

---

## 1. 症状与链路

UI 右下角 computer-indicator 显示 `Connection lost`。该文案只存在于前端静态资源（`computer-indicator.txt`、`pet.txt`、`login.txt`），语义是**浏览器到执行端的链路断了**，与后端进程是否存活无关。

```
浏览器 ──HTTP(S)──> nginx ──┬── /                     → codeg-server:3080
                            └── /v1/tunnel/register   → bridge relay:18880
                                                             ▲
                                              wss 反向隧道    │
                                                            执行端 bridge serve
```

前端重连策略（`pi/apps/p2/src/web/reconnect.ts`）：250ms 起指数退避、上限 5s；服务端 15s 一 ping，**25s 无消息判假死**；连接存活 >10s 才重置退避。所以"接上即断"会持续退避而不是空转。

---

## 2. 三段根因

### 2.1 relay 指向 `:18880`，这条路从设计上就不通

两条独立原因，任一条都致命：

| 检查 | 结果 |
|---|---|
| 执行端 → 控制面 `:80` | OPEN |
| 执行端 → 控制面 `:443` | OPEN |
| 执行端 → 控制面 `:18880` | **BLOCKED**（ufw 已放行，云安全组只开 80/443） |

而且 relay 是明文服务：`bridge relay -listen :18880`，**没有 TLS 终止**。即使安全组放行，`wss://…:18880` 的 TLS 握手也过不去。

日志特征（每 1/2/4/8/16/30s 退避，永不成功）：

```
reverse: reconnecting in 30s (failures=9)...
```

**教训**：relay 是明文 WS 服务，wss 必须由前置 nginx 终止 TLS；不要把 `wss://<IP>:18880` 写进任何配置。

### 2.2 idle-stop 判定失效，把执行端每 5 分钟关一次

`ecs-idle` 规则：距 `last_activity` ≥15min 就 `ecs-ctl stop`。但 `last_activity` 的**唯一写入方 gtest-router 没在跑**，文件冻结：

```
last_activity 内容时间 = 02:35:03   （此后不再更新）
pgrep gtest-router → 未运行
```

于是每次 cron（5 分钟）都判定空闲，日志里 idle 从 115min 一路涨到 135min：

```
[04:30:03] IDLE-CHECK stop: idle 115min >= 15min
[04:45:02] IDLE-CHECK stop: idle 129min >= 15min
[04:50:03] IDLE-CHECK stop: idle 135min >= 15min
```

执行端被反复 clean poweroff（`systemd-poweroff`，非崩溃/OOM），表现为"起来 2 分钟又被关"。

**教训**：任何基于"活动时间戳"的自动关机，必须同时具备 ①写入方存活检查 ②在线会话视为活跃 ③连续 stop 的退避。否则一旦写入方挂掉，策略就从"省钱"变成"定时杀服务"。

### 2.3 codeg-server 重启造成的 2 分钟空窗

```
06:11:05 Stopping codeg.service... Deactivated successfully.
06:13:10 Started codeg.service.
```

`NRestarts=0`、`dmesg` 无 OOM、内存 58M/1.2G —— 人为 stop/start，不是崩溃。这段时间所有浏览器 WS 断开。

**教训**：重启控制面必然造成 1–2 分钟 Connection lost，无法避免，只能选时机；前端应给出"正在重连"而不是静默卡住。

---

## 3. 修复

### 3.1 给隧道一个确定的 HTTPS 入口

```nginx
# code.stickland.top:443（证书由 certbot 签发）
server {
    listen 443 ssl;
    http2 on;
    server_name code.stickland.top;
    client_max_body_size 200M;

    ssl_certificate     /etc/letsencrypt/live/code.stickland.top/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/code.stickland.top/privkey.pem;
    include /etc/letsencrypt/options-ssl-nginx.conf;
    ssl_dhparam /etc/letsencrypt/ssl-dhparams.pem;

    location = /v1/tunnel/register {
        proxy_pass http://127.0.0.1:18880;
        proxy_http_version 1.1;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection "upgrade";
        proxy_set_header Host $host;
        proxy_read_timeout 3600s;
        proxy_send_timeout 3600s;
        proxy_buffering off;
    }
    # ... location / → 127.0.0.1:3080
}
```

要点：隧道 location 必须显式 `Upgrade`/`Connection` 且 `proxy_read_timeout` 拉到小时级（默认 60s 会把长连接掐掉）。

### 3.2 执行端切 wss

```bash
# /opt/bridge/bridge.env
BRIDGE_RELAY_URL=wss://code.stickland.top/v1/tunnel/register
```

### 3.3 掐掉 18880 这个坑

```bash
# /etc/bridge/relay.env
RELAY_LISTEN=127.0.0.1:18880     # 原来 :18880
```

relay 只被 nginx 经回环访问，绑定 loopback 后外部连接**直接拒绝**，杜绝"看着能连其实连不上"的假象。

### 3.4 移除 idle-stop

```bash
mv ~/.local/bin/ecs-idle ~/backup/ecs-idle.disabled-$(date +%Y%m%d-%H%M%S)
# 并确认 crontab / cron.d / systemd timer 均无残留引用
```

`ecs-ctl.py` 保留，手动开关机仍可用。

---

## 4. 验收（可直接抄）

```bash
# 1. relay 视角：执行端在线
curl -s https://code.stickland.top/v1/agents
# → {"agents":[{"name":"agent","since":"...","uptime_s":N}],"count":1}

# 2. wss 握手（应 101）
curl -s -o /dev/null -w '%{http_code}\n' --http1.1 \
  -H 'Connection: Upgrade' -H 'Upgrade: websocket' \
  -H 'Sec-WebSocket-Version: 13' -H 'Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==' \
  https://code.stickland.top/v1/tunnel/register

# 3. 韧性：重启任一端，应在 1–8s 内自动重连
systemctl restart bridge-relay          # 控制面
systemctl restart bridge-runner         # 执行端
journalctl -u bridge-runner --since '30 sec ago' | grep -E 'connected|reconnecting'

# 4. 端口可达性交叉验证（最容易踩坑的一步）
for p in 80 443 18880; do
  printf 'port %-6s ' $p
  timeout 6 bash -c "echo > /dev/tcp/<控制面IP>/$p" 2>/dev/null && echo OPEN || echo BLOCKED
done
```

---

## 4.5 补记：第二次 "Connection lost"（同日 06:33，与隧道无关）

修完隧道 3 分钟后 UI 又报 lost，但这次是**另一个故障域**：

| 判据 | 结果 | 结论 |
|---|---|---|
| `curl https://code.stickland.top/` | **502** | 应用层挂了，不是链路 |
| `curl /v1/agents` | agent 在线，uptime 326s | 隧道健康 |
| `ss -ltn \| grep 3080` | 未监听 | codeg-server 没起 |

journal 证据：

```
06:33:23 sudo: collin : COMMAND=/usr/bin/systemctl stop codeg.service
06:33:23 systemd: codeg.service: Deactivated successfully.
（此后 2min36s 无任何 start）
```

一个 "codeg pre-reinstall restore" 脚本备份完配置后 `stop` 了服务，**脚本中途中断，没有 start 回来**。升级/回滚脚本最危险的时刻不是重启，是失败后没人接手。

处置：`systemctl start codeg.service` → 3080 起来 → 页面 200。同时确认回滚没真的发生（二进制仍是新构建、`codeg.service` 与 `~/.codeg` 均未变）。

**衍生风险**：该脚本的 `config/` 快照早于本次 nginx 改动。若它继续执行并用旧快照覆盖 `sites-available/code.stickland.top`，443 隧道入口会被冲掉，隧道再次断链。回滚 nginx 配置时务必用脚本自己 `pre-restore-current/` 里的最新副本。

**教训**：变更脚本必须 `set -e` + `trap 'systemctl start <svc>' EXIT`，最后一步显式启动并做健康检查；中断时留下"未完成"标记，别让服务停在半路。

---

## 4.6 补记：第三次 "Connection lost"（同日 09:21，ACP 空闲清理误杀）

页面 `200`、隧道在线、codeg 连跑 3.5h 无重启，但 UI 仍报 lost。这次要往**会话层**看。

codeg 应用日志（UTC，`01:21:13Z` = 北京 `09:21:13`）：

```
[ACP] idle sweep disconnecting connection=64e892b7-...
[ACP] disconnect connection=64e892b7-...
[ACP] idle sweep disconnected 1 connection(s)
[ACP] status_changed session=01a1ef8a-... Connected -> Disconnected
```

同一秒执行端记录 `session end pid=31966 code=137 cwd=/work/okx`（SIGKILL）。

根因：`CODEG_ACP_IDLE_TIMEOUT_SECS` **默认 300s**，把"没有 ACP 消息"当成"用户离开了"。而被杀的任务 09:17 还在写 `TODO.md`、`README.md`，只是进入了静默执行阶段——安静 4 分钟就被判空闲。

排除项（都是当场实测）：

| 嫌疑 | 实测 | 结论 |
|---|---|---|
| 隧道断 | agent 在线 `uptime_s=13075` | 排除 |
| OOM | `oom_kill=0`、`dmesg` 无 killed process | 排除 |
| codeg 崩溃 | `NRestarts=0`，连续运行 3.5h | 排除 |
| 502 | `https/http` 均 200 | 排除 |

修复：

```ini
# /etc/systemd/system/codeg.service.d/20-acp-idle.conf
[Service]
Environment=CODEG_ACP_IDLE_TIMEOUT_SECS=43200   # 12h
```

**教训**：所有"空闲即回收"的机制都必须区分"用户离开了"和"任务在静默执行"。只看"多久没有消息"一定会误杀长任务；至少要叠加"是否有子进程在跑 / CPU 是否活跃"。

---

## 5. 防呆清单

- [ ] relay 永远是**明文 WS**，wss 由 nginx 终止；配置里不出现 `wss://<IP>:18880`
- [ ] 隧道入口绑**域名 + 443**，不要依赖"80 端口的默认 server 恰好是我"
- [ ] 隧道 location 必须 `proxy_read_timeout` ≥ 1h，否则空闲即断
- [ ] 云安全组与 ufw **两边都要查**：ufw 放行 ≠ 外网可达
- [ ] 自动关机类脚本必须有写入方存活检查 + 在线即刷新 + 连续 stop 退避
- [ ] 控制面重启前确认无活跃会话，或提前告知使用方
- [ ] 变更脚本必须 `trap` 兜底启动服务；~~关键端口加看门狗（不监听即拉起）~~——codeg 看门狗已于 2026-11-21 移除（重启会误杀在途会话），崩溃改由 systemd `Restart=always` 兜底
- [ ] "502 + relay 有 agent" 直接判应用层，不要去查隧道（反之亦然）
- [ ] "200 但页面仍 lost" 去查会话层：ACP status、idle sweep、session end 记录
- [ ] 空闲回收阈值区分"人走了"与"任务静默执行"，别只看消息间隔

---

## 6. 排障顺序（下次直接照这个走）

0. **先分层**：`curl` 首页。**502/000 是应用层**（查 systemd、端口、OOM），**页面能开但提示 lost 才是链路层**（查 relay、隧道）。这一步能省掉 80% 的瞎查
1. **看 relay 视角**：`curl /v1/agents` —— 有 agent 说明执行端活着，问题在浏览器侧
2. **页面 200 但提示 lost**：查会话层 —— `~/.local/share/codeg/logs/codeg-server.$(date +%F).log` 里搜 `idle sweep` / `status_changed` / `disconnect`，再看执行端同一秒有没有 `session end ... code=137`
3. **看执行端日志**：`journalctl -u bridge-runner | grep -E 'connected|reconnecting'` —— 有 reconnecting 就是隧道断
4. **量端口**：`/dev/tcp` 打三个端口，区分"安全组挡"和"服务没起"
5. **看控制面服务**：`systemctl show <svc> -p NRestarts -p ActiveEnterTimestamp` —— 区分崩溃与人为重启
6. **看 OOM**：`dmesg -T | grep -i 'killed process'` —— 排除内存杀
7. **查"是不是自己关的"**：`journalctl -b -1 | grep -i poweroff` —— 干净 poweroff 说明有东西在调 stop API
