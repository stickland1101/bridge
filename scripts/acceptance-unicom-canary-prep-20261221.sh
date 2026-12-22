#!/usr/bin/env bash
# Local-fixture acceptance for deploy/canary/unicom-canary/*.
# Runs the real scripts with real child processes and prints raw rc for each
# command. Real unicom-win execution remains UNKNOWN; nothing here fakes PASS
# on the real machine.
set -u
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BASE_TMP="${BRIDGE_SESSION_TMP:-/tmp}"
TMP="$(mktemp -d "$BASE_TMP/unicom-canary-accept-XXXXXX")"
trap 'rm -rf "$TMP"' EXIT
python3 - "$ROOT" "$TMP" <<'PY'
import hashlib, json, os, re, shutil, stat, subprocess, sys, threading, time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

ROOT = Path(sys.argv[1])
TMP = Path(sys.argv[2])
CANARY = ROOT / "deploy" / "canary" / "unicom-canary"
PASS = 0
FAIL = 0
RESULTS = []

SENTINEL = "fixture-sentinel-token-not-a-real-credential"


def check(name, cond, detail=""):
    global PASS, FAIL
    if cond:
        PASS += 1
        print(f"ASSERT-OK {name}")
    else:
        FAIL += 1
        print(f"ASSERT-FAIL {name} {detail}")


def clean_env(home=None, extra=None):
    env = {}
    for k, v in os.environ.items():
        ku = k.upper()
        if any(x in ku for x in ("TOKEN", "SECRET", "PASSWORD", "API_KEY", "PRIVATE_KEY")):
            continue
        env[k] = v
    if home is not None:
        home = Path(home)
        home.mkdir(parents=True, exist_ok=True)
        env["HOME"] = str(home)
        env["XDG_CONFIG_HOME"] = str(home / ".config")
        env["XDG_STATE_HOME"] = str(home / ".local" / "state")
        env["GIT_CONFIG_GLOBAL"] = str(home / ".gitconfig")
        env["GIT_CONFIG_NOSYSTEM"] = "1"
    env["GIT_TERMINAL_PROMPT"] = "0"
    if extra:
        env.update(extra)
    return env


def run(cmd, env=None, cwd=None, timeout=120):
    print("\n$ " + " ".join(str(x) for x in cmd))
    p = subprocess.run([str(x) for x in cmd], cwd=cwd, env=env, text=True,
                       capture_output=True, timeout=timeout)
    if p.stdout:
        print(p.stdout, end="" if p.stdout.endswith("\n") else "\n")
    if p.stderr:
        print(p.stderr, end="" if p.stderr.endswith("\n") else "\n")
    print(f"RC={p.returncode}")
    RESULTS.append((cmd, p.returncode))
    return p


def sha(path):
    h = hashlib.sha256()
    with open(path, "rb") as f:
        while True:
            b = f.read(1 << 20)
            if not b:
                break
            h.update(b)
    return h.hexdigest()


def git(args, env, cwd=None):
    return subprocess.run(["git"] + [str(a) for a in args], cwd=cwd, env=env,
                          text=True, capture_output=True, timeout=60)


def seed_broker(base, env):
    seed = base / "seed"
    seed.mkdir(parents=True)
    git(["init", "-b", "main"], env, cwd=seed)
    (seed / "README.md").write_text("fixture seed\n")
    git(["add", "README.md"], env, cwd=seed)
    git(["-c", "user.name=Fixture", "-c", "user.email=fixture@local.invalid",
         "commit", "-m", "seed main"], env, cwd=seed)
    main_sha = git(["rev-parse", "HEAD"], env, cwd=seed).stdout.strip()
    broker_root = base / "broker"
    bare = broker_root / "stickland1101" / "bridge.git"
    bare.parent.mkdir(parents=True)
    r = git(["clone", "--bare", str(seed), str(bare)], env, cwd=base)
    assert r.returncode == 0, r.stderr
    return bare, main_sha, broker_root


def inbox_events(home, lane):
    d = Path(home) / ".local" / "state" / "bridge" / "lane-inbox" / lane
    if not d.is_dir():
        return []
    out = []
    for p in sorted(d.iterdir()):
        if p.is_file() and re.match(r"^\d+-.*\.json$", p.name):
            out.append((p, json.loads(p.read_text())))
    return out


# ---------------------------------------------------------------- Gate0
print("\n=== GATE0 ===")
real_env = os.environ.copy()
p = run(["node", CANARY / "gate0.mjs", "--min-free-gb", "1"], env=real_env)
check("gate0-real-host rc=0", p.returncode == 0)
check("gate0-real-host ok line", "GATE0-OK " in p.stdout and "work=yes" in p.stdout)

base = TMP / "gate0"
base.mkdir()
env = clean_env(base / "home-blocked")
work = base / "work"
work.mkdir()
p = run(["node", CANARY / "gate0.mjs", "--work-root", work,
         "--target-repo", base / "run-blocked" / "bridge",
         "--hostname-override", "hcss-ecs-47d5", "--fixture"], env=env)
check("gate0 forbidden-host rc=2", p.returncode == 2)
check("gate0 forbidden-host reason", "GATE0-BLOCKED reason=forbidden-host" in p.stdout)
check("gate0 forbidden-host zero writes",
      not (base / "home-blocked" / ".gitconfig").exists()
      and not (base / "run-blocked").exists())

env = clean_env(base / "home-nowork")
p = run(["node", CANARY / "gate0.mjs", "--work-root", base / "missing-work",
         "--target-repo", base / "run-nowork" / "bridge",
         "--hostname-override", "canary-fixture-host", "--fixture"], env=env)
check("gate0 work-missing rc=2", p.returncode == 2)
check("gate0 work-missing reason", "GATE0-BLOCKED reason=work-root-missing" in p.stdout)
check("gate0 work-missing zero writes",
      not (base / "home-nowork" / ".gitconfig").exists()
      and not (base / "run-nowork").exists())

env = clean_env(base / "home-direct")
direct_repo = base / "existing" / "bridge"
direct_repo.mkdir(parents=True)
git(["init", "-b", "main"], env, cwd=direct_repo)
git(["remote", "add", "origin", "https://github.com/stickland1101/bridge.git"], env, cwd=direct_repo)
p = run(["node", CANARY / "gate0.mjs", "--work-root", work,
         "--target-repo", direct_repo, "--hostname-override", "canary-fixture-host",
         "--fixture"], env=env)
check("gate0 direct-github rc=2", p.returncode == 2)
check("gate0 direct-github reason", "GATE0-BLOCKED reason=direct-github-forbidden" in p.stdout)
check("gate0 direct-github zero writes", not (base / "home-direct" / ".gitconfig").exists())

clone_base = TMP / "gate0-clone"
clone_base.mkdir()
env = clean_env(clone_base / "home")
cwork = clone_base / "work"
cwork.mkdir()
bare, main_sha, broker_root = seed_broker(clone_base, env)
prefix = broker_root.as_uri() + "/"
p = run(["node", CANARY / "gate0.mjs", "--work-root", cwork,
         "--target-repo", clone_base / "run" / "bridge",
         "--repo-url", "https://github.com/stickland1101/bridge.git",
         "--broker-git-prefix", prefix,
         "--hostname-override", "canary-fixture-host", "--fixture"], env=env)
check("gate0 auto-rewrite+clone rc=0", p.returncode == 0)
check("gate0 auto-rewrite+clone lines",
      "rewrite_added=yes" in p.stdout and "cloned=yes" in p.stdout)
target = clone_base / "run" / "bridge"
check("gate0 clone target real git", (target / ".git").exists())
check("gate0 clone main sha", git(["rev-parse", "HEAD"], env, cwd=target).stdout.strip() == main_sha)
check("gate0 rewrite persisted in isolated config",
      "insteadOf = https://github.com/" in (clone_base / "home" / ".gitconfig").read_text()
      and "insteadOf = git@github.com:" in (clone_base / "home" / ".gitconfig").read_text())
check("gate0 targeted repo cloned through broker URL",
      prefix in git(["ls-remote", "--get-url", "origin"], env, cwd=target).stdout)

env = clean_env(clone_base / "home-fail")
p = run(["node", CANARY / "gate0.mjs", "--work-root", cwork,
         "--target-repo", clone_base / "fail" / "bridge",
         "--repo-url", "https://github.com/stickland1101/bridge.git",
         "--broker-git-prefix", (clone_base / "empty-broker").as_uri() + "/",
         "--hostname-override", "canary-fixture-host", "--fixture"], env=env, timeout=60)
check("gate0 clone-fail rc=2", p.returncode == 2)
check("gate0 clone-fail reason", "GATE0-BLOCKED reason=clone-failed" in p.stdout)
check("gate0 clone-fail no target/partial",
      not (clone_base / "fail" / "bridge").exists()
      and not list((clone_base / "fail").glob("*.clone-partial-*")) if (clone_base / "fail").exists() else True)

# ---------------------------------------------------------------- update-exe
print("\n=== UPDATE-EXE ===")
upd = TMP / "update"
upd.mkdir()
install = upd / "install"
install.mkdir()
old_exe = install / "bridge.exe"
old_exe.write_text("#!/bin/sh\necho 'old exe has no version' >&2\nexit 1\n")
old_exe.chmod(0o755)
old_sha = sha(old_exe)
new_good = upd / "new-good.exe"
new_good.write_text('#!/bin/sh\nif [ "$1" = "--version" ]; then echo "bridge v9.9.9-canary"; exit 0; fi\nexit 0\n')
new_good.chmod(0o755)
good_sha = sha(new_good)
tasklog = upd / "taskctl.log"
taskctl = upd / "taskctl.sh"
taskctl.write_text('#!/bin/sh\nprintf "%s %s\\n" "$1" "$2" >> "$TASK_CTL_LOG"\n')
taskctl.chmod(0o755)
uenv = clean_env(extra={"TASK_CTL_LOG": str(tasklog), "BRIDGE_CRED_TOKEN": SENTINEL})

p = run(["node", CANARY / "update-exe.mjs", "update", "--install-dir", install,
         "--file", new_good, "--sha256", good_sha, "--task-command", taskctl,
         "--task-name", "bridge-serve", "--dry-run", "--fixture"], env=uenv)
check("update dry-run rc=0", p.returncode == 0 and "UPDATE-DRY-RUN-OK" in p.stdout)
check("update dry-run untouched",
      sha(old_exe) == old_sha and not (install / "bridge.exe.bak-canary").exists()
      and not tasklog.exists())

p = run(["node", CANARY / "update-exe.mjs", "update", "--install-dir", install,
         "--file", new_good, "--sha256", "0" * 64, "--task-command", taskctl,
         "--task-name", "bridge-serve", "--fixture"], env=uenv)
check("update bad-sha rc=2", p.returncode == 2 and "ERROR_CLASS=SHA256_MISMATCH" in p.stdout)
check("update bad-sha untouched",
      sha(old_exe) == old_sha and not (install / "bridge.exe.bak-canary").exists()
      and not tasklog.exists())

p = run(["node", CANARY / "update-exe.mjs", "update", "--install-dir", install,
         "--file", new_good, "--sha256", good_sha, "--task-command", taskctl,
         "--task-name", "bridge-serve", "--expect-version", "9.9.9-canary",
         "--fixture"], env=uenv)
check("update success rc=0", p.returncode == 0 and "UPDATE-OK" in p.stdout)
check("update success hashes",
      sha(old_exe) == good_sha and sha(install / "bridge.exe.bak-canary") == old_sha)
check("update success version readback", 'version="bridge v9.9.9-canary"' in p.stdout)
check("update success task stop/start",
      tasklog.read_text().splitlines() == ["stop bridge-serve", "start bridge-serve"])
check("update output scrubbed sentinel", SENTINEL not in p.stdout + p.stderr)

p = run(["node", CANARY / "update-exe.mjs", "rollback", "--install-dir", install,
         "--task-command", taskctl, "--task-name", "bridge-serve", "--fixture"], env=uenv)
check("rollback explicit rc=0", p.returncode == 0 and "ROLLBACK-OK" in p.stdout)
check("rollback explicit restored old sha", sha(old_exe) == old_sha)
check("rollback explicit task stop/start",
      tasklog.read_text().splitlines()[-2:] == ["stop bridge-serve", "start bridge-serve"])

ubad = TMP / "update-bad"
ubad.mkdir()
install_bad = ubad / "install"
install_bad.mkdir()
old_bad = install_bad / "bridge.exe"
old_bad.write_text("#!/bin/sh\nexit 1\n")
old_bad.chmod(0o755)
old_bad_sha = sha(old_bad)
bad_new = ubad / "bad-new.exe"
bad_new.write_text("#!/bin/sh\nexit 1\n")
bad_new.chmod(0o755)
bad_sha = sha(bad_new)
tasklog_bad = ubad / "taskctl.log"
uenv_bad = clean_env(extra={"TASK_CTL_LOG": str(tasklog_bad)})
p = run(["node", CANARY / "update-exe.mjs", "update", "--install-dir", install_bad,
         "--file", bad_new, "--sha256", bad_sha, "--task-command", taskctl,
         "--task-name", "bridge-serve", "--fixture"], env=uenv_bad)
check("update version-fail auto rollback rc=2",
      p.returncode == 2 and "ERROR_CLASS=VERSION_READBACK_FAILED" in p.stdout
      and "ROLLBACK-OK" in p.stdout)
check("update version-fail restored old sha", sha(old_bad) == old_bad_sha)
check("update version-fail backup kept", sha(install_bad / "bridge.exe.bak-canary") == old_bad_sha)

# ---------------------------------------------------------------- preflight
print("\n=== PREFLIGHT-BACKENDS ===")
pf = TMP / "preflight"
pfhome = pf / "home"
(pfhome / ".config" / "bridge").mkdir(parents=True)
token_file = pfhome / ".config" / "bridge" / "unicom.token"
token_file.write_text("fixture-dummy-token-value\n")
token_file.chmod(0o600)
backends = {
    "backends": [{
        "name": "unicom",
        "url": "http://127.0.0.1:19024",
        "kind": "resident",
        "token_file": "~/.config/bridge/unicom.token",
        "priority": 200,
        "session": True,
        "exec": True,
        "max_concurrent": 4,
    }],
    "allowed_roots": {
        "unicom": ["C:\\work", "C:\\Windows\\Temp"],
    },
}
sched = {"routing": {"order": ["colab"]}}
bpath = pfhome / ".config" / "bridge" / "backends.json"
spath = pfhome / ".config" / "bridge" / "sched.json"
bpath.write_text(json.dumps(backends, indent=2) + "\n")
spath.write_text(json.dumps(sched, indent=2) + "\n")
penv = clean_env(pfhome)
p = run(["node", CANARY / "preflight-backends.mjs", "--fixture"], env=penv)
check("preflight valid rc=0", p.returncode == 0 and "PREFLIGHT-OK" in p.stdout)
check("preflight never prints token content", "fixture-dummy-token-value" not in p.stdout + p.stderr)

misplaced = json.loads(json.dumps(backends))
misplaced.pop("allowed_roots", None)
misplaced["backends"][0]["allowed_roots"] = ["C:\\work", "C:\\Windows\\Temp"]
bpath.write_text(json.dumps(misplaced))
p = run(["node", CANARY / "preflight-backends.mjs", "--fixture"], env=penv)
check("preflight entry-level allowed_roots blocked",
      p.returncode == 2 and "allowed-roots-misplaced-entry" in p.stdout
      and "allowed-roots-missing-top-level" in p.stdout)

bad = json.loads(json.dumps(backends))
bad["backends"][0]["token"] = "fixture-plaintext-field-must-be-flagged"
bpath.write_text(json.dumps(bad))
p = run(["node", CANARY / "preflight-backends.mjs", "--fixture"], env=penv)
check("preflight plaintext field blocked",
      p.returncode == 2 and "plaintext-secret-field" in p.stdout)

bpath.write_text(json.dumps(backends))
spath.write_text(json.dumps({"routing": {"order": ["unicom", "colab"]}}))
p = run(["node", CANARY / "preflight-backends.mjs", "--fixture"], env=penv)
check("preflight sched routing blocked",
      p.returncode == 2 and "sched-routing-order-contains-unicom" in p.stdout)

spath.write_text(json.dumps(sched))
token_file.chmod(0o644)
p = run(["node", CANARY / "preflight-backends.mjs", "--fixture"], env=penv)
check("preflight token mode blocked",
      p.returncode == 2 and "token-file-mode=644" in p.stdout)
token_file.chmod(0o600)

# ---------------------------------------------------------------- task + lane_notify
print("\n=== TASK + LANE_NOTIFY ===")


class HealthHandler(BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path == "/health":
            body = json.dumps({"ok": True, "name": "unicom-win", "os": "windows"}).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
        else:
            self.send_response(404)
            self.end_headers()
    def log_message(self, *args):
        pass


srv = ThreadingHTTPServer(("127.0.0.1", 0), HealthHandler)
port = srv.server_address[1]
threading.Thread(target=srv.serve_forever, daemon=True).start()

task_base = TMP / "task-ok"
task_base.mkdir()
tenv = clean_env(task_base / "home")
twork = task_base / "work"
twork.mkdir()
tbare, tmain_sha, tbroker = seed_broker(task_base, tenv)
tprefix = tbroker.as_uri() + "/"
transcript = task_base / "transcript.jsonl"
serve_log = task_base / "serve.log"
transcript.write_text("")
serve_log.write_text("")
stop_writer = threading.Event()


def writer(forbidden=False):
    i = 0
    while not stop_writer.is_set():
        i += 1
        with open(transcript, "a") as f:
            f.write(json.dumps({"type": "session", "backend": "unicom-win", "seq": i}) + "\n")
        with open(serve_log, "a") as f:
            if forbidden and i >= 2:
                f.write("2026-12-21T00:00:00Z WARN 403 Forbidden from upstream\n")
            else:
                f.write(f"2026-12-21T00:00:00Z adapter spawn seq={i} root=C:\\\\work\n")
        time.sleep(0.2)


wt = threading.Thread(target=writer, daemon=True)
wt.start()
branch = "fix/unicom-canary-fixture-20261221"
lane = "lane-unicom-fixture-ok"
tenv["BRIDGE_CRED_TOKEN"] = SENTINEL
tenv["BRIDGE_TRACE_ID"] = "fixture-trace-ok"
p = run(["node", CANARY / "task.mjs", "--fixture",
         "--work-root", twork, "--run-dir", task_base / "run",
         "--repo-url", "https://github.com/stickland1101/bridge.git",
         "--broker-git-prefix", tprefix,
         "--branch", branch, "--lane-id", lane,
         "--marker", "UNICOM-CANARY-PREP-TEST-DONE",
         "--transcript", transcript, "--serve-log", serve_log,
         "--health-url", f"http://127.0.0.1:{port}/health",
         "--observe-seconds", "2", "--sample-seconds", "1"], env=tenv, timeout=60)
stop_writer.set()
wt.join(timeout=3)
srv.shutdown()
check("task success rc=0", p.returncode == 0)
check("task success markers", all(x in p.stdout for x in (
    "GATE0-OK", "rewrite_added=yes", "PUSH_OK", "LS_REMOTE_OK",
    "OBSERVATION-OK", "TASK-OK")))
check("task output has no sentinel", SENTINEL not in p.stdout + p.stderr)
m = re.search(r"TASK-OK branch=(\S+) commit=([0-9a-f]{40}) marker=(\S+)", p.stdout)
commit = m.group(2) if m else ""
check("task output commit parsed", bool(m))
remote_ref = git(["--git-dir", tbare, "rev-parse", f"refs/heads/{branch}"], tenv).stdout.strip()
check("pushed branch head matches", remote_ref == commit)
check("main untouched / beta absent",
      git(["--git-dir", tbare, "rev-parse", "refs/heads/main"], tenv).stdout.strip() == tmain_sha
      and "refs/heads/beta" not in git(["--git-dir", tbare, "show-ref"], tenv).stdout)
evs = inbox_events(task_base / "home", lane)
kinds = [e[1].get("kind") for e in evs]
check("lane events start/milestone/done", kinds == ["start", "milestone", "done"], str(kinds))
done_ev = evs[-1][1] if evs else {}
check("done fields valid",
      done_ev.get("branch") == branch and done_ev.get("commit") == commit
      and done_ev.get("marker") == "UNICOM-CANARY-PREP-TEST-DONE")
all_inbox_text = "\n".join(p.read_text() for p, _ in evs)
check("inbox has no sentinel", SENTINEL not in all_inbox_text)
commit_msg = git(["--git-dir", tbare, "log", "-1", "--format=%B", f"refs/heads/{branch}"], tenv).stdout
check("commit marker present and no sentinel",
      "UNICOM-CANARY-PREP-TEST-DONE" in commit_msg and SENTINEL not in commit_msg)
p_reader = run(["python3", ROOT / "deploy" / "lane_inbox.py",
                "--root", task_base / "home" / ".local" / "state" / "bridge" / "lane-inbox",
                "--lane", lane, "--json"], env=tenv)
check("lane_inbox reader sees done",
      p_reader.returncode == 0 and '"decision": "done"' in p_reader.stdout
      or p_reader.returncode == 0 and '"decision":"done"' in p_reader.stdout)

# blocked host: lane_notify blocked + zero target/config writes
blk = TMP / "task-blocked"
blk.mkdir()
benv = clean_env(blk / "home")
benv["BRIDGE_TRACE_ID"] = "fixture-trace-blocked"
blkwork = blk / "work"
blkwork.mkdir()
p = run(["node", CANARY / "task.mjs", "--fixture",
         "--work-root", blkwork, "--run-dir", blk / "run",
         "--repo-url", "https://github.com/stickland1101/bridge.git",
         "--broker-git-prefix", "file:///nonexistent-broker/",
         "--branch", "fix/unicom-canary-fixture-blocked",
         "--lane-id", "lane-unicom-fixture-blocked",
         "--marker", "UNICOM-CANARY-PREP-TEST-DONE",
         "--transcript", blk / "t.jsonl", "--serve-log", blk / "s.log",
         "--health-url", "http://127.0.0.1:9/health",
         "--hostname-override", "hcss-ecs-47d5",
         "--observe-seconds", "1", "--sample-seconds", "1"], env=benv, timeout=30)
check("task forbidden-host rc=2",
      p.returncode == 2 and "error_class=gate0:forbidden-host" in p.stdout)
check("task forbidden-host zero writes",
      not (blk / "run").exists() and not (blk / "home" / ".gitconfig").exists())
bevs = inbox_events(blk / "home", "lane-unicom-fixture-blocked")
check("task forbidden-host blocked event",
      [e[1].get("kind") for e in bevs] == ["blocked"])

# blocked work-root missing
mis = TMP / "task-missing"
mis.mkdir()
menv = clean_env(mis / "home")
menv["BRIDGE_TRACE_ID"] = "fixture-trace-missing"
p = run(["node", CANARY / "task.mjs", "--fixture",
         "--work-root", mis / "no-work", "--run-dir", mis / "run",
         "--branch", "fix/unicom-canary-fixture-missing",
         "--lane-id", "lane-unicom-fixture-missing",
         "--marker", "UNICOM-CANARY-PREP-TEST-DONE",
         "--transcript", mis / "t.jsonl", "--serve-log", mis / "s.log",
         "--health-url", "http://127.0.0.1:9/health",
         "--hostname-override", "canary-fixture-host",
         "--observe-seconds", "1", "--sample-seconds", "1"], env=menv, timeout=30)
check("task work-missing rc=2",
      p.returncode == 2 and "error_class=gate0:work-root-missing" in p.stdout)
check("task work-missing zero writes",
      not (mis / "run").exists() and not (mis / "home" / ".gitconfig").exists())
check("task work-missing blocked event",
      [e[1].get("kind") for e in inbox_events(mis / "home", "lane-unicom-fixture-missing")] == ["blocked"])

# blocked existing direct-github repo
dirbase = TMP / "task-direct"
dirbase.mkdir()
denv = clean_env(dirbase / "home")
denv["BRIDGE_TRACE_ID"] = "fixture-trace-direct"
dwork = dirbase / "work"
dwork.mkdir()
drun = dirbase / "run"
drepo = drun / "bridge"
drepo.mkdir(parents=True)
git(["init", "-b", "main"], denv, cwd=drepo)
(drepo / "x").write_text("x\n")
git(["add", "x"], denv, cwd=drepo)
git(["-c", "user.name=Fixture", "-c", "user.email=fixture@local.invalid",
     "commit", "-m", "direct fixture"], denv, cwd=drepo)
git(["remote", "add", "origin", "https://github.com/stickland1101/bridge.git"], denv, cwd=drepo)
dhead = git(["rev-parse", "HEAD"], denv, cwd=drepo).stdout.strip()
p = run(["node", CANARY / "task.mjs", "--fixture",
         "--work-root", dwork, "--run-dir", drun,
         "--branch", "fix/unicom-canary-fixture-direct",
         "--lane-id", "lane-unicom-fixture-direct",
         "--marker", "UNICOM-CANARY-PREP-TEST-DONE",
         "--transcript", dirbase / "t.jsonl", "--serve-log", dirbase / "s.log",
         "--health-url", "http://127.0.0.1:9/health",
         "--hostname-override", "canary-fixture-host",
         "--observe-seconds", "1", "--sample-seconds", "1"], env=denv, timeout=30)
check("task direct-github rc=2",
      p.returncode == 2 and "error_class=gate0:direct-github-forbidden" in p.stdout)
check("task direct-github zero repo/config writes",
      git(["rev-parse", "HEAD"], denv, cwd=drepo).stdout.strip() == dhead
      and git(["branch", "--list", "fix/unicom-canary-fixture-direct"], denv, cwd=drepo).stdout.strip() == ""
      and not (dirbase / "home" / ".gitconfig").exists())
check("task direct-github blocked event",
      [e[1].get("kind") for e in inbox_events(dirbase / "home", "lane-unicom-fixture-direct")] == ["blocked"])

# forbidden pattern in observed log must blocked, never done
failbase = TMP / "task-fail"
failbase.mkdir()
fenv = clean_env(failbase / "home")
fenv["BRIDGE_TRACE_ID"] = "fixture-trace-fail"
fwork = failbase / "work"
fwork.mkdir()
fbare, _, fbroker = seed_broker(failbase, fenv)
fprefix = fbroker.as_uri() + "/"
ftr = failbase / "t.jsonl"
fsl = failbase / "s.log"
ftr.write_text("")
fsl.write_text("2026-12-21T00:00:00Z WARN 403 Forbidden from upstream\n")
srv2 = ThreadingHTTPServer(("127.0.0.1", 0), HealthHandler)
port2 = srv2.server_address[1]
threading.Thread(target=srv2.serve_forever, daemon=True).start()
p = run(["node", CANARY / "task.mjs", "--fixture",
         "--work-root", fwork, "--run-dir", failbase / "run",
         "--repo-url", "https://github.com/stickland1101/bridge.git",
         "--broker-git-prefix", fprefix,
         "--branch", "fix/unicom-canary-fixture-fail",
         "--lane-id", "lane-unicom-fixture-fail",
         "--marker", "UNICOM-CANARY-PREP-TEST-DONE",
         "--transcript", ftr, "--serve-log", fsl,
         "--health-url", f"http://127.0.0.1:{port2}/health",
         "--observe-seconds", "1", "--sample-seconds", "1"], env=fenv, timeout=30)
srv2.shutdown()
check("task forbidden-pattern rc=2",
      p.returncode == 2 and "forbidden_pattern:403-forbidden:serve_log" in p.stdout)
fevs = inbox_events(failbase / "home", "lane-unicom-fixture-fail")
check("task forbidden-pattern no done event",
      "done" not in [e[1].get("kind") for e in fevs]
      and "blocked" in [e[1].get("kind") for e in fevs])

print(f"\nACCEPTANCE SUMMARY pass={PASS} fail={FAIL}")
sys.exit(0 if FAIL == 0 else 1)
PY
RC=$?
echo "ACCEPTANCE_RC=$RC"
exit "$RC"
