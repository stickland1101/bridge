#!/usr/bin/python3
"""Tests for deploy/deploy-manifest.py (no network, temp dirs only)."""
import hashlib
import importlib.util
import json
import os
import subprocess
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
SCRIPT = os.path.join(HERE, "deploy-manifest.py")
SPEC = importlib.util.spec_from_file_location("deploy_manifest", SCRIPT)
DM = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(DM)

COMPONENTS = ["bridge_image", "acp_remote", "lease_bin", "local_bin", "colab_harness"]
FAKE_TOKEN = "ghp_FAKE_DEPLOY_MANIFEST_SECRET_7c1d9e"
FAKE_FILE_VALUE = "sk-FAKE_FILE_SECRET_2b8a4f"


def sha_bytes(raw):
    return hashlib.sha256(raw).hexdigest()


def write(path, content):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w", encoding="utf-8") as fh:
        fh.write(content)


def make_observe_dir(root, present=None):
    obs = os.path.join(root, "observe")
    present = COMPONENTS if present is None else present
    for name in present:
        write(os.path.join(obs, name), f"{name}-bytes")
        write(os.path.join(obs, name + ".version"), f"{name}-v1\n")
    os.makedirs(obs, exist_ok=True)
    return obs


class DeployManifestTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix="test-deploy-manifest-")
        self.root = self.tmp.name

    def tearDown(self):
        self.tmp.cleanup()

    def run_cli(self, args, env=None):
        run_env = os.environ.copy()
        if env:
            run_env.update(env)
        return subprocess.run(
            [sys.executable, SCRIPT] + args,
            capture_output=True,
            text=True,
            env=run_env,
            timeout=20,
        )

    def test_missing_components_are_unknown_not_pass(self):
        obs = make_observe_dir(self.root, present=["local_bin"])
        out = os.path.join(self.root, "manifest.json")
        proc = self.run_cli([
            "--observe-dir", obs, "--release-id", "rel-missing-01",
            "--created-at", "2026-12-18T00:00:00Z", "--out", out,
        ])
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertTrue(os.path.exists(out), "missing-component run must still emit manifest")
        with open(out, encoding="utf-8") as fh:
            m = json.load(fh)
        for name in ["bridge_image", "acp_remote", "lease_bin", "colab_harness"]:
            comp = m["components"][name]
            self.assertEqual(comp["sha256"], "UNKNOWN", name)
            ver_field = "tag" if name in ("bridge_image", "colab_harness") else "version"
            self.assertEqual(comp[ver_field], "UNKNOWN", name)
            self.assertNotEqual(comp[ver_field], "PASS", name)
        self.assertEqual(DM.overall_status(m), "UNKNOWN")

    def test_all_five_components_present_collect_version_and_sha(self):
        obs = make_observe_dir(self.root)
        out = os.path.join(self.root, "manifest.json")
        proc = self.run_cli([
            "--observe-dir", obs, "--release-id", "rel-full-01",
            "--created-at", "2026-12-18T00:00:00Z",
            "--known-good", "rel-prev-01", "--out", out,
        ])
        self.assertEqual(proc.returncode, 0, proc.stderr)
        with open(out, encoding="utf-8") as fh:
            m = json.load(fh)
        for name in COMPONENTS:
            comp = m["components"][name]
            self.assertEqual(comp["sha256"], sha_bytes(f"{name}-bytes".encode()), name)
            ver_field = "tag" if name in ("bridge_image", "colab_harness") else "version"
            self.assertEqual(comp[ver_field], f"{name}-v1", name)
        self.assertEqual(m["known_good"], "rel-prev-01")
        self.assertEqual(DM.overall_status(m), "PASS")
        self.assertEqual(m["version"], 1)
        self.assertEqual(m["release_id"], "rel-full-01")
        self.assertEqual(m["created_at"], "2026-12-18T00:00:00Z")

    def test_config_keys_only_never_emit_secret_values(self):
        obs = make_observe_dir(self.root)
        env_file = os.path.join(self.root, "relay.env")
        write(env_file, f"BRIDGE_TOKEN={FAKE_TOKEN}\nBRIDGE_MODE=prod\n")
        out = os.path.join(self.root, "manifest.json")
        proc = self.run_cli(
            [
                "--observe-dir", obs, "--release-id", "rel-config-01",
                "--created-at", "2026-12-18T00:00:00Z",
                "--config-env-file", env_file,
                "--config-key", "DEPLOY_EXTRA_TOKEN",
                "--out", out,
            ],
            env={"DEPLOY_EXTRA_TOKEN": FAKE_FILE_VALUE},
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        with open(out, encoding="utf-8") as fh:
            raw = fh.read()
        combined = raw + proc.stdout + proc.stderr
        self.assertNotIn(FAKE_TOKEN, combined)
        self.assertNotIn(FAKE_FILE_VALUE, combined)
        m = json.loads(raw)
        keys = {k["name"]: k for k in m["config"]["keys"]}
        self.assertEqual(set(keys), {"BRIDGE_TOKEN", "BRIDGE_MODE", "DEPLOY_EXTRA_TOKEN"})
        for key in keys.values():
            self.assertNotIn("value", key)
            self.assertTrue(key["source"])
            self.assertRegex(key["hash"], r"^[0-9a-f]{64}$")

    def test_unknown_config_source_hash_is_unknown_not_pass(self):
        obs = make_observe_dir(self.root)
        out = os.path.join(self.root, "manifest.json")
        proc = self.run_cli([
            "--observe-dir", obs, "--release-id", "rel-cfg-unknown-01",
            "--created-at", "2026-12-18T00:00:00Z",
            "--config-key", "MISSING_DEPLOY_CONFIG_KEY", "--out", out,
        ], env={"MISSING_DEPLOY_CONFIG_KEY": ""})
        self.assertEqual(proc.returncode, 0, proc.stderr)
        with open(out, encoding="utf-8") as fh:
            m = json.load(fh)
        self.assertEqual(m["config"]["keys"][0]["hash"], "UNKNOWN")
        self.assertEqual(DM.overall_status(m), "UNKNOWN")

    def test_known_good_defaults_to_null(self):
        obs = make_observe_dir(self.root)
        out = os.path.join(self.root, "manifest.json")
        proc = self.run_cli([
            "--observe-dir", obs, "--release-id", "rel-kg-01",
            "--created-at", "2026-12-18T00:00:00Z", "--out", out,
        ])
        self.assertEqual(proc.returncode, 0, proc.stderr)
        with open(out, encoding="utf-8") as fh:
            m = json.load(fh)
        self.assertIsNone(m["known_good"])

    def test_live_collect_local_bin_and_acp_remote(self):
        home = os.path.join(self.root, "home")
        local_bin = os.path.join(home, ".local", "bin", "bridge")
        write(local_bin, "local-bridge-bytes")
        write(local_bin + ".version", "v9.9.9\n")
        acp = os.path.join(
            home, ".local", "share", "codeg", "acp-binaries",
            "pi-remote", "0.1.29", "linux-x86_64", "acp-remote",
        )
        write(acp, "acp-remote-bytes")
        m = DM.build_manifest(
            release_id="rel-live-01",
            created_at="2026-12-18T00:00:00Z",
            env={"HOME": home},
            which=lambda _name: None,
        )
        self.assertEqual(m["components"]["local_bin"]["version"], "v9.9.9")
        self.assertEqual(m["components"]["local_bin"]["sha256"],
                         sha_bytes(b"local-bridge-bytes"))
        self.assertEqual(m["components"]["acp_remote"]["version"], "0.1.29")
        self.assertEqual(m["components"]["acp_remote"]["sha256"],
                         sha_bytes(b"acp-remote-bytes"))
        self.assertEqual(m["components"]["bridge_image"]["sha256"], "UNKNOWN")
        self.assertEqual(DM.overall_status(m), "UNKNOWN")

    def test_lease_volume_directory_hashes_deterministically(self):
        lease = os.path.join(self.root, "lease-volume")
        write(os.path.join(lease, "bin", "bridge"), "lease-bridge-bytes")
        write(os.path.join(lease, "VERSION"), "lease-v1\n")
        m = DM.build_manifest(
            release_id="rel-lease-01",
            created_at="2026-12-18T00:00:00Z",
            env={"HOME": self.root},
            which=lambda _name: None,
            lease_path=lease,
        )
        comp = m["components"]["lease_bin"]
        self.assertEqual(comp["version"], "lease-v1")
        self.assertEqual(comp["sha256"], DM.hash_path(lease))

    def test_present_artifact_missing_version_is_unknown(self):
        obs = make_observe_dir(self.root, present=["local_bin"])
        os.unlink(os.path.join(obs, "local_bin.version"))
        m = DM.build_manifest(
            release_id="rel-nover-01",
            created_at="2026-12-18T00:00:00Z",
            observe_dir=obs,
        )
        comp = m["components"]["local_bin"]
        self.assertEqual(comp["sha256"], sha_bytes(b"local_bin-bytes"))
        self.assertEqual(comp["version"], "UNKNOWN")
        self.assertEqual(DM.overall_status(m), "UNKNOWN")

    def test_all_missing_emits_manifest_with_unknowns(self):
        obs = make_observe_dir(self.root, present=[])
        out = os.path.join(self.root, "manifest.json")
        proc = self.run_cli([
            "--observe-dir", obs, "--release-id", "rel-empty-01",
            "--created-at", "2026-12-18T00:00:00Z", "--out", out,
        ])
        self.assertEqual(proc.returncode, 0, proc.stderr)
        with open(out, encoding="utf-8") as fh:
            m = json.load(fh)
        self.assertEqual(DM.overall_status(m), "UNKNOWN")
        for name in COMPONENTS:
            self.assertEqual(m["components"][name]["sha256"], "UNKNOWN")
        self.assertNotIn("PASS", json.dumps(m))

    def test_cli_stdout_json_without_out_file(self):
        obs = make_observe_dir(self.root)
        proc = self.run_cli([
            "--observe-dir", obs, "--release-id", "rel-stdout-01",
            "--created-at", "2026-12-18T00:00:00Z",
        ])
        self.assertEqual(proc.returncode, 0, proc.stderr)
        m = json.loads(proc.stdout)
        self.assertEqual(m["release_id"], "rel-stdout-01")

    def test_observe_dir_config_index_hashes_without_values(self):
        obs = make_observe_dir(self.root)
        write(os.path.join(obs, "config-keys.json"), json.dumps([
            {"name": "BRIDGE_MODE", "source": "env:BRIDGE_MODE"},
            {"name": "MISSING_TOKEN", "source": "env:MISSING_TOKEN"},
        ]))
        m = DM.build_manifest(
            release_id="rel-cfgobs-01",
            created_at="2026-12-18T00:00:00Z",
            observe_dir=obs,
            env={"BRIDGE_MODE": "prod"},
        )
        keys = {k["name"]: k for k in m["config"]["keys"]}
        self.assertEqual(keys["BRIDGE_MODE"]["hash"], sha_bytes(b"prod"))
        self.assertEqual(keys["MISSING_TOKEN"]["hash"], "UNKNOWN")
        self.assertNotIn("value", keys["BRIDGE_MODE"])
        self.assertNotIn("prod", json.dumps(m))
        self.assertEqual(DM.overall_status(m), "UNKNOWN")

    def test_previous_manifest_rollback_point_ok_and_missing_unknown(self):
        obs = make_observe_dir(self.root)
        prev = os.path.join(self.root, "prev.json")
        write(prev, json.dumps({
            "version": 1, "created_at": "2026-12-17T00:00:00Z",
            "release_id": "rel-prev-09",
            "components": {
                name: (
                    {"tag": name + "-v0", "sha256": sha_bytes(name.encode())}
                    if name in ("bridge_image", "colab_harness") else
                    {"version": name + "-v0", "sha256": sha_bytes(name.encode())}
                ) for name in COMPONENTS
            },
            "config": {"keys": [
                {"name": "BRIDGE_MODE", "source": "env:BRIDGE_MODE",
                 "hash": sha_bytes(b"prod")},
            ]},
            "known_good": "rel-prev-08", "rollback": {},
        }))
        out = os.path.join(self.root, "manifest.json")
        proc = self.run_cli([
            "--observe-dir", obs, "--release-id", "rel-rollback-01",
            "--created-at", "2026-12-18T00:00:00Z",
            "--previous-manifest", prev, "--out", out,
        ], env={"BRIDGE_MODE": "prod"})
        self.assertEqual(proc.returncode, 0, proc.stderr)
        with open(out, encoding="utf-8") as fh:
            m = json.load(fh)
        point = m["rollback"]["point"]
        self.assertEqual(point["status"], "OK")
        self.assertEqual(point["previous_release_id"], "rel-prev-09")
        self.assertEqual(point["previous_known_good"], "rel-prev-08")
        self.assertEqual(point["previous_config_keys"][0]["name"], "BRIDGE_MODE")
        self.assertNotIn("value", json.dumps(point))
        self.assertEqual(DM.overall_status(m), "PASS")

        miss = os.path.join(self.root, "missing-prev.json")
        proc2 = self.run_cli([
            "--observe-dir", obs, "--release-id", "rel-rollback-02",
            "--created-at", "2026-12-18T00:00:00Z",
            "--previous-manifest", os.path.join(self.root, "nope.json"),
            "--out", miss,
        ], env={"BRIDGE_MODE": "prod"})
        self.assertEqual(proc2.returncode, 0, proc2.stderr)
        with open(miss, encoding="utf-8") as fh:
            m2 = json.load(fh)
        self.assertEqual(m2["rollback"]["point"]["status"], "UNKNOWN")
        self.assertEqual(DM.overall_status(m2), "UNKNOWN")

    def test_pin_file_explicit_sources_and_partial_unknown(self):
        obs = make_observe_dir(self.root)
        comps = {}
        for name in COMPONENTS:
            with open(os.path.join(obs, name), "rb") as fh:
                digest = sha_bytes(fh.read())
            with open(os.path.join(obs, name + ".version"), encoding="utf-8") as fh:
                version = fh.read().strip()
            entry = {"probe": "file", "source": os.path.join(obs, name),
                     "sha256": digest}
            entry["tag" if name in DM.TAG_COMPONENTS else "version"] = version
            comps[name] = entry
        pin = os.path.join(self.root, "pin-full.json")
        write(pin, json.dumps({"version": 1, "components": comps}))
        empty = os.path.join(self.root, "empty-observe")
        os.makedirs(empty, exist_ok=True)
        m = DM.build_manifest(
            release_id="rel-pin-01", created_at="2026-12-19T00:00:00Z",
            observe_dir=empty, pin_file=pin,
        )
        self.assertEqual(DM.overall_status(m), "PASS")
        self.assertEqual(set(m["pins"]), set(COMPONENTS))
        self.assertEqual(m["pins"]["bridge_image"], {
            "probe": "file", "source": os.path.join(obs, "bridge_image")})
        self.assertEqual(m["components"]["bridge_image"]["tag"], "bridge_image-v1")
        self.assertNotIn("value", json.dumps(m))

        partial = {k: v for k, v in comps.items() if k != "lease_bin"}
        pin_partial = os.path.join(self.root, "pin-partial.json")
        write(pin_partial, json.dumps({"version": 1, "components": partial}))
        mp = DM.build_manifest(
            release_id="rel-pin-02", created_at="2026-12-19T00:00:00Z",
            observe_dir=empty, pin_file=pin_partial,
        )
        self.assertEqual(DM.overall_status(mp), "UNKNOWN")
        self.assertEqual(mp["components"]["lease_bin"],
                         {"version": "UNKNOWN", "sha256": "UNKNOWN"})
        self.assertNotIn("lease_bin", mp["pins"])

    def test_pin_file_rejects_malformed(self):
        obs = make_observe_dir(self.root)
        good = {"probe": "file", "source": os.path.join(obs, "local_bin"),
                "version": "local_bin-v1", "sha256": sha_bytes(b"local_bin-bytes")}
        cases = [
            ("unknown top", {"version": 1, "components": {"local_bin": good}, "token": FAKE_TOKEN}),
            ("wrong version", {"version": 2, "components": {"local_bin": good}}),
            ("unknown component", {"version": 1, "components": {"other": good}}),
            ("unknown entry field", {"version": 1, "components": {"local_bin": dict(good, value=FAKE_TOKEN)}}),
            ("bad probe", {"version": 1, "components": {"local_bin": dict(good, probe="exec")}}),
            ("docker on non-image", {"version": 1, "components": {"local_bin": dict(good, probe="docker-image")}}),
            ("bad sha", {"version": 1, "components": {"local_bin": dict(good, sha256="abc")}}),
            ("wrong field", {"version": 1, "components": {"bridge_image": {
                "probe": "file", "source": "/x", "version": "v1",
                "sha256": "0" * 64}}}),
            ("missing source", {"version": 1, "components": {"local_bin": dict(good, source="")}}),
        ]
        for label, payload in cases:
            with self.subTest(label):
                path = os.path.join(self.root, "bad-pin.json")
                write(path, json.dumps(payload))
                with self.assertRaises(ValueError):
                    DM.build_manifest(
                        release_id="rel-bad-pin", created_at="2026-12-19T00:00:00Z",
                        observe_dir=obs, pin_file=path,
                    )

    def test_cli_pin_file_manifest(self):
        obs = make_observe_dir(self.root)
        comps = {}
        for name in COMPONENTS:
            with open(os.path.join(obs, name), "rb") as fh:
                digest = sha_bytes(fh.read())
            entry = {"probe": "file", "source": os.path.join(obs, name),
                     "sha256": digest}
            entry["tag" if name in DM.TAG_COMPONENTS else "version"] = name + "-v1"
            comps[name] = entry
        pin = os.path.join(self.root, "pin.json")
        write(pin, json.dumps({"version": 1, "components": comps}))
        out = os.path.join(self.root, "manifest-pin.json")
        proc = self.run_cli([
            "--observe-dir", obs, "--pin-file", pin,
            "--release-id", "rel-pin-cli", "--created-at", "2026-12-19T00:00:00Z",
            "--out", out,
        ])
        self.assertEqual(proc.returncode, 0, proc.stderr)
        with open(out, encoding="utf-8") as fh:
            m = json.load(fh)
        self.assertEqual(DM.overall_status(m), "PASS")
        self.assertEqual(len(m["pins"]), 5)

    def test_directory_hash_matches_go_reference_vector(self):
        # Keep this fixture identical to
        # internal/deploymanifest/pins_test.go::TestDirectoryPinHashMatchesPythonReference.
        harness = os.path.join(self.root, "harness-dir")
        for rel, content in {
            "a.txt": "alpha\n",
            "z.txt": "zulu\n",
            "sub/b.txt": "bravo\n",
            "sub/nested/c.txt": "charlie\n",
            "another/d.txt": "delta\n",
            "another/e/f.txt": "foxtrot\n",
            "empty/.keep": "",
        }.items():
            write(os.path.join(harness, *rel.split("/")), content)
        self.assertEqual(
            DM.hash_path(harness),
            "b1e2b9c731bbc23d3716063110358257c7fadc59df14633c14450b08126cc2c0",
        )


if __name__ == "__main__":
    unittest.main()
