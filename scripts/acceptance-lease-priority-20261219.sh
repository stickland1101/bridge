#!/usr/bin/env bash
# acceptance-lease-priority-20261219.sh — DRAFT acceptance gate for lease priority settings.
# Expected to FAIL on the survey HEAD (2026-12-19) until the gaps in
# reports/lease-priority-survey-20261219.md are implemented.
# Read-only w.r.t. host state: uses a private TMPDIR, loopback fake health
# endpoints, and a throwaway dash auth file.
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/.." && pwd)
TMP=$(mktemp -d "${BRIDGE_SESSION_TMP:-/tmp}/lease-priority-accept.XXXXXX")
trap 'rm -rf "$TMP"' EXIT
BIN="$TMP/bridge"
(cd "$ROOT" && go build -o "$BIN" ./cmd/bridge)
export ACCEPT_ROOT="$ROOT" ACCEPT_TMP="$TMP" ACCEPT_BIN="$BIN"
python3 - <<'PY'
import base64, json, os, socket, subprocess, sys, tempfile, threading, time, urllib.request, urllib.error
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

root = os.environ["ACCEPT_ROOT"]
tmp = os.environ["ACCEPT_TMP"]
binp = os.environ["ACCEPT_BIN"]
results = []

def check(name, ok, detail):
    results.append((name, bool(ok), detail))
    print(("PASS" if ok else "FAIL") + f"  {name}: {detail}")

def free_port():
    s = socket.socket(); s.bind(("127.0.0.1", 0)); p = s.getsockname()[1]; s.close(); return p

class Health:
    def __init__(self, name, kind, saturated=False):
        self.name, self.kind, self.saturated = name, kind, saturated
        self.port = free_port()
        outer = self
        class H(BaseHTTPRequestHandler):
            def do_GET(self):
                if self.path != "/v1/health":
                    self.send_response(404); self.end_headers(); return
                body = {
                    "ok": True, "name": outer.name, "host": "accept-local",
                    "session": True, "exec": True,
                    "active": 4 if outer.saturated else 0, "max_jobs": 4,
                    "sessions": 4 if outer.saturated else 0, "max_sessions": 4,
                    "mem_total_mb": 8192, "mem_avail_mb": 6144,
                    "load1": 0.1, "cpu": 4, "runtime_kind": outer.kind,
                }
                if outer.kind:
                    body.update({"runtime_id": outer.name + "-rid", "lease_status": "active",
                                 "lease_expires_at": 4102444800})
                raw = json.dumps(body).encode()
                self.send_response(200); self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(raw))); self.end_headers(); self.wfile.write(raw)
            def log_message(self, *a): pass
        self.srv = ThreadingHTTPServer(("127.0.0.1", self.port), H)
        threading.Thread(target=self.srv.serve_forever, daemon=True).start()

def stop_health(h):
    h.srv.shutdown(); h.srv.server_close()

def write(path, obj):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w") as f:
        f.write(obj if isinstance(obj, str) else json.dumps(obj) + "\n")

def go(args, env):
    e = dict(os.environ); e.update(env)
    return subprocess.run(args, text=True, capture_output=True, env=e, timeout=30)

def get_settings(port, auth):
    req = urllib.request.Request(f"http://127.0.0.1:{port}/api/settings")
    req.add_header("Authorization", "Basic " + base64.b64encode(auth.encode()).decode())
    with urllib.request.urlopen(req, timeout=5) as r:
        return r.status, json.loads(r.read().decode())

def post_settings(port, auth, body):
    req = urllib.request.Request(f"http://127.0.0.1:{port}/api/settings",
                                 data=json.dumps(body).encode(), method="POST")
    req.add_header("Authorization", "Basic " + base64.b64encode(auth.encode()).decode())
    req.add_header("X-Bridge-Dash", "1"); req.add_header("Content-Type", "application/json")
    try:
        with urllib.request.urlopen(req, timeout=5) as r:
            return r.status, json.loads(r.read().decode())
    except urllib.error.HTTPError as e:
        return e.code, json.loads(e.read().decode())

res = Health("cloud", "")
kag = Health("kaggle", "kaggle")
col = Health("colab", "colab")
full = Health("busy", "", saturated=True)
by_health = {h.name: h for h in (res, kag, col, full)}

base_env = {"HOME": os.path.join(tmp, "home"),
            "BRIDGE_SCHED": os.path.join(tmp, "sched.json"),
            "BRIDGE_LEASES": os.path.join(tmp, "leases.json"),
            "BRIDGE_COLAB_CONTROL": os.path.join(tmp, "control.json"),
            "BRIDGE_COLAB_HEALTH": os.path.join(tmp, "health.json")}
os.makedirs(base_env["HOME"], exist_ok=True)
write(base_env["BRIDGE_SCHED"], {"mode": "observe", "remote": {"est_mb": {"pi": 80}},
                                 "routing": {"mode": "priority"}})
write(base_env["BRIDGE_COLAB_CONTROL"], {})
write(base_env["BRIDGE_COLAB_HEALTH"], {})

# ---- T1/T2/T3/T7: dashboard /api/settings contract -------------------------
cfg = {
    "health_ttl_s": 1,
    "backends": [
        {"name": "cloud", "url": f"http://127.0.0.1:{res.port}", "kind": "resident", "session": True, "exec": True},
        {"name": "kaggle", "url": f"http://127.0.0.1:{kag.port}", "kind": "kaggle", "session": True, "exec": True},
        {"name": "colab", "url": f"http://127.0.0.1:{col.port}", "kind": "colab", "session": True, "exec": True},
        {"name": "local", "local": True, "session": True, "exec": True},
    ],
}
backends_path = os.path.join(tmp, "dash-backends.json")
write(backends_path, cfg)
sched_path = os.path.join(tmp, "dash-sched.json")
write(sched_path, {"mode": "observe"})
auth_file = os.path.join(tmp, "auth"); write(auth_file, "admin:accept-pass\n"); os.chmod(auth_file, 0o600)
dport = free_port()
dash_args = [binp, "dash", "-listen", f"127.0.0.1:{dport}", "-config", backends_path,
             "-sched", sched_path, "-auth-file", auth_file, "-admin-file", "",
             "-audit-file", os.path.join(tmp, "audit.jsonl"), "-logs-file", os.path.join(tmp, "logs.json"),
             "-state", "", "-events-file", "", "-leases", os.path.join(tmp, "dleases.json"),
             "-colab-lease", os.path.join(tmp, "dcolab.json"), "-kaggle-lease", os.path.join(tmp, "dkaggle.json"),
             "-modelscope-lease", os.path.join(tmp, "dms.json"), "-colab-control", os.path.join(tmp, "dctl.json"),
             "-colab-health", os.path.join(tmp, "dhealth.json"), "-tasks", "off",
             "-exec-queue", os.path.join(tmp, "execq.json"), "-lane-queue", os.path.join(tmp, "laneq.db"),
             "-bridge-db", os.path.join(tmp, "bridge.db"), "-executors", os.path.join(tmp, "executors.json"),
             "-executor-dead", os.path.join(tmp, "dead.json"), "-placement", os.path.join(tmp, "placement.json"),
             "-agents=false"]
dash = subprocess.Popen(dash_args, stdout=open(os.path.join(tmp, "dash.out"), "w"),
                        stderr=open(os.path.join(tmp, "dash.err"), "w"),
                        env={**os.environ, "HOME": base_env["HOME"]})
try:
    auth = "admin:accept-pass"
    ready = False
    for _ in range(50):
        try:
            get_settings(dport, auth); ready = True; break
        except Exception:
            time.sleep(0.1)
    if not ready:
        raise SystemExit("dash did not start; see stdout/stderr in temp dir (removed)")

    # T1: defaults per executor type: cloud/resident=3, kaggle=2, colab=1, local=-1.
    code, view = get_settings(dport, auth)
    got = {b["name"]: b.get("priority") for b in view.get("backends", [])}
    want = {"cloud": 3, "kaggle": 2, "colab": 1, "local": -1}
    check("T1 type-default priorities from GET /api/settings",
          code == 200 and got == want, f"HTTP={code} got={got} want={want}")

    # T2: dash can change per-type defaults and they round-trip. Field name is
    # a draft contract pending product/API naming; unknown fields are dropped today.
    proposed = {"mode": "priority", "balance_metric": "score",
                "kind_defaults": {"resident": 5, "kaggle": 4, "colab": 2}}
    code, resp = post_settings(dport, auth, {"op": "save_routing", "routing": proposed})
    code2, view2 = get_settings(dport, auth)
    got2 = (view2.get("routing") or {}).get("kind_defaults")
    check("T2 per-type default editable via dash and persisted",
          code == 200 and got2 == proposed["kind_defaults"],
          f"POST HTTP={code} ok={resp.get('ok')} GET.kind_defaults={got2}")

    # T3/T7: explicit per-backend override persists; max_concurrent=0 is preserved.
    override = [
        {"name": "cloud", "url": f"http://127.0.0.1:{res.port}", "kind": "resident",
         "priority": 9, "session": True, "exec": True, "max_concurrent": 0},
        {"name": "kaggle", "url": f"http://127.0.0.1:{kag.port}", "kind": "kaggle",
         "priority": 6, "session": True, "exec": True, "max_concurrent": 0},
        {"name": "local", "local": True, "priority": -7, "session": True, "exec": True, "max_concurrent": 0},
    ]
    code, resp = post_settings(dport, auth, {"op": "save_backends", "backends": override})
    code2, view3 = get_settings(dport, auth)
    got3 = {b["name"]: (b.get("priority"), b.get("max_concurrent")) for b in view3.get("backends", [])}
    check("T3/T7 explicit priority overrides persist and max_concurrent=0 stays 0",
          code == 200 and got3.get("cloud") == (9, 0) and got3.get("kaggle") == (6, 0) and got3.get("local") == (-7, 0),
          f"HTTP={code} got={got3}")
finally:
    dash.terminate()
    try: dash.wait(timeout=5)
    except subprocess.TimeoutExpired: dash.kill()

# ---- CLI dispatch checks ---------------------------------------------------
def run_why(tag, backends):
    p = os.path.join(tmp, tag + ".json")
    write(p, {"health_ttl_s": 1, "backends": backends})
    r = go([binp, "exec", "-why", "-remote", "-backend", "auto", "-agent", "pi",
            "-config", p, "-tasks", "off"], base_env)
    order = ""
    selected = ""
    for line in (r.stdout + "\n" + r.stderr).splitlines():
        if line.startswith("order="):
            order = line.split("=", 1)[1]
        if line.startswith("trace=") and " backend=" in line:
            selected = line.split(" backend=", 1)[1].split()[0]
    return r.returncode, order, selected, r.stdout + r.stderr

# T5: explicit 3/2/1 priorities must order cloud(3) > kaggle(2) > colab(1);
# no type-tier hardcode may override priority.
rc, order, sel, out5 = run_why("t5", [
    {"name": "cloud", "url": f"http://127.0.0.1:{res.port}", "kind": "resident", "priority": 3, "session": True, "exec": True},
    {"name": "kaggle", "url": f"http://127.0.0.1:{kag.port}", "kind": "kaggle", "priority": 2, "session": True, "exec": True},
    {"name": "colab", "url": f"http://127.0.0.1:{col.port}", "kind": "colab", "priority": 1, "session": True, "exec": True},
])
check("T5 priority 3>2>1 orders cloud>kaggle>colab (type tier must not override)",
      rc == 0 and order == "cloud,kaggle,colab" and sel == "cloud",
      f"RC={rc} order={order} selected={sel}")

# T4a: only a negative-priority backend exists -> must not be dispatched.
rc, order, sel, out = run_why("t4a", [
    {"name": "neg", "url": f"http://127.0.0.1:{res.port}", "kind": "resident", "priority": -5, "session": True, "exec": True},
])
check("T4a negative priority backend is not dispatchable",
      not (rc == 0 and order == "neg" and sel == "neg"),
      f"RC={rc} order={order} selected={sel}")

# T4b: explicit -backend neg must also be rejected (negative = disabled, no dispatch).
p = os.path.join(tmp, "t4b.json")
write(p, {"health_ttl_s": 1, "backends": [
    {"name": "neg", "url": f"http://127.0.0.1:{res.port}", "kind": "resident", "priority": -5, "session": True, "exec": True}]})
r = go([binp, "exec", "-why", "-remote", "-backend", "neg", "-agent", "pi", "-config", p, "-tasks", "off"], base_env)
check("T4b explicit negative-priority backend is rejected",
      r.returncode != 0 or "backend=neg " not in (r.stdout + r.stderr) and "backend=neg\n" not in (r.stdout + r.stderr),
      f"RC={r.returncode}")

# T6: primary full -> auto overflows to secondary healthy backend.
rc, order, sel, out6 = run_why("t6", [
    {"name": "busy", "url": f"http://127.0.0.1:{full.port}", "kind": "resident", "priority": 3, "session": True, "exec": True},
    {"name": "idle", "url": f"http://127.0.0.1:{res.port}", "kind": "resident", "priority": 1, "session": True, "exec": True},
])
check("T6 full primary overflows to secondary backend",
      rc == 0 and sel == "idle" and "busy" not in order,
      f"RC={rc} order={order} selected={sel}")

for h in (res, kag, col, full): stop_health(h)
failed = [n for n, ok, _ in results if not ok]
print(f"\nSUMMARY pass={len(results)-len(failed)} fail={len(failed)} failed={failed}")
sys.exit(1 if failed else 0)
PY
