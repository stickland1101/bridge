#!/usr/bin/env python3
"""Property suite S1-S6 over the real canary writer + accept judge.
Default targets are the hardened copies in targets/; point --target-dir
at hidden_files/ to run against the unhardened originals (known FAIL:
bool-as-int full-PASS fabrication, external trailing-newline, non-dict
crashes, parse_ts bool/inf). CLI: shadow default rc0, --enforce rc
PASS=0 FAIL=1 UNKNOWN=3."""
import argparse, contextlib, copy, importlib.util, json, math, os, sys, tempfile

import fuzz_property as fp

HERE = os.path.dirname(os.path.abspath(__file__))
GOOD_SNAP = {"canary_external": "acp-11111111-2222-4333-8444-555555555555",
             "canary_bytes_before": 100, "canary_bytes_after": 900,
             "frames_exec_delta": 7, "first_frame_s": 3.0, "gate0": True,
             "marker_enable_env": True, "marker_applied": True,
             "marker_missing": 0, "fatal_count": 0, "fatal_window_s": 60,
             "fatal_source": "relay-log"}
GOOD_RESULT = {"external_id": GOOD_SNAP["canary_external"],
               "transcript_path": "/t/x.jsonl", "written_at": "2026-12-28",
               "gate0_pass": True, "transcript_bytes_1": 100,
               "transcript_bytes_2": 900,
               "frames_source": "relay_frames_out_counter_diff",
               "frames_out_before": 10, "frames_out_after": 17,
               "frames_exec_delta": 7, "tail_role": "assistant",
               "relay_group": None, "relay_status_path": "/r.json",
               "first_frame_ms": 3000, "prompt_ts": 1000.0,
               "first_ts": 1003.0}
GOOD_BEFORE = {"transcript_path": "/t/x.jsonl", "frames_out": 10,
               "relay_group": None, "relay_status_path": "/r.json",
               "recorded_epoch": 900.0}


def load_targets(target_dir):
    def load(name, fname):
        spec = importlib.util.spec_from_file_location(
            name, os.path.join(target_dir, fname))
        mod = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(mod)
        return mod
    return (load("canary_writer_t", "canary_result_writer.py"),
            load("canary_judge_t", "firstframe_canary_accept_20261228.py"))


@contextlib.contextmanager
def _tmpfile(text, suffix):
    with tempfile.NamedTemporaryFile("w", suffix=suffix, delete=False) as fh:
        fh.write(text)
        path = fh.name
    try:
        yield path
    finally:
        os.unlink(path)


def build_properties(w, j):
    def s1(case):
        v = w.parse_ts(case)
        assert v is None or (isinstance(v, float) and math.isfinite(v) and v > 0), \
            "parse_ts(%r)=%r" % (case, v)
        if isinstance(case, bool) or case in (0, -1, float("inf"),
                                              float("-inf")) or \
                (isinstance(case, float) and math.isnan(case)):
            assert v is None, "parse_ts(%r) must be None, got %r" % (case, v)

    def s2(case):
        with _tmpfile(json.dumps(case), ".json") as path:
            try:
                v = w.read_frames_out(path)
                assert isinstance(v, int) and not isinstance(v, bool) and v >= 0
            except ValueError:
                pass  # only acceptable failure mode; else propagates

    def s3(case):
        kind, s = case
        matched = bool(w.EXTERNAL_RE.match(s)) and bool(j.EXTERNAL_RE.match(s))
        assert matched == (kind == "good"), "%s %r matched=%s" % (kind, s, matched)

    def gen_s3(rng):
        hexd = "0123456789abcdef"
        good = rng.choice([
            "acp-" + "".join(rng.choice(hexd) for _ in range(rng.randint(8, 32))),
            "acp-%s-%s-%s-%s-%s" % tuple(
                "".join(rng.choice(hexd) for _ in range(n))
                for n in (8, 4, 4, 4, 12))])
        if rng.random() < 0.5:
            return ("good", good)
        bad = rng.choice([good + "\n", good + " ", " " + good, good + "g",
                          "temp-mirror", "acp-", "acp-xyz", good.upper().replace("ACP", "acp") + "\n",
                          "acp-1234567", ""])
        return ("bad", bad)

    def s4(lines):
        with _tmpfile("\n".join(lines), ".jsonl") as path:
            t_prompt, t_first, tail = w.scan_transcript(path)
            for t in (t_prompt, t_first):
                assert t is None or (math.isfinite(t) and t > 0)
            assert tail is None or isinstance(tail, str)

    def gen_s4(rng):
        lines = []
        for _ in range(rng.randint(0, 8)):
            r = rng.random()
            if r < 0.4:
                lines.append(json.dumps(fp.json_value(rng)))
            elif r < 0.7:
                lines.append(json.dumps({
                    "role": rng.choice(["user", "assistant", "tool", 5, None]),
                    "timestamp": fp.json_value(rng),
                    "message": fp.json_value(rng)}))
            else:
                lines.append(rng.choice(["", "not json", "{", "null", "[]"]))
        return lines

    def judge_case(rng):
        return [fp.mutate(rng, GOOD_SNAP), fp.mutate(rng, GOOD_RESULT),
                fp.mutate(rng, GOOD_BEFORE),
                rng.choice([None, fp.mutate(rng, GOOD_SNAP), fp.json_value(rng)]),
                rng.choice(["preflip", "postflip"]),
                rng.choice([None, fp.json_value(rng)]),
                rng.choice([None, fp.json_value(rng)])]

    def s5(case):
        checks = j.judge(*copy.deepcopy(case))
        assert checks and all(s in ("PASS", "FAIL", "UNKNOWN")
                              for _, s, _ in checks), checks
        verdict, rc = j.verdict(checks)
        expect = ("FAIL", 1) if any(s == "FAIL" for _, s, _ in checks) else \
            ("UNKNOWN", 3) if any(s == "UNKNOWN" for _, s, _ in checks) else \
            ("PASS", 0)
        assert (verdict, rc) == expect

    corruptions = [
        ("snap", "canary_external", "acp-6d2bfc2e-490e-47ab-bba6-ea58408a33e6"),
        ("snap", "canary_external", "temp-mirror"),
        ("snap", "first_frame_s", None), ("snap", "first_frame_s", True),
        ("snap", "marker_missing", False), ("snap", "marker_missing", 1),
        ("snap", "fatal_count", None), ("snap", "fatal_count", True),
        ("snap", "gate0", "pass"),
        ("result", "transcript_bytes_1", True),
        ("result", "frames_exec_delta", True),
        ("result", "frames_out_after", True),
        ("result", "first_frame_ms", True),
        ("result", "prompt_ts", True),
        ("result", "frames_source", "bytes_derived"),
        ("result", "tail_role", "turn_end"),
        ("result", "gate0_pass", "pass"),
        ("before", "frames_out", 999),
    ]

    def s6(case):
        which, key, val = case
        snap, result, before = (copy.deepcopy(GOOD_SNAP),
                                copy.deepcopy(GOOD_RESULT),
                                copy.deepcopy(GOOD_BEFORE))
        {"snap": snap, "result": result, "before": before}[which][key] = val
        verdict, _ = j.verdict(j.judge(snap, result, before))
        assert verdict != "PASS", "corruption %s.%s=%r still PASS" % (which, key, val)

    return [
        fp.Property("s1_parse_ts", lambda rng: fp.json_value(rng), s1),
        fp.Property("s2_read_frames_out", lambda rng: fp.json_value(rng), s2),
        fp.Property("s3_external_re", gen_s3, s3),
        fp.Property("s4_scan_transcript", gen_s4, s4),
        fp.Property("s5_judge_no_crash", judge_case, s5),
        fp.Property("s6_judge_corruption",
                    lambda rng: rng.choice(corruptions), s6),
    ]


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--target-dir", default=os.path.join(HERE, "targets"))
    ap.add_argument("--runs", type=int, default=500)
    ap.add_argument("--seed", type=int, default=20261228)
    ap.add_argument("--corpus", default=os.path.join(HERE, "corpus"))
    ap.add_argument("--enforce", action="store_true")
    a = ap.parse_args()
    w, j = load_targets(a.target_dir)
    rep = fp.run_properties(build_properties(w, j), runs=a.runs, seed=a.seed,
                            corpus_dir=a.corpus)
    print(json.dumps(rep, default=str, indent=2, sort_keys=True))
    return rep["rc_enforce"] if a.enforce else rep["rc_shadow"]


if __name__ == "__main__":
    sys.exit(main())
