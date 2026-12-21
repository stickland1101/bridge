#!/usr/bin/env python3
"""Deploy manifest generator skeleton (PLAN split lane A).

Reads the five deployed pieces, records version/tag + sha256, key names and
value hashes for configuration, and a known-good pointer. Missing pieces are
recorded as UNKNOWN (never PASS). Credential values are never stored or
printed. This script only generates JSON; deploy orchestration and rollback
execution belong to split lanes B/C.
"""
import argparse
import datetime
import hashlib
import json
import os
import re
import subprocess
import sys
import tempfile

UNKNOWN = "UNKNOWN"
SCHEMA_VERSION = 1
COMPONENT_NAMES = [
    "bridge_image",
    "acp_remote",
    "lease_bin",
    "local_bin",
    "colab_harness",
]
TAG_COMPONENTS = {"bridge_image", "colab_harness"}
SHA256_RE = re.compile(r"^[0-9a-f]{64}$")
MAX_CONFIG_BYTES = 1 << 20


def _sha256_bytes(raw):
    return hashlib.sha256(raw).hexdigest()


def _sha256_file(path):
    h = hashlib.sha256()
    with open(path, "rb") as fh:
        for chunk in iter(lambda: fh.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest()


def _sha256_dir(root):
    """Hash a directory deterministically: relative path + file hash."""
    h = hashlib.sha256()
    for dirpath, dirnames, filenames in os.walk(root):
        dirnames.sort()
        filenames.sort()
        for name in filenames:
            path = os.path.join(dirpath, name)
            rel = os.path.relpath(path, root).replace(os.sep, "/")
            h.update(rel.encode("utf-8", "surrogateescape"))
            h.update(b"\0")
            h.update(_sha256_file(path).encode("ascii"))
            h.update(b"\n")
    return h.hexdigest()


def hash_path(path):
    if os.path.isfile(path):
        return _sha256_file(path)
    if os.path.isdir(path):
        return _sha256_dir(path)
    raise FileNotFoundError(path)


def _read_version_sidecar(path):
    candidates = [path + ".version"]
    if os.path.isdir(path):
        candidates = [os.path.join(path, "VERSION"),
                      os.path.join(path, "version")] + candidates
    for candidate in candidates:
        try:
            with open(candidate, encoding="utf-8") as fh:
                value = fh.read(4096).strip().splitlines()
        except OSError:
            continue
        if value and value[0].strip():
            return value[0].strip()
    return UNKNOWN


def _executable_version(path, args=("version",)):
    if not (os.path.isfile(path) and os.access(path, os.X_OK)):
        return UNKNOWN
    try:
        proc = subprocess.run(
            [path] + list(args),
            capture_output=True, text=True, timeout=3, check=False,
        )
    except (OSError, subprocess.SubprocessError):
        return UNKNOWN
    if proc.returncode != 0:
        return UNKNOWN
    lines = [line.strip() for line in proc.stdout.splitlines() if line.strip()]
    return lines[0] if lines else UNKNOWN


def _component(name, version, sha256):
    version = version.strip() if isinstance(version, str) and version.strip() else UNKNOWN
    sha256 = sha256.strip() if isinstance(sha256, str) and sha256.strip() else UNKNOWN
    if name in TAG_COMPONENTS:
        return {"tag": version, "sha256": sha256}
    return {"version": version, "sha256": sha256}


def _unknown_component(name):
    return _component(name, UNKNOWN, UNKNOWN)


def _collect_observe_dir(observe_dir):
    components = {}
    for name in COMPONENT_NAMES:
        artifact = os.path.join(observe_dir, name)
        if not os.path.exists(artifact):
            components[name] = _unknown_component(name)
            continue
        try:
            digest = hash_path(artifact)
        except OSError:
            components[name] = _unknown_component(name)
            continue
        version = _read_version_sidecar(artifact)
        components[name] = _component(name, version, digest)
    return components


def _natural_key(value):
    return [int(p) if p.isdigit() else p for p in re.split(r"(\d+)", value)]


def _discover_acp_remote(root):
    try:
        versions = [
            entry for entry in os.listdir(root)
            if os.path.isdir(os.path.join(root, entry))
        ]
    except OSError:
        return None, UNKNOWN
    for version in sorted(versions, key=_natural_key, reverse=True):
        base = os.path.join(root, version)
        for platform_dir in ("linux-x86_64", "linux-amd64"):
            candidate = os.path.join(base, platform_dir, "acp-remote")
            if os.path.isfile(candidate):
                return candidate, version
    return None, UNKNOWN


def _infer_acp_version(path):
    sidecar = _read_version_sidecar(path)
    if sidecar != UNKNOWN:
        return sidecar
    parent = os.path.dirname(os.path.abspath(path))
    if os.path.basename(parent).startswith("linux-"):
        version_dir = os.path.dirname(parent)
        version = os.path.basename(version_dir)
        if version and version not in (".", ".."):
            return version
    return _executable_version(path, ("--version",))


def _docker_image_component(ref, which):
    if not ref:
        return _unknown_component("bridge_image")
    docker = which("docker")
    if not docker:
        return _unknown_component("bridge_image")
    try:
        proc = subprocess.run(
            [docker, "image", "inspect", "--format", "{{.Id}}", ref],
            capture_output=True, text=True, timeout=5, check=False,
        )
    except (OSError, subprocess.SubprocessError):
        return _unknown_component("bridge_image")
    digest = proc.stdout.strip()
    if proc.returncode != 0 or not digest:
        return _unknown_component("bridge_image")
    if digest.startswith("sha256:"):
        digest = digest[len("sha256:"):]
    if not SHA256_RE.match(digest):
        return _unknown_component("bridge_image")
    return _component("bridge_image", ref, digest)


def _file_component(name, path, env, version_env):
    if not path or not os.path.exists(path):
        return _unknown_component(name)
    try:
        digest = hash_path(path)
    except OSError:
        return _unknown_component(name)
    version = env.get(version_env, "").strip() or _read_version_sidecar(path)
    if version == UNKNOWN and os.path.isfile(path):
        version = _executable_version(path)
    return _component(name, version, digest)


def collect_components(observe_dir=None, env=None, which=None, image_ref=None,
                       acp_path=None, lease_path=None, local_path=None,
                       colab_path=None):
    env = os.environ if env is None else env
    which = (lambda name: None) if which is None else which
    if observe_dir:
        return _collect_observe_dir(observe_dir)

    components = {}
    home = env.get("HOME", os.path.expanduser("~"))
    ref = image_ref or env.get("BRIDGE_IMAGE_REF") or env.get("CONTROL_IMAGE") \
        or "bridge-control:local"
    components["bridge_image"] = _docker_image_component(ref, which)

    acp = acp_path or env.get("BRIDGE_ACP_REMOTE_BIN")
    version = UNKNOWN
    if acp and os.path.isfile(acp):
        version = _infer_acp_version(acp)
    else:
        root = env.get("CODEG_ACP_BINARIES") or os.path.join(
            home, ".local", "share", "codeg", "acp-binaries", "pi-remote")
        acp, discovered_version = _discover_acp_remote(root)
        if acp:
            version = discovered_version
    if acp and os.path.isfile(acp):
        try:
            digest = _sha256_file(acp)
        except OSError:
            digest = UNKNOWN
        components["acp_remote"] = _component("acp_remote", version, digest)
    else:
        components["acp_remote"] = _unknown_component("acp_remote")

    lease = lease_path or env.get("BRIDGE_LEASE_BIN") \
        or env.get("BRIDGE_LEASE_VOLUME") or "/data/lease/bin/bridge"
    components["lease_bin"] = _file_component(
        "lease_bin", lease, env, "BRIDGE_LEASE_VERSION")

    local_bin = local_path or env.get("BRIDGE_LOCAL_BIN") \
        or os.path.join(home, ".local", "bin", "bridge")
    components["local_bin"] = _file_component(
        "local_bin", local_bin, env, "BRIDGE_LOCAL_VERSION")

    colab = colab_path or env.get("COLAB_HARNESS_PATH") \
        or os.path.join(home, "colab-lab", "harness")
    components["colab_harness"] = _file_component(
        "colab_harness", colab, env, "BRIDGE_COLAB_HARNESS_VERSION")
    return components


def _parse_env_file(path):
    entries = []
    try:
        with open(path, "rb") as fh:
            raw = fh.read(MAX_CONFIG_BYTES + 1)
    except OSError:
        return entries, UNKNOWN
    if len(raw) > MAX_CONFIG_BYTES:
        return entries, UNKNOWN
    file_hash = _sha256_bytes(raw)
    text = raw.decode("utf-8", "replace")
    for line in text.splitlines():
        stripped = line.strip()
        if not stripped or stripped.startswith("#"):
            continue
        if stripped.startswith("export "):
            stripped = stripped[len("export "):].strip()
        if "=" not in stripped:
            continue
        name = stripped.split("=", 1)[0].strip()
        if re.match(r"^[A-Za-z_][A-Za-z0-9_]*$", name):
            entries.append((name, file_hash))
    return entries, file_hash


def _read_observe_config_index(observe_dir):
    """Read <observe-dir>/config-keys.json (same shape as the Go precheck)."""
    path = os.path.join(observe_dir, "config-keys.json")
    if not os.path.exists(path):
        return []
    try:
        with open(path, "rb") as fh:
            raw = fh.read(MAX_CONFIG_BYTES + 1)
    except OSError:
        return [{"name": UNKNOWN, "source": UNKNOWN}]
    if len(raw) > MAX_CONFIG_BYTES:
        return [{"name": UNKNOWN, "source": UNKNOWN}]
    try:
        data = json.loads(raw.decode("utf-8"))
    except (UnicodeDecodeError, json.JSONDecodeError):
        return [{"name": UNKNOWN, "source": UNKNOWN}]
    if not isinstance(data, list):
        return [{"name": UNKNOWN, "source": UNKNOWN}]
    return data


def _hash_config_source(observe_dir, source, env):
    if not isinstance(source, str):
        return UNKNOWN
    if source.startswith("env:"):
        name = source[len("env:"):]
        value = env.get(name)
        if not name or value is None or value == "":
            return UNKNOWN
        return _sha256_bytes(value.encode("utf-8", "surrogateescape"))
    if source.startswith("file:"):
        rel = source[len("file:"):]
        if not rel:
            return UNKNOWN
        path = rel if os.path.isabs(rel) else os.path.join(observe_dir, rel)
        try:
            raw = open(path, "rb").read(MAX_CONFIG_BYTES + 1)
        except OSError:
            return UNKNOWN
        if len(raw) > MAX_CONFIG_BYTES:
            return UNKNOWN
        return _sha256_bytes(raw)
    return UNKNOWN


def collect_config_keys(config_env_files=None, config_keys=None, env=None,
                        observe_dir=None):
    env = os.environ if env is None else env
    by_name = {}
    if observe_dir:
        for entry in _read_observe_config_index(observe_dir):
            if not isinstance(entry, dict):
                by_name[UNKNOWN] = {
                    "name": UNKNOWN, "source": UNKNOWN, "hash": UNKNOWN,
                }
                continue
            name = entry.get("name")
            source = entry.get("source")
            if not isinstance(name, str) or not name or not isinstance(source, str) or not source:
                by_name[UNKNOWN] = {
                    "name": UNKNOWN, "source": UNKNOWN, "hash": UNKNOWN,
                }
                continue
            by_name.setdefault(name, {
                "name": name,
                "source": source,
                "hash": _hash_config_source(observe_dir, source, env),
            })
    for path in config_env_files or []:
        entries, file_hash = _parse_env_file(path)
        source = "file:" + os.path.abspath(path)
        for name, digest in entries:
            by_name.setdefault(name, {
                "name": name,
                "source": source,
                "hash": digest if digest != UNKNOWN else UNKNOWN,
            })
    for name in config_keys or []:
        if name in by_name:
            continue
        value = env.get(name)
        if value:
            digest = _sha256_bytes(value.encode("utf-8", "surrogateescape"))
        else:
            digest = UNKNOWN
        by_name[name] = {
            "name": name,
            "source": "env:" + name,
            "hash": digest,
        }
    return [by_name[name] for name in sorted(by_name)]


def overall_status(manifest):
    status = "PASS"
    components = manifest.get("components", {}) if isinstance(manifest, dict) else {}
    for name in COMPONENT_NAMES:
        comp = components.get(name)
        if not isinstance(comp, dict):
            return "UNKNOWN"
        version_field = "tag" if name in TAG_COMPONENTS else "version"
        version = comp.get(version_field)
        digest = comp.get("sha256")
        if not version or version == UNKNOWN or not digest or digest == UNKNOWN:
            status = "UNKNOWN"
            continue
        if not SHA256_RE.match(str(digest)):
            return "FAIL"
    config = manifest.get("config", {}) if isinstance(manifest, dict) else {}
    if not isinstance(config, dict) or not isinstance(config.get("keys", []), list):
        return "FAIL"
    for key in config.get("keys", []):
        digest = key.get("hash") if isinstance(key, dict) else None
        if not key.get("name") or not key.get("source"):
            return "FAIL"
        if not digest or digest == UNKNOWN:
            status = "UNKNOWN"
        elif not SHA256_RE.match(str(digest)):
            return "FAIL"
    rollback = manifest.get("rollback", {}) if isinstance(manifest, dict) else {}
    if not isinstance(rollback, dict):
        return "FAIL"
    point = rollback.get("point")
    if isinstance(point, dict):
        if point.get("status") == UNKNOWN:
            status = "UNKNOWN"
        prev_sha = point.get("previous_manifest_sha256")
        if point.get("status") not in ("OK", UNKNOWN):
            return "FAIL"
        if point.get("status") == "OK" and (
                not prev_sha or not SHA256_RE.match(str(prev_sha))):
            return "FAIL"
    return status


def build_rollback_point(previous_manifest_path, created_at=None):
    """Capture a non-secret rollback point from the previous manifest file.

    The point records only the previous manifest path/hash, release_id,
    known_good pointer, whitelisted component identifiers and config key
    hashes. Values/tokens are never copied. Missing/unreadable previous
    manifests produce status=UNKNOWN so callers park instead of guessing.
    """
    if created_at is None:
        created_at = datetime.datetime.now(datetime.timezone.utc).strftime(
            "%Y-%m-%dT%H:%M:%SZ")
    point = {
        "point_version": 1,
        "captured_at": created_at,
        "previous_manifest": os.path.abspath(previous_manifest_path),
        "previous_manifest_sha256": UNKNOWN,
        "previous_release_id": UNKNOWN,
        "previous_known_good": None,
        "previous_components": {},
        "previous_config_keys": [],
        "status": UNKNOWN,
    }
    try:
        with open(previous_manifest_path, "rb") as fh:
            raw = fh.read(MAX_CONFIG_BYTES + 1)
        if len(raw) > MAX_CONFIG_BYTES:
            raise ValueError("previous manifest too large")
        point["previous_manifest_sha256"] = _sha256_bytes(raw)
        data = json.loads(raw.decode("utf-8"))
        if not isinstance(data, dict) or not isinstance(data.get("components"), dict):
            raise ValueError("previous manifest invalid shape")
    except (OSError, ValueError, UnicodeDecodeError, json.JSONDecodeError):
        return point
    rel = data.get("release_id")
    point["previous_release_id"] = rel if isinstance(rel, str) and rel.strip() else UNKNOWN
    kg = data.get("known_good")
    point["previous_known_good"] = kg if isinstance(kg, str) and kg.strip() else None
    for name in COMPONENT_NAMES:
        comp = data.get("components", {}).get(name)
        if not isinstance(comp, dict):
            point["previous_components"][name] = UNKNOWN
            continue
        field = "tag" if name in TAG_COMPONENTS else "version"
        ver = comp.get(field)
        sha = comp.get("sha256")
        point["previous_components"][name] = {
            field: ver if isinstance(ver, str) and ver.strip() else UNKNOWN,
            "sha256": sha if isinstance(sha, str) and sha.strip() else UNKNOWN,
        }
    config = data.get("config")
    keys = config.get("keys") if isinstance(config, dict) else None
    if isinstance(keys, list):
        for item in keys:
            if not isinstance(item, dict):
                continue
            name, source, digest = item.get("name"), item.get("source"), item.get("hash")
            if all(isinstance(v, str) and v for v in (name, source, digest)):
                point["previous_config_keys"].append(
                    {"name": name, "source": source, "hash": digest})
    complete = (
        point["previous_release_id"] != UNKNOWN
        and all(
            isinstance(v, dict) and v.get("sha256") not in (None, "", UNKNOWN)
            for v in point["previous_components"].values()
        )
        and all(k.get("hash") not in (None, "", UNKNOWN)
                for k in point["previous_config_keys"])
    )
    point["status"] = "OK" if complete else UNKNOWN
    return point


PIN_PROBES = {"file", "docker-image"}
PIN_SOURCE_MAX = 4096


def load_pin_file(path):
    """Load an explicit five-piece pin source/expectation JSON file.

    Rejects unknown fields, invalid probes, and malformed sha256 values so a
    pin file can never smuggle secret values into the manifest.
    """
    with open(path, "rb") as fh:
        raw = fh.read(MAX_CONFIG_BYTES + 1)
    if len(raw) > MAX_CONFIG_BYTES:
        raise ValueError("pin file too large")
    try:
        data = json.loads(raw.decode("utf-8"))
    except (UnicodeDecodeError, json.JSONDecodeError) as exc:
        raise ValueError(f"invalid pin file JSON: {exc}") from exc
    if not isinstance(data, dict):
        raise ValueError("pin file root must be an object")
    extra = set(data) - {"version", "components"}
    if extra:
        raise ValueError("pin file unexpected fields: " + ",".join(sorted(extra)))
    if data.get("version") != 1:
        raise ValueError(f"unsupported pin file version {data.get('version')!r}")
    comps = data.get("components")
    if not isinstance(comps, dict):
        raise ValueError("pin file components must be an object")
    extra_comps = set(comps) - set(COMPONENT_NAMES)
    if extra_comps:
        raise ValueError("pin file unexpected components: " + ",".join(sorted(extra_comps)))
    pins = {}
    for name, entry in comps.items():
        if not isinstance(entry, dict):
            raise ValueError(f"pin {name}: entry must be an object")
        field = "tag" if name in TAG_COMPONENTS else "version"
        other = "version" if field == "tag" else "tag"
        allowed = {"probe", "source", field, "sha256"}
        extra = set(entry) - allowed
        if extra:
            raise ValueError(f"pin {name}: unexpected fields " + ",".join(sorted(extra)))
        probe = entry.get("probe")
        if probe not in PIN_PROBES:
            raise ValueError(f"pin {name}: probe must be file or docker-image")
        if probe == "docker-image" and name != "bridge_image":
            raise ValueError(f"pin {name}: docker-image probe is only valid for bridge_image")
        source = entry.get("source")
        if not isinstance(source, str) or not source.strip():
            raise ValueError(f"pin {name}: source is required")
        if len(source) > PIN_SOURCE_MAX or "\x00" in source or "\n" in source or "\r" in source:
            raise ValueError(f"pin {name}: source is invalid or too long")
        value = entry.get(field, UNKNOWN)
        if not isinstance(value, str):
            raise ValueError(f"pin {name}: {field} must be a string")
        value = value.strip() or UNKNOWN
        digest = entry.get("sha256", UNKNOWN)
        if not isinstance(digest, str):
            raise ValueError(f"pin {name}: sha256 must be a string")
        digest = digest.strip() or UNKNOWN
        if digest != UNKNOWN and not SHA256_RE.match(digest):
            raise ValueError(f"pin {name}: sha256 must be 64 lowercase hex characters, UNKNOWN, or omitted")
        pins[name] = {"probe": probe, "source": source, field: value, "sha256": digest}
    return pins


def build_manifest(release_id, created_at=None, known_good=None, rollback=None,
                   observe_dir=None, env=None, which=None, image_ref=None,
                   acp_path=None, lease_path=None, local_path=None,
                   colab_path=None, config_env_files=None, config_keys=None,
                   previous_manifest=None, rollback_point=None, pin_file=None):
    if not release_id or not release_id.strip():
        raise ValueError("release_id is required")
    if created_at is None:
        created_at = datetime.datetime.now(datetime.timezone.utc).strftime(
            "%Y-%m-%dT%H:%M:%SZ")
    if known_good is not None and not str(known_good).strip():
        raise ValueError("known_good must be null or a release_id")
    if rollback is None:
        rollback = {}
    if not isinstance(rollback, dict):
        raise ValueError("rollback must be a JSON object")
    rollback = dict(rollback)
    if previous_manifest:
        rollback["point"] = build_rollback_point(previous_manifest, created_at)
    if rollback_point is not None:
        if not isinstance(rollback_point, dict):
            raise ValueError("rollback_point must be a JSON object")
        rollback["point"] = rollback_point
    embedded_pins = {}
    if pin_file:
        pins = load_pin_file(pin_file)
        components = {name: _unknown_component(name) for name in COMPONENT_NAMES}
        for name, pin in pins.items():
            field = "tag" if name in TAG_COMPONENTS else "version"
            components[name] = _component(name, pin[field], pin["sha256"])
            embedded_pins[name] = {"probe": pin["probe"], "source": pin["source"]}
    else:
        components = collect_components(
            observe_dir=observe_dir, env=env, which=which, image_ref=image_ref,
            acp_path=acp_path, lease_path=lease_path, local_path=local_path,
            colab_path=colab_path,
        )
    keys = collect_config_keys(
        config_env_files=config_env_files, config_keys=config_keys, env=env,
        observe_dir=observe_dir)
    manifest = {
        "version": SCHEMA_VERSION,
        "created_at": created_at,
        "release_id": release_id,
        "components": components,
        "config": {"keys": keys},
        "known_good": known_good,
        "rollback": rollback,
    }
    if embedded_pins:
        manifest["pins"] = embedded_pins
    return manifest


def _write_atomic(path, raw):
    directory = os.path.dirname(os.path.abspath(path))
    os.makedirs(directory, exist_ok=True)
    fd, tmp = tempfile.mkstemp(prefix=".deploy-manifest-", suffix=".tmp",
                               dir=directory)
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as fh:
            fh.write(raw)
            fh.flush()
            os.fsync(fh.fileno())
        os.chmod(tmp, 0o644)
        os.replace(tmp, path)
    except Exception:
        try:
            os.unlink(tmp)
        except OSError:
            pass
        raise


def main(argv=None):
    parser = argparse.ArgumentParser(
        description="Generate deploy manifest JSON (split lane A skeleton)")
    parser.add_argument("--release-id", required=True)
    parser.add_argument("--created-at")
    parser.add_argument("--known-good")
    parser.add_argument("--rollback-json", default="{}")
    parser.add_argument("--previous-manifest",
                        help="previous manifest JSON to capture as rollback.point")
    parser.add_argument("--rollback-point-json", default="")
    parser.add_argument("--observe-dir")
    parser.add_argument("--pin-file",
                        help="explicit five-component pin source/expectation JSON")
    parser.add_argument("--image-ref")
    parser.add_argument("--acp-remote")
    parser.add_argument("--lease-bin")
    parser.add_argument("--local-bin")
    parser.add_argument("--colab-harness")
    parser.add_argument("--config-env-file", action="append", default=[])
    parser.add_argument("--config-key", action="append", default=[])
    parser.add_argument("--out", default="-")
    args = parser.parse_args(argv)
    try:
        rollback = json.loads(args.rollback_json)
    except json.JSONDecodeError as exc:
        print(f"deploy-manifest: invalid --rollback-json: {exc}", file=sys.stderr)
        return 2
    rollback_point = None
    if args.rollback_point_json:
        try:
            rollback_point = json.loads(args.rollback_point_json)
        except json.JSONDecodeError as exc:
            print(f"deploy-manifest: invalid --rollback-point-json: {exc}", file=sys.stderr)
            return 2
    try:
        manifest = build_manifest(
            release_id=args.release_id,
            created_at=args.created_at,
            known_good=args.known_good,
            rollback=rollback,
            observe_dir=args.observe_dir,
            image_ref=args.image_ref,
            acp_path=args.acp_remote,
            lease_path=args.lease_bin,
            local_path=args.local_bin,
            colab_path=args.colab_harness,
            config_env_files=args.config_env_file,
            config_keys=args.config_key,
            previous_manifest=args.previous_manifest,
            rollback_point=rollback_point,
            pin_file=args.pin_file,
        )
    except (ValueError, OSError) as exc:
        print(f"deploy-manifest: {exc}", file=sys.stderr)
        return 1
    raw = json.dumps(manifest, ensure_ascii=False, indent=2) + "\n"
    if args.out == "-":
        sys.stdout.write(raw)
    else:
        try:
            _write_atomic(args.out, raw)
        except OSError as exc:
            print(f"deploy-manifest: write {args.out}: {exc}", file=sys.stderr)
            return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
