#!/usr/bin/env python3
"""Guard: trunk-gate-12 backpressure writer must be enabled by default.

The dash collector writes lane-queue backpressure samples only when
bridgedb.WriteConfiguredPath("backpressure") resolves, which requires
BRIDGE_DB_ENABLE to list the backpressure domain (or an explicit BRIDGE_DB
path). Production dash had neither, so metrics_samples held zero
source=backpressure rows while the row was archived done on a generic
keyword hit. Compose must default BRIDGE_DB_ENABLE to backpressure
(operator-overridable, e.g. BRIDGE_DB_ENABLE=off rolls back), and
containers.spec.json must stay in sync with compose.

Run: python3 deploy/test_backpressure_enable_wiring.py
"""

from __future__ import annotations

import json
import unittest
from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parent.parent
COMPOSE = ROOT / "deploy/docker/compose.control.yml"
SPEC = ROOT / "deploy/docker/containers.spec.json"


def _compose_dash_env() -> dict:
    with COMPOSE.open(encoding="utf-8") as f:
        compose = yaml.safe_load(f)
    svc = (compose.get("services") or {}).get("dash")
    assert svc is not None, "compose.control.yml must define the dash service"
    env = svc.get("environment") or {}
    if isinstance(env, list):
        env = dict(item.split("=", 1) for item in env if "=" in str(item))
    return {str(k): str(v) for k, v in env.items()}


class TestBackpressureEnableWiring(unittest.TestCase):
    def test_compose_defaults_db_enable_backpressure(self) -> None:
        env = _compose_dash_env()
        self.assertEqual(
            env.get("BRIDGE_DB_ENABLE"),
            "${BRIDGE_DB_ENABLE:-backpressure}",
            "compose dash must default BRIDGE_DB_ENABLE=backpressure "
            "(operator-overridable) so the writer runs in production",
        )

    def test_containers_spec_matches_compose(self) -> None:
        env = _compose_dash_env()
        spec = json.loads(SPEC.read_text(encoding="utf-8"))
        entry = (spec.get("services") or {}).get("dash")
        self.assertIsNotNone(entry, "containers.spec.json must have a dash entry")
        spec_env = (entry.get("definition") or {}).get("environment") or {}
        self.assertEqual(spec_env.get("BRIDGE_DB_ENABLE"),
                         env.get("BRIDGE_DB_ENABLE"),
                         "containers.spec.json BRIDGE_DB_ENABLE out of sync")
        self.assertIn("BRIDGE_DB_ENABLE", entry.get("environment_keys") or [],
                      "containers.spec.json environment_keys missing "
                      "BRIDGE_DB_ENABLE")


if __name__ == "__main__":
    unittest.main()
