"""队列/ledger 多源 -> task-table 单真相合并 (候选, C2接线+真行后置)。
蓝: 单表驱动字段填充+冲突构造合并, 删重复分支。首源=真相, 后源只补缺。"""
STATES = frozenset({"ready", "红", "绿", "蓝", "blocked", "done"})
FIELDS = ("state", "owner", "deadline", "handle", "next", "lock")
_present = lambda v: v not in (None, "")

def merge_sources(sources):
    rows, conflicts, rejected, duplicates, total = {}, [], 0, 0, 0
    def conflict(rid, reason, kept, seen, src):
        conflicts.append({"id": rid, "field": "state", "reason": reason,
                          "kept": kept, "seen": seen, "source": src})
    for name, items in sources:
        for item in items or []:
            total += 1
            rid = (item or {}).get("id")
            if not rid:
                rejected += 1; continue
            state = item.get("state")
            known = state in STATES
            if rid not in rows:
                row = {"id": rid, "_source": name,
                       **{f: item[f] for f in FIELDS if _present(item.get(f)) and (f != "state" or known)}}
                if _present(state) and not known:
                    conflict(rid, "unknown_state", None, state, name)
                rows[rid] = row; continue
            duplicates += 1
            row = rows[rid]
            if _present(state) and not known:
                conflict(rid, "unknown_state", row.get("state"), state, name)
            elif known and _present(row.get("state")) and state != row["state"]:
                conflict(rid, "state_conflict", row["state"], state, name)
            row.update({f: item[f] for f in FIELDS
                        if not _present(row.get(f)) and _present(item.get(f)) and (f != "state" or known)})
    out = [rows[k] for k in sorted(rows)]
    by_state = {}
    for r in out:
        by_state[r.get("state") or "unknown"] = by_state.get(r.get("state") or "unknown", 0) + 1
    return {"rows": out, "conflicts": conflicts,
            "stats": {"input": total, "unique": len(out), "duplicates": duplicates,
                      "rejected": rejected, "by_state": by_state,
                      "sources": [n for n, _ in sources]}}
