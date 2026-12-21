#!/bin/sh
# A2A 服务端（a2a-server）容器入口，供 control 镜像的 a2a-server service 使用。
#
# 职责（按顺序）：
#   1. 参数来源：优先透传 compose 的 command（"$@"），未给 command 时按 A2A_*
#      环境变量构造默认参数（便于 docker run 单独试跑）。
#   2. bearer 鉴权：a2a-server 现在强制要求 bearer 凭据（auth.go newBearerGuard
#      无 token 直接报错退出）。入口在 token 文件缺失/为空时给出**可操作**的
#      报错和生成命令，而不是让容器进入无声的崩溃循环。
#   3. 真实 ACP adapter：a2a-server 现在强制要求 -acp-command，否则报
#      "-acp-command is required to serve real ACP turns"。入口校验该命令存在
#      且可执行，并补齐 -acp-command / -acp-env-file 默认值。
#   4. 签名 key：用 -file-store-signing-key-file 传入，argv/ps 里只有文件路径，
#      不会出现 key 值；key 不可读时按既有设计退回临时随机 key 并告警。
#
# 安全：本脚本从不打印 token / key / adapter 凭据的值，只打印文件路径。
# 可测性：A2A_SERVER_BIN 可覆盖要 exec 的二进制（测试用，默认 /usr/local/bin/a2a-server）。
set -eu

log() { printf '%s a2a-entrypoint: %s\n' "$(date -u +%FT%TZ)" "$*" >&2; }
die() { log "ERROR: $*"; exit 1; }

SERVER_BIN="${A2A_SERVER_BIN:-/usr/local/bin/a2a-server}"

# 容器内路径：state volume 已把宿主 ~/.local/state/bridge 以同路径挂进来。
STATE_DIR=/home/bridge/.local/state/bridge
tokenfile="${A2A_BEARER_TOKEN_FILE:-$STATE_DIR/a2a/bearer-token}"
acpcommand="${A2A_ACP_COMMAND:-/opt/bridge/acp-bun/claude-agent-acp}"
acpenvfile="${A2A_ACP_ENV_FILE:-$STATE_DIR/a2a/acp.env}"
keyfile="${A2A_SIGNING_KEY_FILE:-$STATE_DIR/a2a-file-store-signing.key}"

# has_flag 判断 "$@" 里是否出现过某个 flag（支持 -flag value 与 -flag=value）。
has_flag() {
  want="$1"
  shift
  for a in "$@"; do
    [ "$a" = "$want" ] && return 0
    case "$a" in
      "$want"=*) return 0 ;;
    esac
  done
  return 1
}

# flag_value 打印某个 flag 的值；未给出则返回 1。调用方用 `|| true` 兜底。
flag_value() {
  want="$1"
  shift
  prev=''
  for a in "$@"; do
    if [ -n "$prev" ]; then
      printf '%s' "$a"
      return 0
    fi
    case "$a" in
      "$want") prev=1 ;;
      "$want"=*)
        printf '%s' "${a#"$want"=}"
        return 0
        ;;
    esac
  done
  return 1
}

# token 文件里至少要有一行有效 token（非空、非注释）；只检查形状，不打印内容。
token_file_has_value() {
  awk 'NF && $1 !~ /^#/ { found = 1 } END { exit(found ? 0 : 1) }' "$1"
}

if [ "$#" -gt 0 ]; then
  # compose command 已给出启动参数，原样保留。
  :
else
  addr="${A2A_ADDR:-127.0.0.1:18993}"
  backend="${A2A_BACKEND:-claude}"
  kind="${A2A_RUNTIME_KIND:-control}"
  rid="${A2A_RUNTIME_ID:-control-1}"
  taskdir="${A2A_TASK_STORE_DIR:-$STATE_DIR/a2a/taskstore}"
  filedir="${A2A_FILE_STORE_DIR:-$STATE_DIR/a2a/filestore}"
  set -- -addr "$addr" -backend "$backend" -runtime-kind "$kind" -runtime-id "$rid" \
      -task-store-dir "$taskdir" -file-store-dir "$filedir"
  [ -z "${A2A_RPC_PATH:-}" ]    || set -- "$@" -rpc-path "$A2A_RPC_PATH"
  [ -z "${A2A_PUBLIC_URL:-}" ]  || set -- "$@" -public-url "$A2A_PUBLIC_URL"
  [ -z "${A2A_CWD:-}" ]         || set -- "$@" -cwd "$A2A_CWD"
fi

# ---- bearer token（强制，缺失即明确报错并给生成命令） ----
if ! has_flag -bearer-token "$@"; then
  if ! has_flag -bearer-token-file "$@"; then
    set -- "$@" -bearer-token-file "$tokenfile"
  fi
  effective_token_file="$(flag_value -bearer-token-file "$@" || true)"
  [ -n "$effective_token_file" ] || die "-bearer-token-file 给定了但没有值"
  if [ ! -e "$effective_token_file" ]; then
    die "bearer token 文件不存在：$effective_token_file
  a2a-server 现在强制要求 bearer 凭据（见 cmd/a2a-server/auth.go），没有它进程会直接退出。
  在控制面宿主上生成（容器内 $effective_token_file 由 state volume 映射自宿主
  ~/.local/state/bridge/a2a/bearer-token；token 值不会被本脚本打印）：
    umask 077
    mkdir -p ~/.local/state/bridge/a2a
    python3 -c 'import secrets; print(secrets.token_urlsafe(32))' > ~/.local/state/bridge/a2a/bearer-token
    chmod 0600 ~/.local/state/bridge/a2a/bearer-token
  然后重启：docker compose -f deploy/docker/compose.control.yml up -d a2a-server
  验证：curl -fsS http://127.0.0.1:18993/healthz"
  fi
  [ -r "$effective_token_file" ] || die "bearer token 文件不可读：$effective_token_file（owner/mode 需让容器内 uid 1000 可读，建议 0600 且属主 collin）"
  token_file_has_value "$effective_token_file" \
    || die "bearer token 文件没有有效 token（空文件或只有注释）：$effective_token_file
  写入一个 token（值不会进 git，也不会被打印）：
    umask 077
    python3 -c 'import secrets; print(secrets.token_urlsafe(32))' > ~/.local/state/bridge/a2a/bearer-token
    chmod 0600 ~/.local/state/bridge/a2a/bearer-token"
  log "bearer token: file $effective_token_file (value not logged)"
else
  log "bearer token: inline -bearer-token (不建议：值会出现在 argv/ps；生产请用 -bearer-token-file)"
fi

# ---- ACP adapter（强制；镜像内已带 /opt/bridge/acp-bun/claude-agent-acp） ----
if ! has_flag -acp-command "$@"; then
  set -- "$@" -acp-command "$acpcommand"
fi
effective_acp_command="$(flag_value -acp-command "$@" || true)"
[ -n "$effective_acp_command" ] || die "-acp-command 给定了但没有值"
if [ ! -x "$effective_acp_command" ]; then
  die "ACP adapter 不可执行：$effective_acp_command
  a2a-server 必须用真实 ACP adapter 才能服务 turn。control 镜像在构建时把
  executor 阶段已校验过的 claude-agent-acp 发布包复制到 /opt/bridge/acp-bun，
  它需要宿主的 glibc（compose 已挂 /lib64、/lib/x86_64-linux-gnu、/etc/ld.so.cache）。
  处理：用仓库 Dockerfile 的 control target 重建镜像（不要手工改容器内文件），
  或显式传 -acp-command 指向镜像内/只读挂载进来的 adapter。"
fi
log "acp adapter: $effective_acp_command"

# ---- ACP env 文件（可选但真实 turn 需要；缺失时创建一个空的 0600 文件并告警） ----
if ! has_flag -acp-env-file "$@"; then
  set -- "$@" -acp-env-file "$acpenvfile"
fi
effective_acp_env="$(flag_value -acp-env-file "$@" || true)"
[ -n "$effective_acp_env" ] || die "-acp-env-file 给定了但没有值"
if [ ! -e "$effective_acp_env" ]; then
  # 不让缺凭据把整个 service 变成崩溃循环：先建空文件，让 /healthz 与 AgentCard
  # 可用；真实 turn 仍然需要 ANTHROPIC_* 等凭据写进这个文件。
  if mkdir -p "$(dirname "$effective_acp_env")" 2>/dev/null \
      && (umask 077; : > "$effective_acp_env") 2>/dev/null; then
    log "WARNING: ACP adapter env 文件不存在，已创建空文件 $effective_acp_env (0600)"
  else
    log "WARNING: ACP adapter env 文件不存在且无法创建：$effective_acp_env"
  fi
  log "WARNING: 真实 ACP turn 需要把凭据（如 ANTHROPIC_AUTH_TOKEN/ANTHROPIC_BASE_URL）写进该文件（0600）；在此之前 sendMessage 会失败，但 /healthz 与 AgentCard 正常"
fi
[ -r "$effective_acp_env" ] || die "ACP adapter env 文件不可读：$effective_acp_env（应为 0600，容器内 uid 1000 可读）"
if [ -s "$effective_acp_env" ]; then
  log "acp env: file $effective_acp_env (values not logged)"
else
  log "WARNING: acp env 文件为空：$effective_acp_env；真实 ACP turn 会因缺凭据失败"
fi

# 可选：确保 HOME 与 -cwd 指向可写目录（read_only rootfs + state volume）。
if [ -n "${HOME:-}" ]; then
  mkdir -p "$HOME" 2>/dev/null || log "WARNING: HOME 不可创建：$HOME（adapter/claude 可能无法写配置）"
fi
effective_cwd="$(flag_value -cwd "$@" || true)"
if [ -n "$effective_cwd" ]; then
  mkdir -p "$effective_cwd" 2>/dev/null || log "WARNING: -cwd 不可创建：$effective_cwd（真实 turn 需要在可写 workspace 里跑）"
fi

# ---- 签名 key（既有行为：不可读则退回临时随机 key，并显著告警） ----
if has_flag -file-store-signing-key "$@" || has_flag -file-store-signing-key-file "$@"; then
  # 已在 command 里显式给出（文件路径或内联 key），值不进日志。
  log "signing key: provided in command (value not logged)"
elif [ -n "$keyfile" ] && [ -r "$keyfile" ]; then
  set -- "$@" -file-store-signing-key-file "$keyfile"
  log "signing key: file $keyfile"
else
  log "WARNING: signing key file unreadable (${keyfile:-unset}); using ephemeral random key, signed URLs die on restart"
fi

exec "$SERVER_BIN" "$@"
