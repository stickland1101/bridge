#!/usr/bin/env bash
# Acceptance: deploy manifest schema and precheck share the tri-state
# PASS/FAIL/UNKNOWN contract. UNKNOWN values must be accepted by the schema,
# parked by precheck (exit 2), never rejected as FAIL and never graded PASS.
set -euo pipefail

repo="${REPO_ROOT:-$(cd "$(dirname "$0")/.." && pwd)}"
work="$(mktemp -d "${TMPDIR:-/tmp}/deploy-manifest-accept.XXXXXX")"
trap 'rm -rf "$work"' EXIT
bin="$work/deploy-manifest"
(cd "$repo" && go build -o "$bin" ./cmd/deploy-manifest)

obs="$work/obs"
mkdir -p "$obs/conf"
for name in bridge_image acp_remote lease_bin local_bin colab_harness; do
  printf '%s-bytes\n' "$name" >"$obs/$name"
  printf '%s-v1\n' "$name" >"$obs/$name.version"
done
printf 'prod\n' >"$obs/conf/mode"
cat >"$obs/config-keys.json" <<'JSON'
[
  {"name": "BRIDGE_MODE", "source": "file:conf/mode"},
  {"name": "BRIDGE_TOKEN", "source": "env:DEPLOY_MANIFEST_ACCEPT_TOKEN"}
]
JSON
export DEPLOY_MANIFEST_ACCEPT_TOKEN="ghp_FAKE_ACCEPT_TOKEN_1234567890"

manifest="$work/manifest.json"
"$bin" build --out "$manifest" --observe-dir "$obs" --release-id rel-accept-01 \
  --created-at "2026-12-17T23:10:00Z" --known-good rel-prev >"$work/build.out"

set +e
"$bin" validate --manifest "$manifest" >"$work/validate-pass.out" 2>&1
vpass=$?
"$bin" precheck --manifest "$manifest" --observe-dir "$obs" >"$work/precheck-pass.out" 2>&1
ppass=$?
set -e
echo "VALIDATE_PASS_RC=$vpass"
echo "PRECHECK_PASS_RC=$ppass"

python3 - "$manifest" "$work/manifest-unknown.json" <<'PY'
import json, sys
src, dst = sys.argv[1], sys.argv[2]
with open(src, encoding="utf-8") as fh:
    m = json.load(fh)
for name, comp in m["components"].items():
    field = "tag" if name in ("bridge_image", "colab_harness") else "version"
    comp[field] = "UNKNOWN"
    comp["sha256"] = "UNKNOWN"
for key in m["config"]["keys"]:
    key["source"] = "UNKNOWN"
    key["hash"] = "UNKNOWN"
with open(dst, "w", encoding="utf-8") as fh:
    json.dump(m, fh, indent=2)
    fh.write("\n")
PY

set +e
"$bin" validate --manifest "$work/manifest-unknown.json" >"$work/validate-unknown.out" 2>&1
vunk=$?
"$bin" precheck --manifest "$work/manifest-unknown.json" --observe-dir "$obs" >"$work/precheck-unknown.out" 2>&1
punk=$?
set -e
echo "VALIDATE_UNKNOWN_RC=$vunk"
echo "PRECHECK_UNKNOWN_RC=$punk"

printf 'drifted\n' >"$obs/local_bin"
set +e
"$bin" precheck --manifest "$manifest" --observe-dir "$obs" >"$work/precheck-fail.out" 2>&1
pfail=$?
set -e
echo "PRECHECK_FAIL_RC=$pfail"

fail=0
if [ "$vpass" -ne 0 ] || ! grep -q '^MANIFEST_VALID' "$work/validate-pass.out"; then
  echo "FAIL: valid manifest validate rc=$vpass: $(cat "$work/validate-pass.out")" >&2
  fail=1
fi
if [ "$ppass" -ne 0 ] || ! grep -q '^PRECHECK PASS' "$work/precheck-pass.out"; then
  echo "FAIL: valid manifest precheck rc=$ppass: $(cat "$work/precheck-pass.out")" >&2
  fail=1
fi
if [ "$vunk" -ne 0 ] || ! grep -q '^MANIFEST_VALID' "$work/validate-unknown.out"; then
  echo "FAIL: schema rejected UNKNOWN rc=$vunk: $(cat "$work/validate-unknown.out")" >&2
  fail=1
fi
if [ "$punk" -ne 2 ] || ! grep -q '^PRECHECK UNKNOWN' "$work/precheck-unknown.out"; then
  echo "FAIL: precheck did not park UNKNOWN at rc=2 (rc=$punk): $(cat "$work/precheck-unknown.out")" >&2
  fail=1
fi
if grep -q '^PRECHECK PASS' "$work/precheck-unknown.out"; then
  echo "FAIL: UNKNOWN graded PASS" >&2
  fail=1
fi
if [ "$pfail" -ne 1 ] || ! grep -q '^PRECHECK FAIL' "$work/precheck-fail.out"; then
  echo "FAIL: drift did not grade FAIL at rc=1 (rc=$pfail): $(cat "$work/precheck-fail.out")" >&2
  fail=1
fi
if [ "$fail" -ne 0 ]; then
  exit 1
fi
echo "PASS: schema accepts UNKNOWN; precheck tri-state PASS=0 FAIL=1 UNKNOWN=2 parks UNKNOWN"
