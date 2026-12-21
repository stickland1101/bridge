# codeg UI：custom agent 的 ACP 视图

codeg-server 0.47.0 对 `custom:*` agent 返回 `is_acp_adapter=false`
（内置 catalog 才标 true）。ACP 协议本身可用：`codeg-cli`/API 的
initialize/session/prompt 都正常，但 Web UI 会隐藏 ACP 视图/徽标。

## 方案 A：本地 ui-proxy（无需 root，已部署）

`bridge ui-proxy` 是本机反向代理，转发 codeg 3080 的同时只改写静态 JS：

```bash
bridge ui-proxy -listen 127.0.0.1:18771 -target http://127.0.0.1:3080
```

把浏览器/SSH 隧道原来指向 3080 的端口改成 **18771** 即可。已由
`deploy/ui-proxy-keepalive.sh` + 用户 cron 常驻；`--status/--stop` 可管理。

公网入口（Cloudflare tunnel，Basic Auth）：
```text
https://codeg-acp.uglycat.cc/   -> 127.0.0.1:18771
```
Basic Auth 凭据在 `~/.local/state/bridge/ui-proxy.auth`（0600）；codeg 自身
的 token/login 仍生效。Cloudflare 的 managed challenge 规则已排除该 host。

回归（2026-11-22）：

```bash
chunk=/_next/static/chunks/0s7bnbou6blnt.js
curl -s http://127.0.0.1:3080$chunk | grep -c 'is_acp_adapter===!0'   # 1
curl -s http://127.0.0.1:18771$chunk | grep -c 'is_acp_adapter===!0'  # 0
curl -s http://127.0.0.1:18771$chunk | grep -c 'is_acp_adapter!==void 0' # 1
curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:18771/        # 200
```

代理支持 WebSocket Upgrade（Go ReverseProxy 原生处理 101），并透传所有
其他请求；只改 `.js` 且带 `Cache-Control: no-store`，避免浏览器缓存旧 chunk。

## 方案 B：直接改静态 bundle（需要 root）

`deploy/codeg-ui-acp-flag.sh` 改静态 bundle 里的判断：

```text
obj?.is_acp_adapter===!0   →   obj?.is_acp_adapter!==void 0
```

即“API 定义了这个字段就按 ACP 处理”（custom agent 返回 false，但字段存在）。
只改前端，不碰 server 二进制。

```bash
# 标准安装的 web root 是 root 所有，需要 sudo
sudo deploy/codeg-ui-acp-flag.sh --dry-run
sudo deploy/codeg-ui-acp-flag.sh --apply
sudo deploy/codeg-ui-acp-flag.sh --revert
```

- `--web-root DIR` 可指向任意副本；
- apply 会在 chunk 旁留 `.bridge-acp-orig` 备份；revert 逐字节恢复；
- codeg 升级替换 chunk 后需重新 apply；
- 浏览器强刷（或清 cache）后生效。

## 回归

在 web 目录副本上执行：

```bash
tmp=$(mktemp -d); cp -a /usr/local/share/codeg/web/. "$tmp/"
deploy/codeg-ui-acp-flag.sh --web-root "$tmp" --apply
grep -rl 'is_acp_adapter!==void 0' "$tmp" | wc -l   # 1
deploy/codeg-ui-acp-flag.sh --web-root "$tmp" --revert
diff -rq /usr/local/share/codeg/web "$tmp"          # 只有 .bridge-acp-orig
```

本机验证结果：apply 命中 1 个 chunk，revert 后除备份文件外逐字节一致。
实际安装的 `/usr/local/share/codeg/web` 是 root 所有，当前用户没有 sudo
免密权限，因此未在线上应用；脚本与副本回归已完成。
