#!/bin/sh
# SSH host key pinning（替代 StrictHostKeyChecking=accept-new 的 TOFU）。
#
# 问题：accept-new 会在首次连接时无条件信任对方出示的 host key，
# 中间人只要抢在第一次连接前就能永久冒充执行端；之后每次连接都不再校验。
# 改成 pin 方案后：
#   1. 首次运行用 ssh-keyscan 拉取执行端 host key，写入 ~/.ssh/known_hosts（0600）；
#   2. 校验：key 必须能过 ssh-keygen -lf 解析；若设置了
#      EXPECTED_HOST_FINGERPRINT（形如 SHA256:xxxx，可从已信任的 known_hosts
#      用 `ssh-keygen -lv -F <host> -f ~/.ssh/known_hosts` 查到），必须逐个比对，
#      不匹配拒绝写入；
#   3. 之后所有连接用 StrictHostKeyChecking=yes + 该 known_hosts 文件。
#
# 首次 pin 仍是 TOFU（没有带外指纹可供比对时，只能信任当次扫描结果），
# 但风险窗口从“每次 accept-new”收敛到“首次 pin 的那一次”，且 pin 住之后
# 中间人换 key 会立刻导致连接失败而不是静默接受。生产上应在首次部署时
# 把 EXPECTED_HOST_FINGERPRINT 写进部署环境做带外校验。
#
# 用法（被调用方 source 本文件后）：
#   ensure_known_hosts <host> [port]   # 默认端口 22
#   ssh_known_hosts_args               # 输出可直接拼进 ssh 命令行的 -o 参数
#
# 幂等：host 已在 known_hosts 里时直接返回 0，不重复扫描、不重复写。
# 失败时返回非零并打印原因到 stderr；调用方决定是重试还是告警——
# 不要在 helper 里静默回落到 accept-new，那会把 pin 方案悄悄作废。

# 可覆盖：known_hosts 位置（测试用临时 HOME 时很有用）。
: "${SSH_KNOWN_HOSTS_FILE:=$HOME/.ssh/known_hosts}"

# ensure_known_hosts HOST [PORT]
ensure_known_hosts() {
  _host=$1
  _port=${2:-22}
  if [ -z "$_host" ]; then
    echo "ensure_known_hosts: host 为空" >&2
    return 2
  fi

  # 已 pin 住就复用（ssh-keygen -F 能处理 hashed 主机名）。
  if [ -f "$SSH_KNOWN_HOSTS_FILE" ] && ssh-keygen -F "$_host" -f "$SSH_KNOWN_HOSTS_FILE" >/dev/null 2>&1; then
    return 0
  fi

  _tmp=$(mktemp) || return 1
  # 最多扫 3 次：单次 keyscan 失败多半是瞬时网络抖动；3 次都失败就 fail-closed，
  # 让调用方按自己的重试节拍再来，不要带着没 pin 的 key 继续连。
  _ok=0
  _i=0
  while [ "$_i" -lt 3 ]; do
    if ssh-keyscan -p "$_port" -t ed25519,rsa,ecdsa "$_host" >"$_tmp" 2>/dev/null && [ -s "$_tmp" ]; then
      _ok=1
      break
    fi
    _i=$(( _i + 1 ))
    sleep 2
  done
  if [ "$_ok" -ne 1 ]; then
    echo "ensure_known_hosts: ssh-keyscan $_host:$_port 3 次均失败，拒绝连接（fail-closed）" >&2
    rm -f "$_tmp"
    return 1
  fi

  # 校验 1：扫到的 key 必须能解析出指纹，否则可能是截断/伪造输出。
  if ! ssh-keygen -lf "$_tmp" >/dev/null 2>&1; then
    echo "ensure_known_hosts: ssh-keyscan 输出无法解析指纹，拒绝写入" >&2
    rm -f "$_tmp"
    return 1
  fi
  # 校验 2：带外指纹（若提供）必须全部命中，否则拒绝写入。
  if [ -n "${EXPECTED_HOST_FINGERPRINT:-}" ]; then
    for _fp in $EXPECTED_HOST_FINGERPRINT; do
      if ! ssh-keygen -lf "$_tmp" | grep -q -- "$_fp"; then
        echo "ensure_known_hosts: 扫描到的 host key 指纹与 EXPECTED_HOST_FINGERPRINT 不匹配（$_fp），拒绝写入——可能是中间人或执行端重装" >&2
        rm -f "$_tmp"
        return 1
      fi
    done
  else
    # 无带外指纹：首次 pin 是 TOFU，把指纹打出来，方便运维事后核对。
    echo "ensure_known_hosts: 首次 pin $_host（TOFU，未设 EXPECTED_HOST_FINGERPRINT）：$(ssh-keygen -lf "$_tmp" | tr '\n' ';')" >&2
  fi

  mkdir -p "$(dirname "$SSH_KNOWN_HOSTS_FILE")"
  chmod 700 "$(dirname "$SSH_KNOWN_HOSTS_FILE")" 2>/dev/null || true
  touch "$SSH_KNOWN_HOSTS_FILE"
  chmod 600 "$SSH_KNOWN_HOSTS_FILE"
  cat "$_tmp" >>"$SSH_KNOWN_HOSTS_FILE"
  rm -f "$_tmp"
  return 0
}

# ssh_known_hosts_args：输出 pin 方案的 ssh 参数（供脚本拼进 ssh 命令行）。
ssh_known_hosts_args() {
  printf '%s' "-o StrictHostKeyChecking=yes -o UserKnownHostsFile=$SSH_KNOWN_HOSTS_FILE"
}
