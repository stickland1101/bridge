#!/usr/bin/env bash
# 在任意可访问 Docker daemon 的宿主机上跑一次分发端 + 执行端冒烟测试：
#   1) relay 空载健康；
#   2) executor 用同一 token 注册；
#   3) /v1/agents 能看到 agent；
#   4) 后端端口转发到执行端（未鉴权请求返回 401/403 而不是 503）；
#   5) 执行端 workspace 可写。
#
# 用法：
#   RELAY_IMAGE=bridge-relay:local EXECUTOR_IMAGE=bridge-executor:local \
#     bash deploy/docker/smoke-test.sh
#
# 只创建带随机后缀的临时容器/网络/卷，退出时全部清理。
set -euo pipefail

RELAY_IMAGE="${RELAY_IMAGE:-bridge-relay:local}"
EXECUTOR_IMAGE="${EXECUTOR_IMAGE:-bridge-executor:local}"
SUFFIX="$$"
NET="bridge-smoke-net-$SUFFIX"
RELAY="bridge-smoke-relay-$SUFFIX"
EXEC="bridge-smoke-exec-$SUFFIX"
VOL="bridge-smoke-home-$SUFFIX"
WORK="$(mktemp -d /tmp/bridge-smoke-work.XXXXXX)"
chmod 0777 "$WORK"   # executor 里的 bridge(10001) 需要可写
TOKEN="$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')"

cleanup() {
  docker rm -f "$RELAY" "$EXEC" >/dev/null 2>&1 || true
  docker volume rm "$VOL" >/dev/null 2>&1 || true
  docker network rm "$NET" >/dev/null 2>&1 || true
  rm -rf "$WORK"
}
trap cleanup EXIT

fail() {
  echo "SMOKE-FAIL: $*" >&2
  echo "--- relay logs ---" >&2
  docker logs --tail 40 "$RELAY" >&2 2>&1 || true
  echo "--- executor logs ---" >&2
  docker logs --tail 40 "$EXEC" >&2 2>&1 || true
  exit 1
}

echo "== create network =="
docker network create --internal "$NET" >/dev/null

echo "== start relay ($RELAY_IMAGE) =="
docker run -d --pull=never --memory=128m --init --name "$RELAY" --network "$NET" \
  -e RELAY_TOKEN="$TOKEN" \
  -e RELAY_LISTEN=:8780 \
  -e RELAY_BACKENDS=agent=:19001 \
  "$RELAY_IMAGE" >/dev/null

for _ in $(seq 1 20); do
  if docker exec "$RELAY" wget -q -T 2 -O /dev/null http://127.0.0.1:8780/v1/health 2>/dev/null; then
    break
  fi
  sleep 0.5
done
docker exec "$RELAY" wget -q -T 2 -O /dev/null http://127.0.0.1:8780/v1/health \
  || fail "relay /v1/health not reachable"

echo "== start executor ($EXECUTOR_IMAGE) =="
docker run -d --pull=never --memory=256m --init --name "$EXEC" --network "$NET" \
  -e BRIDGE_TOKEN="$TOKEN" \
  -e BRIDGE_CONNECT="ws://$RELAY:8780/v1/tunnel/register" \
  -e BRIDGE_NAME=agent \
  -e BRIDGE_ROOTS=/work,/tmp \
  -e BRIDGE_CHILD_HOME=/work/.home \
  -v "$WORK:/work" \
  -v "$VOL:/home/bridge" \
  --read-only \
  --tmpfs /tmp \
  --cap-drop ALL \
  --security-opt no-new-privileges:true \
  "$EXECUTOR_IMAGE" >/dev/null

agents=""
for _ in $(seq 1 30); do
  agents="$(docker exec "$RELAY" wget -q -T 2 -O - http://127.0.0.1:8780/v1/agents 2>/dev/null || true)"
  if printf '%s' "$agents" | grep -q '"count":1'; then
    break
  fi
  sleep 1
done
printf '%s' "$agents" | grep -q '"count":1' || fail "executor did not register: $agents"
printf '%s' "$agents" | grep -q '"name":"agent"' || fail "agent name missing: $agents"
echo "agents: $agents"

echo "== backend forwarding =="
headers="$(docker exec "$RELAY" wget -S -O /dev/null http://127.0.0.1:19001/v1/sysinfo 2>&1 || true)"
printf '%s' "$headers" | grep -qE 'HTTP/1\.1 (401|403|400)' \
  || fail "backend port did not reach executor (expected 4xx, got: $(printf '%s' "$headers" | head -3))"

echo "== executor workspace write =="
docker exec --user 10001 "$EXEC" sh -c 'echo SMOKE-OK > /work/smoke-test.txt' \
  || fail "workspace not writable by uid 10001"
grep -q SMOKE-OK "$WORK/smoke-test.txt" || fail "workspace write not visible on host"

echo "== health status =="
for _ in $(seq 1 20); do
  rs="$(docker inspect -f '{{.State.Health.Status}}' "$RELAY" 2>/dev/null || echo unknown)"
  es="$(docker inspect -f '{{.State.Health.Status}}' "$EXEC" 2>/dev/null || echo unknown)"
  [ "$rs" = healthy ] && [ "$es" = healthy ] && break
  sleep 1
done
echo "relay=$rs executor=$es"

[ "$rs" = healthy ] || fail "relay healthcheck not healthy ($rs)"
[ "$es" = healthy ] || fail "executor healthcheck not healthy ($es)"

echo "SMOKE-OK"
