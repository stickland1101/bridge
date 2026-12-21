#!/usr/bin/env bash
# DASH-ENVELOPE-BETA-VERIFY acceptance.
#
# Verifies on beta d5fdd31 that the dash overview keeps three semantics:
#   1. a missing Colab/Kaggle provider source is no_data, not a trusted 0;
#   2. overview session counts come from the live registry (stale SIDs excluded)
#      and are unioned with fresh, non-settled disk transcripts by UUID;
#   3. the Colab provider source is observed when colab.json exists and is
#      reported missing when it does not.
#
# It really builds and starts `bridge dash`, then calls GET /api/state?full=1.
# No deploy, no credentials, no production paths: every state file lives under
# a fresh temp root and HOME is redirected there.
set -euo pipefail

REPO_ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$REPO_ROOT"

ROOT=${ROOT:-$(mktemp -d "${TMPDIR:-/tmp}/dash-envelope-beta-verify.XXXXXX")}
BIN="$ROOT/bridge"
mkdir -p "$ROOT/home" \
  "$ROOT/smoke-missing/provider-status" \
  "$ROOT/smoke-live/provider-status" \
  "$ROOT/smoke-live/transcripts"

DASH_PID=
stop_dash() {
  if [[ -n "${DASH_PID:-}" ]] && kill -0 "$DASH_PID" 2>/dev/null; then
    kill "$DASH_PID" 2>/dev/null || true
    wait "$DASH_PID" 2>/dev/null || true
  fi
  DASH_PID=
}
trap stop_dash EXIT

free_port() {
  python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()'
}

start_dash() {
  local name=$1 port=$2
  shift 2
  HOME="$ROOT/home" "$BIN" dash -listen "127.0.0.1:$port" -interval 1 "$@" \
    >"$ROOT/$name.stdout" 2>"$ROOT/$name.stderr" &
  DASH_PID=$!
  local i
  for i in $(seq 1 100); do
    if curl -sf "http://127.0.0.1:$port/healthz" >/dev/null 2>&1; then
      # Run() refreshes immediately, then every second; give one full cycle.
      sleep 1.2
      return 0
    fi
    if ! kill -0 "$DASH_PID" 2>/dev/null; then
      echo "dash ($name) exited before becoming healthy" >&2
      cat "$ROOT/$name.stderr" >&2 || true
      return 1
    fi
    sleep 0.1
  done
  echo "dash ($name) did not become healthy" >&2
  cat "$ROOT/$name.stderr" >&2 || true
  return 1
}

fetch_state() {
  local name=$1 port=$2 code rc
  set +e
  code=$(curl -sS -o "$ROOT/$name.state.json" -w '%{http_code}' \
    "http://127.0.0.1:$port/api/state?full=1")
  rc=$?
  set -e
  echo "GET /api/state name=$name curl_rc=$rc http_status=$code"
  [[ $rc -eq 0 && "$code" == "200" ]]
}

COMMON_FLAGS=(
  -state '' -queue-state '' -placement '' -tasks '' -exec-queue '' -lane-queue ''
  -bridge-db '' -executor-telemetry-db '' -relay-control '' -relay-status ''
  -executors '' -executor-dead '' -proxy-status '' -enroll-store '' -admin-file ''
  -logs-file "$ROOT/logsources.json" -sched '' -leases '' -colab-lease '' -kaggle-lease ''
  -modelscope-lease '' -modelscope-cn-lease '' -modelscope-ai-lease '' -lease-params ''
  -colab-control '' -colab-health '' -lane-ledger-db '' -bridge-db-socket '' -device-state '' -agents=false
)

echo "== build =="
go build -o "$BIN" ./cmd/bridge
echo "go build ./cmd/bridge rc=0"

echo "== unit tests =="
go test ./internal/dash ./internal/sessionlog \
  -run 'TestOverview(BothProviderSourcesMissing|KaggleProviderSourceMissingOnly|ColabProviderSourceMissingOnly|MarksColabDataSourceMissing|SessionCountExcludesStaleSIDsFromSessionLog|PerPoolAggregationUsesLiveRegistry|IncludesColabSessionsEndToEnd|ColabUsesProviderStatusWhenProbeFails|ColabProviderStatusNullMaxNotZero)$|TestProviderStatusEnvelopeMissing(ColabPoolNotOK|KagglePoolNoData|BothPoolsNoData)$|TestRefreshDataSourceEnvelopesMissingNoDataNotZero$|TestMergeTranscriptsWithRegistryDedupesAndKeepsStaleExcluded$|TestLiveSessionsAtExcludesStaleSIDs$|TestBuildSessionsMarksStaleUntilResume$' \
  -count=1 -v -timeout 180s

printf '{"backends":[]}\n' >"$ROOT/smoke-missing/backends.json"
printf '{"backends":[]}\n' >"$ROOT/smoke-live/backends.json"

echo "== smoke A: missing provider sources are no_data, not 0 =="
PORT=$(free_port)
start_dash missing "$PORT" \
  -config "$ROOT/smoke-missing/backends.json" \
  -events-file '' \
  -provider-status-dir "$ROOT/smoke-missing/provider-status" \
  "${COMMON_FLAGS[@]}"
fetch_state missing "$PORT"
jq -e '
  .overview.sessions_status == "no_data" and
  .overview.data_source_missing == true and
  .overview.incomplete == true and
  ([.overview.pools[] | select(.pool == "colab")][0] |
    .sessions == 0 and .sessions_status == "no_data" and
    .data_source_missing == true and .incomplete == true and
    (.sessions_error | length) > 0) and
  ([.overview.pools[] | select(.pool == "kaggle")][0] |
    .sessions == 0 and .sessions_status == "no_data" and
    .data_source_missing == true and .incomplete == true and
    (.sessions_error | length) > 0) and
  ([.data_sources[] | select(.source == "provider_status")][0] |
    .status == "no_data" and .observed == false) and
  ([.data_sources[] | select(.source == "provider_status.colab")][0] |
    .status == "no_data" and .observed == false) and
  ([.data_sources[] | select(.source == "provider_status.kaggle")][0] |
    .status == "no_data" and .observed == false)
' "$ROOT/missing.state.json" >/dev/null
echo "smoke A assertions rc=0 (missing pools flagged no_data/data_source_missing)"
stop_dash

echo "== smoke B: live registry + transcript union + observed Colab source =="
NOW=$(date +%s)
{
  printf '{"ts":%d,"id":"shim-colab","kind":"START","trace":"tr-live"}\n' $((NOW - 20))
  printf '{"ts":%d,"id":"acp-colab","kind":"CONNECT","backend":"colab-a","sid":"sid-live","trace":"tr-live"}\n' $((NOW - 19))
  printf '{"ts":%d,"id":"acp-colab","kind":"HEARTBEAT","backend":"colab-a","sid":"sid-live","trace":"tr-live"}\n' $((NOW - 5))
  printf '{"ts":%d,"id":"shim-old","kind":"START","trace":"tr-old"}\n' $((NOW - 18))
  printf '{"ts":%d,"id":"acp-old","kind":"CONNECT","backend":"colab-a","sid":"sid-old","trace":"tr-old"}\n' $((NOW - 17))
  printf '{"ts":%d,"id":"acp-old","kind":"DISCONNECT","backend":"colab-a","sid":"sid-old","trace":"tr-old","reason":"reset","fail":true}\n' $((NOW - 8))
  printf '{"ts":%d,"id":"acp-old","kind":"HEARTBEAT","backend":"colab-a","sid":"sid-old","trace":"tr-old"}\n' $((NOW - 6))
  printf '{"ts":%d,"id":"shim-local","kind":"START","trace":"tr-local"}\n' $((NOW - 16))
  printf '{"ts":%d,"id":"shim-local","kind":"HEARTBEAT","trace":"tr-local"}\n' $((NOW - 4))
} >"$ROOT/smoke-live/sessions.jsonl"

# Transcript fixture: one UUID already in the event registry (overlap), one new
# UUID (added), one UUID belonging to a disconnected stale SID (must be
# skipped), and one settled turn (turn_end, must not count).
printf '{"k":"message"}\n' >"$ROOT/smoke-live/transcripts/sid-live.jsonl"
printf '{"k":"message"}\n' >"$ROOT/smoke-live/transcripts/tr-only-uuid.jsonl"
printf '{"k":"message"}\n' >"$ROOT/smoke-live/transcripts/sid-old.jsonl"
printf '{"k":"turn_end"}\n' >"$ROOT/smoke-live/transcripts/settled-uuid.jsonl"

printf '{"provider":"colab","kind":"leased","updated_at":%d,"backends":[{"name":"colab-a","state":"healthy","health_ok":true,"sessions":{"active":9,"max":12}}],"events":[]}\n' "$NOW" \
  >"$ROOT/smoke-live/provider-status/colab.json"
printf '{"provider":"kaggle","kind":"leased","updated_at":%d,"backends":[{"name":"kaggle-a","state":"healthy","health_ok":true,"sessions":{"active":7,"max":8}}],"events":[]}\n' "$NOW" \
  >"$ROOT/smoke-live/provider-status/kaggle.json"

PORT=$(free_port)
start_dash live "$PORT" \
  -config "$ROOT/smoke-live/backends.json" \
  -events-file "$ROOT/smoke-live/sessions.jsonl" \
  -provider-status-dir "$ROOT/smoke-live/provider-status" \
  -snapshot-transcripts "$ROOT/smoke-live/transcripts" \
  "${COMMON_FLAGS[@]}"
fetch_state live "$PORT"
jq -e '
  def pool($n): [.overview.pools[] | select(.pool == $n)][0];
  .overview.sessions == 3 and
  .overview.sessions == ([.overview.pools[].sessions] | add) and
  (pool("colab") |
    .sessions == 1 and .live_sessions == 1 and .sessions_status == "ok" and
    (.data_source_missing != true) and (.data_source_stale != true)) and
  (pool("kaggle") |
    .sessions == 0 and .live_sessions == 0 and .sessions_status == "ok" and
    (.data_source_missing != true)) and
  (pool("local") |
    .sessions == 2 and .live_sessions == 2) and
  .session_registry.known == true and
  .session_registry.live == 3 and
  .session_registry.live_by_pool.colab == 1 and
  .session_registry.live_by_pool.local == 2 and
  .session_registry.transcript_live == 2 and
  .session_registry.transcript_overlap == 1 and
  .session_registry.transcript_added == 1 and
  .session_transcripts.status == "ok" and
  .session_transcripts.live == 2 and
  .session_transcripts.stale_session_skipped == 1 and
  .session_transcripts.settled == 1 and
  ([.session_reconcile.sources[] | select(.key == "session_registry")][0] |
    .status == "ok" and .count == 2) and
  ([.data_sources[] | select(.source == "provider_status")][0] |
    .status == "ok") and
  ([.data_sources[] | select(.source == "provider_status.colab")][0] |
    .status == "ok" and .observed == true)
' "$ROOT/live.state.json" >/dev/null
echo "smoke B assertions rc=0 (live=3 colab=1 local=2; transcript +1 overlap=1; reconcile event-only=2)"
stop_dash

echo "ACCEPTANCE OK root=$ROOT"
