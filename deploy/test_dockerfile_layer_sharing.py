#!/usr/bin/python3
"""Regression test: stable dependency layers must precede app/version layers.

STORAGE-DOCKERFILE-LAYERS-20261223.

The control image used to put ``ARG VERSION`` + a VERSION-bearing ``LABEL`` at
the top of every final stage, and the executor stage put app binaries before
the large ACP/pi/opencode dependency RUNs.  A new short-SHA ``VERSION`` (every
CNB release) therefore invalidated the whole apk/npm/download chain, and an
app-only change invalidated the downloaded agent runtime as well.

This test models Docker/BuildKit's cache-key chain statically (no Docker daemon):

  * version-bearing ARG/LABEL in a final stage must be the last filesystem
    layer (metadata only) so a VERSION-only change cannot invalidate RUN/COPY;
  * dependency RUNs and static script/asset COPYs must come before any
    ``COPY --from=build /out/...`` app binary;
  * the build stage must download modules before ``COPY . .``, and the
    VERSION-bearing bridge build must come after the non-version binaries;
  * control must not build the full executor stage just to copy acp-bun (the
    agent runtime must live in a dedicated, VERSION-free stage).

The runtime/layer measurements are recorded in
reports/dockerfile-layers-20261223.md.
"""
import re
import unittest
from pathlib import Path

_HERE = Path(__file__).resolve().parent
_DOCKERFILE = _HERE / "docker" / "Dockerfile"

# Final targets that must keep dependencies shareable across releases.
_FINAL_STAGES = ("relay", "executor", "a2a-server", "control", "lane")
# RUNs that fetch/install large third-party dependencies (must be before app
# binaries and before any version-bearing metadata).
_DEP_RUN_RE = re.compile(
    r"\b(?:apk\s+add|npm\s+install|curl|wget|rclone|opencode|unzip|tar\s+-x)\b")
_APP_COPY_RE = re.compile(
    r"^COPY\s+--from=build\s+/out/\S+\s+/usr/local/bin/\S+$")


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
    if buf.strip():
        yield buf.strip()


def _stages(text):
    """Return ordered list of dicts: name, base, instructions."""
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
                "instructions": [line],
            }
            stages.append(current)
            continue
        if current is not None:
            current["instructions"].append(line)
    return stages


def _stage(stages, name):
    for st in stages:
        if st["name"] == name:
            return st
    return None


def _is_version_bearing(line):
    upper = line.upper()
    if upper.startswith("ARG VERSION"):
        return True
    if upper.startswith("LABEL ") and re.search(r"\$\{?VERSION\b", line):
        return True
    if upper.startswith("ENV ") and re.search(r"\$\{?VERSION\b", line):
        return True
    return False


def _layer_instruction(line):
    upper = line.upper()
    return upper.startswith(("RUN ", "COPY ", "ADD "))


def _errors(text):
    errors = []
    stages = _stages(text)
    by_name = {st["name"]: st for st in stages if st["name"]}

    build = by_name.get("build")
    if not build:
        errors.append("no build stage")
    else:
        ins = build["instructions"]
        def idx(pred, label):
            for i, line in enumerate(ins):
                if pred(line):
                    return i
            errors.append("build stage missing %s" % label)
            return None
        i_modcopy = idx(lambda l: l.upper().startswith("COPY GO.MOD GO.SUM"), "COPY go.mod go.sum")
        i_moddl = idx(lambda l: "go mod download" in l, "go mod download")
        i_ctx = idx(lambda l: l.upper() == "COPY . .", "COPY . .")
        if None not in (i_modcopy, i_moddl, i_ctx):
            if not (i_modcopy < i_moddl < i_ctx):
                errors.append(
                    "build stage: go.mod/go.sum COPY (%d), go mod download (%d) "
                    "and COPY . . (%d) must be in that order (dependency layer "
                    "must survive app-source changes)" % (i_modcopy, i_moddl, i_ctx))
        version_builds = [i for i, l in enumerate(ins)
                          if l.upper().startswith("RUN ") and "go build" in l
                          and re.search(r"-X\s+main\.Version", l)]
        nonversion_builds = [i for i, l in enumerate(ins)
                             if l.upper().startswith("RUN ") and "go build" in l
                             and not re.search(r"-X\s+main\.Version", l)]
        if len(version_builds) != 1:
            errors.append("build stage: expected exactly 1 VERSION-bearing "
                          "go build (bridge), found %d" % len(version_builds))
        elif nonversion_builds and version_builds[0] < max(nonversion_builds):
            errors.append(
                "build stage: VERSION-bearing bridge build (instruction %d) "
                "precedes non-version binary build(s) %s; a VERSION-only change "
                "would rebuild unrelated binaries" %
                (version_builds[0], nonversion_builds))

    for st in stages:
        if st["name"] not in _FINAL_STAGES:
            continue
        name = st["name"]
        ins = st["instructions"]
        if any(l.upper() == "COPY . ." for l in ins):
            errors.append("%s stage does full context COPY . .; only build stage "
                          "may copy the whole repo" % name)

        # 1. Version-bearing ARG/LABEL must be metadata at the very end: no
        #    RUN/COPY may follow it.
        vb = [i for i, l in enumerate(ins) if _is_version_bearing(l)]
        if not vb:
            errors.append("%s stage has no VERSION-bearing ARG/LABEL" % name)
        else:
            last_vb = max(vb)
            after = [i for i in range(last_vb + 1, len(ins))
                     if _layer_instruction(ins[i])]
            if after:
                errors.append(
                    "%s stage: VERSION-bearing metadata at instruction %d is "
                    "followed by layer instruction(s) %s; a VERSION-only change "
                    "invalidates them (move ARG VERSION/LABEL to the end)" %
                    (name, last_vb, after))

        # 2. Dependency RUNs and static context COPYs must precede app binary
        #    COPYs from build.
        app_idx = [i for i, l in enumerate(ins) if _APP_COPY_RE.match(l)]
        if not app_idx:
            if name != "lane":
                errors.append("%s stage has no COPY --from=build /out/... app binary" % name)
            continue
        first_app = min(app_idx)
        for i, l in enumerate(ins):
            if i >= first_app:
                continue
            if l.upper().startswith("RUN ") and _DEP_RUN_RE.search(l):
                continue
        late_deps = [i for i, l in enumerate(ins)
                     if i > first_app and l.upper().startswith("RUN ")
                     and _DEP_RUN_RE.search(l)]
        if late_deps:
            errors.append(
                "%s stage: dependency-installing RUN(s) %s occur after first "
                "app binary COPY at instruction %d; an app change would "
                "invalidate the big dependency layers" %
                (name, late_deps, first_app))
        late_context_copy = [
            i for i, l in enumerate(ins)
            if i > first_app and l.upper().startswith("COPY ")
            and not l.startswith("COPY --from=")
        ]
        if late_context_copy:
            errors.append(
                "%s stage: context script/asset COPY(s) %s occur after app "
                "binary COPY at instruction %d; move static COPYs before app "
                "binaries" % (name, late_context_copy, first_app))

    # 3. Executor/control must share the claude-agent-acp asset via a
    #    dedicated stage, and control must not build the whole executor stage.
    control = by_name.get("control")
    if control:
        ctext = "\n".join(control["instructions"])
        if "COPY --from=executor" in ctext:
            errors.append(
                "control stage still depends on executor (COPY --from=executor); "
                "building --target control drags in executor's apk/rclone/pi/opencode "
                "layers. Put claude-agent-acp in a dedicated VERSION-free stage "
                "and COPY acp-bun from it in both executor and control")
        if "COPY --from=acpbun /opt/bridge/acp-bun /opt/bridge/acp-bun" not in ctext:
            errors.append(
                "control stage must COPY /opt/bridge/acp-bun from the dedicated "
                "'acpbun' stage")
    acpbun = by_name.get("acpbun")
    if not acpbun:
        errors.append("no dedicated 'acpbun' stage for claude-agent-acp")
    else:
        atext = "\n".join(acpbun["instructions"])
        if any(_is_version_bearing(l) for l in acpbun["instructions"]):
            errors.append("acpbun stage must be VERSION-free so its layer is "
                          "shared across releases")
        if "claude-agent-acp" not in atext:
            errors.append("acpbun stage does not install claude-agent-acp")
    executor = by_name.get("executor")
    if executor:
        etext = "\n".join(executor["instructions"])
        if "COPY --from=acpbun /opt/bridge/acp-bun /opt/bridge/acp-bun" not in etext:
            errors.append("executor stage must COPY acp-bun from the dedicated "
                          "'acpbun' stage (single source, shared layer)")
    return errors


class DockerfileLayerSharingTest(unittest.TestCase):
    def setUp(self):
        self.text = _DOCKERFILE.read_text(encoding="utf-8")

    def test_layer_order_is_cache_stable(self):
        errs = _errors(self.text)
        self.assertEqual([], errs, "\n".join(errs))

    def test_mutations_are_detected(self):
        # Prove the checks are not vacuous with small, realistic mutations.
        mutations = {}
        # Put VERSION LABEL back at top of control stage (old shape).
        old_control = "FROM alpine:3.22 AS control\n"
        new_control = (
            "FROM alpine:3.22 AS control\n"
            "ARG VERSION=dev\n"
            'LABEL org.opencontainers.image.version="${VERSION}"\n')
        if old_control in self.text:
            mutations["version label at top of control"] = (
                old_control, new_control)
        # Move bridge build before cred-key build in build stage (old order).
        m = re.search(r"RUN CGO_ENABLED=0 GOOS=linux go build \\\n\s+-trimpath -ldflags \"-s -w -X main\.Version=\$\{VERSION\}\" \\\n\s+-o /out/bridge ./cmd/bridge\n", self.text)
        if m:
            bridge_run = m.group(0)
            cred_run = (
                "RUN CGO_ENABLED=0 GOOS=linux go build \\\n"
                "        -trimpath -ldflags \"-s -w\" \\\n"
                "        -o /out/cred-key ./cmd/cred-key\n")
            if cred_run in self.text:
                swapped = self.text.replace(bridge_run, "", 1)
                swapped = swapped.replace(cred_run, cred_run + "\n" + bridge_run, 1)
                mutations["versioned bridge build before non-version builds"] = (
                    self.text, swapped)
        # Reintroduce control --from=executor dependency.
        if "COPY --from=acpbun /opt/bridge/acp-bun /opt/bridge/acp-bun" in self.text:
            mutations["control depends on executor"] = (
                "COPY --from=acpbun /opt/bridge/acp-bun /opt/bridge/acp-bun",
                "COPY --from=executor /opt/bridge/acp-bun /opt/bridge/acp-bun")
        for label, (old, new) in mutations.items():
            with self.subTest(mutation=label):
                self.assertIn(old, self.text)
                mutated = self.text.replace(old, new, 1)
                self.assertNotEqual(self.text, mutated)
                self.assertNotEqual([], _errors(mutated),
                                    "static check missed mutation: %s" % label)


if __name__ == "__main__":
    unittest.main(verbosity=2)
