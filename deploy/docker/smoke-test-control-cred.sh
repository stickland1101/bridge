#!/usr/bin/env bash
# 控制面镜像冒烟：证明 cred-key + cred-broker + cred-lease 真的在镜像里、
# 可执行、默认关闭，且没有把 lane 侧 helper、keystore、master key 或任何
# BRIDGE_CRED_* 开关烘进去。
#
# 用法：
#   CONTROL_IMAGE=bridge-control:local bash deploy/docker/smoke-test-control-cred.sh
#
# 前置：可访问 Docker daemon 的宿主机；镜像已构建（make docker-control）。
# 只创建临时容器，退出时清理；只生成一次性 32 字节 master key 到容器 tmpfs，
# 不读、不打印任何真实凭据或宿主上的 key。
set -euo pipefail

CONTROL_IMAGE="${CONTROL_IMAGE:-bridge-control:local}"
SUFFIX="$$"
CTR="bridge-control-cred-smoke-$SUFFIX"

cleanup() { docker rm -f "$CTR" >/dev/null 2>&1 || true; }
trap cleanup EXIT

fail() {
  echo "CONTROL-CRED-SMOKE-FAIL: $*" >&2
  docker rm -f "$CTR" >/dev/null 2>&1 || true
  exit 1
}

echo "== image =="
docker image inspect "$CONTROL_IMAGE" >/dev/null 2>&1 \
  || fail "image $CONTROL_IMAGE not found (build it with: make docker-control)"

IMG_SIZE="$(docker image inspect -f '{{.Size}}' "$CONTROL_IMAGE")"
echo "image=$CONTROL_IMAGE size=$((IMG_SIZE / 1024 / 1024))MiB (${IMG_SIZE}B)"

echo "== 1. control binaries present + executable, lane helper absent =="
docker run --rm --name "$CTR" --user 0:0 --entrypoint sh "$CONTROL_IMAGE" -c '
  set -e
  for b in cred-key cred-broker cred-lease acp-remote; do
    p="/usr/local/bin/$b"
    test -x "$p" || { echo "missing: $p" >&2; exit 1; }
    ls -l "$p"
  done
  for b in cred-git-helper; do
    p="/usr/local/bin/$b"
    if [ -e "$p" ]; then echo "unexpected lane-only binary on control: $p" >&2; exit 1; fi
  done
' || fail "control binaries are missing or lane-only binaries leaked into control"

echo "== 2. cred-key --help =="
docker run --rm --name "$CTR" --entrypoint /usr/local/bin/cred-key \
  "$CONTROL_IMAGE" --help >/dev/null 2>&1 \
  || fail "cred-key --help exited non-zero"

echo "== 3. cred-broker --help =="
docker run --rm --name "$CTR" --entrypoint /usr/local/bin/cred-broker \
  "$CONTROL_IMAGE" --help >/dev/null 2>&1 \
  || fail "cred-broker --help exited non-zero"

echo "== 4. cred-lease --help =="
docker run --rm --name "$CTR" --entrypoint /usr/local/bin/cred-lease \
  "$CONTROL_IMAGE" --help >/dev/null 2>&1 \
  || fail "cred-lease --help exited non-zero"

echo "== 5. cred-broker refuses to start without -config =="
set +e
OUT="$(docker run --rm --name "$CTR" --entrypoint /usr/local/bin/cred-broker \
        "$CONTROL_IMAGE" 2>&1)"
RC=$?
set -e
[ "$RC" -eq 2 ] || fail "cred-broker (no config) exit=$RC, want 2; output=$OUT"
echo "$OUT" | grep -q -- "-config is required" \
  || fail "cred-broker did not name the missing -config flag: $OUT"

echo "== 6. cred-key init-key writes a 32-byte 0600 key =="
docker run --rm --name "$CTR" --user 1000:1000 --tmpfs /tmp \
  --entrypoint sh "$CONTROL_IMAGE" -c '
  set -e
  umask 077
  /usr/local/bin/cred-key init-key -key-file /tmp/master.key >/dev/null
  test "$(stat -c %a /tmp/master.key)" = 600
  test "$(stat -c %s /tmp/master.key)" = 32
' || fail "cred-key init-key did not create a 32-byte 0600 key"

echo "== 7. no baked credential env / keystore / credential helper =="
ENV_JSON="$(docker image inspect -f '{{json .Config.Env}}' "$CONTROL_IMAGE")"
if printf '%s' "$ENV_JSON" | grep -q 'BRIDGE_CRED_'; then
  fail "image bakes a BRIDGE_CRED_* env: $ENV_JSON"
fi
docker run --rm --name "$CTR" --user 0:0 --entrypoint sh "$CONTROL_IMAGE" -c '
  set -e
  if find / -xdev \( -name ".git-credentials" -o -name "git-credentials" \
       -o -name "master.key" -o -name "cred-broker.json" \) 2>/dev/null | grep -q .; then
    echo "baked credential/config file found" >&2; exit 1
  fi
  for f in /etc/gitconfig /home/bridge/.gitconfig; do
    if [ -f "$f" ] && grep -q "credential" "$f"; then
      echo "credential helper baked into $f" >&2; exit 1
    fi
  done
' || fail "image bakes a credential file, key, broker config or helper"

echo "== 8. sizes =="
docker run --rm --name "$CTR" --user 0:0 --entrypoint sh "$CONTROL_IMAGE" -c \
  'du -h /usr/local/bin/cred-key /usr/local/bin/cred-broker /usr/local/bin/cred-lease /usr/local/bin/acp-remote' \
  || fail "could not record binary sizes"

echo "== 9. acp-remote carries the Stage4 dispatch wiring (ACP-REMOTE-CONTROL-IMAGE) =="
# 2026-12-14 线上阻塞：发布的 0.1.28 acp-remote 里没有 BRIDGE_CRED_DISPATCH，
# dispatch 注入的七值到不了 lane（canary lane 4934）。镜像里的这份必须带符号，
# 否则提取出来做成 tarball 也修不了任何东西。
docker run --rm --name "$CTR" --user 0:0 --entrypoint sh "$CONTROL_IMAGE" -c '
  set -e
  grep -aq BRIDGE_CRED_DISPATCH /usr/local/bin/acp-remote \
    || { echo "acp-remote has no BRIDGE_CRED_DISPATCH symbol" >&2; exit 1; }
  /usr/local/bin/acp-remote --help >/dev/null 2>&1 \
    || { echo "acp-remote --help exited non-zero" >&2; exit 1; }
' || fail "acp-remote is missing the dispatch switch or is not runnable"

echo "== 10. git present (cred-broker push needs it at runtime) =="
# CRED-CONTROL-IMAGE-1838: the transitional broker image carried git only by
# hand (bridge-control-git:sha-37f345c-git). The formal control stage must
# apk-install git and smoke it at build time; assert the built image runs it
# so a regression fails here instead of at broker-push time. Static pin:
# deploy/test_dockerfile_control_git.py.
docker run --rm --name "$CTR" --user 0:0 --entrypoint sh "$CONTROL_IMAGE" -c '
  set -e
  git --version
' || fail "git missing or not runnable in control image (broker push needs it)"

echo "CONTROL-CRED-SMOKE-OK: $CONTROL_IMAGE"
