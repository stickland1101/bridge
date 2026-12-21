#!/usr/bin/env python3
"""Deploy manifest drift comparator (PLAN split lane B).

Compares a current deploy manifest JSON against a known-good baseline manifest.
Every component and configuration key is graded PASS / FAIL / UNKNOWN. Missing,
unreadable, malformed, or UNKNOWN values are graded UNKNOWN, never PASS.

Credential values are never stored in manifests and are never printed here:
the report only emits whitelisted non-secret identifiers (component version/tag,
sha256, config key name/source/hash, release ids) and never raw manifest fields.
"""
import argparse
import json
import re
import sys

PASS = "PASS"
FAIL = "FAIL"
UNKNOWN = "UNKNOWN"
COMPONENT_NAMES = [
    "bridge_image",
    "acp_remote",
    "lease_bin",
    "local_bin",
    "colab_harness",
]
TAG_COMPONENTS = {"bridge_image", "colab_harness"}
SHA256_RE = re.compile(r"^[0-9a-f]{64}$")
MAX_MANIFEST_BYTES = 1 << 20
MAX_LABEL_CHARS = 256


def _label(value):
    if not isinstance(value, str):
        return None
    text = value.strip()
    if not text or text == UNKNOWN:
        return None
    if len(text) > MAX_LABEL_CHARS:
        return text[:MAX_LABEL_CHARS] + "..."
    return text


def _known_sha(value):
    text = _label(value)
    if text is None or not SHA256_RE.match(text):
        return None
    return text


def _release_id(manifest):
    if not isinstance(manifest, dict):
        return None
    return _label(manifest.get("release_id"))


def load_manifest(path):
    """Read a manifest JSON file without ever echoing raw file contents."""
    try:
        with open(path, "rb") as fh:
            raw = fh.read(MAX_MANIFEST_BYTES + 1)
    except FileNotFoundError:
        return None, "manifest missing"
    except IsADirectoryError:
        return None, "manifest unreadable: path is a directory"
    except OSError as exc:
        return None, "manifest unreadable: " + type(exc).__name__
    if len(raw) > MAX_MANIFEST_BYTES:
        return None, "manifest unreadable: too large"
    try:
        data = json.loads(raw.decode("utf-8"))
    except (UnicodeDecodeError, json.JSONDecodeError):
        return None, "manifest invalid JSON"
    if not isinstance(data, dict):
        return None, "manifest invalid: root is not a JSON object"
    return data, None


def _component_fields(manifest, name, manifest_error):
    if manifest is None:
        return None, manifest_error or "manifest unreadable"
    if manifest_error:
        return None, manifest_error
    components = manifest.get("components")
    if not isinstance(components, dict):
        return None, "components missing from manifest"
    comp = components.get(name)
    if not isinstance(comp, dict):
        return None, "component missing from manifest"
    field = "tag" if name in TAG_COMPONENTS else "version"
    version = _label(comp.get(field))
    sha = _known_sha(comp.get("sha256"))
    reasons = []
    if version is None:
        reasons.append(field + " missing or UNKNOWN")
    if sha is None:
        reasons.append("sha256 missing, invalid, or UNKNOWN")
    return (version, sha), "; ".join(reasons) if reasons else None


def _component_check(current, baseline, name, current_error, baseline_error):
    cur, cur_reason = _component_fields(current, name, current_error)
    base, base_reason = _component_fields(baseline, name, baseline_error)
    check = {"name": "component:" + name, "kind": "component"}

    if cur is not None:
        cur_ver, cur_sha = cur
        check["actual"] = f"{cur_ver or UNKNOWN}@{cur_sha or UNKNOWN}"
    if base is not None:
        base_ver, base_sha = base
        check["expected"] = f"{base_ver or UNKNOWN}@{base_sha or UNKNOWN}"

    mismatches = []
    if cur is not None and base is not None:
        cur_ver, cur_sha = cur
        base_ver, base_sha = base
        if cur_ver is not None and base_ver is not None and cur_ver != base_ver:
            mismatches.append(("tag" if name in TAG_COMPONENTS else "version") + " mismatch")
        if cur_sha is not None and base_sha is not None and cur_sha != base_sha:
            mismatches.append("sha256 mismatch")

    if cur is None or base is None:
        reasons = [r for r in (cur_reason, base_reason) if r]
        check["state"] = UNKNOWN
        check["reason"] = "; ".join(reasons) or "manifest or component missing"
    elif mismatches:
        check["state"] = FAIL
        check["reason"] = "; ".join(mismatches)
    elif cur_reason or base_reason:
        reasons = [r for r in (cur_reason, base_reason) if r]
        check["state"] = UNKNOWN
        check["reason"] = "; ".join(reasons)
    else:
        check["state"] = PASS
    return check


def _config_index(manifest, manifest_error):
    if manifest is None:
        return {}, set(), manifest_error or "manifest unreadable"
    if manifest_error:
        return {}, set(), manifest_error
    if "config" not in manifest:
        return {}, set(), "config section missing from manifest"
    config = manifest.get("config")
    if not isinstance(config, dict):
        return {}, set(), "config section invalid"
    if "keys" not in config:
        return {}, set(), "config.keys missing from manifest"
    raw_keys = config.get("keys")
    if not isinstance(raw_keys, list):
        return {}, set(), "config.keys invalid"
    entries = {}
    duplicates = set()
    for item in raw_keys:
        if not isinstance(item, dict):
            return {}, set(), "config.keys has invalid entry"
        name = _label(item.get("name"))
        if name is None:
            return {}, set(), "config.keys has entry without name"
        if name in entries:
            duplicates.add(name)
        entries[name] = item
    return entries, duplicates, None


def _config_check(name, cur_entry, base_entry, cur_dup, base_dup):
    check = {"name": "config:" + name, "kind": "config"}
    if cur_dup or base_dup:
        check["state"] = UNKNOWN
        check["reason"] = "config key duplicated in manifest"
        return check

    cur_source = _label(cur_entry.get("source"))
    cur_hash = _known_sha(cur_entry.get("hash"))
    base_source = _label(base_entry.get("source"))
    base_hash = _known_sha(base_entry.get("hash"))

    check["actual"] = f"{cur_source or UNKNOWN}#{cur_hash or UNKNOWN}"
    check["expected"] = f"{base_source or UNKNOWN}#{base_hash or UNKNOWN}"

    mismatches = []
    if cur_source is not None and base_source is not None and cur_source != base_source:
        mismatches.append("config source changed")
    if cur_hash is not None and base_hash is not None and cur_hash != base_hash:
        mismatches.append("config hash mismatch (value changed)")

    reasons = []
    if cur_source is None:
        reasons.append("current source missing or UNKNOWN")
    if cur_hash is None:
        reasons.append("current hash missing, invalid, or UNKNOWN")
    if base_source is None:
        reasons.append("baseline source missing or UNKNOWN")
    if base_hash is None:
        reasons.append("baseline hash missing, invalid, or UNKNOWN")

    if mismatches:
        check["state"] = FAIL
        check["reason"] = "; ".join(mismatches)
    elif reasons:
        check["state"] = UNKNOWN
        check["reason"] = "; ".join(reasons)
    else:
        check["state"] = PASS
    return check


def _config_checks(current, baseline, current_error, baseline_error):
    cur_index, cur_dups, cur_error = _config_index(current, current_error)
    base_index, base_dups, base_error = _config_index(baseline, baseline_error)
    names = sorted(set(cur_index) | set(base_index))

    if cur_error or base_error:
        reasons = [r for r in (cur_error, base_error) if r]
        reason = "; ".join(reasons)
        if not names:
            return [{
                "name": "config",
                "kind": "config",
                "state": UNKNOWN,
                "reason": reason,
            }]
        checks = []
        for name in names:
            base = base_index.get(name)
            expected = "UNKNOWN"
            if base is not None:
                expected = (f"{_label(base.get('source')) or UNKNOWN}"
                            f"#{_known_sha(base.get('hash')) or UNKNOWN}")
            checks.append({
                "name": "config:" + name,
                "kind": "config",
                "state": UNKNOWN,
                "reason": reason,
                "actual": "UNKNOWN",
                "expected": expected,
            })
        return checks

    checks = []
    for name in names:
        if name not in cur_index:
            base = base_index[name]
            checks.append({
                "name": "config:" + name,
                "kind": "config",
                "state": UNKNOWN,
                "reason": "config key missing from current manifest",
                "expected": f"{_label(base.get('source')) or UNKNOWN}"
                            f"#{_known_sha(base.get('hash')) or UNKNOWN}",
                "actual": "UNKNOWN",
            })
            continue
        if name not in base_index:
            cur = cur_index[name]
            checks.append({
                "name": "config:" + name,
                "kind": "config",
                "state": FAIL,
                "reason": "unexpected config key not in known_good manifest",
                "expected": "UNKNOWN",
                "actual": f"{_label(cur.get('source')) or UNKNOWN}"
                          f"#{_known_sha(cur.get('hash')) or UNKNOWN}",
            })
            continue
        checks.append(_config_check(
            name, cur_index[name], base_index[name],
            name in cur_dups, name in base_dups,
        ))
    return checks


def aggregate(checks):
    states = [c.get("state") for c in checks]
    if FAIL in states:
        return FAIL
    if UNKNOWN in states or not states:
        return UNKNOWN
    return PASS


def exit_code(status):
    if status == PASS:
        return 0
    if status == FAIL:
        return 1
    return 2


def compare_manifests(current, baseline, current_error=None, baseline_error=None):
    """Compare two loaded manifest dicts and return a JSON-safe report."""
    checks = [
        _component_check(current, baseline, name, current_error, baseline_error)
        for name in COMPONENT_NAMES
    ]
    checks.extend(_config_checks(
        current, baseline, current_error, baseline_error))
    status = aggregate(checks)
    summary = {PASS: 0, FAIL: 0, UNKNOWN: 0}
    for check in checks:
        summary[check["state"]] = summary.get(check["state"], 0) + 1
    return {
        "status": status,
        "current_release_id": _release_id(current),
        "baseline_release_id": _release_id(baseline),
        "summary": summary,
        "checks": checks,
    }


def compare_files(current_path, baseline_path):
    current, current_error = load_manifest(current_path)
    baseline, baseline_error = load_manifest(baseline_path)
    return compare_manifests(
        current, baseline,
        current_error=current_error,
        baseline_error=baseline_error,
    )


def main(argv=None):
    parser = argparse.ArgumentParser(
        description="Compare current deploy manifest against known-good baseline")
    parser.add_argument("current", help="path to current manifest JSON")
    parser.add_argument("baseline", help="path to known_good baseline manifest JSON")
    args = parser.parse_args(argv)
    report = compare_files(args.current, args.baseline)
    sys.stdout.write(json.dumps(report, ensure_ascii=False, indent=2) + "\n")
    return exit_code(report["status"])


if __name__ == "__main__":
    sys.exit(main())
