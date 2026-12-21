# codeg 界面 SDK 预检的 nginx 补丁

## 背景

- codeg 网页界面在新建会话前做客户端预检：`enabled && available && installed_version` 才放行；custom agent 的 `is_acp_adapter` 是 False，走 `blocked.sdkMissing`，界面报“[[agent]] SDK 尚未安装”。
- 5 个 remote custom agent（command-code / qoder / codebuddy / codex / antigravity）的 `installed_version` 是 None，只有 claude / pi / opencode 是 0.1.0。原因是 codeg server 把 `installed_version` 存在内存里，本地探测不到远端 adapter 就记 None。
- 已证实无效的四条路：直接写库（约 5 分钟被同步回写清回 None）、写库+重启（启动不认库里的值）、preferences API 带 `installed_version`（被忽略）、删后重注册（不触发复制）。唯一可靠绕过是走 API 起会话（`acp_connect` 不受预检影响）。

## 做法：nginx sub_filter

- 不动 codeg server，不动界面文件。在 nginx 反代 codeg 的链路上，对 `/_next/static/chunks/*.js` 的响应做字符串替换，把预检条件改成“`installed_version` 有值，或者 `agent_type` 以 `custom:` 开头”就放行；内置 agent 的判断原样不动。
- 匹配串（取自 0.48.0 构建；线上是 0.48.1，逻辑与文案一致，压缩后的变量名若有出入则匹配不上——不生效也不破坏）：
  - 匹配：`e.enabled?e.available?e.installed_version?{kind:"none",reason:""}`
  - 替换：`e.enabled?e.available?(e.installed_version||0===(e.agent_type||"").indexOf("custom:"))?{kind:"none",reason:""}`
- 配置片段：`deploy/nginx/codeg-ui-preflight-patch.conf`（插到 `code.stickland.top` 两个 server 块的 `location /` 之前；只对 JS 文件生效，SSE / WebSocket / API 不走这段，不受影响）。
- 应用脚本：`deploy/apply-codeg-ui-nginx-patch.sh`（幂等：已存在则跳过；先备份、`nginx -t` 通过才 reload；`--revert` 撤掉）。

## 应用

```bash
# 先认证 sudo（机器上已有的提权方式），再以 sudo 运行：
sudo -n deploy/apply-codeg-ui-nginx-patch.sh
```

## 验证

- 手机浏览器硬刷新 codeg 界面（清掉缓存的旧 chunk），新建会话选 command-code-remote，能连上即生效；仍报“SDK 尚未安装”说明匹配串没对上（见“回退”）。
- 注意：补丁只对走域名（code.stickland.top → nginx → 3080）的访问生效，直接连 `:3080` 的不受影响。

## 回退与维护

- 撤掉：`sudo -n deploy/apply-codeg-ui-nginx-patch.sh --revert`，或手动删掉两个 location 块后 reload。
- codeg 升级后 chunk 内容可能变化，匹配串若失效则补丁静默失效（界面恢复拦截，不破坏）；升级后复查本文件，必要时重新抓 chunk 更新匹配串。
- 不要把本补丁当成长期方案：治本是 codeg 不再拿本地探测给 remote custom agent 定安装状态。
