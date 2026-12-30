#!/usr/bin/python3
"""Static test: control image ships deploy-manifest (trunk-gate-3 canary-decide).

Background: PR#312 merged internal/deploymanifest/canary.go DecideCanary and
cmd/deploy-manifest (canary-decide --input FILE, rc 0 keep / 1 rollback /
2 hold) into main, but deploy/docker/Dockerfile never built ./cmd/deploy-manifest
nor COPYed it into the control stage, so the production container has no
canary-decide caller binary (same shipped-but-not-packaged class as
audit-redact). Static checks only (no Docker daemon, safe in CI):

  S1 happy: compile-src builds ./cmd/deploy-manifest to /out/deploy-manifest;
  S2 boundary: build uses -s -w only, no -X main.Version (no such symbol);
  S3 error: no other stage (relay/executor/lane/a2a-server) gains the binary;
  S4 wiring: control stage COPYs it to /usr/local/bin/deploy-manifest, chmods
     it 0755 and build-time test -x guards a missing/broken binary;
  S5 regression: removing the COPY line is detected (mutation self-check),
     so the assertions are not vacuous.

Run: python3 deploy/test_dockerfile_deploy_manifest.py
"""
import os
import re
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
DOCKERFILE = os.path.join(HERE, "docker", "Dockerfile")
COPY_LINE = "COPY --from=build /out/deploy-manifest /usr/local/bin/deploy-manifest"


def stages(text):
    """Split Dockerfile into {stage_name: body} by FROM ... AS name."""
    out = {}
    current = None
    for line in text.splitlines():
        m = re.match(r"^FROM\s+\S+(?:\s+AS\s+(\S+))?\s*$", line.strip(), re.I)
        if m:
            current = (m.group(1) or "").lower()
            out.setdefault(current, [])
            continue
        if current is not None:
            out[current].append(line)
    return {k: "\n".join(v) for k, v in out.items()}


def problems(text):
    """Return list of shipping problems; empty means deploy-manifest ships."""
    st = stages(text)
    bad = []
    compile_src = st.get("compile-src", "")
    if "-o /out/deploy-manifest ./cmd/deploy-manifest" not in compile_src:
        bad.append("compile-src does not build ./cmd/deploy-manifest")
    for block in re.split(r"\n(?=RUN )", compile_src):
        if "./cmd/deploy-manifest" in block and "main.Version" in block:
            bad.append("deploy-manifest build must not use -X main.Version")
    control = st.get("control", "")
    if COPY_LINE not in control:
        bad.append("control stage does not COPY deploy-manifest")
    if "/usr/local/bin/deploy-manifest" not in control.split(COPY_LINE)[-1]:
        bad.append("control stage does not chmod/test deploy-manifest")
    if "test -x /usr/local/bin/deploy-manifest" not in control:
        bad.append("control stage lacks build-time test -x deploy-manifest")
    for name in ("relay", "executor", "lane", "a2a-server"):
        if "deploy-manifest" in st.get(name, ""):
            bad.append(f"{name} stage must not gain deploy-manifest")
    return bad


class DeployManifestImageTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        with open(DOCKERFILE, encoding="utf-8") as fh:
            cls.text = fh.read()

    def test_deploy_manifest_ships_in_control_image(self):
        self.assertEqual(problems(self.text), [])

    def test_mutation_removing_copy_is_detected(self):
        mutated = self.text.replace(COPY_LINE + "\n", "", 1)
        self.assertNotEqual(mutated, self.text)
        self.assertTrue(any("COPY" in p for p in problems(mutated)))

    def test_mutation_removing_build_is_detected(self):
        mutated = self.text.replace(
            "-o /out/deploy-manifest ./cmd/deploy-manifest",
            "-o /out/deploy-manifest ./cmd/audit-redact", 1)
        if mutated == self.text:
            self.fail("build line absent: mutation target missing (red state)")
        self.assertTrue(problems(mutated))


if __name__ == "__main__":
    unittest.main()
