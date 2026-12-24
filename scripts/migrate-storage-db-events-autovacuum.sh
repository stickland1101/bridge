#!/usr/bin/env bash
# One-time migration of an existing bridge.db to auto_vacuum=INCREMENTAL.
# Disabled by default; pass --apply (or set BRIDGE_DB_AUTOVACUUM_MIGRATE=1).
set -euo pipefail
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$root"
db=""
apply=""
for a in "$@"; do
  case "$a" in
    --db=*) db="${a#--db=}";;
    --db) shift; db="$1";;
    --apply) apply="--apply";;
  esac
done
if [ -z "$db" ]; then
  echo "usage: $0 --db <path> [--apply]" >&2
  exit 2
fi
go run ./cmd/bridge-db-autovacuum --db "$db" $apply
