#!/usr/bin/env python3
"""Fixture 真跑 transcript-local-share.py 的接口/边界测试（纯标准库）。"""
from __future__ import annotations

import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

SCRIPT = Path(__file__).resolve().parent / "transcript-local-share.py"


def write(root: Path, rel: str, data: bytes) -> Path:
    p = root / rel
    p.parent.mkdir(parents=True, exist_ok=True)
    p.write_bytes(data)
    return p


class TranscriptLocalShareTest(unittest.TestCase):
    def run_cli(self, *args: str, env_extra: dict[str, str] | None = None):
        env = os.environ.copy()
        env.pop("CODEG_ACP_TRANSCRIPTS", None)
        if env_extra:
            env.update(env_extra)
        return subprocess.run(
            [sys.executable, str(SCRIPT), *args],
            capture_output=True,
            text=True,
            env=env,
            timeout=10,
        )

    def test_local_share_with_fixture(self):
        with tempfile.TemporaryDirectory(prefix="tls-test-") as td:
            base = Path(td)
            local = base / "local"
            remote = base / "remote"
            write(local, "pool-a/only-local.jsonl", b'{"k":"turn_end"}\n')
            write(local, "pool-a/shared.jsonl", b'{"k":"shared-local"}\n')
            write(local, "pool-b/archived.jsonl.gz", b"gz-local-archive")
            write(remote, "pool-a/shared.jsonl", b'{"k":"shared-remote-larger"}\n')
            write(remote, "pool-x/only-remote.jsonl", b'{"k":"remote"}\n')

            r = self.run_cli("--local-root", str(local), "--remote-root", str(remote), "--json")
            self.assertEqual(r.returncode, 0, r.stderr)
            rep = json.loads(r.stdout)
            self.assertEqual(rep["schema"], "bridge-transcript-local-share/v1")
            self.assertEqual(rep["total_files"], 4)
            self.assertEqual(rep["local_files"], 3)
            self.assertEqual(rep["local_only_files"], 2)
            self.assertEqual(rep["shared_files"], 1)
            self.assertEqual(rep["remote_only_files"], 1)
            self.assertAlmostEqual(rep["local_share"], 0.75)
            expected_local_bytes = len(b'{"k":"turn_end"}\n') + len(b'{"k":"shared-local"}\n') + len(b"gz-local-archive")
            expected_remote_only = len(b'{"k":"remote"}\n')
            self.assertEqual(rep["local_bytes"], expected_local_bytes)
            self.assertEqual(rep["remote_only_bytes"], expected_remote_only)
            self.assertAlmostEqual(
                rep["local_bytes_share"],
                expected_local_bytes / (expected_local_bytes + expected_remote_only),
            )

    def test_plain_preferred_over_gzip_sibling(self):
        with tempfile.TemporaryDirectory(prefix="tls-test-") as td:
            local = Path(td) / "local"
            write(local, "pi/dup.jsonl", b"plain")
            write(local, "pi/dup.jsonl.gz", b"gzip")
            r = self.run_cli("--local-root", str(local), "--list")
            self.assertEqual(r.returncode, 0, r.stderr)
            self.assertIn("total_files=1 local_files=1", r.stdout)
            self.assertIn("local_share=1.000000", r.stdout)
            self.assertIn("id=dup path=", r.stdout)

    def test_missing_root_rc2(self):
        with tempfile.TemporaryDirectory(prefix="tls-test-") as td:
            r = self.run_cli("--local-root", str(Path(td) / "missing"))
            self.assertEqual(r.returncode, 2)
            self.assertIn("root not found", r.stderr)

    def test_empty_roots_unknown_rc1(self):
        with tempfile.TemporaryDirectory(prefix="tls-test-") as td:
            local = Path(td) / "local"
            local.mkdir()
            r = self.run_cli("--local-root", str(local))
            self.assertEqual(r.returncode, 1)
            self.assertIn("no .jsonl", r.stderr)

    def test_default_root_env_override(self):
        with tempfile.TemporaryDirectory(prefix="tls-test-") as td:
            local = Path(td) / "local"
            write(local, "a.jsonl", b"{}\n")
            r = self.run_cli(env_extra={"CODEG_ACP_TRANSCRIPTS": str(local)})
            self.assertEqual(r.returncode, 0, r.stderr)
            self.assertIn("local_files=1", r.stdout)


if __name__ == "__main__":
    unittest.main()
