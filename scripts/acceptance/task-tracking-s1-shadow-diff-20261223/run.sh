#!/usr/bin/env bash
# S1 shadow-diff acceptance runner (fail-first).  One slice: shadow
# reconciliation criteria, explicit UNKNOWN rows, declared exit.
set -u
here="$(cd "$(dirname "$0")" && pwd)"
exec python3 "$here/acceptance.py" "$@"
