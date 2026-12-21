#!/usr/bin/env bash
# lane（租约宿主）镜像冒烟：证明 cred-lease + cred-git-helper 真的在镜像里、
# 可执行、且默认关闭（零行为变化）。
#
# 用法：
#   LANE_IMAGE=bridge-lane:local bash deploy/docker/smoke-test-lane.sh
#
# 前置：可访问 Docker daemon 的宿主机；镜像已构建（make docker-lane）。
# 本脚本只创建临时容器，退出时清理；不推镜像、不读任何真实凭据
# （只用一个明显的占位票 cbt_placeholder_not_a_secret 验证 helper 的输出形状）。
#
# 校验项：
#   1) 两个二进制存在且可执行（0755）；
#   2) cred-lease 默认（BRIDGE_CRED_LEASE_BOOTSTRAP 关闭）打印 disabled 并 exit 0；
#   3) cred-lease --help 在开关打开时打印 usage；
#   4) cred-git-helper 无 BRIDGE_CRED_TOKEN 时对 get 不输出（降级为无凭据）；
#   5) cred-git-helper 带占位票时输出 username/password 两行；
#   6) 镜像里没有 .git-credentials / 预置 credential.helper；
#   7) 记录镜像体积与二进制体积。
set -euo pipefail

LANE_IMAGE="${LANE_IMAGE:-bridge-lane:local}"
SUFFIX="$$"
CTR="bridge-lane-smoke-$SUFFIX"
PLACEHOLDER_TOKEN="cbt_placeholder_not_a_secret"

cleanup() { docker rm -f "$CTR" >/dev/null 2>&1 || true; }
trap cleanup EXIT

fail() {
  echo "LANE-SMOKE-FAIL: $*" >&2
  docker rm -f "$CTR" >/dev/null 2>&1 || true
  exit 1
}

echo "== image =="
docker image inspect "$LANE_IMAGE" >/dev/null 2>&1 \
  || fail "image $LANE_IMAGE not found (build it with: make docker-lane)"

IMG_SIZE="$(docker image inspect -f '{{.Size}}' "$LANE_IMAGE")"
echo "image=$LANE_IMAGE size=$((IMG_SIZE / 1024 / 1024))MiB (${IMG_SIZE}B)"

echo "== 1. binaries present + executable =="
docker run --rm --name "$CTR" --user 0:0 --entrypoint sh "$LANE_IMAGE" -c '
  set -e
  for b in cred-lease cred-git-helper; do
    p="/usr/local/bin/$b"
    test -x "$p" || { echo "missing: $p" >&2; exit 1; }
    ls -l "$p"
  done
' || fail "cred-lease/cred-git-helper missing or not executable"

echo "== 2. cred-lease default off =="
OUT="$(docker run --rm --name "$CTR" --entrypoint /usr/local/bin/cred-lease \
        -e BRIDGE_CRED_LEASE_BOOTSTRAP= "$LANE_IMAGE" --help 2>&1)" \
  || fail "cred-lease --help (disabled) exited non-zero"
echo "$OUT"
echo "$OUT" | grep -q "disabled" || fail "cred-lease did not report disabled by default"

echo "== 2b. cred-lease inert with no args and switch off =="
docker run --rm --name "$CTR" --entrypoint /usr/local/bin/cred-lease "$LANE_IMAGE" \
  >/dev/null 2>&1 || fail "cred-lease (no args, switch off) exited non-zero"

echo "== 3. cred-lease --help with bootstrap on =="
OUT="$(docker run --rm --name "$CTR" --entrypoint /usr/local/bin/cred-lease \
        -e BRIDGE_CRED_LEASE_BOOTSTRAP=on "$LANE_IMAGE" --help 2>&1)" \
  || fail "cred-lease --help (enabled) exited non-zero"
echo "$OUT" | grep -q "usage: cred-lease" || fail "cred-lease --help printed no usage"

echo "== 4. cred-git-helper with no token prints nothing =="
OUT="$(printf '' | docker run --rm -i --name "$CTR" \
        --entrypoint /usr/local/bin/cred-git-helper -e BRIDGE_CRED_TOKEN= \
        "$LANE_IMAGE" get)" || fail "cred-git-helper (no token) exited non-zero"
[ -z "$OUT" ] || fail "cred-git-helper printed output without a token: $OUT"

echo "== 5. cred-git-helper with placeholder token =="
OUT="$(printf 'protocol=https\nhost=github.com\n\n' | docker run --rm -i --name "$CTR" \
        --entrypoint /usr/local/bin/cred-git-helper \
        -e BRIDGE_CRED_TOKEN="$PLACEHOLDER_TOKEN" "$LANE_IMAGE" get)" \
  || fail "cred-git-helper (placeholder token) exited non-zero"
echo "$OUT" | grep -q '^username=' || fail "helper output missing username"
echo "$OUT" | grep -q "^password=$PLACEHOLDER_TOKEN$" || fail "helper output missing password"

echo "== 6. no baked credential file / helper =="
docker run --rm --name "$CTR" --user 0:0 --entrypoint sh "$LANE_IMAGE" -c '
  set -e
  if find / -xdev \( -name ".git-credentials" -o -name "git-credentials" \) 2>/dev/null | grep -q .; then
    echo "baked credential file found" >&2; exit 1
  fi
  for f in /etc/gitconfig /home/bridge/.gitconfig; do
    if [ -f "$f" ] && grep -q "credential" "$f"; then
      echo "credential helper baked into $f" >&2; exit 1
    fi
  done
' || fail "image bakes a credential file or helper"

echo "== 7. sizes =="
docker run --rm --name "$CTR" --user 0:0 --entrypoint sh "$LANE_IMAGE" -c \
  'du -h /usr/local/bin/cred-lease /usr/local/bin/cred-git-helper' \
  || fail "could not record binary sizes"

echo "LANE-SMOKE-OK: $LANE_IMAGE"
