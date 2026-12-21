#!/usr/bin/env bash
# 黑盒验收：bridge exec 失败时，tasks.jsonl / `bridge tasks show` 必须带稳定
# error_code 与脱敏后的 stderr 尾部（用于真二进制冒烟与回归）。
set -euo pipefail

repo="$(cd "$(dirname "$0")/.." && pwd)"
work="$(mktemp -d "${TMPDIR:-/tmp}/bridge-obs-accept.XXXXXX")"
trap 'rm -rf "$work"' EXIT
bin="$work/bridge"
go build -o "$bin" "$repo/cmd/bridge"

cat >"$work/backends.json" <<'JSON'
{"backends":[{"name":"local","local":true}]}
JSON
tasks="$work/tasks.jsonl"
trace="obs-exec-$(date -u +%H%M%S)"
secret="sk-observability-secret-value-0123456789"

set +e
"$bin" exec -config "$work/backends.json" -tasks "$tasks" -trace "$trace" \
  -backend local -- /bin/sh -c \
  "printf '%s\n' 'upstream model 503 service unavailable' 'OPENAI_API_KEY=$secret' >&2; exit 1" \
  >"$work/stdout" 2>"$work/stderr"
rc=$?
set -e
echo "EXEC_RC=$rc"
if [ "$rc" -eq 0 ]; then
  echo "FAIL: fixture command unexpectedly succeeded" >&2
  exit 1
fi

show_json="$("$bin" tasks show "$trace" -tasks "$tasks" -json)"
show_text="$("$bin" tasks show "$trace" -tasks "$tasks")"
echo "TASKS_SHOW_TEXT_BEGIN"
printf '%s\n' "$show_text"
echo "TASKS_SHOW_TEXT_END"
echo "TASKS_SHOW_JSON=$show_json"

python3 - "$show_json" "$secret" <<'PY'
import json, sys
rec = json.loads(sys.argv[1])
secret = sys.argv[2]
missing = []
if rec.get("error_code") != "model_503":
    missing.append(f"error_code={rec.get('error_code')!r} (want 'model_503')")
tail = rec.get("stderr_tail") or ""
if "upstream model 503 service unavailable" not in tail:
    missing.append(f"stderr_tail missing fixture text: {tail!r}")
if "OPENAI_API_KEY=<redacted>" not in tail:
    missing.append(f"stderr_tail not redacted with shared rule: {tail!r}")
if secret in json.dumps(rec):
    missing.append("raw secret leaked into task record")
if missing:
    print("FAIL: " + "; ".join(missing), file=sys.stderr)
    sys.exit(1)
print("PASS: error_code and redacted stderr_tail visible via bridge tasks")
PY
