#!/usr/bin/env bash
# Build a single-file bundle of the MCP-patched pi-acp adapter.
#
# Why a bundle (not the npm package tree):
#   The colab-lab artifact installer (_install_tar) only extracts individual
#   FILES by basename into dest_dir; it cannot install a directory tree
#   (dist/ + node_modules/). So we bundle dist/index.js and all of its
#   dependencies into one self-contained CJS file that can be shipped as
#   kind=file and exec'd directly (it keeps its #!/usr/bin/env node shebang).
#   CJS (not ESM): the bundle contains dynamic require() calls that esbuild
#   emits as __require; under a .mjs/ESM load require is undefined and
#   __require throws `Dynamic require of "child_process" is not supported`,
#   killing the adapter at startup. As .cjs Node loads it as CJS and
#   __require delegates to the real require.
#
# Input:
#   - deploy/pi-acp-dist-sync.json (canonical dist sha + pins; single source
#     for source-level dist -> consumer sync, see scripts/sync_pi_acp_dist.py)
#   - npm pi-acp@0.0.35 (pristine, version read from manifest)
#   - deploy/docker/pi-acp-mcp-patched-dist.js (MCP patch: pristine pi-acp
#     accepts MCP servers in ACP params but never wires them to pi; the
#     patched dist writes session MCP servers to <cwd>/.pi/mcp.json with
#     "exposure": "direct" and spawns pi with --approve; also carries the
#     silent-length max_tokens mapping required by ade3cff+)
#
# Output:
#   - pi-acp-pkg.cjs (single-file CJS bundle, executable, ~590KB)
#   - pi-acp-pkg.cjs.sha256
#
# Usage:
#   scripts/build-pi-acp-pkg.sh [output-dir]
#   (default output-dir is the repo root's dist/ or the current directory)
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
MANIFEST="${PI_ACP_DIST_MANIFEST:-$REPO_ROOT/deploy/pi-acp-dist-sync.json}"
PATCHED_DIST="$REPO_ROOT/deploy/docker/pi-acp-mcp-patched-dist.js"
OUT_DIR="${1:-$REPO_ROOT/dist}"

if [ ! -f "$PATCHED_DIST" ]; then
  echo "missing patched dist: $PATCHED_DIST" >&2
  exit 1
fi
if [ ! -f "$MANIFEST" ]; then
  echo "missing dist sync manifest: $MANIFEST" >&2
  exit 1
fi

# Fail closed if the canonical dist drifted from the source-level manifest
# (sha256 + required patch markers, including max_tokens mapping).
MANIFEST_VALUES="$(python3 - "$MANIFEST" "$PATCHED_DIST" <<'PY'
import hashlib, json, pathlib, sys
manifest_path, dist_path = pathlib.Path(sys.argv[1]), pathlib.Path(sys.argv[2])
m = json.loads(manifest_path.read_text(encoding="utf-8"))
d = m["dist"]
raw = dist_path.read_bytes()
actual = hashlib.sha256(raw).hexdigest()
if actual != d["sha256"]:
    raise SystemExit(f"dist sha mismatch: manifest={d['sha256']} actual={actual}")
text = raw.decode("utf-8", errors="replace")
for marker in d.get("markers", []):
    if marker not in text:
        raise SystemExit(f"dist missing required marker: {marker!r}")
mt = text.count("max_tokens")
if mt < int(d.get("min_max_tokens", 0)):
    raise SystemExit(f"dist max_tokens={mt} < required {d['min_max_tokens']}")
print(m["pi_acp_version"], m["esbuild_version"], d["sha256"], m["bundle"]["sha256"])
PY
)"
read -r MANIFEST_PI_ACP_VERSION MANIFEST_ESBUILD_VERSION MANIFEST_DIST_SHA MANIFEST_BUNDLE_SHA <<<"$MANIFEST_VALUES"
PI_ACP_VERSION="${PI_ACP_VERSION:-$MANIFEST_PI_ACP_VERSION}"
ESBUILD_VERSION="${ESBUILD_VERSION:-$MANIFEST_ESBUILD_VERSION}"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

echo "==> npm install pi-acp@$PI_ACP_VERSION"
npm install --prefix "$WORK" --no-audit --no-fund "pi-acp@$PI_ACP_VERSION" >/dev/null

echo "==> overlay MCP-patched dist"
cp "$PATCHED_DIST" "$WORK/node_modules/pi-acp/dist/index.js"
PATCH_SHA="$(sha256sum "$WORK/node_modules/pi-acp/dist/index.js" | cut -d' ' -f1)"
if [ "$PATCH_SHA" != "$MANIFEST_DIST_SHA" ]; then
  echo "overlaid dist sha mismatch: want $MANIFEST_DIST_SHA got $PATCH_SHA" >&2
  exit 1
fi
echo "    patched dist sha256: $PATCH_SHA"

echo "==> rewrite top-level await import (esbuild --format=cjs rejects it)"
# pi-acp's dist lazy-loads child_process with a module-top-level
# `await import()` in the --terminal-login branch. A builtin require() is
# equivalent there, and the other two `await import()` occurrences are
# inside async functions, which CJS output supports. Patch the work copy
# only; the committed patched dist is left untouched.
sed -i 's|await import("child_process")|require("child_process")|' \
  "$WORK/node_modules/pi-acp/dist/index.js"
if grep -q 'await import("child_process")' "$WORK/node_modules/pi-acp/dist/index.js"; then
  echo "top-level await import still present after rewrite" >&2
  exit 1
fi

echo "==> bundle with esbuild@$ESBUILD_VERSION"
npm install --prefix "$WORK" --no-audit --no-fund "esbuild@$ESBUILD_VERSION" >/dev/null
# Build from inside $WORK with relative paths: esbuild embeds source paths in
# module comments/keys; an absolute/random mktemp path would make the bundle
# nondeterministic and break the manifest sha gate.
(
  cd "$WORK"
  ./node_modules/.bin/esbuild \
    node_modules/pi-acp/dist/index.js \
    --bundle --platform=node --format=cjs \
    --outfile=pi-acp-pkg.cjs
)

echo "==> node --check"
node --check "$WORK/pi-acp-pkg.cjs"
BUNDLE_SHA="$(sha256sum "$WORK/pi-acp-pkg.cjs" | cut -d' ' -f1)"
echo "    bundle sha256: $BUNDLE_SHA"
if [ "${PI_ACP_ALLOW_BUNDLE_DRIFT:-0}" != "1" ] && [ "$BUNDLE_SHA" != "$MANIFEST_BUNDLE_SHA" ]; then
  echo "bundle sha mismatch: manifest=$MANIFEST_BUNDLE_SHA built=$BUNDLE_SHA" >&2
  echo "update deploy/pi-acp-dist-sync.json deliberately (or set PI_ACP_ALLOW_BUNDLE_DRIFT=1 to inspect)" >&2
  exit 1
fi

mkdir -p "$OUT_DIR"
cp "$WORK/pi-acp-pkg.cjs" "$OUT_DIR/pi-acp-pkg.cjs"
chmod 0755 "$OUT_DIR/pi-acp-pkg.cjs"
( cd "$OUT_DIR" && sha256sum pi-acp-pkg.cjs > pi-acp-pkg.cjs.sha256 )

echo "==> done"
ls -l "$OUT_DIR/pi-acp-pkg.cjs"
cat "$OUT_DIR/pi-acp-pkg.cjs.sha256"
