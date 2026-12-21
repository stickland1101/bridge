#!/usr/bin/env python3
"""Tests for the live-shape gate task-book template and validator."""
from __future__ import annotations

import importlib.util
import re
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
TEMPLATE = ROOT / "docs" / "executor-guides" / "live-shape-gate-template.md"
SCRIPT = ROOT / "scripts" / "validate-live-shape-gate-template.py"

_spec = importlib.util.spec_from_file_location("validate_live_shape_gate_template", SCRIPT)
assert _spec is not None and _spec.loader is not None
validator = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(validator)


def drop_heading(text: str, pattern: str) -> str:
    """Remove the heading line matching pattern (and keep the rest)."""
    lines = text.splitlines(keepends=True)
    return "".join(line for line in lines if not re.match(pattern, line))


class LiveShapeGateTemplateTest(unittest.TestCase):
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

    def test_each_required_section_is_mandatory(self):
        text = TEMPLATE.read_text(encoding="utf-8")
        for _key, label, pattern in validator.REQUIRED_SECTIONS:
            with self.subTest(section=label):
                mutated = drop_heading(text, pattern)
                # Keep the exact original pattern anchored to the heading line.
                self.assertNotEqual(mutated, text, f"test mutation did not remove {label}")
                failures = validator.validate_text(mutated)
                self.assertTrue(
                    any("missing required section" in f for f in failures),
                    f"removing {label} should fail, got {failures}",
                )

    def test_missing_sections_reported_one_by_one(self):
        with tempfile.TemporaryDirectory(prefix="live-shape-neg-") as tmp:
            bad = Path(tmp) / "incomplete.md"
            bad.write_text("# incomplete task book\n", encoding="utf-8")
            proc = subprocess.run(
                [sys.executable, str(SCRIPT), str(bad)],
                capture_output=True,
                text=True,
                check=False,
            )
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("FAIL:", proc.stdout)
        for _key, label, _pattern in validator.REQUIRED_SECTIONS:
            self.assertIn(label, proc.stdout)

    def test_raw_package_items_are_each_reported(self):
        text = TEMPLATE.read_text(encoding="utf-8")
        marker = r"^##\s+.*现网原文包"
        body = validator.section_body(text, marker)
        self.assertIsNotNone(body)
        mutated = text.replace(body, "\n<占位>\n")
        failures = validator.validate_text(mutated)
        raw_failures = [f for f in failures if "raw_package item" in f]
        self.assertGreaterEqual(
            len(raw_failures),
            8,
            f"expected all raw-package items reported, got {failures}",
        )
        for item in ("调用方脚本", "argv", "env 键名", "HOME", "cwd", "gitconfig"):
            self.assertTrue(any(item in f for f in raw_failures), (item, raw_failures))
        self.assertTrue(any("binary version" in f for f in raw_failures), raw_failures)
        self.assertTrue(any("sha256" in f for f in raw_failures), raw_failures)

    def test_unannotated_unknown_fails_cli(self):
        text = TEMPLATE.read_text(encoding="utf-8")
        mutated = text + "\n| A9 | `probe` | UNKNOWN |\n"
        failures = validator.validate_text(mutated)
        self.assertTrue(
            any("UNKNOWN without annotation" in f for f in failures),
            f"unannotated UNKNOWN should fail, got {failures}",
        )
        with tempfile.TemporaryDirectory(prefix="live-shape-unknown-") as tmp:
            bad = Path(tmp) / "bad-unknown.md"
            bad.write_text(mutated, encoding="utf-8")
            proc = subprocess.run(
                [sys.executable, str(SCRIPT), str(bad)],
                capture_output=True,
                text=True,
                check=False,
            )
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("FAIL:", proc.stdout)
        self.assertIn("UNKNOWN without annotation", proc.stdout)

    def test_multiple_unannotated_unknowns_reported_individually(self):
        text = TEMPLATE.read_text(encoding="utf-8")
        mutated = text + "\n| A9 | `p1` | UNKNOWN |\n| A10 | `p2` | UNKNOWN |\n"
        failures = [
            f for f in validator.validate_text(mutated)
            if "UNKNOWN without annotation" in f
        ]
        self.assertEqual(len(failures), 2, failures)

    def test_annotated_unknown_is_allowed(self):
        text = TEMPLATE.read_text(encoding="utf-8")
        mutated = text + (
            "\n| A9 | `probe` | UNKNOWN[已标注: 原因=现网样本缺失; "
            "证据/补测=待 keeper 补跑; 负责人=owner] |\n"
        )
        failures = validator.validate_text(mutated)
        self.assertFalse(
            any("UNKNOWN without annotation" in f for f in failures),
            failures,
        )


if __name__ == "__main__":
    unittest.main(verbosity=2)
