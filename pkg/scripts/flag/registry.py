#!/usr/bin/env python3
"""Flag registry: shadow->canary->enforce->cleaned, expiry forced, inventory cap.
Row = enable claim ticket. Expired rows cannot be marked done, only transition/rollback.
register is insert-only (no REPLACE): state changes go through transition();
direct canary/enforce registration is an import of an existing state and
requires evidence, same gate as transition. expire-scan records every run
in flag_expire_runs so a resident caller leaves a DB true row each round.
Usage: registry.py --db flags.db init|seed|list|expire-scan|evidence|transition NAME STATE [--evidence REF]
"""
import argparse, json, sqlite3, time, os
STATES=["off","shadow","canary","enforce","cleaned"]
NEXT={"off":["shadow","cleaned"],"shadow":["canary","off","cleaned"],
      "canary":["enforce","shadow","off"],"enforce":["cleaned","shadow"],"cleaned":[]}
TTL={"shadow":72*3600,"canary":72*3600,"enforce":14*86400,"off":14*86400,"cleaned":14*86400}
CAP=20
EVIDENCE_STATES=("canary","enforce")  # shared gate: register import + transition
SCHEMA="""CREATE TABLE IF NOT EXISTS flag_registry(
 name TEXT PRIMARY KEY, owner TEXT NOT NULL, state TEXT NOT NULL,
 default_value TEXT, target TEXT, canary TEXT, rollback TEXT,
 entered_at INTEGER NOT NULL, expires_at INTEGER NOT NULL,
 evidence TEXT, created_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS flag_events(
 id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT, from_state TEXT,
 to_state TEXT, evidence TEXT, ts INTEGER);
CREATE TABLE IF NOT EXISTS flag_expire_runs(
 id INTEGER PRIMARY KEY AUTOINCREMENT, ts INTEGER NOT NULL,
 expired_count INTEGER NOT NULL, p0_count INTEGER NOT NULL, detail TEXT);"""
def db(p):
    c=sqlite3.connect(p); c.row_factory=sqlite3.Row; c.executescript(SCHEMA); return c
def _now(now=None):
    return now or int(time.time())
def _one(c,sql,*a):
    return c.execute(sql,a).fetchone()[0]
def _event(c,name,from_state,to_state,evidence,now):
    c.execute("INSERT INTO flag_events(name,from_state,to_state,evidence,ts) VALUES (?,?,?,?,?)",
      (name,from_state,to_state,evidence,now))
def _require_evidence(state,evidence):
    if state in EVIDENCE_STATES and not evidence:
        raise SystemExit("canary/enforce requires evidence ref (L2+L3 true row)")
def register(c,r,now=None):
    now=_now(now)
    st=r.get("state","off")
    if st not in STATES: raise SystemExit(f"unknown state {st}")
    _require_evidence(st,r.get("evidence"))
    if c.execute("SELECT 1 FROM flag_registry WHERE name=?", (r["name"],)).fetchone():
        raise SystemExit(f"flag {r['name']} already registered: use transition, register never overwrites")
    active=_one(c,"SELECT COUNT(*) FROM flag_registry WHERE state!='cleaned'")
    if active>=CAP: raise SystemExit(f"inventory cap {CAP}: clean old flags first")
    c.execute("INSERT INTO flag_registry VALUES (?,?,?,?,?,?,?,?,?,?,?)",
      (r["name"],r["owner"],st,r.get("default"),r.get("target"),r.get("canary"),
       r.get("rollback"),now,now+TTL[st],r.get("evidence"),now))
    _event(c,r["name"],None,st,r.get("evidence"),now); c.commit()
def transition(c,name,to,evidence=None,now=None):
    now=_now(now)
    row=c.execute("SELECT * FROM flag_registry WHERE name=?", (name,)).fetchone()
    if not row: raise SystemExit(f"unknown flag {name}")
    if to not in NEXT[row["state"]]:
        raise SystemExit(f"illegal {row['state']}->{to} for {name}")
    _require_evidence(to,evidence)
    c.execute("UPDATE flag_registry SET state=?,entered_at=?,expires_at=?,evidence=? WHERE name=?",
      (to,now,now+TTL[to],evidence or row["evidence"],name))
    _event(c,name,row["state"],to,evidence,now); c.commit()
def expire_scan(c,now=None,record=True):
    now=_now(now)
    rows=c.execute("SELECT * FROM flag_registry WHERE state!='cleaned' AND expires_at<? ORDER BY expires_at",(now,)).fetchall()
    out=[{"name":r["name"],"owner":r["owner"],"state":r["state"],
             "overdue_h":round((now-r["expires_at"])/3600,1),
             "successor":"transition-or-rollback","p0":now-r["expires_at"]>86400} for r in rows]
    if record:  # caller true row: even 0-expired rounds are recorded
        c.execute("INSERT INTO flag_expire_runs(ts,expired_count,p0_count,detail) VALUES (?,?,?,?)",
          (now,len(out),sum(1 for o in out if o["p0"]),json.dumps(out,ensure_ascii=False))); c.commit()
    return out
def export_evidence(c,unregistered_flags=None):
    """Fields consumed by red-tests/trunk-gate-4.py via FLAG_REGISTRY_EVIDENCE_JSON.
    Placeholder owners counted honestly; unregistered=None stays null (unknown)."""
    q=lambda s,*a: _one(c,s,*a)
    probe=db(":memory:")
    try:
        register(probe,{"name":"probe","owner":"probe","state":"enforce"},now=1); rejects=False
    except SystemExit: rejects=True
    expire_runs=q("SELECT COUNT(*) FROM flag_expire_runs")
    return {
      "flag_rows_with_evidence":q("SELECT COUNT(*) FROM flag_registry WHERE evidence IS NOT NULL AND evidence!='' AND owner!='' AND expires_at>0"),
      "expire_scan_caller_wired":expire_runs>0,
      "expire_scan_last_run_rows":expire_runs,
      "unregistered_flags":unregistered_flags,
      "placeholder_owners":q("SELECT COUNT(*) FROM flag_registry WHERE owner IN ('main-session','')"),
      "register_rejects_no_evidence_enforce":rejects}
def main():
    a=argparse.ArgumentParser(); a.add_argument("--db",default="flags.db")
    a.add_argument("cmd"); a.add_argument("args",nargs="*"); a.add_argument("--evidence")
    a.add_argument("--unregistered-count",type=int,default=None)
    x=a.parse_args(); c=db(x.db)
    if x.cmd=="init": print("ok")
    elif x.cmd=="seed":
        seed=json.load(open(os.path.join(os.path.dirname(__file__),"seed.json")))
        for r in seed: register(c,r)
        print(f"seeded {len(seed)}")
    elif x.cmd=="list":
        for r in c.execute("SELECT name,state,owner,expires_at FROM flag_registry ORDER BY name"):
            print(dict(r))
    elif x.cmd=="transition": transition(c,x.args[0],x.args[1],x.evidence); print("ok")
    elif x.cmd=="expire-scan": print(json.dumps(expire_scan(c),ensure_ascii=False))
    elif x.cmd=="evidence": print(json.dumps(export_evidence(c,x.unregistered_count),ensure_ascii=False))
    else: raise SystemExit("unknown cmd")
if __name__=="__main__": main()
