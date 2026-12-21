#!/usr/bin/env bash
# 本地单元/回测：scripts/sync-bridge-release.sh 对 mock GitHub API 的逻辑。
#
# 起一个只监听 127.0.0.1 的 python mock（实现同步脚本用到的 API 子集：
# 按 tag 查 release、创建 release、列资产、删同名资产、上传资产），用假的
# fixture dist 目录（dummy exe + 真实 sha256 sidecar + ps1）跑同步脚本，
# 断言请求顺序/上传字节/鉴权头，以及四条 fail-closed 路径：
#   - DRY_RUN=1 无 token：只打印计划、零请求、退出 0；
#   - 无 token 非 dry-run：明确报错退出、零请求（不得静默跳过）；
#   - 只有 GHCR_PAT、缺 BRIDGE_RELEASE_PAT：明确报错退出、零请求（不回退）；
#   - sha256 校验不符：任何网络写操作之前本地退出、零请求。
# 再覆盖两条发布路径：release 不存在→创建后上传；同名旧资产存在→先删后传。
#
# 不发任何对真实 GitHub 的请求（GITHUB_API_BASE 指向本地 mock），
# 不需要真 token（token 是写死的假字符串 test-dummy-token-not-real，
# 只用来验证脚本确实带 Authorization 头发出）。
#
# 用法：bash scripts/test-sync-bridge-release.sh
# 退出码：全部通过 0，否则非 0（末行打印 SUMMARY pass=N fail=M）。
set -u

cd "$(dirname "$0")/.." || exit 99
SYNC_SCRIPT="scripts/sync-bridge-release.sh"
FAKE_TOKEN="test-dummy-token-not-real"
TAG="v9.9.9"
VERSION="9.9.9"

PASS=0
FAIL=0
ok()   { PASS=$((PASS + 1)); echo "PASS: $*"; }
bad()  { FAIL=$((FAIL + 1)); echo "FAIL: $*" >&2; }
check() { # check <label> <cmd...>
  local label="$1"; shift
  if "$@" >/dev/null 2>&1; then ok "$label"; else bad "$label"; fi
}

WORK="$(mktemp -d)"
MOCK_PID=""
cleanup() {
  [ -n "$MOCK_PID" ] && kill "$MOCK_PID" 2>/dev/null
  rm -rf "$WORK"
}
trap cleanup EXIT

# ---------- fixture dist（不跑 go build：exe 是 dummy 字节，sha 是真的） ----------
DIST="$WORK/dist/windows"
mkdir -p "$DIST"
printf 'MZ dummy exe bytes for sync test\nsecond-line\n' > "$DIST/bridge-windows-amd64.exe"
printf '# dummy install script\n' > "$DIST/install-bridge.ps1"
printf '# dummy uninstall script\n' > "$DIST/uninstall-bridge.ps1"
printf '%s\n' "$VERSION" > "$DIST/VERSION"
(cd "$DIST" && sha256sum bridge-windows-amd64.exe > bridge-windows-amd64.exe.sha256)
(cd "$DIST" && sha256sum bridge-windows-amd64.exe > SHA256SUMS)
cp "$DIST/bridge-windows-amd64.exe" "$WORK/exe.orig"

# ---------- mock GitHub API ----------
cat > "$WORK/mock_github.py" <<'PY'
import json, os, sys, urllib.parse
from http.server import BaseHTTPRequestHandler, HTTPServer

MODE = os.environ.get("MOCK_MODE", "create")          # create | exists
LOG = os.environ["MOCK_LOG"]
UPLOAD_DIR = os.environ["MOCK_UPLOAD_DIR"]
PORT_FILE = os.environ["MOCK_PORT_FILE"]
EXPECT_AUTH = "Bearer " + os.environ["MOCK_EXPECT_TOKEN"]
RELEASE_ID = 42

def log(line):
    with open(LOG, "a") as f:
        f.write(line + "\n")

class H(BaseHTTPRequestHandler):
    def log_message(self, *a):  # silence stderr server logs
        pass
    def _send(self, code, body=b"", ctype="application/json"):
        self.send_response(code)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        if body:
            self.wfile.write(body)
    def _auth_ok(self):
        return self.headers.get("Authorization") == EXPECT_AUTH
    def _upload_url(self):
        return (f"http://127.0.0.1:{PORT}/uploads/repos/stickland1101/bridge-release"
                f"/releases/{RELEASE_ID}/assets{{?name,label}}")
    def _handle(self, method):
        u = urllib.parse.urlparse(self.path)
        path = u.path
        if path == "/__health":
            return self._send(200, b"ok", "text/plain")
        auth = "auth-ok" if self._auth_ok() else "auth-BAD"
        log(f"{method} {path} {auth}")
        if not self._auth_ok():
            return self._send(401, b'{"message":"Bad credentials"}')
        length = int(self.headers.get("Content-Length") or 0)
        body = self.rfile.read(length) if length else b""
        if method == "GET" and "/releases/tags/" in path:
            if MODE == "exists":
                return self._send(200, json.dumps(
                    {"id": RELEASE_ID, "upload_url": self._upload_url()}).encode())
            return self._send(404, b'{"message":"Not Found"}')
        if method == "POST" and path.endswith("/releases"):
            return self._send(201, json.dumps(
                {"id": RELEASE_ID, "upload_url": self._upload_url()}).encode())
        if method == "GET" and path.endswith(f"/releases/{RELEASE_ID}/assets"):
            assets = []
            if MODE == "exists":
                assets = [{"name": "bridge-windows-amd64.exe", "id": 99}]
            return self._send(200, json.dumps(assets).encode())
        if method == "DELETE" and "/releases/assets/" in path:
            return self._send(204)
        if method == "POST" and path.startswith("/uploads/"):
            name = urllib.parse.parse_qs(u.query).get("name", [""])[0]
            name = os.path.basename(name)
            if not name:
                return self._send(400, b'{"message":"missing name"}')
            with open(os.path.join(UPLOAD_DIR, name), "wb") as f:
                f.write(body)
            return self._send(201, b'{"ok":true}')
        return self._send(404, b'{"message":"unmatched mock route"}')
    def do_GET(self): self._handle("GET")
    def do_POST(self): self._handle("POST")
    def do_DELETE(self): self._handle("DELETE")

srv = HTTPServer(("127.0.0.1", 0), H)
PORT = srv.server_address[1]
with open(PORT_FILE, "w") as f:
    f.write(str(PORT))
srv.serve_forever()
PY

PORT=""
start_mock() { # start_mock <mode> <logfile> <uploaddir>
  local mode="$1" logf="$2" updir="$3"
  mkdir -p "$updir"; : > "$logf"; rm -f "$WORK/port"
  MOCK_MODE="$mode" MOCK_LOG="$logf" MOCK_UPLOAD_DIR="$updir" \
  MOCK_PORT_FILE="$WORK/port" MOCK_EXPECT_TOKEN="$FAKE_TOKEN" \
    python3 "$WORK/mock_github.py" &
  MOCK_PID=$!
  for _ in $(seq 1 50); do
    [ -s "$WORK/port" ] && PORT="$(cat "$WORK/port")" && \
      curl -s "http://127.0.0.1:$PORT/__health" >/dev/null 2>&1 && return 0
    sleep 0.2
  done
  echo "mock server failed to start (mode=$mode)" >&2; exit 99
}
stop_mock() { [ -n "$MOCK_PID" ] && kill "$MOCK_PID" 2>/dev/null; wait "$MOCK_PID" 2>/dev/null; MOCK_PID=""; }

run_sync() { # run_sync <env-args...> ; prints via $WORK/out ; rc in $RC
  OUT="$WORK/out"; ERR="$WORK/err"
  env -i PATH="$PATH" HOME="$HOME" TAG="$TAG" DIST_DIR="$DIST" \
      GITHUB_API_BASE="http://127.0.0.1:$PORT" "$@" \
      bash "$SYNC_SCRIPT" >"$OUT" 2>"$ERR"
  RC=$?
}

# ---------- 1. dry-run：无 token、零请求、退出 0 ----------
start_mock create "$WORK/log1" "$WORK/up1"
run_sync DRY_RUN=1
[ "$RC" -eq 0 ] && ok "dry-run exits 0 without token" || bad "dry-run exits 0 without token (rc=$RC)"
check "dry-run prints plan" grep -q '\[dry-run\] done' "$ERR"
check "dry-run sends zero requests" test ! -s "$WORK/log1"
stop_mock

# ---------- 2. fail-closed：无 token 非 dry-run → 报错退出、零请求 ----------
start_mock create "$WORK/log2" "$WORK/up2"
run_sync BRIDGE_RELEASE_PAT= GHCR_PAT=
[ "$RC" -ne 0 ] && ok "missing secret fails closed (nonzero exit)" || bad "missing secret fails closed (nonzero exit)"
check "missing secret error names BRIDGE_RELEASE_PAT" grep -q 'BRIDGE_RELEASE_PAT is not set' "$ERR"
check "missing secret sends zero requests" test ! -s "$WORK/log2"
stop_mock

# ---------- 2b. fail-closed：缺 BRIDGE_RELEASE_PAT 时不得静默回退 GHCR_PAT ----------
start_mock create "$WORK/log2b" "$WORK/up2b"
run_sync BRIDGE_RELEASE_PAT= GHCR_PAT="$FAKE_TOKEN"
[ "$RC" -ne 0 ] && ok "missing BRIDGE_RELEASE_PAT fails closed even with GHCR_PAT" || bad "missing BRIDGE_RELEASE_PAT fails closed even with GHCR_PAT"
check "missing BRIDGE_RELEASE_PAT error is explicit" grep -q 'no silent GHCR_PAT fallback' "$ERR"
check "missing BRIDGE_RELEASE_PAT sends zero requests" test ! -s "$WORK/log2b"
stop_mock

# ---------- 3. sha256 不符 → 网络前本地退出、零请求 ----------
start_mock create "$WORK/log3" "$WORK/up3"
printf 'tampered' >> "$DIST/bridge-windows-amd64.exe"
run_sync BRIDGE_RELEASE_PAT="$FAKE_TOKEN"
[ "$RC" -ne 0 ] && ok "checksum mismatch fails (nonzero exit)" || bad "checksum mismatch fails (nonzero exit)"
check "checksum mismatch error is explicit" grep -q 'does not match' "$ERR"
check "checksum mismatch sends zero requests" test ! -s "$WORK/log3"
cp "$WORK/exe.orig" "$DIST/bridge-windows-amd64.exe"
stop_mock

# ---------- 4. happy path（release 不存在→创建→上传全部资产） ----------
start_mock create "$WORK/log4" "$WORK/up4"
run_sync BRIDGE_RELEASE_PAT="$FAKE_TOKEN"
[ "$RC" -eq 0 ] && ok "create-path sync exits 0" || bad "create-path sync exits 0 (rc=$RC; err=$(cat "$ERR"))"
check "create-path looks up release by tag" grep -q "GET .*releases/tags/$TAG" "$WORK/log4"
check "create-path creates release" grep -q "POST .*repos/stickland1101/bridge-release/releases " "$WORK/log4"
check "create-path lists existing assets" grep -q "GET .*releases/42/assets" "$WORK/log4"
check "all requests carry the token" bash -c "! grep -q auth-BAD '$WORK/log4'"
for a in bridge-windows-amd64.exe bridge-windows-amd64.exe.sha256 install-bridge.ps1 uninstall-bridge.ps1 SHA256SUMS; do
  check "uploaded asset: $a" test -f "$WORK/up4/$a"
done
check "uploaded exe bytes identical" cmp -s "$WORK/exe.orig" "$WORK/up4/bridge-windows-amd64.exe"
NUP="$(grep -c '^POST /uploads/' "$WORK/log4")"
[ "$NUP" -eq 5 ] && ok "create-path uploads exactly 5 assets" || bad "create-path uploads exactly 5 assets (got $NUP)"
stop_mock

# ---------- 5. 幂等替换（同名旧资产先删后传） ----------
start_mock exists "$WORK/log5" "$WORK/up5"
run_sync BRIDGE_RELEASE_PAT="$FAKE_TOKEN"
[ "$RC" -eq 0 ] && ok "replace-path sync exits 0" || bad "replace-path sync exits 0 (rc=$RC; err=$(cat "$ERR"))"
check "replace-path deletes old exe asset id=99" grep -q "DELETE .*releases/assets/99" "$WORK/log5"
DEL_LINE="$(grep -n '^DELETE ' "$WORK/log5" | head -1 | cut -d: -f1)"
UP_LINE="$(grep -n '^POST /uploads/' "$WORK/log5" | head -1 | cut -d: -f1)"
if [ -n "$DEL_LINE" ] && [ -n "$UP_LINE" ] && [ "$DEL_LINE" -lt "$UP_LINE" ]; then
  ok "delete happens before first upload"
else
  bad "delete happens before first upload (del=$DEL_LINE up=$UP_LINE)"
fi
check "replace-path re-uploads exe" test -f "$WORK/up5/bridge-windows-amd64.exe"
stop_mock

echo "SUMMARY pass=$PASS fail=$FAIL"
[ "$FAIL" -eq 0 ]
