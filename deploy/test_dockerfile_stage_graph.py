#!/usr/bin/python3
"""Static stage-graph smoke for deploy/docker/Dockerfile.

The lane constraint forbids a local ``docker build``, so the build graph is
the runnable critical path here: every ``COPY --from=<stage>`` must resolve to
an earlier stage, and the target dependency closures must match the layer
sharing contract (STORAGE-DOCKERFILE-LAYERS-R2):

  * ``control`` depends on ``acpbun`` and must NOT depend on ``executor``;
  * ``executor`` also gets the agent runtime from ``acpbun`` (one shared
    VERSION-free layer);
  * ``lane`` is layered on ``executor``.

Run: python3 deploy/test_dockerfile_stage_graph.py
"""
import re
import unittest
from pathlib import Path

_DOCKERFILE = Path(__file__).resolve().parent / "docker" / "Dockerfile"
_TARGETS = ("relay", "executor", "a2a-server", "control", "lane")


def _logical_lines(text):
    buf = ""
    for raw in text.splitlines():
        line = raw.rstrip()
        if line.lstrip().startswith("#"):
            continue
        if line.endswith("\\"):
            buf += line[:-1] + " "
            continue
        buf += line
        if buf.strip():
            yield buf.strip()
        buf = ""


def _stages(text):
    """Ordered [{name, base, refs}] records; refs are COPY --from stages."""
    stages = []
    current = None
    for line in _logical_lines(text):
        if line.upper().startswith("FROM "):
            m = re.search(r"\bAS\s+([\w.-]+)\s*$", line, re.IGNORECASE)
            parts = line.split()
            refs = [p for p in parts[1:]
                    if not p.startswith("--") and p.upper() != "AS"]
            current = {
                "name": m.group(1).lower() if m else None,
                "base": refs[0].lower() if refs else "",
                "refs": [],
                "instructions": [line],
            }
            stages.append(current)
            continue
        if current is None:
            continue
        current["instructions"].append(line)
        m = re.match(r"COPY\s+--from=(\S+)", line)
        if m:
            current["refs"].append(m.group(1).lower())
    return stages


def _closure(by_name, name, acc=None):
    acc = set() if acc is None else acc
    refs = list(by_name[name]["refs"])
    if by_name[name]["base"] in by_name:
        refs.append(by_name[name]["base"])
    for ref in refs:
        if ref not in acc:
            acc.add(ref)
            _closure(by_name, ref, acc)
    return acc


class DockerfileStageGraphTest(unittest.TestCase):
    def setUp(self):
        self.stages = _stages(_DOCKERFILE.read_text(encoding="utf-8"))
        self.by_name = {s["name"]: s for s in self.stages if s["name"]}
        self.order = [s["name"] for s in self.stages]

    def test_stage_names_are_unique_and_targets_exist(self):
        names = [s["name"] for s in self.stages if s["name"]]
        self.assertEqual(len(names), len(set(names)), "duplicate stage name")
        for target in _TARGETS:
            self.assertIn(target, self.by_name, "missing target %s" % target)

    def test_copy_from_references_resolve_and_precede(self):
        for stage in self.stages:
            for ref in stage["refs"]:
                self.assertIn(ref, self.by_name,
                              "%s COPY --from=%s: undefined stage"
                              % (stage["name"], ref))
                self.assertLess(self.order.index(ref),
                                self.order.index(stage["name"]),
                                "%s references later stage %s"
                                % (stage["name"], ref))

    def test_control_does_not_build_executor(self):
        control = _closure(self.by_name, "control")
        self.assertIn("acpbun", control)
        self.assertNotIn("executor", control,
                         "control must not depend on executor: %s" % control)
        for target in ("relay", "a2a-server"):
            self.assertNotIn("executor", _closure(self.by_name, target))
            self.assertNotIn("acpbun", _closure(self.by_name, target))

    def test_executor_and_control_share_acpbun(self):
        for target in ("executor", "control"):
            self.assertIn("acpbun", _closure(self.by_name, target))
        self.assertIn("executor", _closure(self.by_name, "lane"))

    def test_acpbun_is_version_free(self):
        for line in self.by_name["acpbun"]["instructions"]:
            upper = line.upper()
            self.assertFalse(upper.startswith("ARG VERSION"), line)
            self.assertFalse(
                upper.startswith("LABEL ") and re.search(r"\$\{?VERSION\b", line),
                "acpbun must stay VERSION-free: %s" % line)


if __name__ == "__main__":
    unittest.main(verbosity=2)
