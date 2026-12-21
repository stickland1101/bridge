#!/usr/bin/env bash
# Run the upstream A2A TCK (MUST level, JSON-RPC transport) against a server.
#
# Usage: run-tck.sh SUT_URL [extra run_tck.py args...]
#   SUT_URL is the JSON-RPC base URL (the TCK posts JSON-RPC to "/").
#
# Env:
#   TCK_DIR     checkout location (default: ~/.cache/bridge-a2a-tck)
#   TCK_PYTHON  python version for uv (default: 3.15; the TCK requires >=3.15)
set -euo pipefail

SUT="${1:?usage: run-tck.sh SUT_URL [extra args...]}"
shift

TCK_DIR="${TCK_DIR:-$HOME/.cache/bridge-a2a-tck}"
if [ ! -d "$TCK_DIR/.git" ]; then
  echo "[tck] cloning a2a-tck into $TCK_DIR"
  mkdir -p "$(dirname "$TCK_DIR")"
  git clone --depth 1 https://github.com/a2aproject/a2a-tck.git "$TCK_DIR"
fi

cd "$TCK_DIR"
if [ ! -x .venv/bin/python ]; then
  echo "[tck] creating venv (python ${TCK_PYTHON:-3.15})"
  uv venv --python "${TCK_PYTHON:-3.15}"
fi
uv pip install -e . >/dev/null
echo "[tck] running against $SUT"
.venv/bin/python run_tck.py --sut-host "$SUT" --transport jsonrpc --level must "$@"
echo "[tck] reports: $TCK_DIR/reports/compatibility.json"