#!/bin/sh
# executor-link 入口：确保配置文件存在（缺失=无目标=空转且健康），再 exec 常驻服务。
# 目标清单 / 转发 / 路径镜像全走这份配置，运行期不认任何硬编码主机。
# 接入新执行端：编辑宿主 /home/collin/.config/bridge/executor-link.yaml 即可，
# 无需重建镜像；改完 `docker compose restart executor-link` 生效。
set -eu

CFG="${BRIDGE_EXECUTOR_LINK:-/home/bridge/.config/bridge/executor-link.yaml}"
if [ ! -f "$CFG" ]; then
  mkdir -p "$(dirname "$CFG")"
  # 空配置合法：无目标 → 服务空转且健康（不退出、不报错）。
  : >"$CFG"
  echo "executor-link: 未发现配置，创建空配置（无目标，空转健康）: $CFG" >&2
fi

exec bridge executor-link run -config "$CFG"