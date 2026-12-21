# MCP workspace 工具过滤修复（2026-12-09）

## 1. 根因与证据

pi-remote 会话有两条 bash 执行面：Pi 原生 terminal（ACP tool_call
kind=execute，落 Colab 租约 host）与 codeg-mcp 的 workspace_bash
（落 codeg 沙箱文件系统，kata overlay、/openai、无 /work）。模型逐次
随机选择；选错时 Gate0 因 /work 不存在假死。

实证（2026-12-08 23:28–00:01 CST）：
- conv4195 attempt4 首段原生 terminal 落租约 05739eaf69cf，推送分支
  06bf093；续段与 conv4200 attempt5 落沙箱，首命令即 BLOCKED。
- conv4201 诊断 lane：terminal_output 原文 hostname=05739eaf69cf
  （租约），同会话后续命令输出为沙箱（f57a963ac288、overlay 根、
  CUA_* 环境名），双面并存实证。
- bridge exec 同刻在租约可见 /work 与 credstage（397/600），租约本身
  健康；故障纯属工具路由。

## 2. 修复

deploy/codeg-mcp-relay.py 增加行缓冲 JSON 过滤：
- 服务端→客户端：tools/list 结果摘除 workspace_bash、workspace_sync；
- 客户端→服务端：对被禁工具的 tools/call 不转发，回 JSON-RPC 错误
  （-32602，附改用原生 terminal 的说明），保留原 id；
- 非 JSON、非目标消息原样透传；跨 chunk 半行缓冲；超 16MB 行透传；
- 名单由 CODEG_MCP_RELAY_BLOCKED_TOOLS 覆盖（置空关闭过滤）；
- 双向 sendall 加锁，避免泵线程与主线程交错。

委托类工具（delegate_to_agent 等）不受影响。

## 3. 测试

deploy/test_codeg_mcp_relay_filter.py：10 项全 PASS（list 过滤/透传、
call 阻断与回复 id、垃圾行透传、跨 chunk、多行、flush）。
Go 双侧对账见合并报告（relay 为 Python 脚本，Go 面预期零差异）。

## 4. 后续

合并→GHCR 车（bridge-control 镜像含新 relay）→重建 mcp-relay 容器→
诊断 lane 复跑（bash 须落租约 host、tools/list 无 workspace_*）→
QP attempt6 续双侧对账。

## 5. 合并对账（2026-12-09）

租约双侧（同一环境、Go 工具链 /work/go）：main vet rc0 / go test rc0；
branch vet rc0 / go test rc0；失败集对称差 0（两侧均空）。
Python：branch 过滤单测 10/10 PASS，executor_target 双侧 rc0。
