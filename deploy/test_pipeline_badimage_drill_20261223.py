#!/usr/bin/env python3
"""Regression entrypoint for the bad-image drill-prep fail-first script.

Run: python3 deploy/test_pipeline_badimage_drill_20261223.py

The drill reads live main/beta refs through the broker remote.  A checkout that
has not fetched ``origin/beta`` cannot produce a PASS (UNKNOWN is not PASS), so
the test skips instead of pretending to be green.
"""

from __future__ import annotations

import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
SCRIPT = ROOT / "scripts" / "pipeline-badimage-drill-20261223.py"


def _has_origin_beta() -> bool:
    proc = subprocess.run(
        ["git", "-C", str(ROOT), "rev-parse", "--verify", "origin/beta"],
        capture_output=True, text=True, check=False)
    return proc.returncode == 0


class PipelineBadimageDrillTest(unittest.TestCase):
    @unittest.skipUnless(_has_origin_beta(),
                         "origin/beta not fetched; live refs would be UNKNOWN, not PASS")
    def test_drill_script_passes_disposable_checks(self):
        with tempfile.TemporaryDirectory(prefix="pipeline-badimage-test-") as tmp:
            root = Path(tmp) / "evidence"
            proc = subprocess.run(
                [sys.executable, "-B", str(SCRIPT), "--root", str(root), "--json"],
                capture_output=True, text=True, timeout=300, check=False)
            self.assertEqual(
                proc.returncode, 0,
                f"rc={proc.returncode}\nstdout={proc.stdout[-4000:]}\n"
                f"stderr={proc.stderr[-2000:]}")
            self.assertIn("BADIMAGE_SUMMARY overall=PASS", proc.stdout)
            for check_id in (
                "unknown.no_rollback_hook",
                "unknown.point_before_apply",
                "bad.restored_from_point.bridge_image",
                "bad.rollback_not_repeated",
                "point_unavailable.judged_unknown",
                "point_unavailable.no_apply",
            ):
                self.assertIn(check_id, proc.stdout, f"missing check {check_id}")


if __name__ == "__main__":
    unittest.main(verbosity=2)
