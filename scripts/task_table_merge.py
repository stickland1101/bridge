"""队列/ledger 多源 -> task-table 单真相合并 (候选, C2接线+真行后置)。
首源=task-table真相; 后源只补缺字段不覆盖; 冲突全记录不静默。"""
STATES = {"ready", "红", "绿", "蓝", "blocked", "done"}
FIELDS = ("state", "owner", "deadline", "handle", "next", "lock")

def merge_sources(sources):
    rows, conflicts, rejected, duplicates, total = {}, [], 0, 0, 0
    for name, items in sources:
        for item in items or []:
            total += 1
            rid = (item or {}).get("id")
            if not rid:
                rejected += 1; continue
            state = item.get("state")
            if rid not in rows:
                row = {"id": rid, "_source": name}
                for f in FIELDS:
                    if item.get(f) not in (None, ""):
                        row[f] = item[f]
                if state and state not in STATES:
                    conflicts.append({"id": rid, "field": "state", "reason": "unknown_state",
                                      "kept": None, "seen": state, "source": name})
                    row.pop("state", None)
                rows[rid] = row; continue
            duplicates += 1
            row = rows[rid]
            if state and state not in STATES:
                conflicts.append({"id": rid, "field": "state", "reason": "unknown_state",
                                  "kept": row.get("state"), "seen": state, "source": name})
            elif state and row.get("state") and state != row["state"]:
                conflicts.append({"id": rid, "field": "state", "reason": "state_conflict",
                                  "kept": row["state"], "seen": state, "source": name})
            for f in FIELDS:
                if f == "state" and state not in STATES:
                    continue
                if row.get(f) in (None, "") and item.get(f) not in (None, ""):
                    row[f] = item[f]
    out = [rows[k] for k in sorted(rows)]
    by_state = {}
    for r in out:
        by_state[r.get("state") or "unknown"] = by_state.get(r.get("state") or "unknown", 0) + 1
    return {"rows": out, "conflicts": conflicts,
            "stats": {"input": total, "unique": len(out), "duplicates": duplicates,
                      "rejected": rejected, "by_state": by_state,
                      "sources": [n for n, _ in sources]}}
