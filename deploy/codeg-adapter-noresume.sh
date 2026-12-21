#!/bin/sh
# Codeg 0.47 + @agentclientprotocol/claude-agent-acp 0.109.x:
#
# Codeg 在恢复旧 Claude 会话时优先调用 ACP `session/resume`（只要 agent
# 在 initialize 里宣称 sessionCapabilities.resume）。该适配器的 v1
# resumeSession 只把会话挂起来，不发历史回放；Codeg 的 /acp_connect 会等
# “historical replay notifications”，于是固定 60s 后报 Request timed out。
#
# adapters 的 `session/load` 会回放（replaySessionHistory），而 Codeg 在
# agent 不宣称 resume 时会走 load。这里把 v1 能力表里的 resume 去掉。
#
# 幂等；适配器每次连接都是新进程，改完对后续新连接立即生效，无需重启 codeg。
# 注意：重装/升级 claude-agent-acp 会覆盖该文件，升级后请重跑本脚本。
set -eu

ROOT="${CODEG_NPM_GLOBAL:-$HOME/.codeg/npm-global}"
F="$ROOT/lib/node_modules/@agentclientprotocol/claude-agent-acp/dist/v1/acp-agent.js"
[ -f "$F" ] || { echo "adapter not found: $F" >&2; exit 1; }

if grep -q 'resume: {},' "$F"; then
  cp -a "$F" "$F.orig-$(date +%Y%m%d-%H%M%S)"
  python3 - "$F" <<'PY'
import sys
p=sys.argv[1]; s=open(p).read()
old="            resume: {},\n"
new=("            // resume disabled (deploy/codeg-adapter-noresume.sh): the v1 resume\n"
     "            // handler sends no history replay, but codeg 0.47 waits for it on\n"
     "            // /acp_connect and times out after 60s. Omitting the capability\n"
     "            // makes codeg use session/load, which replays.\n")
assert s.count(old)==1
open(p,"w").write(s.replace(old,new))
PY
  echo "patched: $F"
else
  echo "already patched or pattern absent: $F"
fi

node --input-type=module --check < "$F" && echo "syntax OK"
