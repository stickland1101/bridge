# 执行端接入契约（colab-lab ↔ bridge）

本文定义一个边界：**执行端侧只声明“我有什么”，控制面要的配置全部由 bridge 推导。**

- 策略文件（执行端侧写）：`~/.config/bridge/executors/<name>.json`
- 读取与落地（bridge）：`bridge executor apply` / `bridge executor relay`
- 结果落在：`backends.json`、`sched.json`、relay 进程参数

## 1. 为什么需要这个边界

接一个 Colab runtime 曾经要同时改三处：

1. `backends.json`：`url` / `token_file` / `kind` / `priority` / `max_concurrent`
2. `sched.json`：`colab` 段的一堆阈值（`reserve_slots`、`drain_before_s`…）
3. 手写一条 relay 命令行：`-listen 127.0.0.1:18881 -backend colab=127.0.0.1:19002 -token-env RELAY_TOKEN`

三处必须严格一致，而其中真正的“事实”只有执行端自己知道（隧道地址、roots、
会话上限、token 文件、租约文件），其余全是控制面的推导。于是漂移必然发生：

- relay 用 `-token-env` 读到的是**启动瞬间**的密钥，租约重建轮换 token 后
  永远验签不过 → 端口有人守着、注册永远 401（2026-11-22 实际踩过）；
- `backends.json` 指向被占用的端口，`sched colab` 显示满载但根本没有会话；
- `sched.json` 的 `reserve_slots` 和实际槽位对不上，2 槽机器上等于永不准入。

现在这些推导都收进 `bridge executor`：执行端侧只有一份策略文件。

## 2. 策略文件

```json
{
  "version": 1,
  "name": "colab",
  "kind": "colab",
  "tunnel": "wss://colab-relay.example/v1/tunnel/register",
  "token_file": "~/.config/bridge/colab.token",
  "lease_file": "~/.config/bridge/colab-lease.json",
  "roots": ["/work", "/tmp", "/content"],
  "sessions": { "max": 0, "idle": "45m" },
  "path_map": { "/home/collin": "/work" },
  "priority": 50,
  "max_concurrent": 0,
  "agents": ["pi"],
  "listen": { "backend": 19002, "relay": 18881 },
  "sched": { "reserve_slots": 0 }
}
```

| 字段 | 谁的知识 | 说明 |
|---|---|---|
| `name` | 执行端 | 也是 `backends.json` 的 name、relay 的 `-backend` 名 |
| `kind` | 执行端 | 空=常驻；`colab`=带租约 TTL 的临时运行时（启用 `sched.json` 的 colab 段） |
| `tunnel` | 执行端 | 执行端自己拨的注册地址；bridge 只用于校验与展示 |
| `token_file` | 共享 | 必须已存在且 ≥24 字符，否则 `apply` 直接失败（不接没有密钥的执行端） |
| `lease_file` | 执行端 | `kind=colab` 必填：调度器据此判断租约到期/排空 |
| `roots` / `sessions` / `path_map` | 执行端 | 执行端的能力声明；`sessions.max` 必须与执行端 `-max-sessions` 一致 |
| `priority` / `max_concurrent` / `agents` | 让渡给运维 | 准入旋钮，直接写进 `backends.json` |
| `listen.backend` / `listen.relay` | 控制面领地 | 端口由 bridge 校验冲突，不做二次分配 |
| `sched` | 让渡给运维 | 只对 `kind=colab` 生效，合并进 `sched.json` 的 `colab` 段 |

策略只写**要覆盖的键**：策略里没有的 `sched` 键不落盘，默认值仍归调度器自己的
`normalize`，避免两处各存一份默认值。

## 3. 命令

```bash
bridge executor ls                  # 已接入执行端：类型/后端/relay/会话/密钥/配置是否漂移
bridge executor show colab          # 策略推导结果 + 即将执行的 relay 命令
bridge executor apply               # 物化：backends.json + sched.json（幂等、写前备份）
bridge executor apply -dry-run      # 只报告
bridge executor check               # 比对策略与配置，有漂移退出码 1（给 cron 用）
bridge executor relay -name colab   # 用策略参数起 relay
bridge executor relay -name colab -if-idle   # 端口已在监听就安静退出（cron 用）
```

`apply` 的纪律：

- **幂等**：内容相同就一个字节都不写，可以每分钟跑；
- **只动自己那一条**：其它后端、`sched.json` 的其它段、未知字段原样保留
  （按 map 合并，不经过 typed struct 往返）；
- **冲突不猜**：端口撞车、全局 `path_map` 已被别的值占用，报错或跳过并说明，
  绝不静默覆盖；
- **写前备份 + 原子替换**：`*.bak.<时间戳>`，权限 0600；
- **不部分成功**：任何一份策略非法就整体失败（半套配置比没有配置更难查）。

## 4. relay 的密钥来源：`-token-file`，不是 `-token-env`

`bridge relay -token-file PATH` 在**每轮验签前**重读文件（按 mtime+size 缓存，
同秒内重写也能识别；文件瞬时读不到时沿用上一次的值，不会把在线执行端踢下线）。

这是把“令牌漂移”整类故障消掉的关键：relay 是常驻进程，环境变量在启动时冻结，
而 token 会随租约重建轮换。`bridge executor relay` 生成的就是 `-token-file` 形式：

```bash
bridge relay -listen 127.0.0.1:18881 -backend colab=127.0.0.1:19002 \
             -token-file /home/collin/.config/bridge/colab.token
```

因此 colab-lab 的 keepalive 里不再需要 `/proc/<pid>/environ` 比对那种补丁式守卫。

## 5. 接入一个新执行端的完整步骤

执行端侧（只需两件事）：

1. 写入共享密钥：`head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n' > <token_file>`；
2. 写好策略文件 `~/.config/bridge/executors/<name>.json`。

控制面侧（各一次，之后由 cron 保持在位）：

```bash
bridge executor apply -dry-run   # 先看会改什么
bridge executor apply
bridge executor check            # 应输出“配置与策略一致”
```

之后 keepalive 每分钟做的是同一件事，因此新增/调整执行端只需要改策略文件：

```bash
bridge executor apply -name colab        # 幂等
bridge executor relay -name colab -if-idle
```

## 6. 当前 colab 接入的实际取值

| 项 | 值 |
|---|---|
| 策略文件 | `~/.config/bridge/executors/colab.json`（由 `colab-lab/harness/executor-colab.json` 安装） |
| 后端 url | `http://127.0.0.1:19002` |
| relay | `127.0.0.1:18881`，`-backend colab=127.0.0.1:19002`，`-token-file` |
| 密钥 | `~/.config/bridge/colab.token`（64 字符） |
| 租约 | `~/.config/bridge/colab-lease.json` |
| 调度 | `sched.json` 的 `colab.reserve_slots = -1`（不保留槽位，见 `colab-scheduling.md` §9.1） |

## 7. 与非托管执行端的关系

`agent` 这类常驻执行端目前仍直接写在 `backends.json` 里（`priority 100`）。
它们同样可以用策略文件描述，`apply` 只 upsert 同名条目，不会与手写条目冲突；
迁移与否不影响调度语义。

## 8. 多账号：一个号一份策略，共用同一条隧道

Colab 一个账号只能占一个 runtime 槽位，想横向扩容只能加账号。加第二个号时**不是**
复制 relay，而是：

```
~/.config/bridge/executors/colab.json         name=colab        listen.backend=19002
~/.config/bridge/executors/colab-backup.json  name=colab-backup listen.backend=19003
                                              listen.relay 都是 18881（同一条隧道）
```

```bash
bridge executor apply            # 两份策略 → backends.json 两条、sched.json 一份
bridge executor relay -print     # 一条 relay，指向策略目录（热加载）
# relay -listen 127.0.0.1:18881
#       -policy-dir ~/.config/bridge/executors
#       -policy-relay-port 18881
#       -token-file ~/.config/bridge/colab.token
```

三条硬约束（`apply` 会检查）：

1. **`listen.backend` 必须唯一**：每个执行端在控制面要一个自己的转发口；
2. **`listen.relay` 允许相同**（甚至是必须相同）：一个 relay 进程可以挂多个
   backend，隧道入口只有一条 hostname，注册按 name 多路复用；
3. **策略目录模式允许共用 relay 端口的策略使用不同 `token_file`**：relay
   按注册名查策略取密钥（`TokenSourceFor`），enroll 新设备无需重启即可
   加入；没有 `-policy-dir` 的静态 `-backend` 模式仍只有一套验签密钥，
   不同 `token_file` 必须分端口。

> 2026-11-22 起支持“单进程多 relay group”：一个 `bridge executor relay
> -all` 可以同时托管 18880（agent）和 18881（colab），并允许面板按 group
> 启停；策略目录新增 `listen.relay` 端口时运行期热建 group。见
> [`relay-groups.md`](relay-groups.md)。

执行端侧（colab-lab）要保证的是 **backend 名按账号唯一**：`serve -name` 就是
relay 上的身份，两个号都叫 `colab` 时后注册的会被拒（或在 mux 上互相顶掉），
表现为执行端忽隐忽现。colab-lab 的 `LeaseConfig.backend_for()` 负责这件事：
第一个号沿用 `name`（`colab`，不动现有部署），第二个号起自动派生
`colab-<slug>`，并把这个名字写进租约记录与 `colab-lease.json` 的 `backend`
字段，bridge 侧按 backend 名对租约、按 backend 名选执行端。

新增账号的完整顺序：

1. 控制面写第二份策略（`name`/`listen.backend` 换新，`listen.relay` 保持）；
2. `bridge executor apply`；
3. 在执行端建该账号的租约 —— **不用重启 relay**（见 §8.1）；
4. `bridge sched colab` 应看到两个 backend 都 `admit: true`。

### 8.1 relay 热加载：策略目录是唯一真相源

relay 用 `-policy-dir` 启动后，每次注册与每 `-policy-refresh`（默认 2s）都重扫
一次策略目录，把"监听端口 + 允许注册的名字"对齐到策略：

| 策略变化 | relay 侧行为 |
|---|---|
| 新增一份策略 | 立刻开 `listen.backend` 端口、把 `name` 加入白名单；若带新 `listen.relay` 端口则热建 group |
| 删掉一份策略 | 关端口、把该名的执行端从注册表踢掉（它的工装会按退避重连） |
| 端口被占用 | 只跳过这一个后端并记日志，其它后端照常服务 |
| 策略半写/坏文件 | 保留上一份可用 group/后端表，不踢在线执行端 |
| 目录读不出来（瞬时 IO 错误） | `BackendsSource` 返回 `nil` = "这轮读不到真相源"，保持现状，**不会**误踢在线执行端 |

一次性加三个号的效果：

```console
$ bridge executor apply && bridge executor relay -name colab
relay backend colab-c -> 127.0.0.1:19004（热加载）
relay 热加载: +[colab-c] -[]
```

已经在跑的会话不会被打断 —— 重启 relay 会掐断所有在线会话，热加载不会。

`-policy-relay-port` 用来在多隧道部署时限定"这个 relay 进程只管哪条入口"：
只加载 `listen.relay` 等于该端口的策略，避免两条 relay 抢同一个
`listen.backend` 端口。

策略来源未知（直接构造的 `Policy`，如单测）时 `RelayArgsFor` 仍退回静态
`-backend name=host:port` 列表，行为与旧版一致。

## 9. 面板的事实来源（2026-12-14 起）

`executors.json` 曾同时承担两件事：`bridge executor apply` 的落盘摘要，以及
dash 面板合成「服务器卡」的输入。后者是错的：**只有 `apply` 会写这个文件，
没有任何定时器或对账会刷新它**，所以只要最后一次 apply 之后策略/端口/上下架
有变动，摘要就永久停在旧状态。2026-12-14 的事故就是它：`prized` 的策略和
执行端都删了，摘要条目还在，而它记录的 19021 已被另一台执行端复用，面板
于是显示「prized 在线」并挂着别人的规格。

现在面板只用三份**在运行时被持续维护**的事实：

| 来源 | 回答什么 | 谁在写 |
| --- | --- | --- |
| `~/.config/bridge/executors/<name>.json` | 这个执行端声明自己是什么（kind、roots、槽位、region） | 执行端安装/`apply` |
| `backends.json` | 控制面怎么调度它（URL、token、优先级） | `apply` / 手改 |
| `relay-status.json` | 它现在真的连上了吗（成员、端口、注册数） | relay 进程，秒级 |

规则：

- **同一 `backend_url` 只出一张卡**。名字优先取执行端 `/v1/health` 的
  `name`，其次 `executors/` 策略名，再次 `backends.json` 名；其余名字进
  `aliases` 只做展示，不单独出卡，也不影响调度。
- **身份校验**：health 报的名字与卡片名不一致时，卡片标
  `identity_mismatch`、降级并显示真实名字，绝不按旧名显示在线。
- **kind/副标题回填**：`health.runtime_kind` > 策略 `kind` > 常驻兜底；
  副标题取 account/host/runtime_id。缺失字段区分「未上报」与「不适用」
  （常驻设备没有租约实例 id），只有完全无数据才显示 `unknown`。
- `executors.json` 仍保留给 `bridge executor ls`/漂移检查，但面板每轮对账
  会删掉残留条目（策略文件已不存在，或既不在 `executors/` 也不在
  `backends.json`），并写审计日志 `registry_prune`。摘要 `updated` 超过
  24h 时面板标「已过期」，以三份事实来源为准。
