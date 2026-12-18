# Relay close_fin 部署后复测：UNKNOWN

- Lane：`fix/relay-closefin-retest-20261218`
- Marker：`RELAY-CLOSEFIN-RETEST-DONE`
- 日期：2026-12-18
- 被核提交：`78d730da4b9a8e43005ff56e8d314ed5d8e6be12`（`fix(relay): classify RST by peer close_fin capability`）
- 报告分支基点：`origin/main` @ `3cc0ea397412b2dfef267f152b10aaf4903edc66`

## 结论

| 项目 | 结果 | 证据 |
|---|---|---|
| 78d730d 已入 beta | **YES** | `git merge-base --is-ancestor 78d730d origin/beta` → rc=0；beta `26eea485ee94bf939442b3935897a902982f69db` |
| 78d730d 已入 main | **NO** | 同命令对 `origin/main` → rc=1；main `3cc0ea3` |
| 线上 relay 已部署 78d730d | **UNKNOWN** | lane 内无法读取线上 relay 版本、镜像、`/v1/stats` 或 4h 日志；不能由 beta 合入推出部署 |
| 近 4h STREAM-DROP/h 复测 | **未执行** | 无同口径生产数据；274/4h、167/4h 未重算，不造数 |

## 1. 合入核验

在隔离 clone `/work/bridge-lane-est-20261218` 中执行：

```text
$ git merge-base --is-ancestor 78d730da4b9a8e43005ff56e8d314ed5d8e6be12 origin/beta; echo $?
0
$ git merge-base --is-ancestor 78d730da4b9a8e43005ff56e8d314ed5d8e6be12 origin/main; echo $?
1
$ git show -s --format='%H %ci %s' 916abbc
916abbc670896cce9d6e043d6cab4015e9bb6d34 2026-12-17 19:15:05 +0000 Merge remote-tracking branch 'origin/fix/integrate-bridge-batch-e-20261218' into beta
```

合入链的最早后继为 `3accdd6 Merge fix/relay-stream-drop-20261217 into fix/integrate-infra1-20261217`，随后经 integrate/batch E 于 `916abbc` 进入 beta。`git tag --contains 78d730d` 为空，因此没有 release tag 可作部署线索。

## 2. 线上 relay 版本证据

没有拿到能证明线上 relay 运行哪个 commit/镜像的证据，因此部署状态只能记 **UNKNOWN**，不写成“已部署”或“未部署”。

只读探测记录：

```text
$ curl -sS --max-time 15 -o /tmp/out -w '%{http_code}' https://code.stickland.top/v1/health
200   # 返回 Next.js HTML，不是 relay JSON
$ curl -sS --max-time 15 -o /tmp/out -w '%{http_code}' https://code.stickland.top/v1/agents
404   # nginx/1.30.8 404，不是 relay 的 /v1/agents
$ curl -sS --max-time 15 -o /tmp/out -w '%{http_code}' https://code.stickland.top/v1/stats
200   # 同样是 Next.js HTML
$ curl -sS --max-time 15 -o /tmp/out -w '%{http_code}' https://colab.uglycat.cc/v1/health
401   # {"error":"未登录","error_code":"unauthenticated",...}
$ curl -sS --max-time 15 -o /tmp/out -w '%{http_code}' https://bridge-dash.uglycat.cc/v1/health
401   # 401 unauthorized（Basic Auth）
```

本沙箱内只有执行端进程 `bridge serve -connect wss://colab.uglycat.cc/...`；`ss -ltnp` 没有 18880/18881 relay 监听，也没有 docker socket。故无法在 lane 内检查 `docker inspect bridge-relay`、容器内 `/v1/stats`、relay-status.json 或 4h 日志。

缺口：需要控制面执行者提供以下任一证据后才能继续同口径复测：

1. `docker inspect bridge-relay` 的镜像 digest/tag 与启动时间；
2. relay 容器内 `bridge --version` 或镜像 label/commit；
3. `/v1/stats` 快照（含 `stream_drops`、PID/uptime）；
4. 近 4h relay 日志与同窗口 `/v1/stats` 增量。

## 3. 4h STREAM-DROP/h 复测

未执行。没有生产 relay 日志或 `stream_drops` 增量，不能用 beta 代码、测试夹具或历史报告替代线上数据。`274/4h`、`167/4h` 两个对照值本报告未重算，也未填入任何推算值。

## 4. 冒烟

本 lane 只新增报告，无代码修改。按要求对统计脚本做了真跑：

```text
$ python3 scripts/relay-streamdrop-backtest.py selftest
SELFTEST=PASS
$ echo $?
0
```

原文计数：脚本 selftest 只输出 `SELFTEST=PASS`，不输出计数；`streamdrop` 子命令因无生产日志/`/v1/stats` 未运行，因此没有可附的 4h 原文计数，不造数。

## 5. 新问题

1. **线上 relay 版本与 stream-drop 统计在 lane 内不可观测。** 现象：公开入口不是 relay API 或需要未提供的鉴权；影响：无法确认 78d730d 是否部署，也无法做 274/4h、167/4h 同口径对比；建议：由控制面执行者提供镜像 digest、`/v1/stats` 与 4h 日志，或给 lane 一个只读 relay 查询能力。
2. **`https://code.stickland.top/v1/health` 返回 200 的 Next.js HTML。** 现象：该路径不是 relay JSON 健康响应；影响：若被当作 relay 健康证据会假阳性；建议：健康检查固定到 relay 实际监听端口/路径，并校验 `role=relay` JSON。

## 6. 边界

只推 `fix/relay-closefin-retest-20261218`，未改代码，未推 beta/main，未重启或修改任何生产 relay。删除源分支不在本 lane 范围。
