#!/usr/bin/env bash
# 滚动升级回测：新旧二进制任意顺序混跑，端到端功能必须一致。
#
#   A. 旧 relay + 新执行端   B. 新 relay + 旧执行端   C. 新 + 新（对照）
#   D. 旧 + 旧（只做基线观测，不要求通过空闲 CPU 断言）
#
# 同时观测"空闲隧道"的 CPU 消耗：v1 的 ping 回弹会让 relay 越跑越忙，
# 只要有一端升级，空闲帧率就应回到常数级。
#
# 用法: bash test/mixed_regress.sh <新二进制> [旧二进制]
# 不给旧二进制时，从 v2 协议引入前最后一个可构建的提交现场构建（不改动当前工作区）。
# 注意不能用 git main：main 已包含 v2，拿它当“旧版”会让兼容性断言失去意义。
# 44093ab 是 v2 合入前的 origin/main（ProtocolVersion=1）。
# 可用 MIXED_OLD_REF=<commit> 覆盖基线。
set -u
NEW=$(readlink -f "${1:?用法: mixed_regress.sh <新二进制> [旧二进制]}")
OLD_REF=${MIXED_OLD_REF:-44093ab}
WORK=$(mktemp -d /tmp/bridge-mixed.XXXXXX)
export BRIDGE_TASKS="$WORK/tasks.jsonl"
export BRIDGE_QUEUE="$WORK/exec-queue.json"
PIDS=""
cleanup() {
  for p in $PIDS; do kill -9 "$p" 2>/dev/null; wait "$p" 2>/dev/null; done
  rm -rf "$WORK"
}
trap cleanup EXIT

if [ $# -ge 2 ]; then
  OLD=$(readlink -f "$2")
else
  echo "== 从 $OLD_REF（v2 之前的基线）构建旧二进制 =="
  mkdir -p "$WORK/oldsrc"
  git archive "$OLD_REF" | tar -x -C "$WORK/oldsrc" \
    || { echo "git archive $OLD_REF 失败；可显式传入旧二进制或设置 MIXED_OLD_REF"; exit 1; }
  ( cd "$WORK/oldsrc" && CGO_ENABLED=0 go build -trimpath -o "$WORK/bridge-old" ./cmd/bridge ) \
    || { echo "旧二进制构建失败"; exit 1; }
  OLD="$WORK/bridge-old"
fi
[ -x "$NEW" ] && [ -x "$OLD" ] || { echo "二进制不存在"; exit 2; }
echo "新: $NEW ($("$NEW" version))"
echo "旧: $OLD ($("$OLD" version))"
NEW_VER=$("$NEW" version | awk '{print $2}')
OLD_VER=$("$OLD" version | awk '{print $2}')

# wscheck 来自当前工作区，作为"浏览器/pi 会话"的代表客户端。
CGO_ENABLED=0 go build -o "$WORK/wscheck" ./cmd/wscheck || exit 1

PASS=0; FAIL=0
ok()  { echo "  ok   $1"; PASS=$((PASS+1)); }
bad() { echo "  FAIL $1"; FAIL=$((FAIL+1)); }
ck()  { if [ "$2" = "$3" ]; then ok "$1"; else bad "$1  期望[$3] 实际[$2]"; fi; }

TOKEN="mixed-regress-token-0123456789abcdef"
ROOT="$WORK/root"; mkdir -p "$ROOT"

# written 命令pid... —— 进程累计写出的字节数（/proc/pid/io 的 wchar，含 socket 写）
written() {
  local p total=0
  for p in "$@"; do
    total=$((total + $(awk '/^wchar:/{print $2}' /proc/$p/io 2>/dev/null || echo 0)))
  done
  echo "$total"
}

# idle_traffic 秒 命令pid... —— 空闲窗口内新写出的字节数。
# 窗口必须覆盖 v1 的 20s 心跳：否则"风暴尚未开始"会被误读成"没有风暴"。
idle_traffic() {
  local secs=$1; shift
  local before after
  before=$(written "$@")
  sleep "$secs"
  after=$(written "$@")
  echo $((after - before))
}

# run_combo 名称 relay二进制 serve二进制 期望mux
run_combo() {
  local name=$1 relaybin=$2 servebin=$3 wantmux=$4
  local rport=$5 bport=$6
  echo
  echo "== $name =="
  local cfg="$WORK/backends-$name.json"
  cat > "$cfg" <<JSON
{ "backends": [{"name":"agent","url":"http://127.0.0.1:$bport","token":"$TOKEN",
                "priority":100,"session":true,"exec":true,"max_concurrent":4}],
  "auto_push": false, "sync_pi_auth": false, "fallback_local": false, "health_ttl_s": 1 }
JSON
  RELAY_TOKEN="$TOKEN" "$relaybin" relay -listen "127.0.0.1:$rport" \
    -backend "agent=127.0.0.1:$bport" -token-env RELAY_TOKEN >> "$WORK/$name-relay.log" 2>&1 &
  local rpid=$!; PIDS="$PIDS $rpid"
  BRIDGE_TOKEN="$TOKEN" "$servebin" serve -connect "ws://127.0.0.1:$rport/v1/tunnel/register" \
    -name agent -roots "$ROOT,/tmp" -token-env BRIDGE_TOKEN -max-jobs 4 \
    -session-detach-grace 30s >> "$WORK/$name-serve.log" 2>&1 &
  local spid=$!; PIDS="$PIDS $spid"

  local up=0
  for _ in $(seq 1 60); do
    curl -fsS "http://127.0.0.1:$bport/v1/health" >/dev/null 2>&1 && { up=1; break; }
    sleep 0.1
  done
  [ "$up" = 1 ] && ok "执行端挂载（$relaybin + $servebin）" || { bad "执行端未能挂载"; tail -5 "$WORK/$name-"*.log; return; }

  # 协商结果。旧二进制不打印 mux 标记，所以只验证"新的一侧"看到的版本，
  # 以及"没有任何一侧协商出 v2"（当其中一端是旧版时）。
  local muxlog
  muxlog=$(cat "$WORK/$name-relay.log" "$WORK/$name-serve.log" 2>/dev/null)
  if [ "$wantmux" = 2 ]; then
    case "$muxlog" in
      *"mux=v2"*) ok "隧道版本协商为 v2";;
      *) bad "隧道版本不是 v2：$(echo "$muxlog" | grep -o 'mux=v[0-9]' | sort -u | tr '\n' ' ')";;
    esac
  else
    case "$muxlog" in
      *"mux=v2"*) bad "有一端是旧版却协商出了 v2";;
      *) ok "未启用 v2（旧版一端把版本压回 v1）";;
    esac
    # 有新版参与时，它应明确记录自己降级到了 v1（旧↔旧没有新版，跳过）。
    if [ "$relaybin" = "$NEW" ] || [ "$servebin" = "$NEW" ]; then
      local newside
      if [ "$relaybin" = "$NEW" ]; then newside="$WORK/$name-relay.log"; else newside="$WORK/$name-serve.log"; fi
      case "$(cat "$newside" 2>/dev/null)" in
        *"mux=v1"*) ok "新版一侧记录为 v1 兼容模式";;
        *) bad "新版一侧没有记录 mux=v1：$(grep -o 'mux=v[0-9]' "$newside" | sort -u | tr '\n' ' ')";;
      esac
    fi
  fi

  # exec 往返。旧版 handleExec 先 Wait 再读 StdoutPipe，进程秒退时可能丢尾巴；
  # 这里留 200ms 给旧版读协程（验证的是隧道兼容，不是旧版已知缺陷）。
  local out
  out=$(BRIDGE_CONFIG="$cfg" "$NEW" exec -cwd /tmp -- /bin/sh -c 'echo mixed-ok; sleep 0.2' 2>&1)
  ck "exec 往返" "$out" "mixed-ok"

  # 3MiB 大负载（覆盖切片/流控在两种模式下的行为）。
  head -c 3145728 /dev/urandom > "$ROOT/blob.bin"
  local sum want
  sum=$(BRIDGE_CONFIG="$cfg" "$NEW" exec -cwd "$ROOT" -- sha256sum blob.bin 2>&1 | awk '{print $1}')
  want=$(sha256sum "$ROOT/blob.bin" | awk '{print $1}')
  ck "3MiB 文件校验经隧道" "$sum" "$want"

  # WS 双工会话。
  local wsout
  wsout=$(timeout 15 "$WORK/wscheck" "http://127.0.0.1:$bport" "$TOKEN" "$ROOT" 2>&1 | tail -1)
  ck "WS 会话双工" "$wsout" "WS_TUNNEL_OK"

  # session ps：新执行端应给出空表；旧执行端没有该端点，必须干净地报"不支持"而不是挂住。
  # 判断依据是端点本身是否可用（ERR 行），而不是 health：旧执行端同样会报告
  # session_resume=true，但它没有 /v1/sessions。
  local sess
  sess=$(BRIDGE_CONFIG="$cfg" "$NEW" session ps 2>&1)
  if echo "$sess" | grep -q "http 404"; then
    ok "旧执行端缺 /v1/sessions 时报错清晰"
  elif echo "$sess" | grep -q "无会话"; then
    ok "session ps 可用"
  else
    bad "session ps 输出异常: $(echo "$sess" | tr '\n' '|')"
  fi

  # 空闲流量：窗口覆盖 v1 的 20s 心跳。v1↔v1 的 ping 回弹会让写出的字节随窗口增长；
  # 只要有一端升级，空闲流量就只与心跳周期成正比（几百字节量级）。
  local bytes
  bytes=$(idle_traffic 25 "$rpid" "$spid")
  echo "  空闲 25s 写出的字节：relay+serve = ${bytes}B"
  if [ "$wantmux" = 2 ] || [ "$relaybin" = "$NEW" ] || [ "$servebin" = "$NEW" ]; then
    [ "$bytes" -lt 65536 ] && ok "空闲流量为常数级" || bad "空闲 25s 写出 ${bytes}B，疑似 ping 回弹"
  else
    [ "$bytes" -ge 65536 ] && echo "  （基线）旧↔旧：${bytes}B，确认回弹存在" \
      || echo "  （基线）旧↔旧：${bytes}B，本机未观察到回弹（不影响其它断言）"
  fi

  # 断联：执行端退出后后端立即 503。
  kill "$spid" 2>/dev/null; wait "$spid" 2>/dev/null
  local code=000
  for _ in $(seq 1 30); do
    code=$(curl -s -o /dev/null -w '%{http_code}' --max-time 2 "http://127.0.0.1:$bport/v1/health" 2>/dev/null || echo 000)
    [ "$code" = 503 ] && break
    sleep 0.1
  done
  ck "断联后后端 503" "$code" "503"
  kill "$rpid" 2>/dev/null; wait "$rpid" 2>/dev/null
}

# 端口与线上（18880/19001）及其他脚本错开。
run_combo "new-new" "$NEW" "$NEW" 2 18896 19016
run_combo "old-relay" "$OLD" "$NEW" 1 18897 19017
run_combo "old-serve" "$NEW" "$OLD" 1 18898 19018
run_combo "old-old" "$OLD" "$OLD" 1 18899 19019

echo
echo "===== 混跑回测: 通过 $PASS / 失败 $FAIL ====="
[ "$FAIL" = 0 ] || { for f in "$WORK"/*.log; do echo "--- $f ---"; tail -20 "$f"; done; }
[ "$FAIL" = 0 ]
