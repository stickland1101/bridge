#!/usr/bin/env python3
"""Regression entrypoint for the autoclaim drill-prep fail-first script.

Run: python3 deploy/test_pipeline_autoclaim_drill_prep.py
"""

from __future__ import annotations

import subprocess
import sys
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
SCRIPT = ROOT / "scripts" / "pipeline-autoclaim-drill-prep-20261223.py"


class PipelineAutoclaimDrillPrepTest(unittest.TestCase):
    def test_drill_script_passes_all_disposable_checks(self):
        proc = subprocess.run(
            [sys.executable, "-B", str(SCRIPT), "--repo-root", str(ROOT)],
            capture_output=True,
            text=True,
            timeout=120,
            check=False,
        )
        self.assertEqual(
            proc.returncode,
            0,
            f"rc={proc.returncode}\nstdout={proc.stdout[-2000:]}\nstderr={proc.stderr[-1000:]}",
        )
        self.assertIn("PIPELINE-AUTOCLAIM-DRILL-PREP=PASS checks=44/44", proc.stdout)


if __name__ == "__main__":
    unittest.main(verbosity=2)
