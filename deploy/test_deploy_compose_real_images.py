#!/usr/bin/env python3
"""plan-220774ea: deploy compose must reference real bridge-control image
and real entrypoints; broker healthcheck must probe admin.sock."""
import unittest
from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parent.parent


def services(path):
    with (ROOT / path).open(encoding="utf-8") as f:
        return yaml.safe_load(f)["services"]


class DeployComposeRealImagesTest(unittest.TestCase):
    def test_skeleton_compose_uses_real_image_and_entrypoints(self):
        svc = services("deploy/docker-compose.yml")
        for name in ("broker", "cred-lease"):
            image = svc[name]["image"]
            self.assertNotIn("helloworld/", image, name)
            self.assertIn("bridge-control", image, name)
        broker = svc["broker"]
        self.assertIn("/usr/local/bin/cred-broker", str(broker.get("entrypoint")))
        self.assertIn("/run/broker/admin.sock", str(broker.get("command")))
        self.assertIn("test -S /run/broker/admin.sock",
                      str(broker["healthcheck"]["test"]))
        lease = svc["cred-lease"]
        self.assertIn("/usr/local/bin/cred-lease", str(lease.get("entrypoint")))
        self.assertEqual(
            lease["depends_on"]["broker"]["condition"], "service_healthy")

    def test_control_compose_broker_healthcheck_probes_admin_sock(self):
        svc = services("deploy/docker/compose.control.yml")
        hc = str(svc["cred-broker"]["healthcheck"]["test"])
        self.assertIn("admin.sock", hc)
        self.assertIn("test -S", hc)


if __name__ == "__main__":
    unittest.main()
