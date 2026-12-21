#!/usr/bin/env bash
# Exercise a2a-cli against a server: card discovery, send and streaming send.
# Current a2a-cli has no `discover` subcommand; `a2a card get` is the
# equivalent discovery command (the design doc's "a2a-cli discover").
#
# Usage: run-cli.sh SUT_URL
set -euo pipefail

SUT="${1:?usage: run-cli.sh SUT_URL}"
CLI="${A2A_CLI:-$(go env GOPATH)/bin/a2a-cli}"
if [ ! -x "$CLI" ]; then
  echo "a2a-cli not found at $CLI; install with: go install github.com/a2aproject/a2a-cli@latest" >&2
  exit 2
fi

echo "== card get (discover) =="
"$CLI" card get -a "$SUT"

echo "== send =="
"$CLI" send -a "$SUT" "harness ping"

echo "== send --stream =="
"$CLI" send -a "$SUT" --stream "harness stream ping"