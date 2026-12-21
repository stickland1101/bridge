#!/usr/bin/env bash
# Smoke acceptance for fix/cred-promoter-shadow-20261221.
#
# Starts the real cred-broker binary with a temp config/state, a temp bare git
# upstream served through git http-backend, a fake read-only GitHub API, and a
# temp SQLite check ledger. Exercises the full admin-socket flow:
#   probe -> drill guard(main refused) -> shadow promote -> audit query ->
#   real escape promote -> audit query -> idempotent rerun.
# The real GitHub branch-protection/PAT probe is deployment-time UNKNOWN and is
# NOT claimed by this local smoke (the API above is a fixture).
set -euo pipefail

repo_root=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/cred-promoter-smoke.XXXXXX")
secret='ghp_smokeTestSecret0123456789'
fake_pid=
broker_pid=
cleanup() {
  [ -n "$broker_pid" ] && kill "$broker_pid" 2>/dev/null || true
  [ -n "$fake_pid" ] && kill "$fake_pid" 2>/dev/null || true
  rm -rf "$work"
}
trap cleanup EXIT

# Keep the real Go caches even though HOME/TMPDIR point into the temp sandbox.
orig_gomodcache=${GOMODCACHE:-$(go env GOMODCACHE)}
orig_gocache=${GOCACHE:-$(go env GOCACHE)}
export HOME="$work/home"
mkdir -p "$HOME"
export GOMODCACHE="$orig_gomodcache" GOCACHE="$orig_gocache"
export GIT_CONFIG_NOSYSTEM=1 GIT_TERMINAL_PROMPT=0
export GIT_AUTHOR_NAME=promoter-smoke GIT_AUTHOR_EMAIL=promoter-smoke@controller.invalid
export GIT_COMMITTER_NAME=promoter-smoke GIT_COMMITTER_EMAIL=promoter-smoke@controller.invalid

say() { printf '%s\n' "$*"; }
fail() { printf 'SMOKE FAIL: %s\n' "$*" >&2; exit 1; }

cd "$repo_root"
say "== build cred-broker =="
go build -o "$work/cred-broker" ./cmd/cred-broker
say "rc=0 binary=$work/cred-broker"

# Temp bare upstream: main=R, beta=B2, plus side branch for refusal checks.
upstream="$work/upstream"
bare="$upstream/owner/demo.git"
mkdir -p "$(dirname "$bare")"
git init --bare -q "$bare"
git -C "$bare" config http.receivepack true
git -C "$bare" config uploadpack.allowFilter true
git -C "$bare" config uploadpack.allowAnySHA1InWant true
git -C "$bare" config gc.auto 0
seed="$work/seed"
git clone -q "$bare" "$seed"
git -C "$seed" checkout -q -b main
printf 'base\n' >"$seed/base.txt"
git -C "$seed" add -A
git -C "$seed" commit -q -m base
main0=$(git -C "$seed" rev-parse HEAD)
git -C "$seed" push -q origin main
git -C "$bare" symbolic-ref HEAD refs/heads/main
git -C "$seed" checkout -q -b beta "$main0"
printf 'beta1\n' >"$seed/beta1.txt"
git -C "$seed" add -A
git -C "$seed" commit -q -m beta1
printf 'beta2\n' >"$seed/beta2.txt"
git -C "$seed" add -A
git -C "$seed" commit -q -m beta2
beta=$(git -C "$seed" rev-parse HEAD)
git -C "$seed" push -q origin beta
say "== temp upstream =="
say "main0=$main0 beta=$beta"

# Fake git HTTP backend + fake read-only GitHub API.
cat >"$work/fake_servers.go" <<'GO'
package main

import (
	"fmt"
	"net"
	"net/http"
	"net/http/cgi"
	"os"
	"os/exec"
)

func main() {
	root, gitAddrFile, apiAddrFile := os.Args[1], os.Args[2], os.Args[3]
	gitBin, err := exec.LookPath("git")
	if err != nil {
		panic(err)
	}
	gitLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	go http.Serve(gitLn, &cgi.Handler{
		Path: gitBin,
		Args: []string{"http-backend"},
		Root: root,
		Env: []string{
			"GIT_PROJECT_ROOT=" + root,
			"GIT_HTTP_EXPORT_ALL=1",
			"GIT_CONFIG_NOSYSTEM=1",
			"HOME=" + os.Getenv("HOME"),
		},
	})
	apiLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/owner/demo/branches/main", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			http.Error(w, `{"message":"missing auth"}`, http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-OAuth-Scopes", "repo, workflow")
		fmt.Fprint(w, `{"name":"main","protected":true}`)
	})
	mux.HandleFunc("/repos/owner/demo", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			http.Error(w, `{"message":"missing auth"}`, http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-OAuth-Scopes", "repo, workflow")
		fmt.Fprint(w, `{"full_name":"owner/demo","private":true}`)
	})
	go http.Serve(apiLn, mux)
	if err := os.WriteFile(gitAddrFile, []byte("http://"+gitLn.Addr().String()), 0o600); err != nil {
		panic(err)
	}
	if err := os.WriteFile(apiAddrFile, []byte("http://"+apiLn.Addr().String()), 0o600); err != nil {
		panic(err)
	}
	select {}
}
GO
(cd "$work" && go build -o "$work/fake_servers" fake_servers.go)
"$work/fake_servers" "$upstream" "$work/git.addr" "$work/api.addr" >"$work/fake.log" 2>&1 &
fake_pid=$!
for _ in $(seq 1 100); do
  [ -s "$work/git.addr" ] && [ -s "$work/api.addr" ] && break
  sleep 0.1
done
[ -s "$work/git.addr" ] && [ -s "$work/api.addr" ] || fail "fake servers did not start"
git_url=$(cat "$work/git.addr")
api_url=$(cat "$work/api.addr")
say "git_upstream=$git_url api_fixture=$api_url"

# Temp SQLite check ledger in 7476 check_runs/check_cases shape with one PASS row.
check_db="$work/check.db"
CHECK_DB="$check_db" BETA_SHA="$beta" python3 - <<'PY'
import os, sqlite3, time
db = os.environ["CHECK_DB"]
head = os.environ["BETA_SHA"]
now = int(time.time() * 1000)
con = sqlite3.connect(db)
con.executescript("""
CREATE TABLE check_runs (
  run_id TEXT PRIMARY KEY,
  started_at_ms INTEGER NOT NULL,
  finished_at_ms INTEGER NOT NULL,
  repo TEXT NOT NULL,
  head_sha TEXT NOT NULL,
  suite TEXT NOT NULL,
  trigger_source TEXT NOT NULL,
  lane_id TEXT NOT NULL DEFAULT '',
  duration_ms INTEGER NOT NULL,
  conclusion TEXT NOT NULL,
  input_format TEXT NOT NULL DEFAULT '',
  source_ref TEXT NOT NULL DEFAULT '',
  ingested_at_ms INTEGER NOT NULL
);
CREATE TABLE check_cases (
  case_id INTEGER PRIMARY KEY AUTOINCREMENT,
  run_id TEXT NOT NULL,
  case_name TEXT NOT NULL,
  module TEXT NOT NULL DEFAULT '',
  attempt INTEGER NOT NULL,
  conclusion TEXT NOT NULL,
  duration_ms INTEGER NOT NULL,
  failure_fingerprint TEXT NOT NULL DEFAULT '',
  source_ref TEXT NOT NULL DEFAULT ''
);
""")
con.execute("INSERT INTO check_runs VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)",
            ("smoke-run-1", now - 2000, now - 1000, "owner/demo", head,
             "go-test", "lane", "", 1000, "PASS", "go-test-json",
             "transcript://smoke-run-1", now - 1000))
con.execute("INSERT INTO check_cases (run_id,case_name,module,attempt,conclusion,duration_ms) VALUES (?,?,?,?,?,?)",
            ("smoke-run-1", "TestSmoke", "credbroker", 1, "PASS", 1000))
con.commit()
con.close()
PY
say "== temp check DB =="
say "check_db=$check_db PASS_ROW=smoke-run-1 sha=$beta"

# Broker config (promoter real_push switch on + single-repo allowlist; default
# request without real_push still stays shadow).
state_dir="$work/state"
mkdir -p "$state_dir"
broker_cfg="$work/cred-broker.json"
python3 - "$broker_cfg" "$work/admin.sock" "$state_dir" "$git_url" "$api_url" "$check_db" "$state_dir/promoter-audit.db" <<'PY'
import json, os, sys
path, sock, state, git_url, api_url, check_db, audit_db = sys.argv[1:]
cfg = {
    "data_addr": "127.0.0.1:0",
    "admin_socket": sock,
    "state_dir": state,
    "entries": [{
        "name": "git/test",
        "upstream": git_url,
        "username": "x-access-token",
        "token_env": "SMOKE_UPSTREAM_SECRET"
    }],
    "promoter": {
        "entry": "git/test",
        "check_db": check_db,
        "pass_max_age_seconds": 3600,
        "real_push": True,
        "real_push_repos": ["owner/demo.git"],
        "api_base": api_url,
        "audit_db": audit_db
    }
}
with open(path, "w") as f:
    json.dump(cfg, f, indent=2)
os.chmod(path, 0o600)
PY

SMOKE_UPSTREAM_SECRET="$secret" "$work/cred-broker" -config "$broker_cfg" >"$work/broker.log" 2>&1 &
broker_pid=$!
sock="$work/admin.sock"
for _ in $(seq 1 100); do
  [ -S "$sock" ] && curl -sS --unix-socket "$sock" "http://unix/healthz" >/dev/null 2>&1 && break
  kill -0 "$broker_pid" 2>/dev/null || { cat "$work/broker.log" >&2; fail "broker exited early"; }
  sleep 0.1
done
[ -S "$sock" ] || { cat "$work/broker.log" >&2; fail "admin socket not ready"; }
say "== broker startup =="
say "broker_pid=$broker_pid socket=$sock"
say "--- broker.log ---"
cat "$work/broker.log"

admin_call() {
  local method=$1 path=$2 body=${3:-}
  local raw http
  if [ -n "$body" ]; then
    raw=$(curl --unix-socket "$sock" -sS -m 30 -X "$method" -H 'Content-Type: application/json' --data "$body" -w $'\n%{http_code}' "http://unix$path" 2>&1) || {
      say "curl_rc=$?"
      return 1
    }
  else
    raw=$(curl --unix-socket "$sock" -sS -m 30 -X "$method" -w $'\n%{http_code}' "http://unix$path" 2>&1) || {
      say "curl_rc=$?"
      return 1
    }
  fi
  http=$(printf '%s\n' "$raw" | tail -n1)
  resp=$(printf '%s\n' "$raw" | sed '$d')
  say "HTTP=$http BODY=$resp"
}

expect() {
  local body=$1; shift
  printf '%s' "$body" | python3 -c '
import json, sys
d = json.load(sys.stdin)
checks = sys.argv[1:]
for c in checks:
    k, want = c.split("=", 1)
    cur = d
    for part in k.split("."):
        cur = cur[part] if isinstance(cur, dict) and part in cur else None
    if isinstance(cur, bool):
        want_v = want == "true"
    elif isinstance(cur, (int, float)) and not isinstance(cur, bool):
        want_v = int(want)
    else:
        want_v = want
    if cur != want_v:
        print(f"CHECK FAIL {k}: got {cur!r} want {want_v!r} in {d}", file=sys.stderr)
        sys.exit(1)
' "$@"
}

# 1. Read-only probe (fake GitHub API; real GitHub probe remains deployment UNKNOWN).
say "== 1. probe (read-only, fixture GitHub API) =="
body=$(curl --unix-socket "$sock" -sS -m 30 -w $'\n%{http_code}' "http://unix/v1/promoter/probe?repo=owner/demo.git")
probe_body=${body%$'\n'*}
probe_http=${body##*$'\n'}
say "HTTP=$probe_http BODY=$probe_body"
[ "$probe_http" = "200" ] || fail "probe HTTP=$probe_http"
expect "$probe_body" read_only=true main_branch_protected=yes pat_kind=classic pat_permissions.contents_write=granted pat_permissions.pull_requests_write=granted ff_drill_guard.main_rejected=true

# 2. Drill must refuse main at code level.
say "== 2. drill main refusal =="
body=$(curl --unix-socket "$sock" -sS -m 30 -X POST -H 'Content-Type: application/json' \
  --data "{\"repo\":\"owner/demo.git\",\"drill_ref\":\"refs/heads/main\",\"target_sha\":\"$beta\"}" \
  -w $'\n%{http_code}' "http://unix/v1/promoter/probe/ff")
resp=${body%$'\n'*}; http=${body##*$'\n'}
say "HTTP=$http BODY=$resp"
[ "$http" = "403" ] || fail "drill main HTTP=$http"
expect "$resp" code=drill-ref-denied
[ "$(git -C "$bare" rev-parse refs/heads/main)" = "$main0" ] || fail "drill changed main"

# 3. Shadow promotion does not push.
say "== 3. shadow promote =="
body=$(curl --unix-socket "$sock" -sS -m 60 -X POST -H 'Content-Type: application/json' \
  --data "{\"repo\":\"owner/demo.git\",\"target_sha\":\"$beta\"}" \
  -w $'\n%{http_code}' "http://unix/v1/promoter/promote")
resp=${body%$'\n'*}; http=${body##*$'\n'}
say "HTTP=$http BODY=$resp"
[ "$http" = "200" ] || fail "shadow promote HTTP=$http"
expect "$resp" mode=shadow result=would-fast-forward pushed=false would_fast_forward_to="$beta" old_sha="$main0" new_sha="$beta"
[ "$(git -C "$bare" rev-parse refs/heads/main)" = "$main0" ] || fail "shadow really pushed main"

# 4. Audit query shows shadow row.
say "== 4. audit query (shadow) =="
body=$(curl --unix-socket "$sock" -sS -m 30 -w $'\n%{http_code}' "http://unix/v1/promoter/audit?repo=owner/demo.git")
resp=${body%$'\n'*}; http=${body##*$'\n'}
say "HTTP=$http BODY=$resp"
[ "$http" = "200" ] || fail "audit query HTTP=$http"
printf '%s' "$resp" | python3 -c '
import json,sys
d=json.load(sys.stdin)
rows=d.get("rows",[])
assert rows, "no audit rows"
r=rows[0]
assert r["mode"]=="shadow" and r["result"]=="would-fast-forward", r
assert r["old_sha"]==sys.argv[1] and r["new_sha"]==sys.argv[2], r
assert r["check_row_ref"]=="check_runs:smoke-run-1", r
print("shadow audit row verified:", r["mode"], r["result"], r["old_sha"][:8]+".."+r["new_sha"][:8], r["check_row_ref"])
' "$main0" "$beta"

# 5. Explicit escape switch + allowlist performs the real fast-forward.
say "== 5. real escape promote =="
body=$(curl --unix-socket "$sock" -sS -m 60 -X POST -H 'Content-Type: application/json' \
  --data "{\"repo\":\"owner/demo.git\",\"target_sha\":\"$beta\",\"real_push\":true}" \
  -w $'\n%{http_code}' "http://unix/v1/promoter/promote")
resp=${body%$'\n'*}; http=${body##*$'\n'}
say "HTTP=$http BODY=$resp"
[ "$http" = "200" ] || fail "real promote HTTP=$http"
expect "$resp" mode=real result=fast-forwarded pushed=true old_sha="$main0" new_sha="$beta"
main_after=$(git -C "$bare" rev-parse refs/heads/main)
say "remote_main_after=$main_after"
[ "$main_after" = "$beta" ] || fail "real promote did not fast-forward main"

# 6. Audit query shows real fast-forward row.
say "== 6. audit query (real) =="
body=$(curl --unix-socket "$sock" -sS -m 30 -w $'\n%{http_code}' "http://unix/v1/promoter/audit?repo=owner/demo.git")
resp=${body%$'\n'*}; http=${body##*$'\n'}
say "HTTP=$http BODY=$resp"
printf '%s' "$resp" | python3 -c '
import json,sys
rows=json.load(sys.stdin).get("rows",[])
real=[r for r in rows if r["mode"]=="real" and r["result"]=="fast-forwarded"]
assert len(real)==1, real
print("real audit row verified:", real[0]["result"], real[0]["check_row_ref"])
'

# 7. Idempotent rerun.
say "== 7. idempotent rerun =="
body=$(curl --unix-socket "$sock" -sS -m 60 -X POST -H 'Content-Type: application/json' \
  --data "{\"repo\":\"owner/demo.git\",\"target_sha\":\"$beta\",\"real_push\":true}" \
  -w $'\n%{http_code}' "http://unix/v1/promoter/promote")
resp=${body%$'\n'*}; http=${body##*$'\n'}
say "HTTP=$http BODY=$resp"
[ "$http" = "200" ] || fail "idempotent HTTP=$http"
expect "$resp" result=idempotent pushed=false
[ "$(git -C "$bare" rev-parse refs/heads/main)" = "$beta" ] || fail "idempotent changed main"

# Secret hygiene + no real GitHub probe claim.
if grep -R -q -- "$secret" "$work/broker.log" "$state_dir/audit.jsonl" 2>/dev/null; then
  fail "upstream secret leaked into broker log/audit"
fi
say "== secret hygiene =="
say "rc=0 secret_absent_from_broker_log_and_audit=true"
say "== real GitHub probe =="
say "DEPLOYMENT_TIME_UNKNOWN: local smoke used fixture GitHub API; real branch-protection/PAT shape probe pending deployment"
say "SMOKE PASS"
