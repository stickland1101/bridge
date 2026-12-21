#!/usr/bin/env bash
# Empty-SQLite full-history replay + idempotent rerun.
# Uses bridgedb.Open through cmd/bridge-schema; there is no second executor.
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
tmp="${TMPDIR:-/tmp}/bridge-schema-replay-$$"
mkdir -p "$tmp"
trap 'rm -rf "$tmp"' EXIT

cd "$root"
db="$tmp/replay.db"
echo "== replay: $db =="
go run ./cmd/bridge-schema replay --db "$db" --runs 2
echo "== replay rc=0 =="
