"""Machine-judged production probe for reuse-7-usage / super-1-router-ctx.
Verdict: PASS only L2(db row/flag readback)+L3(keyword log) both present and
consistent; FAIL on contradictory evidence; UNKNOWN on missing. HTTP 200 alone
never PASS. Missing != 0."""
import json,sys
def judge(ev):
    checks={}
    # reuse-7 quota direction: remaining<=10 must be blocked, >10 eligible
    q=ev.get("quota") or {}
    if "remaining" in q and "blocked" in q:
        checks["quota_direction"]= (q["blocked"]==(q["remaining"]<=10))
    led=ev.get("ledger_rows") or []
    if led: checks["ledger_wired"]= any("tokens" in r or "tokens_total" in r for r in led)
    # super-1 router caller wiring
    logs=ev.get("logs") or []
    if logs: checks["router_caller_log"]= any("router_ctx" in l and "caller=" in l for l in logs)
    if logs: checks["recall_log"]= any("recall" in l and ("hit" in l or "miss" in l) for l in logs)
    rows=ev.get("router_rows") or []
    if rows: checks["router_db_row"]= True
    flags=ev.get("flags") or {}
    if flags: checks["flag_readback"]= all(v is not None for v in flags.values())
    required=["quota_direction","ledger_wired","router_caller_log","recall_log","router_db_row","flag_readback"]
    if any(v is False for v in checks.values()): verdict="FAIL"
    elif all(checks.get(k) is True for k in required): verdict="PASS"
    else: verdict="UNKNOWN"
    return {"verdict":verdict,"checks":checks,"missing":[k for k in required if k not in checks],
            "http_status":ev.get("http_status"),"note":"200 alone never PASS; L2+L3 required"}
if __name__=="__main__":
    print(json.dumps(judge(json.load(sys.stdin))))
