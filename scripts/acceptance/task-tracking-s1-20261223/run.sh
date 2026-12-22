#!/usr/bin/env bash
# S1 unified-schema / shadow acceptance runner. Fail-first on the current
# shape; --self-test proves red-on-current and green-on-target.
set -u
here="$(cd "$(dirname "$0")" && pwd)"
exec python3 "$here/acceptance.py" "$@"
