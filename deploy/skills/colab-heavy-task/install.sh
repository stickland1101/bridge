#!/usr/bin/env bash
# Install the colab-heavy-task skill for Claude Code and pi.
#
#   install.sh --local      # ~/.claude/skills + ~/.pi/agent/skills
#   install.sh --project    # <repo>/.claude/skills + <repo>/.pi/skills (codeg/remote)
#   install.sh --agent      # remote pi agent home (/work/.home/.pi/agent/skills)
#   install.sh --colab      # running Colab runtime (/work, /tmp, project dirs)
#   install.sh --all
#   install.sh --status | --uninstall
set -euo pipefail

SKILL_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
HOME_DIR="${HOME:-/home/collin}"
REPO="${BRIDGE_REPO:-/home/collin/bridge}"
BRIDGE="${BRIDGE_BIN:-/home/collin/.local/bin/bridge}"

DO_LOCAL=0 DO_PROJECT=0 DO_AGENT=0 DO_COLAB=0
ACTION=install

usage() {
  sed -n '2,12p' "$0" | sed 's/^# \{0,1\}//'
}

while [ $# -gt 0 ]; do
  case "$1" in
    --local) DO_LOCAL=1 ;;
    --project) DO_PROJECT=1 ;;
    --agent) DO_AGENT=1 ;;
    --colab) DO_COLAB=1 ;;
    --all) DO_LOCAL=1; DO_PROJECT=1; DO_AGENT=1; DO_COLAB=1 ;;
    --status) ACTION=status ;;
    --uninstall) ACTION=uninstall ;;
    --repo) REPO="${2:?--repo needs a path}"; shift ;;
    --repo=*) REPO="${1#*=}" ;;
    --bridge) BRIDGE="${2:?--bridge needs a path}"; shift ;;
    --bridge=*) BRIDGE="${1#*=}" ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
  shift
done

[ -f "$SKILL_DIR/SKILL.md" ] || { echo "skill source missing: $SKILL_DIR" >&2; exit 2; }
if [ "$ACTION" = install ] && [ "$DO_LOCAL$DO_PROJECT$DO_AGENT$DO_COLAB" = "0000" ]; then
  DO_LOCAL=1; DO_PROJECT=1
fi

LOCAL_DIRS=("$HOME_DIR/.claude/skills/colab-heavy-task" "$HOME_DIR/.pi/agent/skills/colab-heavy-task")
PROJECT_DIRS=("$REPO/.claude/skills/colab-heavy-task" "$REPO/.pi/skills/colab-heavy-task")
AGENT_SKILLS=("/work/.home/.pi/agent/skills" "/work/bridge/.pi/skills" "/work/bridge/.claude/skills" "/work/.home/.claude/skills")
COLAB_SKILLS=("/work/.home/.pi/agent/skills" "/tmp/.pi/agent/skills" "/tmp/.claude/skills" "/work/bridge/.pi/skills" "/work/bridge/.claude/skills")

install_tree() {
  local dest="$1"
  mkdir -p "$dest/scripts"
  install -m 0644 "$SKILL_DIR/SKILL.md" "$dest/SKILL.md"
  install -m 0755 "$SKILL_DIR"/scripts/*.sh "$dest/scripts/"
  echo "installed $dest"
}

remove_tree() {
  rm -rf "$1"
  echo "removed $1"
}

remote_install() {
  local backend="$1"; shift
  local dirs=("$@")
  local tmp b64
  tmp="$(mktemp -d)"
  tar -C "$(dirname "$SKILL_DIR")" -czf "$tmp/skill.tgz" colab-heavy-task
  b64="$(base64 -w0 "$tmp/skill.tgz")"
  rm -rf "$tmp"
  "$BRIDGE" exec -backend "$backend" -cwd /work -timeout 180 -- /bin/sh -lc "
    set -e
    mkdir -p /tmp/colab-skill
    printf %s '$b64' | base64 -d | tar -C /tmp/colab-skill -xzf -
    for d in ${dirs[*]}; do
      mkdir -p \"\$d\"
      rm -rf \"\$d/colab-heavy-task\"
      cp -a /tmp/colab-skill/colab-heavy-task \"\$d/colab-heavy-task\"
    done
    echo installed:$backend
  "
}

remote_remove() {
  local backend="$1"; shift
  local dirs=("$@")
  "$BRIDGE" exec -backend "$backend" -cwd /work -timeout 120 -- /bin/sh -lc "
    for d in ${dirs[*]}; do rm -rf \"\$d/colab-heavy-task\"; done
    echo removed:$backend
  "
}

show_status() {
  local d
  echo "== local =="
  for d in "${LOCAL_DIRS[@]}"; do
    [ -f "$d/SKILL.md" ] && echo "ok $d" || echo "missing $d"
  done
  echo "== project =="
  for d in "${PROJECT_DIRS[@]}"; do
    [ -f "$d/SKILL.md" ] && echo "ok $d" || echo "missing $d"
  done
  echo "== agent backend =="
  if "$BRIDGE" status 2>/dev/null | awk '$1=="agent" && $3=="yes"{found=1} END{exit !found}'; then
    "$BRIDGE" exec -backend agent -cwd /work -timeout 60 -- /bin/sh -lc \
      'for d in /work/.home/.pi/agent/skills /work/bridge/.pi/skills /work/bridge/.claude/skills /work/.home/.claude/skills; do [ -f "$d/colab-heavy-task/SKILL.md" ] && echo "ok $d" || echo "missing $d"; done' 2>/dev/null || echo "agent unreachable"
  else
    echo "agent unavailable"
  fi
  echo "== colab =="
  if "$BRIDGE" sched colab 2>/dev/null | grep -q 'admit: *true'; then
    "$BRIDGE" exec -backend colab -cwd /work -timeout 60 -- /bin/sh -lc \
      'for d in /work/.home/.pi/agent/skills /tmp/.pi/agent/skills /tmp/.claude/skills /work/bridge/.pi/skills /work/bridge/.claude/skills; do [ -f "$d/colab-heavy-task/SKILL.md" ] && echo "ok $d" || echo "missing $d"; done' 2>/dev/null || echo "colab unreachable"
  else
    echo "colab lease not active (skipped)"
  fi
}

case "$ACTION" in
  status) show_status; exit 0 ;;
  uninstall)
    for d in "${LOCAL_DIRS[@]}" "${PROJECT_DIRS[@]}"; do remove_tree "$d"; done
    "$BRIDGE" exec -backend agent -cwd /work -timeout 120 -- /bin/sh -lc '
      for d in /work/.home/.pi/agent/skills /work/bridge/.pi/skills /work/bridge/.claude/skills /work/.home/.claude/skills; do rm -rf "$d/colab-heavy-task"; done' 2>/dev/null || true
    if "$BRIDGE" sched colab 2>/dev/null | grep -q 'admit: *true'; then
      "$BRIDGE" exec -backend colab -cwd /work -timeout 120 -- /bin/sh -lc '
        for d in /work/.home/.pi/agent/skills /tmp/.pi/agent/skills /tmp/.claude/skills /work/bridge/.pi/skills /work/bridge/.claude/skills; do rm -rf "$d/colab-heavy-task"; done' 2>/dev/null || true
    fi
    echo "uninstalled"
    exit 0 ;;
esac

if [ "$DO_LOCAL" = 1 ]; then
  for d in "${LOCAL_DIRS[@]}"; do install_tree "$d"; done
fi
if [ "$DO_PROJECT" = 1 ]; then
  for d in "${PROJECT_DIRS[@]}"; do install_tree "$d"; done
fi
if [ "$DO_AGENT" = 1 ]; then
  remote_install agent "${AGENT_SKILLS[@]}"
fi
if [ "$DO_COLAB" = 1 ]; then
  if "$BRIDGE" sched colab 2>/dev/null | grep -q 'admit: *true'; then
    remote_install colab "${COLAB_SKILLS[@]}"
  else
    echo "colab lease not active; skipped --colab (start/renew it and rerun)" >&2
  fi
fi
