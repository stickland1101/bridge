"""accesskey (reuse-5-accesskey) 蓝: per-node 只存哈希, 常量时间比对, 计划重叠窗/CAS/fail-closed."""
import base64, hashlib, hmac, json, secrets

def _hash(k):
    return hashlib.sha256(k.encode()).hexdigest()

def _new_key():
    return "nk_" + base64.urlsafe_b64encode(secrets.token_bytes(32)).decode().rstrip("=")

def mask(k):
    return k[:3] + "…" + k[-4:]

class NodeCreds:
    def __init__(self):
        self.store, self.audit, self._fail_since = {}, [], None

    def _record(self, node, op, gen, key, **extra):
        self.audit.append({"node": node, "op": op, "gen": gen, "fp": _hash(key)[:8], **extra})

    def issue(self, node):
        k = _new_key()
        self.store[node] = {"gen": 1, "hash": _hash(k), "prev": None, "deadline": None}
        self._record(node, "issue", 1, k)
        return k

    def auth(self, node, k, new_conn=False, now=None):
        if self._fail_since is not None and now is not None and now - self._fail_since > 60:
            return None
        r = self.store.get(node)
        if not r or not k or not hmac.compare_digest(_hash(k), r["hash"]):
            return None
        return {"node": node, "gen": r["gen"]}

    def stale(self, g):
        r = self.store[g["node"]]
        return g["gen"] != r["gen"] and g["gen"] != r.get("prev_gen")

    def rotate(self, node, mode, now, window=0, expect_gen=None):
        r = self.store[node]
        if expect_gen is not None and expect_gen != r["gen"]:
            return None
        k = _new_key()
        plan = mode == "plan"
        r.update(prev_gen=r["gen"] if plan else None,
                 deadline=now + window if plan else None,
                 gen=r["gen"] + 1, hash=_hash(k))
        self._record(node, "rotate", r["gen"], k, mode=mode)
        return k

    def reload_failed(self, since):
        self._fail_since = since

    def dump(self):
        return json.dumps({"store": self.store, "audit": self.audit})

    @classmethod
    def restore(cls, s):
        c, d = cls(), json.loads(s)
        c.store, c.audit = d["store"], d["audit"]
        return c
