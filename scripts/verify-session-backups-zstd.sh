#!/usr/bin/env bash
# Fail-first acceptance for session-backup zstd incremental archiving.
#
# RED on the old tree: deploy/session-backups-archive.py does not exist, so the
# zstd-magic / no-gzip / size-vs-gzip assertions cannot pass.
# GREEN after the change: archive a realistic snapshot, verify the zstd frame
# and size win over gzip-6, delete the source, restore, and compare sha256.
#
# Usage: bash scripts/verify-session-backups-zstd.sh
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
TOOL="$ROOT/deploy/session-backups-archive.py"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/verify-session-backups-zstd.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT
SRC="$TMP/session-backups/20261223-120000"
ARCH="$TMP/archive"
RESTORED="$TMP/restored"

fail() { echo "FAIL: $*" >&2; exit 1; }
pass() { echo "PASS: $*"; }

[ -f "$TOOL" ] || fail "archive tool missing: $TOOL (old tree / no zstd)"

# Realistic snapshot: nested dir, structured JSONL, a binary-ish file.
python3 - "$SRC" <<'PY'
import json, os, sys
root = sys.argv[1]
os.makedirs(os.path.join(root, "sessions", "nested"), exist_ok=True)
rows = []
for i in range(1500):
    rows.append(json.dumps({"type": "message", "i": i,
                            "message": {"role": "assistant",
                                        "content": "payload-%d-%s" % (i, "xyz" * (i % 9)),
                                        "stopReason": "stop"}}))
open(os.path.join(root, "sessions", "a.jsonl"), "w").write("\n".join(rows) + "\n")
open(os.path.join(root, "sessions", "nested", "b.jsonl"), "w").write("\n".join(rows[:700]) + "\n")
open(os.path.join(root, "MANIFEST.txt"), "w").write("snapshot fixture\n")
os.symlink("sessions/a.jsonl", os.path.join(root, "latest-link"))
PY

python3 "$TOOL" archive --snapshot "$SRC" --archive-root "$ARCH" >/dev/null \
  || fail "archive command rc != 0"
pass "archive command rc=0"

# zstd frames only, no gzip sibling, and smaller than the gzip-6 baseline.
python3 - "$SRC" "$ARCH" <<'PY'
import gzip, os, sys
src, arch = sys.argv[1], sys.argv[2]
blobs = []
for dp, _dn, fns in os.walk(os.path.join(arch, "blobs")):
    for fn in fns:
        if fn.endswith(".zst"):
            blobs.append(os.path.join(dp, fn))
assert blobs, "no zstd blobs written"
for b in blobs:
    assert open(b, "rb").read(4) == b"\x28\xb5\x2f\xfd", "not a zstd frame: %s" % b
gz = [os.path.join(dp, fn) for dp, _dn, fns in os.walk(arch)
      for fn in fns if fn.endswith(".gz")]
assert not gz, "gzip files in archive: %r" % gz
raw = []
for dp, _dn, fns in os.walk(src):
    for fn in fns:
        p = os.path.join(dp, fn)
        if not os.path.islink(p):
            raw.append(open(p, "rb").read())
gzip_baseline = sum(len(gzip.compress(d, 6)) for d in raw)
zstd_total = sum(os.path.getsize(b) for b in blobs)
assert zstd_total < gzip_baseline, "zstd=%d not smaller than gzip=%d" % (zstd_total, gzip_baseline)
print("PASS: zstd frames=%d zstd_bytes=%d gzip6_bytes=%d" % (len(blobs), zstd_total, gzip_baseline))
PY

# Real backup -> restore round: delete the source, restore, compare sha256.
BEFORE="$TMP/before.sha"
AFTER="$TMP/after.sha"
( cd "$SRC" && find . -type f -print0 | sort -z | xargs -0 sha256sum ) > "$BEFORE"
rm -rf "$SRC"
python3 "$TOOL" restore --archive-root "$ARCH" --snapshot 20261223-120000 \
  --dest "$RESTORED" >/dev/null || fail "restore command rc != 0"
( cd "$RESTORED" && find . -type f -print0 | sort -z | xargs -0 sha256sum ) > "$AFTER"
cmp -s "$BEFORE" "$AFTER" || fail "restored tree checksum mismatch"
[ -L "$RESTORED/latest-link" ] || fail "symlink not restored"
pass "backup/restore checksum round rc=0"

# Retention exit is zero-write in dry-run.
python3 "$TOOL" gc --archive-root "$ARCH" --max-count 1 >/dev/null
[ -f "$ARCH/snapshots/20261223-120000.json" ] || fail "dry-run gc deleted a manifest"
pass "gc dry-run zero-write rc=0"

echo "ALL PASS (verify-session-backups-zstd)"
