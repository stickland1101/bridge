#!/usr/bin/env bash
# Fail-closed acceptance for the InstaBox free canary (lane 0948).
#
# Local mode proves only the wiring that can run without an InstaBox account:
# source/lease classification, leased onboard planning, credential entry
# write-only path, model-listing probe, and ai.usage attribution.
#
# Real mode requires an evidence JSON produced by an actual InstaBox lane. It
# never turns missing evidence into PASS: absent/incomplete evidence prints
# UNKNOWN and exits 2. No credential value is ever read or printed here.
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
MODE=local
EVIDENCE=

usage() {
  cat <<'USAGE'
usage: acceptance-instabox-canary-next-20261223.sh [--local] [--real --evidence FILE]

  --local              run the hermetic wiring smoke (default)
  --real --evidence F  require a real-lane evidence JSON; missing/incomplete
                       evidence fails closed as UNKNOWN (rc=2)
USAGE
}

while [ $# -gt 0 ]; do
  case "$1" in
    --local) MODE=local; shift ;;
    --real) MODE=real; shift ;;
    --evidence) EVIDENCE=${2:-}; shift 2 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown arg: $1" >&2; usage >&2; exit 2 ;;
  esac
done

TMP=$(mktemp -d "${TMPDIR:-/tmp}/instabox-0948.XXXXXX")
trap 'rm -rf "$TMP"' EXIT
export TMPDIR="$TMP/tmp"
mkdir -p "$TMPDIR" "$TMP/home"
cd "$ROOT"

step() { printf '\n== %s ==\n' "$*"; }

step "focused wiring tests"
go test ./internal/execmodel ./internal/sched ./internal/executor ./internal/credevents
go test ./internal/credbroker -run 'TestAIInstaBoxEntryModelsChatUsage|TestAIKeyIssueAndChatDeductsQuota|TestAIModelsEndpointFiltersWhitelist' -timeout 120s
go test ./internal/dash -run 'TestCredInstaBoxEntryWriteOnly|TestCredProviderKeyImportNoEchoNoFingerprint' -timeout 120s

step "build bridge"
go build -o "$TMP/bridge" ./cmd/bridge

step "leased onboard dry-run (instabox)"
printf '{"version":1,"leases":[]}\n' > "$TMP/instabox-lease.json"
HOME="$TMP/home" "$TMP/bridge" executor onboard \
  -provider instabox -name instabox-canary \
  -lease-file "$TMP/instabox-lease.json" \
  -dry-run -json > "$TMP/onboard.json"
python3 - "$TMP/onboard.json" <<'PY'
import json, sys
doc = json.load(open(sys.argv[1]))
p = doc["plan"]["policy"]
assert doc.get("dry_run") is True, doc
assert p.get("kind") == "leased", p
assert p.get("provider") == "instabox", p
assert p.get("lease_file"), p
assert doc["plan"].get("register_path") == "/v1/tunnel/register-instabox", doc["plan"].get("register_path")
print("ONBOARD_PLAN=PASS kind=%s provider=%s register=%s lease_file=present" % (
    p["kind"], p["provider"], doc["plan"]["register_path"]))
PY

if [ "$MODE" = local ]; then
  step "result"
  echo "LOCAL_SMOKE=PASS (wiring only; real InstaBox lane remains UNKNOWN)"
  exit 0
fi

step "real-lane evidence"
if [ -z "$EVIDENCE" ] || [ ! -s "$EVIDENCE" ]; then
  echo "CANARY=UNKNOWN (no real-lane evidence file)"
  exit 2
fi
python3 - "$EVIDENCE" <<'PY'
import json, sys
path = sys.argv[1]
try:
    doc = json.load(open(path))
except Exception as exc:
    print("CANARY=UNKNOWN (evidence is not JSON: %s)" % exc)
    raise SystemExit(2)
problems = []
if doc.get("canary_status") != "PASS":
    problems.append("canary_status != PASS")
if doc.get("entry") != "cloud/instabox":
    problems.append("entry != cloud/instabox")
for key in ("upstream_probe", "chat"):
    v = doc.get(key) or {}
    if v.get("rc") != 0:
        problems.append("%s.rc != 0" % key)
usage = doc.get("usage_db") or {}
if usage.get("event") != "ai.usage" or usage.get("entry") != "cloud/instabox":
    problems.append("usage_db must be ai.usage for cloud/instabox")
shadow = doc.get("routing_shadow") or {}
if shadow.get("source") != "instabox" or shadow.get("enforce") is not False:
    problems.append("routing_shadow must be source=instabox enforce=false")
if problems:
    print("CANARY=UNKNOWN (" + "; ".join(problems) + ")")
    raise SystemExit(2)
print("CANARY=PASS lane=%s marker=%s" % (doc.get("lane", "?"), doc.get("marker", "?")))
PY
