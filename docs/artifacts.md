# 执行端工件：声明式安装、内容寻址缓存与清理

执行端（尤其 Colab）是临时的：runtime 重启/换代后，手工 `curl`/`tar`/`ln`
放进去的 ACP adapter、CLI 和路径符号链接都可能消失。漏装一个的后果不是“启动慢”，
而是 adapter 起不来，调用方只看到一句泛化的 ACP 错误。

`bridge artifacts` 把“执行端应该有什么”变成一份带 sha256 的清单，并提供
幂等的 `ensure` / `gc`：

```bash
bridge artifacts list                      # 只读清单（不联网）
bridge artifacts ensure -backend colab -v  # 幂等安装/校验
bridge artifacts gc -backend colab -ttl 168h
```

## 1. 清单

默认读取 `~/.config/bridge/artifacts.json`（`BRIDGE_ARTIFACTS` 可覆盖）；
文件不存在时使用二进制内置的 Colab 清单（`internal/artifact/colab.json`）。

```json
{
  "version": 1,
  "cache_dir": "/work/.cache/bridge/artifacts",
  "require": [],
  "artifacts": [
    {
      "name": "claude-agent-acp",
      "url": "https://.../claude-agent-acp-linux-x64.tar.gz",
      "sha256": "e6928844...",
      "dest": "/work/acp-bun",
      "kind": "tar",
      "chmod": ["claude-agent-acp", "claude"],
      "provides": ["/work/acp-bun/claude-agent-acp", "/work/acp-bun/claude"]
    },
    {
      "name": "pi-acpinator",
      "url": "https://.../pi-acpinator-linux-x64",
      "sha256": "766cba2a...",
      "dest": "/work/pi-acpinator",
      "kind": "file",
      "mode": "0755",
      "requires": ["/usr/local/bin/pi"],
      "provides": ["/work/pi-acpinator"]
    }
  ],
  "links": [
    {"path": "/home/collin/bridge", "target": "/work/bridge"}
  ]
}
```

字段：

| 字段 | 说明 |
|---|---|
| `kind` | `file`（单文件）或 `tar`（.tar.gz）。 |
| `mode` | `file` 的权限（八进制字符串，默认 `0755`）。 |
| `chmod` | `tar` 解包后需要 chmod 0755 的相对路径。 |
| `strip_components` | 传给 `tar --strip-components`。 |
| `provides` | 安装后必须存在的文件；也用于 `acp-remote -ensure` 的按需安装。 |
| `requires` | 安装该工件前必须已存在的路径（如 pi CLI）。 |
| `require` | 全局前置条件（不下载，只 stat）。 |
| `required` | 预留；当前失败即整体失败。 |

`links` 会先判断“路径和目标是否其实是同一个目录项”。在 `/home/collin`
被镜像/绑定到 `/work` 的 runtime 里，`/home/collin/bridge` 与 `/home/collin/bridge`
是同一个 entry；此时不会创建自指软链，已有的自指链接会被删除并告警。

## 2. 幂等与缓存

缓存是内容寻址的：

```text
/work/.cache/bridge/artifacts/sha256/<sha256>
```

`ensure` 的顺序：

1. `dest` 已存在且 sha256 匹配 → `ok`，不下载；
2. 缓存里已有匹配的 sha256 → 直接复制到 `dest`；
3. 否则 `curl` 到临时文件，校验 sha256 后才移入缓存并安装。

所以同一版本重复执行不会重复下载 215MB；换版本会新增缓存项，旧项由 `gc` 按 TTL
清理。`tar` 安装用 `dest/.bridge-artifact-<name>.sha256` 记录已解包的版本，
避免每次启动都解包。

## 3. 与 acp-remote / 会话的关系

`acp-remote -ensure`（默认开启）在建立会话前按 adapter 路径查清单：

- 清单声明了该 adapter → 已存在时只做 stat（快路径，不进远端 exec）；
  缺失时才运行 `ensure`（下载/解包并校验 sha256）；
- 清单没有声明但文件存在 → 放行（不覆盖用户自建路径）；
- 清单没有声明且文件不存在 → 明确失败，并说明清单未覆盖该路径。

`ensure` 失败会先尝试下一个远端（`-fallback`）；仍失败且配置了
`-local-adapter`（或 `ACP_REMOTE_LOCAL_ADAPTER`）时回退本地，否则带 trace id 失败。

```bash
acp-remote -backend colab -cwd /home/collin/bridge \
  -adapter /work/acp-bun/claude-agent-acp \
  -set CLAUDE_CODE_EXECUTABLE=/work/acp-bun/claude \
  -local-adapter /home/collin/.local/bin/claude-agent-acp \
  -log
```

## 4. 清理

`gc` 会：

- 删除 `sha256/` 下**不再被当前清单引用**且超过 `-ttl` 的缓存；
- 删除超过 1 小时的 `.tmp.*` / `.unpack.*` 残留；
- 删除 `/tmp/.acp-env/*.env` 过期文件（acp-remote 正常退出会自己删，异常退出由这里兜底）。

正在使用中的缓存（清单里仍引用）不会被删；`gc` 不碰 `dest`。
它还会清理 `/tmp/.cache/go-build`、`/tmp/go-build*`、`/tmp/.npm/_cacache`
里超过 TTL 的普通文件，避免 `bridge exec` 的临时构建把 Colab 磁盘吃满。

```bash
bridge artifacts gc -backend colab -ttl 168h
```

## 5. 失败语义

- 下载后 sha256 不匹配：非零退出，**不**写入 dest；
- `-timeout` 是 Go duration（如 `20m`、`900s`），不是裸秒数；
- `provides` 缺失：非零退出（防止“tar 解开了但目录结构不对”被当成成功）；
- 符号链接目标位置已存在且不是链接：跳过并告警，不删除用户目录；
- 所有远端都不可用：CLI 打印每个后端的拒绝原因（健康/槽位/租约临期/排空/冷却）。
  `bridge exec -wait 5m` 会按同一套预检每 2s 重试，槽位/租约恢复后自动开始。
