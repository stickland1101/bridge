#!/usr/bin/env python3
"""Flag 注册表 (trunk-gate-4, 蓝: 表驱动重构, 测不变): name/default/owner/expiry,
过期清理清单, 重复注册拒绝, UNKNOWN 不填 0 (缺失/未知一律 "UNKNOWN", 与 0/False 可区分)."""
import argparse, json, sys
from dataclasses import dataclass
from datetime import date, datetime

UNKNOWN = "UNKNOWN"

class DuplicateFlagError(ValueError):
    pass

def _is_missing(v):
    return v is None or v == UNKNOWN or (isinstance(v, str) and not v.strip())

def _parse_date(value):
    if isinstance(value, datetime): return value.date()
    if isinstance(value, date): return value
    return date.fromisoformat(str(value).strip()[:10])

# 字段规格表: (字段名, 归一化函数) —— 新增字段只加一行, register 主流程不变
def _norm_expiry(name, v):
    if _is_missing(v): return UNKNOWN
    try: return _parse_date(v).isoformat()
    except (ValueError, TypeError) as e:
        raise ValueError(f"invalid expiry for {name}: {v!r}") from e

_FIELD_SPECS = (
    ("default", lambda name, v: UNKNOWN if v is None else v),
    ("owner",   lambda name, v: UNKNOWN if _is_missing(v) else v),
    ("expiry",  _norm_expiry),
)
# 分类表: (类别, 判定函数(flag, today)) —— cleanup/summary 共用同一分类, 防口径漂移
_CLASSES = (
    ("expired", lambda f, today: f.expiry != UNKNOWN and _parse_date(f.expiry) < today),
    ("unknown", lambda f, today: f.expiry == UNKNOWN),
    ("active",  lambda f, today: f.expiry != UNKNOWN and _parse_date(f.expiry) >= today),
)

@dataclass(frozen=True)
class Flag:
    name: str
    default: object = UNKNOWN
    owner: object = UNKNOWN
    expiry: object = UNKNOWN

class FlagRegistry:
    def __init__(self):
        self._flags = {}
    def __len__(self): return len(self._flags)
    def register(self, name, default=UNKNOWN, owner=UNKNOWN, expiry=UNKNOWN):
        if not isinstance(name, str) or not name.strip():
            raise ValueError("flag name must be non-empty string")
        name = name.strip()
        if name in self._flags:
            raise DuplicateFlagError(f"duplicate flag: {name}")
        raw = {"default": default, "owner": owner, "expiry": expiry}
        fields = {field: norm(name, raw[field]) for field, norm in _FIELD_SPECS}
        flag = Flag(name=name, **fields)
        self._flags[name] = flag
        return flag
    def get(self, name):
        return self._flags.get(name, UNKNOWN)
    def value(self, name):
        flag = self._flags.get(name)
        return UNKNOWN if flag is None else flag.default
    def _classify(self, now):
        today = _parse_date(now)
        groups = {label: [] for label, _ in _CLASSES}
        for flag in self._flags.values():
            for label, pred in _CLASSES:
                if pred(flag, today):
                    groups[label].append(flag); break
        groups["expired"].sort(key=lambda f: (f.expiry, f.name))
        groups["unknown"].sort(key=lambda f: f.name)
        return groups
    def cleanup_list(self, now):
        return [{"name": f.name, "default": f.default, "owner": f.owner,
                 "expiry": f.expiry, "action": "remove"}
                for f in self._classify(now)["expired"]]
    def summary(self, now):
        g = self._classify(now)
        return {"total": len(self._flags),
                "expired_count": UNKNOWN if g["unknown"] else len(g["expired"]),
                "active_count": len(g["active"]),
                "unknown_expiry": [f.name for f in g["unknown"]]}

def main(argv=None):
    p = argparse.ArgumentParser(description="flag registry expired cleanup")
    p.add_argument("path", help="JSON file: [{name,default,owner,expiry},...]")
    p.add_argument("--now", default=date.today().isoformat())
    args = p.parse_args(argv)
    with open(args.path, encoding="utf-8") as fh:
        rows = json.load(fh)
    reg = FlagRegistry()
    for row in rows:
        reg.register(row.get("name"), row.get("default", UNKNOWN),
                     row.get("owner", UNKNOWN), row.get("expiry", UNKNOWN))
    print(json.dumps({"cleanup": reg.cleanup_list(args.now),
                      "summary": reg.summary(args.now)}, ensure_ascii=False))
    return 0

if __name__ == "__main__":
    sys.exit(main())
