#!/usr/bin/env python3
"""Static checks for the isolated laneq shadow-owner spec and seed cron."""

from __future__ import annotations

import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
SPEC = ROOT / "deploy/laneq-shadow/README.md"
ENV = ROOT / "deploy/laneq-shadow/laneq-shadow.env.example"
CRON = ROOT / "deploy/cron/bridge-laneq-shadow-seed.cron"
SMOKE = ROOT / "scripts/laneq-shadow-owner-smoke.sh"
PROD_PREFIXES = (
    "/home/collin/.local/state/bridge",
    "/home/bridge/.local/state/bridge",
    "/root/.local/state/bridge",
    "/tmp/bridge-state",
)


class ShadowOwnerSpecTest(unittest.TestCase):
    def test_state_paths_are_isolated_and_loopback(self) -> None:
        text = ENV.read_text(encoding="utf-8")
        for key in ("BRIDGE_LANE_QUEUE", "BRIDGE_DISPATCH_LEDGER", "BRIDGE_LANE_SINK_LEDGER"):
            line = next(x for x in text.splitlines() if x.startswith(key + "="))
            value = line.split("=", 1)[1]
            self.assertIn("/laneq-shadow/", value, line)
            for prefix in PROD_PREFIXES:
                self.assertFalse(value == prefix or value.startswith(prefix + "/"), line)
        self.assertIn("BRIDGE_DB_WRITE=0", text)
        self.assertIn("BRIDGE_LANE_HEALTH_LISTEN=127.0.0.1:8790", text)
        self.assertIn("BRIDGE_LANE_SINK_LISTEN=127.0.0.1:8791", text)
        self.assertIn("BRIDGE_LANE_SINK_MODE=shadow", text)

    def test_readme_documents_self_heal_and_staged_rollout(self) -> None:
        text = SPEC.read_text(encoding="utf-8")
        for want in (
            "state/laneq-shadow",
            "Restart=always",
            "restart: unless-stopped",
            "127.0.0.1:8790",
            "127.0.0.1:8791",
            "**Shadow**",
            "**Single project**",
            "**Full**",
            "starts serve/sink",
        ):
            self.assertIn(want, text)

    def test_seed_cron_is_enqueue_only(self) -> None:
        text = CRON.read_text(encoding="utf-8")
        self.assertIn("laneq-shadow-seed", text)
        self.assertIn("/laneq-shadow/", text)
        self.assertIn("-min 6 -max 6", text)
        self.assertNotIn("laneq serve", text)
        self.assertNotIn("laneq sink", text)
        self.assertNotIn("sink-mode real", text)
        self.assertNotIn("ALLOW_REAL=1", text)

    def test_smoke_covers_serve_once_list_and_shadow_only(self) -> None:
        text = SMOKE.read_text(encoding="utf-8")
        for want in ("laneq serve -once", "laneq list", "laneq sink -sink-listen", "codeg_hits=0", "SMOKE_OK"):
            self.assertIn(want, text)


if __name__ == "__main__":
    unittest.main()
