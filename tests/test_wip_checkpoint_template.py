#!/usr/bin/env python3
"""Tests for the WIP-checkpoint task-book template and validator."""
from __future__ import annotations

import importlib.util
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
TEMPLATE = ROOT / "docs" / "executor-guides" / "wip-checkpoint-template.md"
SCRIPT = ROOT / "scripts" / "validate-wip-checkpoint-template.py"

_spec = importlib.util.spec_from_file_location("validate_wip_template", SCRIPT)
validator = importlib.util.module_from_spec(_spec)
assert _spec.loader is not None
_spec.loader.exec_module(validator)


class WipCheckpointTemplateTest(unittest.TestCase):
    def test_repository_template_passes(self):
        text = TEMPLATE.read_text(encoding="utf-8")
        self.assertEqual(validator.validate_text(text), [])

    def test_cli_repository_template_passes(self):
        proc = subprocess.run(
            [sys.executable, str(SCRIPT), str(TEMPLATE)],
            capture_output=True,
            text=True,
            check=False,
        )
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertIn("PASS:", proc.stdout)

    def test_missing_cadence_fails(self):
        text = TEMPLATE.read_text(encoding="utf-8").replace("≤15 分钟", "定期")
        failures = validator.validate_text(text)
        self.assertTrue(
            any("cadence" in f for f in failures), f"failures={failures}"
        )

    def test_missing_wip_push_or_persistence_fails(self):
        text = TEMPLATE.read_text(encoding="utf-8")
        text = text.replace("refs/heads/wip/", "refs/heads/topic/")
        failures = validator.validate_text(text)
        self.assertTrue(
            any("persistence" in f for f in failures), f"failures={failures}"
        )

    def test_missing_recovery_steps_fails(self):
        text = TEMPLATE.read_text(encoding="utf-8")
        text = text.replace("## 3. 租约迁移 / worktree 丢失后的恢复步骤", "## 3. 备注")
        failures = validator.validate_text(text)
        self.assertTrue(
            any("recovery" in f for f in failures), f"failures={failures}"
        )

    def test_missing_done_ordering_fails(self):
        text = TEMPLATE.read_text(encoding="utf-8").replace("已推送", "未确认")
        failures = validator.validate_text(text)
        self.assertTrue(
            any("ordering" in f for f in failures), f"failures={failures}"
        )

    def test_cli_negative_exit_nonzero(self):
        with tempfile.TemporaryDirectory(prefix="wip-template-neg-") as tmp:
            bad = Path(tmp) / "bad.md"
            bad.write_text("# template without required sections\n", encoding="utf-8")
            proc = subprocess.run(
                [sys.executable, str(SCRIPT), str(bad)],
                capture_output=True,
                text=True,
                check=False,
            )
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("FAIL:", proc.stdout)


if __name__ == "__main__":
    unittest.main(verbosity=2)
