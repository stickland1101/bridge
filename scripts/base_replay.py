"""组合门CI回放校验: base_sha入行, base+test红/+impl绿证据齐才绿。"""
RULES=[
 ("missing base_sha", lambda e: not e.get("base_sha")),
 ("base==head", lambda e: e.get("base_sha") and e.get("base_sha")==e.get("head_sha")),
 ("missing then_hash", lambda e: not e.get("then_hash")),
 ("missing ci run_id", lambda e: not (e.get("ci") or {}).get("run_id")),
]
def check_envelope(env): return [m for m,f in RULES if f(env)]
