#!/usr/bin/env python3
"""Seeded fuzz/property gate (tdd-rigor-4, 2026-12-28). Stdlib only:
hypothesis is not installed on this host and CI must not depend on it.
Deterministic: same seed -> same cases -> same verdict; failing case is
saved to corpus and shrunk (smaller, still failing) for reproduction.
Verdicts: PASS / FAIL / UNKNOWN (no properties or runs < min_runs;
UNKNOWN is never filled as PASS). shadow rc always 0; enforce rc
PASS=0 FAIL=1 UNKNOWN=3."""
import copy, json, math, os, random


class Property:
    def __init__(self, name, gen, check):
        self.name, self.gen, self.check = name, gen, check


# --- generators -----------------------------------------------------------
_ATOMS = [None, True, False, 0, 1, -1, 2, 120, 121, 10 ** 20, 0.0, 0.001,
          1.5, -0.5, float("inf"), float("-inf"), float("nan"),
          "", "x", "pass", "PASS", "assistant", "turn_end", "temp-mirror",
          "acp-12345678", "acp-12345678\n", "2026-12-28T00:00:00Z",
          "relay_frames_out_counter_diff"]


def json_value(rng, depth=0):
    if depth >= 3 or rng.random() < 0.55:
        return copy.deepcopy(rng.choice(_ATOMS))
    if rng.random() < 0.5:
        return [json_value(rng, depth + 1) for _ in range(rng.randint(0, 4))]
    keys = ["role", "type", "timestamp", "ts", "message", "frames_out",
            "external_id", "gate0_pass", "fatal_count", "a", "b"]
    return {rng.choice(keys): json_value(rng, depth + 1)
            for _ in range(rng.randint(0, 4))}


def mutate(rng, obj):
    """Deep-copy obj and corrupt 1-3 leaves / replace whole subtrees."""
    obj = copy.deepcopy(obj)
    for _ in range(rng.randint(1, 3)):
        if not isinstance(obj, (dict, list)) or rng.random() < 0.08:
            return json_value(rng)
        node = obj
        for _ in range(rng.randint(0, 2)):
            if isinstance(node, dict) and node:
                node = node[rng.choice(list(node))]
            elif isinstance(node, list) and node:
                node = node[rng.randrange(len(node))]
            else:
                break
        if isinstance(node, dict) and node:
            node[rng.choice(list(node))] = json_value(rng)
        elif isinstance(node, list) and node:
            node[rng.randrange(len(node))] = json_value(rng)
    return obj


# --- shrink ---------------------------------------------------------------
def _candidates(case):
    if isinstance(case, dict):
        for k in list(case):
            c = {kk: vv for kk, vv in case.items() if kk != k}
            yield c
            for sub in _candidates(case[k]):
                c = dict(case); c[k] = sub; yield c
    elif isinstance(case, list):
        for i in range(len(case)):
            yield case[:i] + case[i + 1:]
            for sub in _candidates(case[i]):
                yield case[:i] + [sub] + case[i + 1:]
    elif isinstance(case, str) and case:
        yield ""
        yield case[:len(case) // 2]
    elif isinstance(case, bool):
        yield None
    elif isinstance(case, (int, float)) and case not in (0, 1):
        yield 0
        yield 1


def _size(case):
    return len(json.dumps(case, default=str, sort_keys=True))


def shrink(case, fails):
    """Greedy: accept any strictly-smaller candidate that still fails."""
    size = _size
    improved = True
    while improved:
        improved = False
        for cand in _candidates(case):
            if size(cand) < size(case) and fails(cand):
                case, improved = cand, True
                break
    return case


# --- runner ---------------------------------------------------------------
def _fails(prop, case, err_type=None):
    # Shrink must preserve the failure kind: a KeyError from a gutted case
    # is not the original AssertionError and must not count as still-failing.
    try:
        return prop.check(copy.deepcopy(case)) is False and err_type is None
    except Exception as e:
        return err_type is None or type(e) is err_type


def run_properties(props, runs=300, seed=20261228, corpus_dir=None,
                   min_runs=100):
    if not props or runs < min_runs:
        return {"verdict": "UNKNOWN", "rc_enforce": 3, "rc_shadow": 0,
                "seed": seed, "reason": "no properties or runs<min_runs",
                "results": []}
    results, any_fail = [], False
    for prop in props:
        rng = random.Random("%s:%s" % (seed, prop.name))
        entry = {"name": prop.name, "runs": runs, "failed": False}
        for i in range(runs):
            case = prop.gen(rng)
            err = err_type = None
            try:
                ok = prop.check(copy.deepcopy(case)) is not False
            except Exception as e:  # property violated / target crashed
                ok, err, err_type = False, "%s: %s" % (type(e).__name__, e), type(e)
            if not ok:
                any_fail = True
                shrunk = shrink(case, lambda c: _fails(prop, c, err_type))
                entry.update(failed=True, case_index=i, error=err,
                             shrunk=shrunk)
                if corpus_dir:
                    os.makedirs(corpus_dir, exist_ok=True)
                    path = os.path.join(
                        corpus_dir, "%s-seed%s.json" % (prop.name, seed))
                    with open(path, "w") as fh:
                        json.dump({"property": prop.name, "seed": seed,
                                   "case_index": i, "case": case,
                                   "shrunk": shrunk, "error": err},
                                  fh, default=str, indent=2, sort_keys=True)
                    entry["corpus"] = os.path.basename(path)
                break
        results.append(entry)
    verdict = "FAIL" if any_fail else "PASS"
    return {"verdict": verdict, "rc_enforce": 1 if any_fail else 0,
            "rc_shadow": 0, "seed": seed, "results": results}
