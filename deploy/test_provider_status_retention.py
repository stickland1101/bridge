#!/usr/bin/python3
"""Tests for deploy/provider-status-retention.py (no network, temp dirs only)."""
import contextlib
import importlib.util
import io
import json
import os
import stat
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
SPEC = importlib.util.spec_from_file_location(
    "provider_status_retention", os.path.join(HERE, "provider-status-retention.py"))
PSR = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(PSR)

NOW = 1_800_000_000.0


def write_json(path, doc, compact=False):
    if compact:
        text = json.dumps(doc, ensure_ascii=False, separators=(",", ":"))
    else:
        text = json.dumps(doc, ensure_ascii=False, indent=1) + "\n"
    with open(path, "w", encoding="utf-8") as fh:
        fh.write(text)
    return os.path.getsize(path)


def read_json(path):
    with open(path, "r", encoding="utf-8") as fh:
        return json.load(fh)


def read_bytes(path):
    with open(path, "rb") as fh:
        return fh.read()


class ProviderStatusRetentionTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix="test-psr-")
        self.root = self.tmp.name
        self.cfg = PSR.resolve_config("14", "500", env={})

    def tearDown(self):
        self.tmp.cleanup()

    def run_retention(self, apply=False, dedupe=True, settle=0.0, sleep_fn=None):
        lines = []
        summary = PSR.run(
            [self.root], self.cfg, apply=apply, dedupe=dedupe,
            settle_seconds=settle, now=NOW, out=lines.append,
            sleep_fn=sleep_fn or (lambda _: None),
        )
        return summary, lines

    def test_prunes_expired_events_and_keeps_missing_ts(self):
        old = NOW - 15 * 86400
        fresh = NOW - 2 * 86400
        path = os.path.join(self.root, "kaggle.json")
        write_json(path, {
            "provider": "kaggle",
            "generated_at": "2026-12-15T00:00:00Z",
            "backends": [{"name": "a", "health_ok": True}],
            "events": [
                {"ts": old, "kind": "stale"},
                {"ts": fresh, "kind": "fresh"},
                {"kind": "no-ts"},
                {"ts": "not-a-date", "kind": "bad-ts"},
                {"ts": old + 1, "kind": "stale2"},
            ],
            "unknown_field": {"keep": True},
        })
        summary, lines = self.run_retention(apply=True)
        self.assertEqual(summary["candidates"], 1)
        self.assertEqual(summary["events_pruned"], 2)
        self.assertTrue(any(line.startswith("pruned ") for line in lines))
        doc = read_json(path)
        self.assertEqual(len(doc["events"]), 3)
        self.assertEqual(doc["unknown_field"], {"keep": True})
        self.assertEqual(doc["generated_at"], "2026-12-15T00:00:00Z")

    def test_event_cap_keeps_last_n(self):
        events = [{"ts": NOW - i, "n": i} for i in range(10)]
        doc = {"events": events}
        cfg = PSR.resolve_config("14", "3", env={})
        new_doc, dropped, _ = PSR.prepare_document(doc, cfg, NOW)
        self.assertEqual(dropped, 7)
        self.assertEqual([e["n"] for e in new_doc["events"]], [7, 8, 9])

    def test_dedupe_backends_keeps_best_row_and_order(self):
        backends = [
            {"name": "alpha", "state": "offline", "health_ok": False},
            {"name": "beta", "state": "online", "health_ok": True,
             "sessions": {"active": 1, "max": 2}},
            {"name": "ALPHA", "state": "online", "health_ok": True,
             "sessions": {"active": 0, "max": 4}},
            {"name": "", "state": "online"},
            {"name": "beta", "state": "online", "health_ok": False,
             "sessions": {"active": 0, "max": 2}},
        ]
        out, dropped = PSR.dedupe_backends(backends)
        self.assertEqual(dropped, 2)
        self.assertEqual([b["name"] for b in out], ["ALPHA", "beta", ""])
        self.assertTrue(out[0]["health_ok"])
        self.assertTrue(out[1]["health_ok"])
        self.assertEqual(len(out), 3)


    def test_dedupe_backends_uses_instance_uuid_not_name(self):
        backends = [
            {"name": "old-label", "instance_id": "uuid-1", "state": "offline",
             "health_ok": False},
            {"name": "new-label", "instance_id": "UUID-1", "state": "online",
             "health_ok": True, "sessions": {"active": 1, "max": 4}},
            # Same display name but different instance UUIDs are distinct instances.
            {"name": "shared", "instance_id": "uuid-2", "state": "online",
             "health_ok": True},
            {"name": "SHARED", "instance_id": "uuid-3", "state": "online",
             "health_ok": True},
        ]
        out, dropped = PSR.dedupe_backends(backends)
        self.assertEqual(dropped, 1)
        self.assertEqual([b["name"] for b in out], ["new-label", "shared", "SHARED"])
        self.assertTrue(out[0]["health_ok"])
        self.assertEqual(out[0]["instance_id"], "UUID-1")

    def test_current_state_is_preserved_while_history_is_pruned(self):
        path = os.path.join(self.root, "bridge.json")
        write_json(path, {
            "provider": "bridge",
            "kind": "resident",
            "updated_at": int(NOW),
            "backends": [{
                "name": "box-1", "instance_id": "uuid-9", "state": "healthy",
                "health_ok": True, "sessions": {"active": 1, "max": 2},
            }],
            "events": [
                {"ts": NOW - 30 * 86400, "event": "onboard"},
                {"ts": NOW - 60, "event": "health"},
            ],
        })
        summary, _ = self.run_retention(apply=True)
        self.assertEqual(summary["events_pruned"], 1)
        self.assertEqual(summary["backends_pruned"], 0)
        doc = read_json(path)
        # Current state is not rewritten or folded into history.
        self.assertEqual(doc["provider"], "bridge")
        self.assertEqual(doc["kind"], "resident")
        self.assertEqual(doc["updated_at"], int(NOW))
        self.assertEqual(len(doc["backends"]), 1)
        self.assertEqual(doc["backends"][0]["instance_id"], "uuid-9")
        self.assertEqual(doc["backends"][0]["sessions"], {"active": 1, "max": 2})
        # History array only keeps the fresh event.
        self.assertEqual([e["event"] for e in doc["events"]], ["health"])

    def test_dry_run_never_writes(self):
        path = os.path.join(self.root, "bridge.json")
        write_json(path, {"events": [{"ts": NOW - 20 * 86400}]})
        before = read_bytes(path)
        summary, _ = self.run_retention(apply=False)
        self.assertEqual(summary["files_rewritten"], 0)
        self.assertEqual(read_bytes(path), before)

    def test_apply_is_atomic_idempotent_and_preserves_mode(self):
        path = os.path.join(self.root, "bridge.json")
        write_json(path, {
            "provider": "bridge",
            "events": [
                {"ts": NOW - 20 * 86400, "kind": "old"},
                {"ts": NOW - 86400, "kind": "new"},
            ],
            "backends": [
                {"name": "x", "state": "offline"},
                {"name": "x", "state": "online", "health_ok": True},
            ],
        })
        os.chmod(path, 0o640)
        summary, lines = self.run_retention(apply=True)
        self.assertEqual(summary["files_rewritten"], 1)
        self.assertEqual(summary["events_pruned"], 1)
        self.assertEqual(summary["backends_pruned"], 1)
        self.assertGreater(summary["bytes_saved"], 0)
        self.assertTrue(any(line.startswith("pruned ") for line in lines))
        doc = read_json(path)
        self.assertEqual(doc["provider"], "bridge")
        self.assertEqual(len(doc["events"]), 1)
        self.assertEqual(doc["events"][0]["kind"], "new")
        self.assertEqual(len(doc["backends"]), 1)
        self.assertTrue(doc["backends"][0]["health_ok"])
        self.assertEqual(stat.S_IMODE(os.stat(path).st_mode), 0o640)
        self.assertEqual([n for n in os.listdir(self.root) if ".tmp-" in n], [])
        summary2, lines2 = self.run_retention(apply=True)
        self.assertEqual(summary2["candidates"], 0)
        self.assertEqual(summary2["files_rewritten"], 0)
        self.assertTrue(any(line.startswith("skip-unchanged ") for line in lines2))

    def test_compact_json_stays_compact(self):
        path = os.path.join(self.root, "kaggle.json")
        write_json(path, {"events": [
            {"ts": NOW - 30 * 86400}, {"ts": NOW - 86400},
        ]}, compact=True)
        self.assertNotIn(b"\n", read_bytes(path))
        self.run_retention(apply=True)
        raw = read_bytes(path)
        self.assertNotIn(b"\n", raw)
        self.assertEqual(len(read_json(path)["events"]), 1)

    def test_skips_symlink_invalid_and_unchanged(self):
        sub = os.path.join(self.root, "sub")
        os.mkdir(sub)
        target = os.path.join(sub, "target.json")
        write_json(target, {"events": [{"ts": NOW - 30 * 86400}]})
        link = os.path.join(self.root, "link.json")
        os.symlink(target, link)
        bad = os.path.join(self.root, "bad.json")
        with open(bad, "w", encoding="utf-8") as fh:
            fh.write("{not json")
        fresh = os.path.join(self.root, "fresh.json")
        write_json(fresh, {"events": [{"ts": NOW - 10}]})
        summary, lines = self.run_retention(apply=True)
        self.assertEqual(summary["files_rewritten"], 0)
        self.assertEqual(len(read_json(target)["events"]), 1)
        self.assertTrue(any(line.startswith("skip-nonregular ") for line in lines))
        self.assertTrue(any(line.startswith("skip-invalid ") for line in lines))
        self.assertTrue(any(line.startswith("skip-unchanged ") for line in lines))

    def test_changed_during_settle_is_skipped(self):
        path = os.path.join(self.root, "kaggle.json")
        write_json(path, {"events": [{"ts": NOW - 30 * 86400}]})

        def mutate(_seconds):
            with open(path, "w", encoding="utf-8") as fh:
                json.dump({"events": [{"ts": NOW - 30 * 86400}, {"ts": NOW - 1}]}, fh)

        summary, lines = self.run_retention(apply=True, settle=0.1, sleep_fn=mutate)
        self.assertEqual(summary["files_rewritten"], 0)
        self.assertEqual(summary["events_pruned"], 0)
        self.assertTrue(any(line.startswith("skip-changed ") for line in lines))
        self.assertEqual(len(read_json(path)["events"]), 2)

    def test_no_dedupe_flag_only_prunes_events(self):
        path = os.path.join(self.root, "bridge.json")
        write_json(path, {
            "events": [{"ts": NOW - 30 * 86400}],
            "backends": [{"name": "x"}, {"name": "x"}],
        })
        summary, _ = self.run_retention(apply=True, dedupe=False)
        self.assertEqual(summary["events_pruned"], 1)
        self.assertEqual(summary["backends_pruned"], 0)
        self.assertEqual(len(read_json(path)["backends"]), 2)

    def test_default_is_unlimited_events_and_explicit_cap_works(self):
        # B 类自设帽禁用：默认保留全部事件（600 条不丢）；显式正数才裁剪。
        path = os.path.join(self.root, "bridge.json")
        write_json(path, {"events": [{"ts": NOW - 1, "i": i} for i in range(600)]})
        cfg = PSR.resolve_config("14", None, env={})
        self.assertEqual(cfg["max_events"], 0)
        summary = PSR.run([self.root], cfg, apply=True, settle_seconds=0,
                          now=NOW, out=lambda _line: None)
        self.assertEqual(summary["events_pruned"], 0)
        self.assertEqual(len(read_json(path)["events"]), 600)
        cfg_cap = PSR.resolve_config("14", "10", env={})
        self.assertEqual(cfg_cap["max_events"], 10)
        large = PSR.resolve_config("14", "1000001", env={})
        self.assertEqual(large["max_events"], 1000001)
        self.assertEqual(large["warnings"], [])
        summary2 = PSR.run([self.root], cfg_cap, apply=True, settle_seconds=0,
                           now=NOW, out=lambda _line: None)
        self.assertEqual(summary2["events_pruned"], 590)
        self.assertEqual(len(read_json(path)["events"]), 10)

    def test_config_fallbacks_and_default_roots(self):
        cfg = PSR.resolve_config("nope", "-1", env={})
        self.assertEqual(cfg["retention_days"], PSR.DEFAULT_RETENTION_DAYS)
        self.assertEqual(cfg["max_events"], 0)
        self.assertEqual(len(cfg["warnings"]), 2)
        cfg2 = PSR.resolve_config("0", "99999999", env={})
        self.assertEqual(cfg2["retention_days"], PSR.DEFAULT_RETENTION_DAYS)
        self.assertEqual(cfg2["max_events"], 99999999)
        roots = PSR.default_roots({"BRIDGE_PROVIDER_STATUS_DIR": "/x",
                                   "COLAB_LAB_PROVIDER_STATUS_DIR": "/y"})
        self.assertEqual(roots, ["/x"])
        self.assertFalse(PSR.safe_root("/"))
        self.assertFalse(PSR.safe_root(os.path.join(self.root, "missing")))

    def test_cli_requires_existing_explicit_root(self):
        err = io.StringIO()
        with contextlib.redirect_stderr(err):
            rc = PSR.main(["--root", os.path.join(self.root, "missing")])
        self.assertEqual(rc, 2)
        self.assertIn("unsafe or missing root", err.getvalue())

    def test_cli_apply_and_json_summary(self):
        path = os.path.join(self.root, "bridge.json")
        write_json(path, {"events": [{"ts": 1}]})
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            rc = PSR.main(["--root", self.root, "--apply", "--json", "--settle-seconds", "0"])
        self.assertEqual(rc, 0)
        summary = json.loads(out.getvalue())
        self.assertEqual(summary["files_rewritten"], 1)
        self.assertEqual(len(read_json(path)["events"]), 0)


if __name__ == "__main__":
    unittest.main(verbosity=2)
