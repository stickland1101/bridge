#!/usr/bin/env bash
# Acceptance for fix/deploy-manifest-fivepiece-20261219.
# Exercises the real deploy-manifest CLI: missing pins must stay UNKNOWN/FAIL
# (never PASS), adding explicit pins must verify observed artifacts and PASS,
# and existing manifests without pins must keep validating.
set -euo pipefail

repo="${REPO_ROOT:-$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)}"
base_tmp="${TMPDIR:-/tmp}"
work="$(mktemp -d "$base_tmp/deploy-manifest-fivepiece.XXXXXX")"
cleanup() { rm -rf "$work"; }
trap cleanup EXIT

dm="$work/deploy-manifest"
echo "STEP build deploy-manifest"
(cd "$repo" && go build -o "$dm" ./cmd/deploy-manifest)
echo "BUILD_DEPLOY_MANIFEST_RC=0"

fixture="$work/fixture"
empty="$work/empty-observe"
mkdir -p "$fixture" "$empty"
for name in bridge_image acp_remote lease_bin local_bin colab_harness; do
  printf 'fivepiece-%s-prod-bytes\n' "$name" > "$fixture/$name"
  printf 'fivepiece-%s-v1\n' "$name" > "$fixture/$name.version"
done

python3 - "$fixture" "$work/pin-full.json" "$work/pin-partial.json" <<'PY'
import hashlib, json, os, sys
fixture, full_path, partial_path = sys.argv[1:4]
tag_components = {"bridge_image", "colab_harness"}
components = {}
for name in ("bridge_image", "acp_remote", "lease_bin", "local_bin", "colab_harness"):
    with open(os.path.join(fixture, name), "rb") as fh:
        digest = hashlib.sha256(fh.read()).hexdigest()
    with open(os.path.join(fixture, name + ".version"), encoding="utf-8") as fh:
        value = fh.read().strip()
    entry = {
        "probe": "file",
        "source": os.path.join(fixture, name),
        "sha256": digest,
    }
    entry["tag" if name in tag_components else "version"] = value
    components[name] = entry
with open(full_path, "w", encoding="utf-8") as fh:
    json.dump({"version": 1, "components": components}, fh, indent=2)
    fh.write("\n")
partial = {"version": 1, "components": {k: v for k, v in components.items() if k != "lease_bin"}}
with open(partial_path, "w", encoding="utf-8") as fh:
    json.dump(partial, fh, indent=2)
    fh.write("\n")
PY

echo "STEP missing pin fixture cannot PASS"
set +e
"$dm" build --out "$work/no-pin.json" --observe-dir "$empty" \
  --release-id rel-no-pin --created-at 2026-12-19T00:00:00Z \
  --rollback-json '{}'
no_pin_build_rc=$?
set -e
echo "NO_PIN_BUILD_RC=$no_pin_build_rc"
[ "$no_pin_build_rc" -ne 0 ]

# A manifest whose values are UNKNOWN validates but prechecks UNKNOWN (rc=2).
existing="$repo/reports/bridge-beta-promote-integrate2-20261219-manifest.json"
set +e
"$dm" validate --manifest "$existing"
existing_validate_rc=$?
"$dm" precheck --manifest "$existing" --observe-dir "$empty"
existing_precheck_rc=$?
set -e
echo "EXISTING_VALIDATE_RC=$existing_validate_rc"
echo "EXISTING_PRECHECK_RC=$existing_precheck_rc"
[ "$existing_validate_rc" -eq 0 ]
[ "$existing_precheck_rc" -eq 2 ]

echo "STEP build with explicit pin file"
set +e
"$dm" build --out "$work/pinned.json" --observe-dir "$empty" \
  --release-id rel-pinned --created-at 2026-12-19T00:00:00Z \
  --pin-file "$work/pin-full.json" --rollback-json '{}'
pin_build_rc=$?
"$dm" validate --manifest "$work/pinned.json"
pin_validate_rc=$?
"$dm" precheck --manifest "$work/pinned.json" --observe-dir "$empty"
pin_precheck_rc=$?
set -e
echo "PIN_BUILD_RC=$pin_build_rc"
echo "PIN_VALIDATE_RC=$pin_validate_rc"
echo "PIN_PRECHECK_RC=$pin_precheck_rc"
[ "$pin_build_rc" -eq 0 ]
[ "$pin_validate_rc" -eq 0 ]
[ "$pin_precheck_rc" -eq 0 ]

echo "STEP partial pin parks the unpinned component UNKNOWN"
set +e
"$dm" build --out "$work/partial.json" --observe-dir "$empty" \
  --release-id rel-partial --created-at 2026-12-19T00:00:00Z \
  --pin-file "$work/pin-partial.json" --rollback-json '{}'
partial_build_rc=$?
"$dm" validate --manifest "$work/partial.json"
partial_validate_rc=$?
"$dm" precheck --manifest "$work/partial.json" --observe-dir "$empty"
partial_precheck_rc=$?
set -e
echo "PARTIAL_BUILD_RC=$partial_build_rc"
echo "PARTIAL_VALIDATE_RC=$partial_validate_rc"
echo "PARTIAL_PRECHECK_RC=$partial_precheck_rc"
[ "$partial_build_rc" -eq 0 ]
[ "$partial_validate_rc" -eq 0 ]
[ "$partial_precheck_rc" -eq 2 ]

echo "STEP pinned artifact drift is FAIL"
printf 'drifted-local-bin\n' > "$fixture/local_bin"
set +e
"$dm" precheck --manifest "$work/pinned.json" --observe-dir "$empty"
drift_precheck_rc=$?
set -e
echo "DRIFT_PRECHECK_RC=$drift_precheck_rc"
[ "$drift_precheck_rc" -eq 1 ]
printf 'fivepiece-local_bin-prod-bytes\n' > "$fixture/local_bin"

echo "STEP unreadable/missing pinned probe is UNKNOWN with evidence"
rm -f "$fixture/colab_harness"
set +e
"$dm" precheck --manifest "$work/pinned.json" --observe-dir "$empty" \
  > "$work/missing-probe.out" 2>&1
missing_probe_rc=$?
set -e
cat "$work/missing-probe.out"
echo "MISSING_PROBE_RC=$missing_probe_rc"
[ "$missing_probe_rc" -eq 2 ]
grep -q "UNKNOWN colab_harness" "$work/missing-probe.out"
grep -qi "probe" "$work/missing-probe.out"

echo "ACCEPTANCE_DEPLOY_MANIFEST_FIVEPIECE_RC=0"
