#!/usr/bin/env bash
D=/work/audit-sample-7603-7618-20261221T1452
export GOCACHE="$D/cache/go-build" GOMODCACHE="$D/cache/mod" GOTMPDIR="$D/cache/tmp" GOSUMDB=off
cd "$D/wt-beta" || exit 1
{
echo "== go build ./... =="
go build ./...; echo "BUILD_RC=$?"
echo "== go vet ./... =="
go vet ./...; echo "VET_RC=$?"
echo "== scripts/merge-gate.sh -C $D/wt-beta =="
MERGE_GATE_CACHE_DIR="$D/cache/go-build" MERGE_GATE_TMPDIR="$D/cache/tmp" ./scripts/merge-gate.sh -C "$D/wt-beta"; echo "GATE_RC=$?"
} >"$D/evidence/7603_gate.log" 2>&1
echo DONE >"$D/evidence/7603_gate_wrapper.done"
