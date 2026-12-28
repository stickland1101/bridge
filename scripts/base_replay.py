"""组合门CI回放校验: base_sha入行, base+test红/+impl绿证据齐才绿。"""
def check_envelope(env):
    errs=[]
    if not env.get("base_sha"): errs.append("missing base_sha")
    if env.get("base_sha") and env.get("base_sha")==env.get("head_sha"): errs.append("base==head")
    if not env.get("then_hash"): errs.append("missing then_hash")
    if not (env.get("ci") or {}).get("run_id"): errs.append("missing ci run_id")
    return errs
