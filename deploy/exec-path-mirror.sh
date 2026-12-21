#!/bin/bash
# 执行端绝对路径镜像：在 bridge serve 的 mount namespace 里把 /work bind 到
# /home/collin，使控制面绝对路径（/home/collin/<x>）在执行端原生
# Bash / Read / Write / Edit 里同样可用。
#
# 背景：执行端 bridge-runner.service 配置了 ProtectHome=yes，/home 是只读
# tmpfs；普通用户（runner，且 CapabilityBoundingSet= 为空）无法建挂载点。
# 只能由控制面 root SSH 进来，进入 serve 的 namespace 操作。
#
# 用法（控制面）：
#   ssh root@<executor> 'bash -s' < deploy/exec-path-mirror.sh
# 常驻：offload-keepalive.sh 每分钟调用；已镜像时立即返回，不产生输出。
# 幂等：serve 重启后 namespace 重建，下一次 keepalive 会重新建好。
set -u

SRC=/work
DST=/home/collin
SP=$(pgrep -f 'bridge[[:space:]]serve' | head -1)
if [ -z "$SP" ]; then
  echo "exec-path-mirror: bridge serve not running yet"
  exit 0
fi

exec nsenter -t "$SP" -m /bin/bash -s -- "$SRC" "$DST" <<'EOS'
set -u
src=$1
dst=$2
a=$(stat -c '%d:%i' "$src" 2>/dev/null) || { echo "exec-path-mirror: source $src missing"; exit 1; }
b=$(stat -c '%d:%i' "$dst" 2>/dev/null) || b=
if [ -n "$b" ] && [ "$a" = "$b" ]; then
  exit 0   # 已经是同一 inode（bind 就位）
fi

# 目标上有别的挂载（来源变过 / 旧镜像）：先卸掉，避免叠加。
if awk -v m="$dst" '$5==m {found=1} END {exit !found}' /proc/self/mountinfo; then
  umount "$dst" 2>/dev/null || true
fi

home_opts=$(awk '$5=="/home" {print $6; exit}' /proc/self/mountinfo)
was_ro=0
case ",$home_opts," in *,ro,*) was_ro=1 ;; esac

if ! mount -o remount,rw /home 2>/dev/null; then
  echo "exec-path-mirror: remount rw /home failed"
  exit 1
fi
mkdir -p "$dst" || { echo "exec-path-mirror: mkdir $dst failed"; exit 1; }
# ProtectHome 把 /home 设成 000；只放开"已知路径可穿越"，不允许列目录。
chmod 711 /home 2>/dev/null || true
if ! mount --bind "$src" "$dst"; then
  echo "exec-path-mirror: bind $src -> $dst failed"
  [ "$was_ro" = 1 ] && mount -o remount,ro /home 2>/dev/null || true
  exit 1
fi
# bind 子挂载不受父挂载 ro 影响；恢复 /home 原有的只读加固。
if [ "$was_ro" = 1 ]; then
  mount -o remount,ro /home 2>/dev/null || true
fi
echo "exec-path-mirror: $src -> $dst ok (pid=$PPID)"
EOS
