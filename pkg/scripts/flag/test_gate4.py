import json, os, subprocess, sys, tempfile
sys.path.insert(0, os.path.dirname(__file__))
import registry as R

def fresh():
    return R.db(tempfile.mktemp(suffix=".db"))

def raises(fn):
    try:
        fn(); return False
    except SystemExit:
        return True

# S1 REPLACE bypass closed
c = fresh()
R.register(c, {"name": "f1", "owner": "alice", "state": "shadow"}, now=1000)
assert raises(lambda: R.register(c, {"name": "f1", "owner": "bob", "state": "enforce", "evidence": "x"}, now=2000))
row = c.execute("SELECT * FROM flag_registry WHERE name='f1'").fetchone()
assert row["state"] == "shadow" and row["owner"] == "alice" and row["created_at"] == 1000, dict(row)
# S2 direct canary/enforce without evidence rejected, with evidence import ok
assert raises(lambda: R.register(c, {"name": "f2", "owner": "alice", "state": "enforce"}, now=1000))
assert raises(lambda: R.register(c, {"name": "f2", "owner": "alice", "state": "canary"}, now=1000))
R.register(c, {"name": "f2", "owner": "alice", "state": "enforce", "evidence": "run:9"}, now=1000)
# S3 register writes event
ev = c.execute("SELECT COUNT(*) FROM flag_events WHERE name='f1' AND to_state='shadow'").fetchone()[0]
assert ev == 1, ev
# S4/S5 expire-scan records runs
c2 = fresh()
R.register(c2, {"name": "old", "owner": "main-session", "state": "shadow"}, now=1000)
out = R.expire_scan(c2, now=1000 + 100 * 3600)
assert out and out[0]["name"] == "old", out
runs = c2.execute("SELECT * FROM flag_expire_runs").fetchall()
assert len(runs) == 1 and runs[0]["expired_count"] == 1, [dict(r) for r in runs]
c3 = fresh()
R.register(c3, {"name": "new", "owner": "alice", "state": "shadow", "evidence": "run:1"}, now=1000)
assert R.expire_scan(c3, now=2000) == []
runs3 = c3.execute("SELECT * FROM flag_expire_runs").fetchall()
assert len(runs3) == 1 and runs3[0]["expired_count"] == 0
# S6 evidence export honest fields
e = R.export_evidence(c2, unregistered_flags=0)
assert e["expire_scan_caller_wired"] is True and e["expire_scan_last_run_rows"] >= 1, e
assert e["placeholder_owners"] == 1, e  # main-session counted, not hidden
assert e["register_rejects_no_evidence_enforce"] is True, e
assert e["unregistered_flags"] == 0 and e["flag_rows_with_evidence"] == 0, e
# S7 caller CLI
dbp = tempfile.mktemp(suffix=".db"); evp = tempfile.mktemp(suffix=".json")
cc = R.db(dbp); R.register(cc, {"name": "old", "owner": "alice", "state": "shadow"}, now=1000); cc.close()
caller = os.path.join(os.path.dirname(__file__), "expire_scan_caller.py")
r = subprocess.run([sys.executable, caller, "--db", dbp, "--evidence-out", evp,
                    "--unregistered-count", "0", "--now", str(1000 + 200 * 3600)],
                   capture_output=True, text=True)
assert r.returncode == 1 and "old" in r.stdout, (r.returncode, r.stdout, r.stderr)
evj = json.load(open(evp)); assert evj["expire_scan_last_run_rows"] >= 1, evj
print("PASS gate4 7/7 scenarios")
