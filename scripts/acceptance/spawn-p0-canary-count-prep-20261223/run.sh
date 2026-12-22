#!/bin/sh
# Thin wrapper for the read-only spawn P0 canary counter.
set -eu
exec python3 "$(dirname "$0")/canary_count.py" "$@"
