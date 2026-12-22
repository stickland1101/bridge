#!/usr/bin/env python3
"""Fail-first tests for scripts/verify-cred-traffic-20261222.py.

The traffic verifier must never turn missing/UNKNOWN evidence into PASS.  These
tests exercise the real CLI with hermetic fixture files (proc/net/dev, ss -tin,
nft JSON, and a temporary SQLite cred_events DB) so every source parser and the
comparison path run end to end.
"""

from __future__ import annotations

import json
import os
import sqlite3
import subprocess
import sys
import tempfile
import unittest
from datetime import datetime, timedelta, timezone
from pathlib import Path

REPO = Path(__file__).resolve().parent.parent
SCRIPT = REPO / "scripts" / "verify-cred-traffic-20261222.py"
SECRET = "cbt_SHOULD_NOT_APPEAR_9876543210"

BROKER_IP = "203.0.113.10"
MIB = 1024 * 1024


def write_netdev(path: Path, rx_bytes: int, tx_bytes: int, iface: str = "eth0") -> None:
    rows = [
        "Inter-|   Receive                                                |  Transmit",
        " face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed",
        f"  {iface}: {rx_bytes} 1 0 0 0 0 0 0 {tx_bytes} 1 0 0 0 0 0 0",
    ]
    path.write_text("\n".join(rows) + "\n", encoding="utf-8")


def write_ss(path: Path, rx_bytes: int, tx_bytes: int) -> None:
    text = (
        f"ESTAB 0 0 172.28.0.12:50000 {BROKER_IP}:443\n"
        f"\t cubic bytes_sent:{tx_bytes} bytes_acked:{tx_bytes} bytes_received:{rx_bytes}\n"
    )
    path.write_text(text, encoding="utf-8")


def write_nft(path: Path, present: bool) -> None:
    if not present:
        obj = {"nftables": [{"metainfo": {"version": "1.0.0", "release_name": "test"}}]}
    else:
        obj = {
            "nftables": [
                {"metainfo": {"version": "1.0.0", "release_name": "test"}},
                {"table": {"family": "inet", "name": "cred_traffic_rate", "handle": 1}},
                {"chain": {"family": "inet", "table": "cred_traffic_rate", "name": "out", "handle": 1}},
                {
                    "rule": {
                        "family": "inet",
                        "table": "cred_traffic_rate",
                        "chain": "out",
                        "handle": 2,
                        "expr": [{"limit": {"rate": 96, "burst": 10, "per": "minute"}}],
                    }
                },
            ]
        }
    path.write_text(json.dumps(obj), encoding="utf-8")


def make_evidence_log(rates: list[float], step: int = 60) -> str:
    lines: list[str] = []
    t0 = datetime(2026, 12, 23, 0, 0, 0, tzinfo=timezone.utc)
    rx = tx = 0
    lines.extend([t0.strftime("%Y-%m-%dT%H:%M:%SZ"), str(rx), str(tx)])
    for i, rate in enumerate(rates):
        delta = int(round(rate * MIB * step / 60.0))
        rx += delta
        tx += max(1, delta // 100)
        ts = (t0 + timedelta(seconds=step * (i + 1))).strftime("%Y-%m-%dT%H:%M:%SZ")
        lines.extend([ts, str(rx), str(tx)])
    return "\n".join(lines) + "\n"


def write_cred_db(path: Path, *, with_bytes: bool, bytes_in: int = 0, rows: int = 1) -> None:
    con = sqlite3.connect(path)
    try:
        if with_bytes:
            con.execute(
                "CREATE TABLE cred_events(id INTEGER PRIMARY KEY, event_id TEXT UNIQUE, ts INTEGER, bytes_in INTEGER, bytes_out INTEGER)"
            )
            for i in range(rows):
                con.execute(
                    "INSERT INTO cred_events(event_id, ts, bytes_in, bytes_out) VALUES(?,?,?,?)",
                    (f"ev-{i}", 1, bytes_in, bytes_in * 2),
                )
        else:
            con.execute(
                "CREATE TABLE cred_events(id INTEGER PRIMARY KEY, event_id TEXT UNIQUE, ts INTEGER)"
            )
            con.execute("INSERT INTO cred_events(event_id, ts) VALUES('ev-0', 1)")
        con.commit()
    finally:
        con.close()


class TrafficVerifyFailFirstTest(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory(prefix="cred-traffic-test-")
        self.dir = Path(self.tmp.name)
        self.addCleanup(self.tmp.cleanup)

    def _fixtures(
        self,
        tag: str,
        *,
        downstream_mib_min: float,
        nft_present: bool,
        nft_file: Path | None = None,
        canary_cmd: str = "true",
        extra: list[str] | None = None,
    ) -> tuple[Path, list[str]]:
        d = self.dir / tag
        d.mkdir(parents=True, exist_ok=True)
        nd_before = d / "netdev.before"
        nd_after = d / "netdev.after"
        ss_before = d / "ss.before"
        ss_after = d / "ss.after"
        nft = d / "nft.json"
        # sample-seconds=60 => bytes delta maps 1:1 to MiB/min
        delta = int(round(downstream_mib_min * MIB))
        write_netdev(nd_before, 10 * MIB, 1 * MIB)
        write_netdev(nd_after, 10 * MIB + delta, 1 * MIB + delta // 2)
        write_ss(ss_before, 1024, 2048)
        write_ss(ss_after, 1024 + delta, 2048 + delta // 2)
        if nft_file is None:
            write_nft(nft, nft_present)
            nft_file = nft
        args = [
            sys.executable,
            str(SCRIPT),
            "snapshot",
            "--stage",
            "post_deploy",
            "--out",
            str(d / "snapshot.json"),
            "--iface",
            "eth0",
            "--sample-seconds",
            "60",
            "--skip-gate0",
            "--net-dev-before",
            str(nd_before),
            "--net-dev-after",
            str(nd_after),
            "--ss-before",
            str(ss_before),
            "--ss-after",
            str(ss_after),
            "--nft-file",
            str(nft_file),
            "--broker-ip",
            BROKER_IP,
            "--broker-port",
            "443",
            "--canary-cmd",
            canary_cmd,
        ]
        if extra:
            args.extend(extra)
        return d / "snapshot.json", args

    def _run(self, args: list[str]) -> subprocess.CompletedProcess[str]:
        return subprocess.run(args, text=True, capture_output=True, timeout=30)

    def _snapshot(self, args: list[str], *, expect_rc: int, stage: str | None = None) -> Path:
        cp = self._run(args)
        self.assertEqual(cp.returncode, expect_rc, msg=f"stdout={cp.stdout!r} stderr={cp.stderr!r}")
        out = Path(args[args.index("--out") + 1])
        if stage is not None:
            obj = json.loads(out.read_text(encoding="utf-8"))
            obj["stage"] = stage
            out.write_text(json.dumps(obj), encoding="utf-8")
        return out

    def _verify(self, post: Path, remove: Path) -> subprocess.CompletedProcess[str]:
        return self._run(
            [
                sys.executable,
                str(SCRIPT),
                "verify",
                "--post-deploy",
                str(post),
                "--post-remove",
                str(remove),
            ]
        )

    def _good_pair(self, *, post: float = 5.0, remove: float = 5.5, remove_nft: bool = False):
        post_args = self._snapshot_args(
            "good-post", downstream_mib_min=post, nft_present=True, stage="post_deploy"
        )
        post = self._snapshot(post_args, expect_rc=0, stage="post_deploy")
        remove_args = self._snapshot_args(
            "good-remove", downstream_mib_min=remove, nft_present=remove_nft, stage="post_limit_removed"
        )
        remove = self._snapshot(remove_args, expect_rc=0, stage="post_limit_removed")
        return post, remove

    def _snapshot_args(self, tag: str, *, downstream_mib_min: float, nft_present: bool, stage: str):
        out, args = self._fixtures(tag, downstream_mib_min=downstream_mib_min, nft_present=nft_present)
        args[args.index("--stage") + 1] = stage
        return args

    def test_missing_script_fails_first(self) -> None:
        # Preserve the fail-first intent: when the verifier is absent, the suite
        # fails instead of silently skipping the traffic gate.
        self.assertTrue(SCRIPT.is_file(), f"missing verifier: {SCRIPT}")

    def test_good_direct_canary_and_limit_withdrawal_pass(self) -> None:
        post, remove = self._good_pair()
        cp = self._verify(post, remove)
        self.assertEqual(cp.returncode, 0, cp.stdout + cp.stderr)
        self.assertIn("RESULT=PASS", cp.stdout)
        self.assertIn("CHECK downstream.post_deploy=PASS", cp.stdout)
        self.assertIn("CHECK nft.post_remove=PASS", cp.stdout)

    def test_missing_nft_is_unknown_never_pass(self) -> None:
        post_args = self._fixtures(
            "unknown-post",
            downstream_mib_min=5.0,
            nft_present=True,
            nft_file=Path("/nonexistent/cred-nft.json"),
            extra=["--json"],
        )
        post = self._snapshot(post_args[1], expect_rc=2, stage="post_deploy")
        remove_args = self._snapshot_args(
            "unknown-remove", downstream_mib_min=5.5, nft_present=False, stage="post_limit_removed"
        )
        remove = self._snapshot(remove_args, expect_rc=0, stage="post_limit_removed")
        cp = self._verify(post, remove)
        self.assertEqual(cp.returncode, 2, cp.stdout + cp.stderr)
        self.assertIn("RESULT=UNKNOWN", cp.stdout)
        self.assertNotIn("RESULT=PASS", cp.stdout)
        self.assertIn("CHECK nft.post_deploy=UNKNOWN", cp.stdout)

    def test_insufficient_drop_fails(self) -> None:
        post, remove = self._good_pair(post=80.0, remove=80.0)
        cp = self._verify(post, remove)
        self.assertEqual(cp.returncode, 1, cp.stdout + cp.stderr)
        self.assertIn("RESULT=FAIL", cp.stdout)
        self.assertIn("CHECK downstream.post_deploy=FAIL", cp.stdout)

    def test_rebound_after_limit_withdrawal_fails(self) -> None:
        post, remove = self._good_pair(post=5.0, remove=20.0)
        cp = self._verify(post, remove)
        self.assertEqual(cp.returncode, 1, cp.stdout + cp.stderr)
        self.assertIn("RESULT=FAIL", cp.stdout)
        self.assertIn("CHECK downstream.no_rebound=FAIL", cp.stdout)

    def test_limit_still_present_after_withdrawal_fails(self) -> None:
        post, remove = self._good_pair(post=5.0, remove=5.0, remove_nft=True)
        cp = self._verify(post, remove)
        self.assertEqual(cp.returncode, 1, cp.stdout + cp.stderr)
        self.assertIn("RESULT=FAIL", cp.stdout)
        self.assertIn("CHECK nft.post_remove=FAIL", cp.stdout)

    def test_failed_canary_command_fails(self) -> None:
        post_args = self._fixtures(
            "bad-canary", downstream_mib_min=5.0, nft_present=True, canary_cmd="false"
        )[1]
        post = self._snapshot(post_args, expect_rc=1, stage="post_deploy")
        remove_args = self._snapshot_args(
            "bad-canary-remove", downstream_mib_min=5.5, nft_present=False, stage="post_limit_removed"
        )
        remove = self._snapshot(remove_args, expect_rc=0, stage="post_limit_removed")
        cp = self._verify(post, remove)
        self.assertEqual(cp.returncode, 1, cp.stdout + cp.stderr)
        self.assertIn("CHECK canary.fetch=FAIL", cp.stdout)

    def test_cred_events_present_but_db_missing_is_unknown(self) -> None:
        post_args = self._fixtures(
            "cred-missing",
            downstream_mib_min=5.0,
            nft_present=True,
            extra=["--cred-db", str(self.dir / "missing.db")],
        )[1]
        post = self._snapshot(post_args, expect_rc=2, stage="post_deploy")
        remove_args = self._snapshot_args(
            "cred-missing-remove", downstream_mib_min=5.5, nft_present=False, stage="post_limit_removed"
        )
        remove = self._snapshot(remove_args, expect_rc=0, stage="post_limit_removed")
        cp = self._verify(post, remove)
        self.assertEqual(cp.returncode, 2, cp.stdout + cp.stderr)
        self.assertIn("RESULT=UNKNOWN", cp.stdout)
        self.assertNotIn("RESULT=PASS", cp.stdout)
        self.assertIn("CHECK cred_events=UNKNOWN", cp.stdout)

    def test_cred_events_byte_columns_are_measured_read_only(self) -> None:
        db_before = self.dir / "cred.before.db"
        db_after = self.dir / "cred.after.db"
        write_cred_db(db_before, with_bytes=True, bytes_in=1000, rows=10)
        write_cred_db(db_after, with_bytes=True, bytes_in=1000, rows=20)
        post_args = self._fixtures(
            "cred-ok",
            downstream_mib_min=5.0,
            nft_present=True,
            extra=[
                "--cred-db-before",
                str(db_before),
                "--cred-db-after",
                str(db_after),
            ],
        )[1]
        post = self._snapshot(post_args, expect_rc=0, stage="post_deploy")
        obj = json.loads(post.read_text(encoding="utf-8"))
        self.assertEqual(obj["metrics"]["cred_events"]["state"], "ok")
        self.assertGreater(obj["metrics"]["cred_events"]["bytes_per_min"], 0)
        remove_args = self._snapshot_args(
            "cred-ok-remove", downstream_mib_min=5.5, nft_present=False, stage="post_limit_removed"
        )
        remove_args.extend([
            "--cred-db-before", str(db_after), "--cred-db-after", str(db_after)
        ])
        remove = self._snapshot(remove_args, expect_rc=0, stage="post_limit_removed")
        cp = self._verify(post, remove)
        self.assertEqual(cp.returncode, 0, cp.stdout + cp.stderr)
        self.assertIn("RESULT=PASS", cp.stdout)

    def test_secrets_in_inputs_are_redacted(self) -> None:
        bad_nft = self.dir / "bad-nft.json"
        bad_nft.write_text(f'{{"nftables": "{SECRET}"', encoding="utf-8")
        args = self._fixtures(
            "redact",
            downstream_mib_min=5.0,
            nft_present=True,
            nft_file=bad_nft,
            canary_cmd=f"python3 -c 'print(\"{SECRET}\")'",
        )[1]
        cp = self._run(args)
        self.assertEqual(cp.returncode, 2, cp.stdout + cp.stderr)
        snapshot = Path(args[args.index("--out") + 1]).read_text(encoding="utf-8")
        self.assertNotIn(SECRET, cp.stdout + cp.stderr)
        self.assertNotIn(SECRET, snapshot)
        self.assertNotIn("cbt_", snapshot)


class TrafficEvidenceFailFirstTest(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory(prefix="cred-traffic-evidence-")
        self.dir = Path(self.tmp.name)
        self.addCleanup(self.tmp.cleanup)

    def _run_evidence(self, text: str | None, *extra: str) -> subprocess.CompletedProcess[str]:
        path = self.dir / "eth0.log"
        if text is not None:
            path.write_text(text, encoding="utf-8")
        args = [sys.executable, str(SCRIPT), "evidence", "--log", str(path), *extra]
        return subprocess.run(args, text=True, capture_output=True, timeout=30)

    def _expect(self, text: str | None, status: str, rc: int, *extra: str) -> str:
        cp = self._run_evidence(text, *extra)
        self.assertEqual(cp.returncode, rc, msg=f"stdout={cp.stdout!r} stderr={cp.stderr!r}")
        self.assertIn(f"STATUS={status}", cp.stdout)
        self.assertIn(f"EVIDENCE_RC={rc}", cp.stdout)
        if status == "UNKNOWN":
            self.assertNotIn("STATUS=PASS", cp.stdout)
        return cp.stdout

    def test_missing_file_is_unknown(self) -> None:
        cp = subprocess.run(
            [sys.executable, str(SCRIPT), "evidence", "--log", str(self.dir / "absent.log")],
            text=True, capture_output=True, timeout=30,
        )
        self.assertEqual(cp.returncode, 2, cp.stdout + cp.stderr)
        self.assertIn("STATUS=UNKNOWN", cp.stdout)
        self.assertNotIn("STATUS=PASS", cp.stdout)

    def test_short_and_malformed_are_unknown(self) -> None:
        self._expect(make_evidence_log([5.0] * 5), "UNKNOWN", 2)
        self._expect("2026-12-23T00:00:00Z\nnotanint\n1\n", "UNKNOWN", 2)
        good = make_evidence_log([5.0] * 10)
        self._expect(good + "garbage\n", "UNKNOWN", 2)
        reset = good.splitlines()
        reset[-2] = str(max(0, int(reset[-2]) - 10 * MIB))
        self._expect("\n".join(reset) + "\n", "UNKNOWN", 2)

    def test_rate_limited_threshold_and_remainder_cap(self) -> None:
        self._expect(make_evidence_log([5.0] * 7 + [90.0] * 3), "FAIL", 1)
        self._expect(make_evidence_log([5.0] * 8 + [50.0] * 2), "PASS", 0)
        self._expect(make_evidence_log([5.0] * 8 + [96.0] * 2), "FAIL", 1)
        out = self._expect(make_evidence_log([5.0] * 10, step=120), "PASS", 0)
        self.assertIn("dt_s=120.0", out)

    def test_unlimited_baseline_and_json(self) -> None:
        self._expect(make_evidence_log([40.0] * 8 + [90.0] * 2), "FAIL", 1)
        self._expect(
            make_evidence_log([40.0] * 8 + [90.0] * 2), "PASS", 0,
            "--baseline", "unlimited",
        )
        cp = self._run_evidence(make_evidence_log([5.0] * 10), "--json")
        self.assertEqual(cp.returncode, 0, cp.stdout + cp.stderr)
        obj = json.loads(cp.stdout)
        self.assertEqual(obj["status"], "PASS")
        self.assertEqual(obj["baseline"], "rate-limited")


if __name__ == "__main__":
    unittest.main()
