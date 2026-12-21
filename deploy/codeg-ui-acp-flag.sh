#!/usr/bin/env bash
# Codeg UI workaround: custom:* agents are usable over ACP, but codeg-server
# computes is_acp_adapter=false for them, so the web UI hides the ACP view/badge.
#
# This patches the static web bundle check:
#   obj?.is_acp_adapter===!0
# to:
#   obj?.is_acp_adapter!==void 0
# i.e. "the API defined the field" (custom agents report false), which is enough
# for the UI to show the ACP controls. It does not touch the server binary.
#
# The web root is root-owned in the standard install; run with sudo:
#   sudo deploy/codeg-ui-acp-flag.sh --apply
#   sudo deploy/codeg-ui-acp-flag.sh --revert
#
# Revert also works after a codeg upgrade (the .bridge-acp-orig backups are
# kept next to the chunks; an upgrade replaces chunks, so re-run --apply).
set -euo pipefail

ROOT="/usr/local/share/codeg/web"
ACTION="dry-run"
while [ $# -gt 0 ]; do
  case "$1" in
    --web-root) ROOT="${2:?--web-root needs a directory}"; shift ;;
    --web-root=*) ROOT="${1#*=}" ;;
    --apply) ACTION=apply ;;
    --revert) ACTION=revert ;;
    --dry-run) ACTION=dry-run ;;
    -h|--help)
      sed -n '2,20p' "$0" | sed 's/^# \{0,1\}//'
      exit 0 ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
  shift
done

[ -d "$ROOT" ] || { echo "web root not found: $ROOT" >&2; exit 2; }
command -v python3 >/dev/null || { echo "python3 required" >&2; exit 2; }

python3 - "$ROOT" "$ACTION" <<'PY'
import os, sys
root, action = sys.argv[1], sys.argv[2]
OLD = "?.is_acp_adapter===!0"
NEW = "?.is_acp_adapter!==void 0"
backups = []
hits = []
for dirpath, _, files in os.walk(root):
    for name in files:
        if not name.endswith(".js"):
            continue
        p = os.path.join(dirpath, name)
        try:
            s = open(p, "r", encoding="utf-8", errors="surrogateescape").read()
        except OSError:
            continue
        if action == "revert":
            b = p + ".bridge-acp-orig"
            if os.path.exists(b):
                backups.append(b)
                raw = open(b, "rb").read()
                with open(p, "wb") as f:
                    f.write(raw)
                print("reverted", p)
            continue
        if OLD not in s:
            continue
        hits.append((p, s.count(OLD)))
        if action == "apply":
            b = p + ".bridge-acp-orig"
            if not os.path.exists(b):
                with open(b, "wb") as f:
                    f.write(s.encode("utf-8", "surrogateescape"))
            s2 = s.replace(OLD, NEW)
            with open(p, "w", encoding="utf-8", errors="surrogateescape") as f:
                f.write(s2)
            print("patched", p, "occurrences=", s.count(OLD), "backup=", b)
if action == "apply" and not hits:
    print("no matching web chunk; already patched or different codeg build")
    sys.exit(1 if os.environ.get("STRICT") == "1" else 0)
if action == "dry-run":
    if not hits:
        print("no matching web chunk under", root)
    for p, n in hits:
        print("would patch", p, "occurrences=", n)
    sys.exit(0)
PY
