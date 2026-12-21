#!/usr/bin/env bash
# FAIL_TO_PASS acceptance for fix/dispatch-capability-repo-binding-rebase-20261219.
# On current beta (a2abe93) the post-spawn repo-probe blocked terminal writes a
# lane-inbox event with marker=SILENT-LENGTH-END-TURN-BLOCKED and no error_code;
# on the rebased branch it must write marker=dispatch_repo_probe_failed_blocked
# and error_code=dispatch_repo_probe_failed.
set -euo pipefail
repo="${1:?usage: $0 <repo-dir>}"
tmp="$(mktemp -d /tmp/f2p-caprepo-XXXXXX)"
trap 'rm -rf "$tmp"' EXIT
testfile="$repo/cmd/acp-remote/cred_repo_probe_test.go"
if grep -q 'lane-inbox marker=' "$testfile"; then
  cd "$repo"
  go test ./cmd/acp-remote -run '^TestDispatchRepoProbeFailureMarksBlocked$' -count=1 -v
  exit 0
fi
python3 - "$testfile" "$tmp/cred_repo_probe_test.go" <<'PY'
import sys
from pathlib import Path
src=Path(sys.argv[1]).read_text()
old='''\t// The failed dispatch must leave a blocked lane-inbox event, not silently
\t// rely on codeg interpreting auth_required.
\tfiles, _ := filepath.Glob(filepath.Join(home, ".local", "state", "bridge", "lane-inbox", "lane-repo-probe-test", "*blocked*.json"))
\tif len(files) == 0 {
\t\t// laneinbox root may be XDG-based; verify through the audit log too.
\t\tif !lg.has("MIGRATE-INBOX-BLOCKED") {
\t\t\tt.Fatalf("no lane-inbox blocked event recorded: %s", strings.Join(lg.snapshot(), "\\n"))
\t\t}
\t}
}
'''
new='''\t// The failed dispatch must leave a structured blocked lane-inbox event
\t// (marker + error_code), not a generic or silent-length marker.
\tfiles, _ := filepath.Glob(filepath.Join(home, ".local", "state", "bridge", "lane-inbox", "lane-repo-probe-test", "*blocked*.json"))
\tif len(files) == 0 {
\t\tt.Fatalf("no lane-inbox blocked event recorded: %s", strings.Join(lg.snapshot(), "\\n"))
\t}
\tevRaw, err := os.ReadFile(files[0])
\tif err != nil {
\t\tt.Fatal(err)
\t}
\tvar ev map[string]any
\tif err := json.Unmarshal(evRaw, &ev); err != nil {
\t\tt.Fatalf("bad lane-inbox blocked event json: %v", err)
\t}
\tif ev["marker"] != "dispatch_repo_probe_failed_blocked" {
\t\tt.Fatalf("lane-inbox marker=%v want dispatch_repo_probe_failed_blocked payload=%s", ev["marker"], evRaw)
\t}
\tif ev["error_code"] != "dispatch_repo_probe_failed" {
\t\tt.Fatalf("lane-inbox error_code=%v want dispatch_repo_probe_failed payload=%s", ev["error_code"], evRaw)
\t}
\tif ev["kind"] != "blocked" || ev["trace"] == "" {
\t\tt.Fatalf("lane-inbox event missing kind/trace: %s", evRaw)
\t}
\tif strings.Contains(string(evRaw), strings.TrimPrefix(gotAuth, "Bearer ")) {
\t\tt.Fatalf("lane-inbox leaked capability token")
\t}
}
'''
if old not in src:
    raise SystemExit("anchor not found in test file")
Path(sys.argv[2]).write_text(src.replace(old,new,1))
PY
python3 - "$testfile" "$tmp/cred_repo_probe_test.go" "$tmp/overlay.json" <<'PY'
import json, os, sys
src, dst, out = sys.argv[1:4]
json.dump({"Replace": {os.path.abspath(src): os.path.abspath(dst)}}, open(out,"w"))
PY
cd "$repo"
go test -overlay "$tmp/overlay.json" ./cmd/acp-remote -run '^TestDispatchRepoProbeFailureMarksBlocked$' -count=1 -v
