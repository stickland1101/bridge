#!/usr/bin/env python3
"""Read-only pre-expiry probe for the cred MAX resign-window runbook.

This probe never renews, bootstraps, revokes, issues, or writes a capability.
It only inspects credential metadata (key names, token shape, timestamps,
permissions, socket/spec presence) and reports PASS/WARN/FAIL without ever
printing a token, key, or URL path.

Exit codes:
  0  no FAIL (PASS or WARN)
  1  at least one FAIL (fail-closed: HOLD before any renewal action)
  2  usage / setup error

See docs/cred-max-resign-runbook-20261223.md for operator procedure.
"""
from __future__ import annotations

import argparse
import datetime as dt
import json
import os
import stat
import sys
import urllib.error
import urllib.request
from pathlib import Path
from urllib.parse import urlsplit, urlunsplit

REQUIRED = (
    "BRIDGE_CRED_URL",
    "BRIDGE_CRED_TOKEN",
    "BRIDGE_CRED_EXPIRES",
    "BRIDGE_CRED_MAX_EXPIRES",
    "BRIDGE_CRED_ID",
    "BRIDGE_CRED_LANE",
    "BRIDGE_CRED_LEASE",
)
DEFAULT_EXPIRES_LEAD_S = 300
DEFAULT_MAX_LEAD_S = 900
DEFAULT_ENV_FILE = "~/.local/state/bridge/cred-broker/lane.env"
TRUE_VALUES = {"1", "true", "yes", "on"}
FALSE_VALUES = {"", "0", "false", "no", "off"}


def parse_ts(raw: str) -> dt.datetime:
    """Parse an RFC3339 timestamp and require an explicit timezone."""
    text = raw.strip()
    if not text:
        raise ValueError("empty timestamp")
    if text.endswith("Z"):
        text = text[:-1] + "+00:00"
    value = dt.datetime.fromisoformat(text)
    if value.tzinfo is None:
        raise ValueError("timestamp has no timezone")
    return value.astimezone(dt.timezone.utc)


def fmt_ts(value: dt.datetime) -> str:
    return value.astimezone(dt.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def parse_env_text(text: str) -> tuple[dict[str, str], list[str]]:
    values: dict[str, str] = {}
    duplicates: list[str] = []
    for line in text.splitlines():
        stripped = line.strip()
        if not stripped or stripped.startswith("#"):
            continue
        if "=" not in stripped:
            continue
        key, value = stripped.split("=", 1)
        key = key.strip()
        value = value.strip()
        if len(value) >= 2 and value[0] == value[-1] and value[0] in ("'", '"'):
            value = value[1:-1]
        if key in values:
            duplicates.append(key)
        values[key] = value
    return values, duplicates


def mode_string(st: os.stat_result) -> str:
    return f"{stat.S_IMODE(st.st_mode):04o}"


def token_shape_ok(token: str) -> tuple[bool, str]:
    # Never include the token value in a detail string.
    if not token.startswith("cbt_"):
        return False, "missing cbt_ prefix"
    if len(token) != 47:
        return False, f"len={len(token)} (want 47)"
    if any(ch.isspace() for ch in token):
        return False, "contains whitespace"
    return True, "cbt_ prefix, len=47, no whitespace"


def url_ok(raw: str) -> tuple[bool, str, str]:
    try:
        parsed = urlsplit(raw.strip())
    except ValueError:
        return False, "unparseable URL", ""
    if parsed.scheme not in ("http", "https"):
        return False, "URL scheme must be http(s)", ""
    if not parsed.hostname:
        return False, "URL host missing", ""
    if parsed.username or parsed.password:
        return False, "URL must not contain userinfo", ""
    base = urlunsplit((parsed.scheme, parsed.netloc, parsed.path.rstrip("/"), "", ""))
    return True, f"scheme={parsed.scheme} host={parsed.hostname}", base


class Probe:
    def __init__(self, now: dt.datetime, expires_lead_s: int, max_lead_s: int):
        self.now = now
        self.expires_lead_s = expires_lead_s
        self.max_lead_s = max_lead_s
        self.checks: list[dict[str, str]] = []

    def add(self, name: str, status: str, cls: str, detail: str) -> None:
        self.checks.append({"name": name, "status": status, "class": cls, "detail": detail})

    def check_source(self, label: str, values: dict[str, str], duplicates: list[str]) -> bool:
        ok = True
        missing = [k for k in REQUIRED if not str(values.get(k, "")).strip()]
        if missing:
            ok = False
            self.add(f"{label}.keys", "FAIL", "env_keys", "missing=" + ",".join(missing))
        else:
            self.add(f"{label}.keys", "PASS", "", "7/7 required keys present")
        if duplicates:
            ok = False
            self.add(f"{label}.duplicates", "FAIL", "duplicate_key", "duplicate keys: " + ",".join(sorted(set(duplicates))))
        else:
            self.add(f"{label}.duplicates", "PASS", "", "no duplicate keys")

        token = str(values.get("BRIDGE_CRED_TOKEN", "")).strip()
        if token:
            good, detail = token_shape_ok(token)
            if not good:
                ok = False
                self.add(f"{label}.token_shape", "FAIL", "token_shape", detail)
            else:
                self.add(f"{label}.token_shape", "PASS", "", detail)

        url = str(values.get("BRIDGE_CRED_URL", "")).strip()
        if url:
            good, detail, _ = url_ok(url)
            if not good:
                ok = False
                self.add(f"{label}.broker_url", "FAIL", "broker_url", detail)
            else:
                self.add(f"{label}.broker_url", "PASS", "", detail)

        expires_raw = str(values.get("BRIDGE_CRED_EXPIRES", "")).strip()
        max_raw = str(values.get("BRIDGE_CRED_MAX_EXPIRES", "")).strip()
        if expires_raw and max_raw:
            try:
                expires = parse_ts(expires_raw)
                max_expires = parse_ts(max_raw)
            except ValueError as exc:
                ok = False
                self.add(f"{label}.timestamps", "FAIL", "timestamp_parse", str(exc))
            else:
                if expires > max_expires:
                    ok = False
                    self.add(
                        f"{label}.order",
                        "FAIL",
                        "expiry_order",
                        f"expires={fmt_ts(expires)} is after max={fmt_ts(max_expires)}",
                    )
                else:
                    self.add(
                        f"{label}.order",
                        "PASS",
                        "",
                        f"expires={fmt_ts(expires)} <= max={fmt_ts(max_expires)}",
                    )
        return ok


def resolve_path(raw: str) -> Path:
    return Path(raw).expanduser()


def check_env_file(probe: Probe, path: Path, explicit: bool) -> tuple[bool, dict[str, str]]:
    if not path.exists() and not path.is_symlink():
        if explicit:
            probe.add("lane_env.file", "FAIL", "env_file_missing", f"missing explicit env file: {path}")
            return False, {}
        probe.add("lane_env.file", "WARN", "lane_env_missing", f"no env file at {path}; process env only")
        return False, {}
    try:
        st = os.lstat(path)
    except OSError as exc:
        probe.add("lane_env.file", "FAIL", "env_file_unreadable", f"{path}: {exc.strerror}")
        return False, {}
    if stat.S_ISLNK(st.st_mode):
        probe.add("lane_env.file", "FAIL", "env_file_symlink", f"{path} is a symlink")
        return False, {}
    if not stat.S_ISREG(st.st_mode):
        probe.add("lane_env.file", "FAIL", "env_file_not_regular", f"{path} is not a regular file")
        return False, {}
    mode = stat.S_IMODE(st.st_mode)
    if mode & 0o077:
        probe.add(
            "lane_env.file",
            "FAIL",
            "env_mode",
            f"{path} mode={mode_string(st)} exposes group/other bits (want 0600)",
        )
    else:
        probe.add("lane_env.file", "PASS", "", f"{path} mode={mode_string(st)} regular")
    try:
        text = path.read_text(encoding="utf-8")
    except OSError as exc:
        probe.add("lane_env.file", "FAIL", "env_file_unreadable", f"{path}: {exc.strerror}")
        return False, {}
    values, duplicates = parse_env_text(text)
    probe.check_source("lane_env", values, duplicates)
    return True, values


def check_process_env(probe: Probe, environ: dict[str, str]) -> tuple[bool, dict[str, str]]:
    values = {k: str(environ.get(k, "")) for k in REQUIRED}
    if not any(values.values()):
        probe.add("process_env.keys", "FAIL", "process_env_missing", "no BRIDGE_CRED_* keys in process env")
        return False, {}
    probe.check_source("process_env", values, [])
    return all(values.values()), values


def check_window(
    probe: Probe,
    label: str,
    values: dict[str, str],
    expected_max: str,
    expires_lead_s: int,
    max_lead_s: int,
) -> None:
    try:
        expires = parse_ts(values["BRIDGE_CRED_EXPIRES"])
        max_expires = parse_ts(values["BRIDGE_CRED_MAX_EXPIRES"])
    except (KeyError, ValueError):
        return  # already reported by check_source
    now = probe.now
    expires_left = int((expires - now).total_seconds())
    max_left = int((max_expires - now).total_seconds())

    if expires_left <= 0:
        probe.add(
            f"{label}.expires",
            "FAIL",
            "expired",
            f"capability expired {abs(expires_left)}s ago (expires={fmt_ts(expires)})",
        )
    elif expires_left <= expires_lead_s:
        probe.add(
            f"{label}.expires",
            "FAIL",
            "expires_within_lead",
            f"expires in {expires_left}s <= lead {expires_lead_s}s (expires={fmt_ts(expires)})",
        )
    else:
        probe.add(
            f"{label}.expires",
            "PASS",
            "",
            f"expires in {expires_left}s > lead {expires_lead_s}s (expires={fmt_ts(expires)})",
        )

    if max_left <= 0:
        probe.add(
            f"{label}.max",
            "FAIL",
            "max_reached",
            f"MAX expired {abs(max_left)}s ago (max={fmt_ts(max_expires)})",
        )
    elif max_left <= max_lead_s:
        probe.add(
            f"{label}.max",
            "FAIL",
            "max_within_lead",
            f"MAX in {max_left}s <= lead {max_lead_s}s (max={fmt_ts(max_expires)})",
        )
    else:
        probe.add(
            f"{label}.max",
            "PASS",
            "",
            f"MAX in {max_left}s > lead {max_lead_s}s (max={fmt_ts(max_expires)})",
        )

    if expected_max:
        try:
            expected = parse_ts(expected_max)
        except ValueError as exc:
            probe.add(f"{label}.max_source", "FAIL", "expected_max_invalid", str(exc))
        else:
            delta = int((max_expires - expected).total_seconds())
            if delta != 0:
                probe.add(
                    f"{label}.max_source",
                    "FAIL",
                    "time_source_conflict",
                    f"expected_max={fmt_ts(expected)} live_max={fmt_ts(max_expires)} delta_s={delta:+d}; "
                    "pin the live broker-issued value only after owner confirmation",
                )
            else:
                probe.add(
                    f"{label}.max_source",
                    "PASS",
                    "",
                    f"expected_max matches live_max={fmt_ts(max_expires)}",
                )


def check_local_renew(
    probe: Probe,
    environ: dict[str, str],
    admin_socket: str,
    spec_path: str,
    token_file: str,
    require_local: bool,
) -> None:
    raw_gate = str(environ.get("BRIDGE_CRED_LEASE_BOOTSTRAP", "")).strip()
    low_gate = raw_gate.lower()
    gate_on = False
    if low_gate in TRUE_VALUES:
        gate_on = True
        probe.add("renew.gate", "PASS", "", "BRIDGE_CRED_LEASE_BOOTSTRAP=on")
    elif low_gate in FALSE_VALUES:
        if require_local:
            probe.add(
                "renew.gate",
                "FAIL",
                "bootstrap_gate_off",
                "BRIDGE_CRED_LEASE_BOOTSTRAP is off; local renew/bootstrap is disabled",
            )
        else:
            probe.add(
                "renew.gate",
                "WARN",
                "local_renew_off",
                "BRIDGE_CRED_LEASE_BOOTSTRAP is off; relying on external watcher",
            )
    else:
        probe.add(
            "renew.gate",
            "FAIL",
            "bootstrap_gate_invalid",
            "BRIDGE_CRED_LEASE_BOOTSTRAP has an unrecognized value",
        )

    socket_raw = admin_socket or str(environ.get("BRIDGE_CRED_ADMIN_SOCKET", "")).strip()
    if not socket_raw:
        if require_local or gate_on:
            probe.add("renew.admin_socket", "FAIL", "admin_socket_missing", "BRIDGE_CRED_ADMIN_SOCKET/-admin-socket unset")
        else:
            probe.add("renew.admin_socket", "WARN", "admin_socket_missing", "not mounted on this host (external watcher mode)")
    else:
        sock = resolve_path(socket_raw)
        if not sock.is_absolute():
            probe.add("renew.admin_socket", "FAIL", "admin_socket_insecure", "admin socket path must be absolute")
        else:
            try:
                st = os.lstat(sock)
            except OSError:
                probe.add("renew.admin_socket", "FAIL", "admin_socket_missing", f"missing admin socket: {sock}")
            else:
                if stat.S_ISLNK(st.st_mode):
                    probe.add("renew.admin_socket", "FAIL", "admin_socket_insecure", "admin socket must not be a symlink")
                elif not stat.S_ISSOCK(st.st_mode):
                    probe.add("renew.admin_socket", "FAIL", "admin_socket_not_socket", "path is not a unix socket")
                elif stat.S_IMODE(st.st_mode) & 0o077:
                    probe.add(
                        "renew.admin_socket",
                        "FAIL",
                        "admin_socket_insecure",
                        f"mode={mode_string(st)} exposes group/other bits (want 0600)",
                    )
                else:
                    probe.add("renew.admin_socket", "PASS", "", f"unix socket mode={mode_string(st)}")

    spec_raw = (
        spec_path
        or str(environ.get("BRIDGE_CRED_LEASE_SPEC", "")).strip()
        or str(environ.get("BRIDGE_CRED_DECLARATION_FILE", "")).strip()
    )
    if not spec_raw:
        if require_local or gate_on:
            probe.add("renew.spec", "FAIL", "spec_missing", "lease spec is not configured")
        else:
            probe.add("renew.spec", "WARN", "spec_missing", "no lease spec configured on this host")
    else:
        spec = resolve_path(spec_raw)
        if not spec.is_absolute() or not spec.is_file():
            probe.add("renew.spec", "FAIL", "spec_missing", f"missing/unreadable spec: {spec}")
        else:
            probe.add("renew.spec", "PASS", "", f"spec regular file: {spec}")

    token_raw = token_file or str(environ.get("BRIDGE_CRED_LEASE_TOKEN_FILE", "")).strip()
    if token_raw:
        tf = resolve_path(token_raw)
        if not tf.is_absolute():
            probe.add("renew.token_file", "FAIL", "token_file_insecure", "token file path must be absolute")
        else:
            try:
                st = os.lstat(tf)
            except OSError:
                probe.add("renew.token_file", "FAIL", "token_file_missing", f"missing token file: {tf}")
            else:
                if stat.S_ISLNK(st.st_mode) or not stat.S_ISREG(st.st_mode):
                    probe.add("renew.token_file", "FAIL", "token_file_insecure", "token file must be a regular non-symlink file")
                elif stat.S_IMODE(st.st_mode) & 0o077:
                    probe.add(
                        "renew.token_file",
                        "FAIL",
                        "token_file_insecure",
                        f"mode={mode_string(st)} exposes group/other bits (want 0600)",
                    )
                else:
                    probe.add("renew.token_file", "PASS", "", f"token file mode={mode_string(st)}")
    else:
        probe.add("renew.token_file", "WARN", "token_file_missing", "BRIDGE_CRED_LEASE_TOKEN_FILE unset")


def check_broker(probe: Probe, broker_base: str) -> None:
    base = broker_base.rstrip("/")
    if not base:
        probe.add("broker.health", "FAIL", "broker_url", "no valid broker URL available")
        return
    url = base + "/healthz"
    try:
        req = urllib.request.Request(url, method="GET")
        with urllib.request.urlopen(req, timeout=5) as resp:  # noqa: S310 - explicit broker URL
            status = resp.status
            body = resp.read(4096)
    except urllib.error.HTTPError as exc:
        probe.add("broker.health", "FAIL", "broker_unhealthy", f"healthz http={exc.code} ok=false")
        return
    except (urllib.error.URLError, TimeoutError, ValueError) as exc:
        probe.add("broker.health", "FAIL", "broker_unreachable", f"healthz error: {type(exc).__name__}")
        return
    ok_json = False
    try:
        payload = json.loads(body.decode("utf-8"))
        ok_json = payload.get("ok") is True
    except (UnicodeDecodeError, json.JSONDecodeError, AttributeError):
        ok_json = False
    if status == 200 and ok_json:
        probe.add("broker.health", "PASS", "", "healthz http=200 ok=true")
    else:
        probe.add("broker.health", "FAIL", "broker_unhealthy", f"healthz http={status} ok={str(ok_json).lower()}")


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        description="Read-only fail-first probe for the cred MAX resign window. Never renews or prints secrets."
    )
    parser.add_argument(
        "--env-file",
        help=f"lane env file (default: $BRIDGE_CRED_LEASE_ENV_FILE or {DEFAULT_ENV_FILE})",
    )
    parser.add_argument("--process-only", action="store_true", help="skip lane env file and inspect process env only")
    parser.add_argument("--ignore-process-env", action="store_true", help="do not compare process env with lane env")
    parser.add_argument("--now", help="override current time (RFC3339) for deterministic checks")
    parser.add_argument("--expires-lead", type=int, default=DEFAULT_EXPIRES_LEAD_S, help="FAIL lead seconds for EXPIRES")
    parser.add_argument("--max-lead", type=int, default=DEFAULT_MAX_LEAD_S, help="FAIL lead seconds for MAX_EXPIRES")
    parser.add_argument("--expected-max", help="expected MAX_EXPIRES (RFC3339); mismatch is a time_source_conflict FAIL")
    parser.add_argument("--admin-socket", help="override BRIDGE_CRED_ADMIN_SOCKET for prerequisite checks")
    parser.add_argument("--spec", help="override BRIDGE_CRED_LEASE_SPEC/BRIDGE_CRED_DECLARATION_FILE")
    parser.add_argument("--token-file", help="override BRIDGE_CRED_LEASE_TOKEN_FILE")
    parser.add_argument(
        "--require-local-renew",
        action="store_true",
        help="require local renew prerequisites (bootstrap gate, 0600 admin socket, lease spec)",
    )
    parser.add_argument("--check-broker", action="store_true", help="GET broker /healthz read-only")
    parser.add_argument("--json", action="store_true", help="emit JSON instead of lines")
    return parser


def run(
    argv: list[str],
    environ: dict[str, str] | None = None,
    stdout=None,
    stderr=None,
) -> int:
    parser = build_parser()
    try:
        args = parser.parse_args(argv)
    except SystemExit as exc:
        return int(exc.code) if isinstance(exc.code, int) else 2
    env = dict(os.environ if environ is None else environ)
    out = sys.stdout if stdout is None else stdout
    err = sys.stderr if stderr is None else stderr

    if args.expires_lead < 0 or args.max_lead < 0:
        print("--expires-lead/--max-lead must be non-negative", file=err)
        return 2
    try:
        now = parse_ts(args.now) if args.now else dt.datetime.now(dt.timezone.utc)
    except ValueError as exc:
        print(f"invalid --now: {exc}", file=err)
        return 2

    probe = Probe(now, args.expires_lead, args.max_lead)

    explicit_env_file = args.env_file is not None
    env_file_raw = args.env_file or str(env.get("BRIDGE_CRED_LEASE_ENV_FILE", "")).strip() or DEFAULT_ENV_FILE
    env_file_path = resolve_path(env_file_raw)

    file_ok = False
    file_values: dict[str, str] = {}
    if not args.process_only:
        file_ok, file_values = check_env_file(probe, env_file_path, explicit_env_file)

    process_ok = False
    process_values: dict[str, str] = {}
    if not args.ignore_process_env:
        process_ok, process_values = check_process_env(probe, env)

    primary_label = ""
    primary: dict[str, str] = {}
    if file_values and all(str(file_values.get(k, "")).strip() for k in REQUIRED):
        primary_label = "lane_env"
        primary = file_values
    elif process_values and all(str(process_values.get(k, "")).strip() for k in REQUIRED):
        primary_label = "process_env"
        primary = process_values
    else:
        probe.add("primary", "FAIL", "no_complete_source", "no complete set of seven BRIDGE_CRED_* values")

    if primary:
        check_window(probe, primary_label, primary, args.expected_max or "", args.expires_lead, args.max_lead)

    if file_values and process_values:
        mismatch = [k for k in REQUIRED if file_values.get(k, "") != process_values.get(k, "")]
        if mismatch:
            probe.add(
                "sources.identity",
                "FAIL",
                "identity_mismatch",
                "process_env differs from lane_env for keys: " + ",".join(mismatch),
            )
        elif file_ok or process_ok:
            probe.add("sources.identity", "PASS", "", "process_env and lane_env agree on all 7 keys")

    check_local_renew(
        probe,
        env,
        args.admin_socket or "",
        args.spec or "",
        args.token_file or "",
        args.require_local_renew,
    )

    if args.check_broker:
        broker_base = ""
        if primary:
            good, _detail, base = url_ok(str(primary.get("BRIDGE_CRED_URL", "")))
            if good:
                broker_base = base
        check_broker(probe, broker_base)

    fails = sum(1 for c in probe.checks if c["status"] == "FAIL")
    warns = sum(1 for c in probe.checks if c["status"] == "WARN")
    passes = sum(1 for c in probe.checks if c["status"] == "PASS")
    if fails:
        result, disposition, rc = "FAIL", "HOLD", 1
    elif warns:
        result, disposition, rc = "WARN", "PROCEED_WITH_WARNINGS", 0
    else:
        result, disposition, rc = "PASS", "PROCEED", 0

    summary = {
        "result": result,
        "disposition": disposition,
        "rc": rc,
        "pass": passes,
        "warn": warns,
        "fail": fails,
    }
    if args.json:
        payload = {
            "now": fmt_ts(now),
            "summary": summary,
            "checks": probe.checks,
        }
        json.dump(payload, out, sort_keys=True)
        out.write("\n")
    else:
        for c in probe.checks:
            suffix = f" class={c['class']}" if c["class"] else ""
            print(f"{c['status']:4s} {c['name']}{suffix} {c['detail']}", file=out)
        print(
            f"SUMMARY result={result} disposition={disposition} pass={passes} warn={warns} fail={fails}",
            file=out,
        )
    return rc


def main() -> int:
    return run(sys.argv[1:])


if __name__ == "__main__":
    raise SystemExit(main())
