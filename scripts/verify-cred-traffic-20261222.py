#!/usr/bin/env python3
"""Fail-closed git traffic verification for cred-direct canary.

Evidence sources (all read-only, all output redacted):
  * eth0 byte rate from /proc/net/dev
  * broker TCP connection byte counters from ss -tin
  * cred_events byte columns, only when the 8001 schema/DB has them
  * nftables rate-limit table state from nft -j list ruleset

Exit codes:
  0 PASS, 1 FAIL, 2 UNKNOWN, 3 BLOCKED (Gate0).
UNKNOWN is never reported as PASS.  Snapshot commands may exit non-zero while
still writing the JSON evidence file; verify is the only PASS/FAIL gate.
"""

from __future__ import annotations

import argparse
import importlib.util
import json
import os
import re
import shlex
import socket
import sqlite3
import subprocess
import sys
import time
from datetime import datetime, timezone
from pathlib import Path

MIB = 1024 * 1024
SNAPSHOT_SCHEMA = "cred-traffic-snapshot/v1"
DEFAULT_MIN_DROP_PCT = 90.0
DEFAULT_REBOUND_TOL_PCT = 10.0
DEFAULT_REBOUND_ABS = 0.5
SECRET_ENV_RE = re.compile(r"(TOKEN|SECRET|KEY|PASS)", re.I)
EVIDENCE_TS_RE = re.compile(r"^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?Z$")


def _load_traffic_evidence_module():
    path = Path(__file__).resolve().parent / "cred-direct-traffic-evidence.py"
    spec = importlib.util.spec_from_file_location("cred_traffic_evidence", path)
    if spec is None or spec.loader is None:
        raise RuntimeError("cannot load cred-direct-traffic-evidence.py")
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


# One source of truth for the baselines and the >=90% target formula: the
# traffic-evidence evaluator used by the direct-fetch gate and its tests.
TRAFFIC_EVIDENCE = _load_traffic_evidence_module()
BASELINE_PRE_LIMIT = TRAFFIC_EVIDENCE.BASELINES["unlimited"]["bytes_per_min"]
BASELINE_LIMITED = TRAFFIC_EVIDENCE.BASELINES["rate-limited"]["bytes_per_min"]
EVIDENCE_BASELINES = {
    name: {
        "baseline_mib_per_min": base["bytes_per_min"],
        "target_mib_per_min": TRAFFIC_EVIDENCE.target_mib_per_min(name, DEFAULT_MIN_DROP_PCT),
    }
    for name, base in TRAFFIC_EVIDENCE.BASELINES.items()
}
EVIDENCE_CAP_MIB_PER_MIN = TRAFFIC_EVIDENCE.CAP_MIB_PER_MIN


def sanitize(text: object) -> str:
    s = str(text)
    for key, val in os.environ.items():
        if SECRET_ENV_RE.search(key) and len(val) >= 8:
            s = s.replace(val, "<redacted>")
    patterns = [
        (r"(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----", "<redacted-private-key>"),
        (r"(?i)(authorization\s*:\s*bearer\s+)\S+", r"\1<redacted>"),
        (r"(?i)(authorization\s*:\s*)[^\s,;]+", r"\1<redacted>"),
        (r"(?i)(bearer\s+)[A-Za-z0-9._~+/=-]{8,}", r"\1<redacted>"),
        (r"(?i)(https?://)[^\s/@:]+:[^\s/@]+@", r"\1<redacted>@"),
        (r"\b(?:cbt|cbk|sk|ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9._-]{6,}", "<redacted>"),
        (r"\bgithub_pat_[A-Za-z0-9_]{8,}", "<redacted>"),
        (r"\b(?:AKIA|ASIA)[A-Z0-9]{12,}\b", "<redacted>"),
    ]
    for pat, repl in patterns:
        s = re.sub(pat, repl, s)
    return s


def redact_obj(obj):
    if isinstance(obj, str):
        return sanitize(obj)
    if isinstance(obj, (list, tuple, set, frozenset)):
        return [redact_obj(v) for v in obj]
    if isinstance(obj, dict):
        return {sanitize(k): redact_obj(v) for k, v in obj.items()}
    return obj


def run_cmd(argv: list[str], timeout: float = 15.0) -> tuple[int, str, str, str | None]:
    try:
        cp = subprocess.run(argv, text=True, capture_output=True, timeout=timeout)
        return cp.returncode, cp.stdout, cp.stderr, None
    except FileNotFoundError:
        return 127, "", "", "command_not_found"
    except subprocess.TimeoutExpired:
        return 124, "", "", "timeout"
    except Exception as exc:  # keep error class only; never dump raw command/env
        return 125, "", "", type(exc).__name__


# ---------------------------------------------------------------------------
# Gate0
# ---------------------------------------------------------------------------

def evaluate_gate0(repo_root: str, disk_path: str, need_gib: float) -> dict:
    reasons: list[str] = []
    host = os.uname().nodename
    if host == "hcss-ecs-47d5":
        reasons.append("control_plane_host")

    repo = Path(repo_root)
    if not repo.is_dir():
        reasons.append("repo_missing")
    else:
        rc, out, _err, err = run_cmd(["git", "-C", str(repo), "rev-parse", "--show-toplevel"])
        if rc != 0:
            reasons.append(f"repo_not_git:{err or rc}")

    rc_cfg, cfg_out, _e, _x = run_cmd(
        ["git", "-C", str(repo), "config", "--get-regexp", r"url\..*\.insteadof"]
    )
    rc_url, url_out, _e, _x = run_cmd(["git", "-C", str(repo), "ls-remote", "--get-url", "origin"])
    effective = url_out.strip()
    broker_ok = "code.stickland.top" in effective
    rewrite_ok = "https://github.com/" in cfg_out and "code.stickland.top" in cfg_out
    if not (broker_ok and rewrite_ok and rc_cfg == 0 and rc_url == 0):
        reasons.append("broker_rewrite_missing")

    free_gib = None
    try:
        st = os.statvfs(disk_path)
        free_gib = st.f_bavail * st.f_frsize / (1 << 30)
        if free_gib < need_gib:
            reasons.append("disk_low")
    except OSError:
        reasons.append("disk_stat_error")

    return {
        "state": "blocked" if reasons else "ok",
        "host": host,
        "effective_origin": sanitize(effective),
        "free_gib": None if free_gib is None else round(free_gib, 2),
        "need_gib": need_gib,
        "reasons": reasons,
    }


# ---------------------------------------------------------------------------
# eth0 / proc/net/dev
# ---------------------------------------------------------------------------

def parse_netdev(text: str, iface: str) -> tuple[int, int]:
    for line in text.splitlines():
        if ":" not in line:
            continue
        name, rest = line.split(":", 1)
        if name.strip() != iface:
            continue
        parts = rest.split()
        if len(parts) < 16:
            raise ValueError("short_row")
        return int(parts[0]), int(parts[8])
    raise ValueError("iface_missing")


def evaluate_eth0(iface: str, elapsed: float, before: str | None, after: str | None) -> dict:
    base = {"iface": iface, "sample_seconds": round(elapsed, 3)}
    if before is None or after is None:
        return {**base, "state": "unknown", "reason": "netdev_unavailable"}
    try:
        rx0, tx0 = parse_netdev(before, iface)
        rx1, tx1 = parse_netdev(after, iface)
    except (ValueError, OSError) as exc:
        return {**base, "state": "unknown", "reason": f"netdev_parse:{exc}"}
    if elapsed <= 0:
        return {**base, "state": "unknown", "reason": "nonpositive_window"}
    drx, dtx = rx1 - rx0, tx1 - tx0
    if drx < 0 or dtx < 0:
        return {**base, "state": "unknown", "reason": "counter_reset"}
    return {
        **base,
        "state": "ok",
        "rx_bytes_delta": drx,
        "tx_bytes_delta": dtx,
        "rx_mib_per_min": round(drx / elapsed * 60.0 / MIB, 6),
        "tx_mib_per_min": round(dtx / elapsed * 60.0 / MIB, 6),
    }


# ---------------------------------------------------------------------------
# broker connections / ss -tin
# ---------------------------------------------------------------------------

def _endpoint(token: str) -> tuple[str, str]:
    if token.startswith("[") and "]:" in token:
        host, port = token[1:].rsplit("]:", 1)
        return host, port
    if ":" in token:
        host, port = token.rsplit(":", 1)
        return host, port
    return token, ""


def parse_ss_tin(text: str) -> dict[tuple[str, str], tuple[str, str, int, int]]:
    """Return {(local, peer): (local_host, peer_host, bytes_sent, bytes_received)}."""
    out: dict[tuple[str, str], tuple[str, str, int, int]] = {}
    cur: tuple[str, str] | None = None
    for line in text.splitlines():
        if not line.strip():
            continue
        if line[0].isspace():
            if cur is None:
                continue
            ms = re.search(r"bytes_sent:(\d+)", line)
            mr = re.search(r"bytes_received:(\d+)", line)
            if ms and mr:
                local, peer = cur
                lh, _lp = _endpoint(local)
                ph, _pp = _endpoint(peer)
                out[cur] = (lh, ph, int(ms.group(1)), int(mr.group(1)))
            continue
        parts = line.split()
        if len(parts) >= 5 and parts[0].isupper():
            cur = (parts[3], parts[4])
        else:
            cur = None
    return out


def resolve_broker_matcher(args) -> tuple[dict | None, str | None]:
    local_ports = [int(x) for x in (args.broker_local_port or [])]
    if local_ports:
        return (
            {
                "mode": "local_port",
                "local_ports": set(local_ports),
                "remote_port": int(args.broker_port),
                "source": "cli_local_port",
            },
            None,
        )
    if args.broker_ip:
        ips = set(args.broker_ip)
        source = "cli_ip"
    else:
        try:
            infos = socket.getaddrinfo(args.broker_host, args.broker_port, type=socket.SOCK_STREAM)
        except OSError as exc:
            return None, f"dns_error:{exc.__class__.__name__}"
        ips = {info[4][0] for info in infos}
        source = "dns"
    if not ips:
        return None, "no_broker_ips"
    return (
        {
            "mode": "remote",
            "ips": ips,
            "remote_port": int(args.broker_port),
            "host": args.broker_host,
            "source": source,
        },
        None,
    )


def _match_socket(key: tuple[str, str], matcher: dict) -> bool:
    local, peer = key
    _lh, lp = _endpoint(local)
    ph, pp = _endpoint(peer)
    if matcher["mode"] == "local_port":
        return lp in matcher["local_ports"] and (not matcher["remote_port"] or pp == str(matcher["remote_port"]))
    return ph in matcher["ips"] and pp == str(matcher["remote_port"])


def evaluate_broker(
    matcher: dict | None,
    matcher_err: str | None,
    samples: list[str] | None,
    elapsed: float,
    ss_err: str | None,
) -> dict:
    base = {"matcher": matcher or {}, "sample_seconds": round(elapsed, 3)}
    if matcher is None or matcher_err:
        return {**base, "state": "unknown", "reason": matcher_err or "matcher_missing"}
    if ss_err or samples is None or not samples:
        return {**base, "state": "unknown", "reason": ss_err or "ss_unavailable"}
    if elapsed <= 0:
        return {**base, "state": "unknown", "reason": "nonpositive_window"}
    total_tx = 0
    total_rx = 0
    observed: set[tuple[str, str]] = set()
    prev: dict[tuple[str, str], tuple[int, int]] = {}
    for idx, text in enumerate(samples):
        parsed = parse_ss_tin(text)
        cur: dict[tuple[str, str], tuple[int, int]] = {}
        for key, (_lh, _ph, sent, recv) in parsed.items():
            if not _match_socket(key, matcher):
                continue
            observed.add(key)
            cur[key] = (sent, recv)
        for key, (sent, recv) in cur.items():
            if key in prev:
                ps, pr = prev[key]
                total_tx += max(0, sent - ps)
                total_rx += max(0, recv - pr)
            elif idx > 0:
                # New connection observed after t0: all bytes happened in-window.
                total_tx += sent
                total_rx += recv
        prev = cur
    return {
        **base,
        "state": "ok",
        "rx_bytes_delta": total_rx,
        "tx_bytes_delta": total_tx,
        "rx_mib_per_min": round(total_rx / elapsed * 60.0 / MIB, 6),
        "tx_mib_per_min": round(total_tx / elapsed * 60.0 / MIB, 6),
        "sockets_observed": len(observed),
        "samples": len(samples),
    }


# ---------------------------------------------------------------------------
# nftables state
# ---------------------------------------------------------------------------

def evaluate_nft(text: str | None, err_reason: str | None, table_exact: str | None, pattern: str) -> dict:
    base = {"table_exact": table_exact, "pattern": pattern}
    if text is None:
        return {**base, "state": "unknown", "reason": err_reason or "nft_unavailable", "tables": []}
    try:
        obj = json.loads(text)
    except (ValueError, TypeError):
        return {**base, "state": "unknown", "reason": "nft_json_invalid", "tables": []}
    entries = obj.get("nftables") if isinstance(obj, dict) else None
    if not isinstance(entries, list):
        return {**base, "state": "unknown", "reason": "nft_json_shape", "tables": []}
    try:
        rx = re.compile(pattern)
    except re.error:
        return {**base, "state": "unknown", "reason": "bad_table_pattern", "tables": []}

    def table_matches(name: str) -> bool:
        if table_exact is not None:
            return name == table_exact
        return bool(rx.search(name))

    tables: list[str] = []
    limit_rules = 0
    matching_table_names: set[str] = set()
    for ent in entries:
        if not isinstance(ent, dict):
            continue
        tbl = ent.get("table")
        if isinstance(tbl, dict) and isinstance(tbl.get("name"), str) and table_matches(tbl["name"]):
            tables.append(tbl["name"])
            matching_table_names.add(tbl["name"])
    for ent in entries:
        if not isinstance(ent, dict):
            continue
        rule = ent.get("rule")
        if isinstance(rule, dict):
            tname = str(rule.get("table", ""))
            if table_matches(tname):
                matching_table_names.add(tname)
                expr_blob = json.dumps(rule.get("expr", []), sort_keys=True)
                if re.search(r'"(?:limit|quota|meter)"\s*:', expr_blob):
                    limit_rules += 1
        chain = ent.get("chain")
        if isinstance(chain, dict):
            tname = str(chain.get("table", ""))
            if table_matches(tname):
                matching_table_names.add(tname)
                expr_blob = json.dumps(chain, sort_keys=True)
                if re.search(r'"(?:limit|quota|meter)"\s*:', expr_blob):
                    limit_rules += 1
    state = "present" if matching_table_names and limit_rules > 0 else "absent"
    return {
        **base,
        "state": state,
        "tables": sorted(matching_table_names),
        "limit_rules": limit_rules,
        "reason": "limit_rule_found" if state == "present" else "no_limit_rule",
    }


# ---------------------------------------------------------------------------
# cred_events bytes (optional until 8001 merges byte columns)
# ---------------------------------------------------------------------------

def schema_has_byte_columns(repo_root: str) -> bool:
    p = Path(repo_root) / "internal" / "credevents" / "schema.go"
    try:
        text = p.read_text(encoding="utf-8", errors="replace")
    except OSError:
        return False
    m = re.search(r"CREATE TABLE IF NOT EXISTS cred_events\s*\((.*?)\);", text, re.S)
    if not m:
        return False
    for line in m.group(1).splitlines():
        cm = re.match(r"\s*([A-Za-z_][A-Za-z0-9_]*)\s+(INTEGER|REAL|NUMERIC)\b", line, re.I)
        if cm and re.search(r"byte", cm.group(1), re.I):
            return True
    return False


def open_cred_readonly(path: Path):
    uri = path.resolve().as_uri() + "?mode=ro"
    return sqlite3.connect(uri, uri=True, timeout=2.0)


def cred_byte_columns(con: sqlite3.Connection) -> tuple[bool, list[str], str | None]:
    try:
        rows = con.execute("PRAGMA table_info(cred_events)").fetchall()
    except sqlite3.Error as exc:
        return False, [], f"db_read_error:{exc.__class__.__name__}"
    if not rows:
        return False, [], "cred_events_table_missing"
    cols = []
    for row in rows:
        name = str(row[1])
        typ = str(row[2] or "").upper()
        if re.search(r"byte", name, re.I) and any(t in typ for t in ("INT", "REAL", "NUM")):
            cols.append(name)
    return True, cols, None


def read_cred_totals(path: Path) -> tuple[list[str] | None, dict[str, int] | None, str | None]:
    if not path.is_file():
        return None, None, "db_missing"
    try:
        con = open_cred_readonly(path)
    except sqlite3.Error as exc:
        return None, None, f"db_open_error:{exc.__class__.__name__}"
    try:
        exists, cols, err = cred_byte_columns(con)
        if err:
            return None, None, err
        if not exists or not cols:
            return [], None, "schema_no_byte_columns"
        exprs = ", ".join(f'COALESCE(SUM(CAST("{c.replace(chr(34), chr(34)*2)}" AS INTEGER)),0)' for c in cols)
        row = con.execute(f"SELECT {exprs} FROM cred_events").fetchone()
        return cols, {c: int(row[i] or 0) for i, c in enumerate(cols)}, None
    except sqlite3.Error as exc:
        return None, None, f"db_query_error:{exc.__class__.__name__}"
    finally:
        con.close()


def evaluate_cred_events(
    args,
    repo_root: str,
    fixture_paths: tuple[Path, Path] | None,
    live_path: Path | None,
    live_totals_pair: tuple[tuple[list[str] | None, dict[str, int] | None, str | None], tuple[list[str] | None, dict[str, int] | None, str | None]] | None,
    elapsed: float,
) -> dict:
    base = {"elapsed_seconds": round(elapsed, 3), "merged_8001_detected": False}
    if fixture_paths is not None:
        bpath, apath = fixture_paths
        cols0, tot0, err0 = read_cred_totals(bpath)
        cols1, tot1, err1 = read_cred_totals(apath)
    elif live_totals_pair is not None:
        (cols0, tot0, err0), (cols1, tot1, err1) = live_totals_pair
    else:
        source_bytes = schema_has_byte_columns(repo_root)
        explicit = args.cred_db
        if explicit:
            path = Path(explicit)
        elif source_bytes:
            envp = os.environ.get("BRIDGE_DB")
            if envp:
                path = Path(envp)
            else:
                state = os.environ.get("XDG_STATE_HOME") or str(Path.home() / ".local" / "state")
                path = Path(state) / "bridge" / "bridge.db"
        else:
            return {**base, "state": "skipped", "reason": "8001_not_merged_no_byte_columns"}
        res = read_cred_totals(path)
        cols0, tot0, err0 = res
        cols1, tot1, err1 = res
        if err0 == "schema_no_byte_columns":
            return {**base, "state": "skipped", "columns": [], "reason": "schema_no_byte_columns"}
        if live_path is None and path.exists():
            # Re-read at the end of the live window by caller if available.
            pass

    if err0 == "schema_no_byte_columns" and (err1 == "schema_no_byte_columns" or err1 is None):
        return {**base, "state": "skipped", "columns": [], "reason": "schema_no_byte_columns"}
    if err0 or err1:
        return {**base, "state": "unknown", "reason": err0 or err1}
    if not cols0 or cols0 != cols1 or tot0 is None or tot1 is None:
        return {**base, "state": "unknown", "reason": "byte_columns_missing_or_changed"}
    if elapsed <= 0:
        return {**base, "state": "unknown", "reason": "nonpositive_window"}
    deltas: dict[str, int] = {}
    for c in cols0:
        d = tot1[c] - tot0[c]
        if d < 0:
            return {**base, "state": "unknown", "reason": "counter_reset", "columns": cols0}
        deltas[c] = d
    total = sum(deltas.values())
    return {
        **base,
        "state": "ok",
        "merged_8001_detected": True,
        "columns": cols0,
        "bytes_delta_by_column": deltas,
        "bytes_delta": total,
        "bytes_per_min": round(total / elapsed * 60.0, 3),
    }

# ---------------------------------------------------------------------------
# Snapshot collection
# ---------------------------------------------------------------------------

def _read_text(path: str | None) -> tuple[str | None, str | None]:
    if not path:
        return None, None
    try:
        return Path(path).read_text(encoding="utf-8", errors="replace"), None
    except OSError as exc:
        return None, f"read_error:{exc.__class__.__name__}"


def _nft_source(args) -> tuple[str | None, str | None]:
    if args.nft_file:
        text, err = _read_text(args.nft_file)
        return text, (f"nft_file_unreadable:{err}" if err else None)
    rc, out, err, xerr = run_cmd([args.nft_bin, "-j", "list", "ruleset"], timeout=10.0)
    if rc == 0:
        return out, None
    if rc == 127:
        return None, "nft_command_not_found"
    if rc == 124:
        return None, "nft_timeout"
    return None, f"nft_rc_{rc}"


def _canary_result(cmd: str | None, rc: int | None, timed_out: bool, duration: float, reason: str | None = None) -> dict:
    base = {"rc": rc, "duration_seconds": round(duration, 4), "timed_out": timed_out}
    if not cmd:
        return {**base, "state": "unknown", "reason": "not_configured"}
    if reason:
        return {**base, "state": "fail", "reason": reason}
    if timed_out:
        return {**base, "state": "fail", "rc": 124, "reason": "timeout"}
    if rc == 0:
        return {**base, "state": "ok"}
    return {**base, "state": "fail", "reason": f"rc_{rc}"}


def _run_canary_fixture(cmd: str | None, timeout: float) -> dict:
    if not cmd:
        return _canary_result(None, None, False, 0.0)
    try:
        argv = shlex.split(cmd)
    except ValueError:
        return _canary_result(cmd, 125, False, 0.0, "bad_canary_cmd")
    if not argv:
        return _canary_result(cmd, 125, False, 0.0, "empty_canary_cmd")
    t0 = time.monotonic()
    # stdout/stderr are never stored; the verifier records only rc/timing.
    rc, _out, _err, xerr = run_cmd(argv, timeout=timeout)
    dur = time.monotonic() - t0
    if xerr == "command_not_found":
        return _canary_result(cmd, 127, False, dur, "command_not_found")
    if xerr == "timeout":
        return _canary_result(cmd, 124, True, dur, "timeout")
    if xerr:
        return _canary_result(cmd, 125, False, dur, xerr)
    return _canary_result(cmd, rc, False, dur)


def _live_cred_path(args, repo_root: str) -> Path | None:
    if args.cred_db:
        return Path(args.cred_db)
    if schema_has_byte_columns(repo_root):
        envp = os.environ.get("BRIDGE_DB")
        if envp:
            return Path(envp)
        state = os.environ.get("XDG_STATE_HOME") or str(Path.home() / ".local" / "state")
        return Path(state) / "bridge" / "bridge.db"
    return None


def _snapshot_result(metrics: dict, stage: str) -> str:
    if metrics.get("canary", {}).get("state") == "fail":
        return "FAIL"
    for name in ("eth0", "broker"):
        if metrics.get(name, {}).get("state") != "ok":
            return "UNKNOWN"
    if metrics.get("nft", {}).get("state") not in ("present", "absent"):
        return "UNKNOWN"
    if metrics.get("cred_events", {}).get("state") == "unknown":
        return "UNKNOWN"
    if stage == "post_deploy" and metrics.get("canary", {}).get("state") != "ok":
        return "UNKNOWN"
    return "PASS"


def capture_snapshot(args) -> tuple[int, dict | None, str]:
    gate0 = {"state": "skipped"}
    if not args.skip_gate0:
        gate0 = evaluate_gate0(args.repo_root, args.disk_path or args.repo_root, args.min_free_gib)
        if gate0["state"] == "blocked":
            return 3, None, f"GATE0 BLOCKED reasons={','.join(gate0['reasons'])}"

    fixture_mode = any([
        args.net_dev_before, args.net_dev_after, args.ss_before, args.ss_after,
        args.nft_file, args.cred_db_before, args.cred_db_after,
    ])
    net_before = net_after = None
    ss_samples: list[str] | None = None
    ss_err: str | None = None
    nft_text = None
    nft_err = None
    cred_fixture_paths: tuple[Path, Path] | None = None
    cred_live_pair = None

    if fixture_mode:
        elapsed = float(args.sample_seconds)
        if args.net_dev_before and args.net_dev_after:
            net_before, e1 = _read_text(args.net_dev_before)
            net_after, e2 = _read_text(args.net_dev_after)
            if e1 or e2:
                net_before = net_after = None
        if args.ss_before and args.ss_after:
            s1, e1 = _read_text(args.ss_before)
            s2, e2 = _read_text(args.ss_after)
            if e1 or e2:
                ss_err = "ss_fixture_unreadable"
            else:
                ss_samples = [s1 or "", s2 or ""]
        nft_text, nft_err = _nft_source(args)
        if args.cred_db_before or args.cred_db_after:
            if args.cred_db_before and args.cred_db_after:
                cred_fixture_paths = (Path(args.cred_db_before), Path(args.cred_db_after))
            else:
                cred_live_pair = ((None, None, "cred_db_fixture_pair_missing"), (None, None, "cred_db_fixture_pair_missing"))
        canary = _run_canary_fixture(args.canary_cmd, args.canary_timeout)
    else:
        t0 = time.monotonic()
        net0, _ = _read_text("/proc/net/dev")
        ss_samples = []
        rc, out, _err, _x = run_cmd([args.ss_bin, "-tinH"], timeout=5.0)
        if rc == 0:
            ss_samples.append(out)
        else:
            ss_err = "ss_command_not_found" if rc == 127 else f"ss_rc_{rc}"
        cred_live_path = _live_cred_path(args, args.repo_root)
        cred_t0 = read_cred_totals(cred_live_path) if cred_live_path is not None else None

        canary_argv = None
        canary_reason = None
        parent = None
        canary_rc: int | None = None
        canary_timed_out = False
        if args.canary_cmd:
            try:
                canary_argv = shlex.split(args.canary_cmd)
                if not canary_argv:
                    canary_reason = "empty_canary_cmd"
            except ValueError:
                canary_reason = "bad_canary_cmd"
            if canary_argv:
                try:
                    parent = subprocess.Popen(canary_argv, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
                except OSError:
                    canary_reason = "canary_start_failed"

        while True:
            now = time.monotonic() - t0
            if parent is not None:
                prc = parent.poll()
                if prc is not None:
                    canary_rc = prc
                    parent = None
                elif now >= args.canary_timeout:
                    parent.kill()
                    parent.wait()
                    canary_timed_out = True
                    canary_rc = 124
                    parent = None
            if parent is None and now >= args.sample_seconds:
                break
            sleep_for = 0.1 if parent is not None else min(0.5, max(0.01, args.sample_seconds - now))
            time.sleep(sleep_for)
            rc, out, _err, _x = run_cmd([args.ss_bin, "-tinH"], timeout=3.0)
            if rc == 0:
                ss_samples.append(out)
            elif ss_err is None:
                ss_err = "ss_command_not_found" if rc == 127 else f"ss_rc_{rc}"

        net1, _ = _read_text("/proc/net/dev")
        rc, out, _err, _x = run_cmd([args.ss_bin, "-tinH"], timeout=3.0)
        if rc == 0:
            ss_samples.append(out)
        elif ss_err is None:
            ss_err = "ss_command_not_found" if rc == 127 else f"ss_rc_{rc}"
        elapsed = max(0.001, time.monotonic() - t0)
        net_before, net_after = net0, net1
        nft_text, nft_err = _nft_source(args)
        cred_t1 = read_cred_totals(cred_live_path) if cred_live_path is not None else None
        if cred_t0 is not None and cred_t1 is not None:
            cred_live_pair = (cred_t0, cred_t1)
        canary = _canary_result(
            args.canary_cmd, canary_rc, canary_timed_out,
            elapsed if canary_rc is not None or canary_timed_out else elapsed,
            canary_reason,
        )

    eth0 = evaluate_eth0(args.iface, elapsed, net_before, net_after)
    matcher, matcher_err = resolve_broker_matcher(args)
    broker = evaluate_broker(matcher, matcher_err, ss_samples, elapsed, ss_err)
    nft = evaluate_nft(nft_text, nft_err, args.nft_table, args.nft_table_pattern)
    cred = evaluate_cred_events(args, args.repo_root, cred_fixture_paths, None, cred_live_pair, elapsed)
    metrics = {"eth0": eth0, "broker": broker, "nft": nft, "cred_events": cred, "canary": canary}
    result = _snapshot_result(metrics, args.stage)
    rc = {"PASS": 0, "FAIL": 1, "UNKNOWN": 2}[result]

    snapshot = {
        "schema": SNAPSHOT_SCHEMA,
        "captured_at": datetime.now(timezone.utc).isoformat(timespec="seconds"),
        "stage": args.stage,
        "host": os.uname().nodename,
        "sample_seconds": round(elapsed, 3),
        "fixture_mode": fixture_mode,
        "redacted": True,
        "baselines_reference": {
            "pre_limit_mib_per_min": BASELINE_PRE_LIMIT,
            "limited_mib_per_min": BASELINE_LIMITED,
        },
        "gate0": gate0,
        "metrics": metrics,
        "result": result,
    }
    clean = redact_obj(snapshot)
    out_path = Path(args.out)
    try:
        out_path.parent.mkdir(parents=True, exist_ok=True)
        tmp = out_path.with_name(out_path.name + f".tmp.{os.getpid()}")
        tmp.write_text(json.dumps(clean, indent=2, sort_keys=True, ensure_ascii=False) + "\n", encoding="utf-8")
        os.replace(tmp, out_path)
    except OSError as exc:
        return 2, None, sanitize(f"SNAPSHOT write failed: {exc.__class__.__name__}")

    if args.json:
        summary = json.dumps(clean, sort_keys=True, ensure_ascii=False)
    else:
        summary = (
            f"SNAPSHOT stage={args.stage} result={result} rc={rc} out={out_path} "
            f"eth0={eth0['state']} broker={broker['state']} nft={nft['state']} "
            f"cred_events={cred['state']} canary={canary['state']} gate0={gate0['state']}"
        )
    return rc, clean, sanitize(summary)

# ---------------------------------------------------------------------------
# Verify
# ---------------------------------------------------------------------------

METRIC_KEYS = ("broker_rx", "broker_tx", "eth0_rx", "eth0_tx")


def _downstream_value(snap: dict, metric: str) -> tuple[float | None, str]:
    metrics = snap.get("metrics", {}) if isinstance(snap, dict) else {}
    if metric.startswith("eth0"):
        block = metrics.get("eth0", {})
        key = "rx_mib_per_min" if metric == "eth0_rx" else "tx_mib_per_min"
    else:
        block = metrics.get("broker", {})
        key = "rx_mib_per_min" if metric == "broker_rx" else "tx_mib_per_min"
    if not isinstance(block, dict) or block.get("state") != "ok":
        return None, "metric_state_unknown"
    val = block.get(key)
    if not isinstance(val, (int, float)):
        return None, "metric_value_missing"
    return float(val), "ok"


def _load_snapshot(path: str) -> tuple[dict | None, str | None]:
    try:
        obj = json.loads(Path(path).read_text(encoding="utf-8"))
    except OSError:
        return None, "snapshot_unreadable"
    except (ValueError, TypeError):
        return None, "snapshot_invalid_json"
    if not isinstance(obj, dict) or obj.get("schema") != SNAPSHOT_SCHEMA:
        return None, "snapshot_bad_schema"
    return obj, None


def verify_snapshots(args) -> tuple[int, list[tuple[str, str, str]], str]:
    checks: list[tuple[str, str, str]] = []

    def add(cid: str, status: str, detail: str = "") -> None:
        checks.append((cid, status, detail))

    post, perr = _load_snapshot(args.post_deploy)
    remove, rerr = _load_snapshot(args.post_remove)
    if perr or rerr or post is None or remove is None:
        add("evidence.load", "UNKNOWN", f"post={perr or 'ok'} remove={rerr or 'ok'}")
        return 2, checks, "UNKNOWN"

    pm = post.get("metrics", {}) if isinstance(post.get("metrics"), dict) else {}
    rm = remove.get("metrics", {}) if isinstance(remove.get("metrics"), dict) else {}

    if pm.get("eth0", {}).get("state") == "ok" and rm.get("eth0", {}).get("state") == "ok":
        add("eth0", "PASS", "both snapshots ok")
    else:
        add("eth0", "UNKNOWN", f"post={pm.get('eth0', {}).get('state')} remove={rm.get('eth0', {}).get('state')}")
    if pm.get("broker", {}).get("state") == "ok" and rm.get("broker", {}).get("state") == "ok":
        add("broker", "PASS", "both snapshots ok")
    else:
        add("broker", "UNKNOWN", f"post={pm.get('broker', {}).get('state')} remove={rm.get('broker', {}).get('state')}")

    pnft = pm.get("nft", {})
    rnft = rm.get("nft", {})
    if pnft.get("state") == "present":
        add("nft.post_deploy", "PASS", f"tables={pnft.get('tables', [])}")
    elif pnft.get("state") in ("unknown", None):
        add("nft.post_deploy", "UNKNOWN", f"state={pnft.get('state')}")
    else:
        add("nft.post_deploy", "FAIL", f"state={pnft.get('state')}")
    if rnft.get("state") == "absent":
        add("nft.post_remove", "PASS", "rate-limit rule absent")
    elif rnft.get("state") in ("unknown", None):
        add("nft.post_remove", "UNKNOWN", f"state={rnft.get('state')}")
    else:
        add("nft.post_remove", "FAIL", f"rate-limit still present: state={rnft.get('state')}")

    pc = pm.get("canary", {})
    if pc.get("state") == "ok" and pc.get("rc") == 0:
        add("canary.fetch", "PASS", f"rc=0 duration={pc.get('duration_seconds')}s")
    elif pc.get("state") == "fail":
        add("canary.fetch", "FAIL", f"rc={pc.get('rc')} reason={pc.get('reason')}")
    else:
        add("canary.fetch", "UNKNOWN", f"state={pc.get('state')} reason={pc.get('reason')}")

    pce = pm.get("cred_events", {})
    rce = rm.get("cred_events", {})
    ps, rs = pce.get("state"), rce.get("state")
    if ps == "unknown" or rs == "unknown":
        add("cred_events", "UNKNOWN", f"post={ps} remove={rs} reason={pce.get('reason') or rce.get('reason')}")
    elif ps == "skipped" and rs == "skipped":
        add("cred_events", "SKIP", "8001 byte columns not merged")
    elif ps == "ok" and rs == "ok":
        add("cred_events", "PASS", f"post_bytes_per_min={pce.get('bytes_per_min')} remove_bytes_per_min={rce.get('bytes_per_min')}")
    else:
        add("cred_events", "UNKNOWN", f"post={ps} remove={rs}")

    metric = args.downstream_metric
    pval, pwhy = _downstream_value(post, metric)
    rval, rwhy = _downstream_value(remove, metric)

    if pval is None:
        add("downstream.post_deploy", "UNKNOWN", f"metric={metric} reason={pwhy}")
    else:
        refs: list[tuple[str, float]] = []
        if args.drop_reference in ("pre_limit", "both"):
            refs.append(("pre_limit", args.baseline_unlimited))
        if args.drop_reference in ("limited", "both"):
            refs.append(("limited", args.baseline_limited))
        ok_all = True
        details = []
        for name, ref in refs:
            drop = 0.0 if ref <= 0 else (1.0 - pval / ref) * 100.0
            threshold = ref * (1.0 - args.min_drop_pct / 100.0)
            if pval > threshold + 1e-9:
                ok_all = False
            details.append(f"{name}_ref={ref:.1f} drop={drop:.2f}% need>={args.min_drop_pct:.1f}% threshold={threshold:.3f}")
        if args.drop_reference == "pre_limit":
            drop_lim = (1.0 - pval / args.baseline_limited) * 100.0 if args.baseline_limited > 0 else 0.0
            details.append(f"limited_drop_reference={drop_lim:.2f}%")
        add("downstream.post_deploy", "PASS" if ok_all else "FAIL", f"value={pval:.3f}MiB/min metric={metric} " + " ".join(details))

    if rval is None:
        add("downstream.post_remove", "UNKNOWN", f"metric={metric} reason={rwhy}")
        add("downstream.no_rebound", "UNKNOWN", f"metric={metric} reason={rwhy}")
    else:
        abs_threshold = args.baseline_unlimited * (1.0 - args.min_drop_pct / 100.0)
        add(
            "downstream.post_remove",
            "PASS" if rval <= abs_threshold + 1e-9 else "FAIL",
            f"value={rval:.3f}MiB/min threshold={abs_threshold:.3f} metric={metric}",
        )
        if pval is None:
            add("downstream.no_rebound", "UNKNOWN", "post_deploy metric unavailable")
        else:
            rebound_limit = pval * (1.0 + args.rebound_tolerance_pct / 100.0) + args.rebound_abs
            add(
                "downstream.no_rebound",
                "PASS" if rval <= rebound_limit + 1e-9 else "FAIL",
                f"remove={rval:.3f} post_deploy={pval:.3f} limit={rebound_limit:.3f} "
                f"tol={args.rebound_tolerance_pct:.1f}%+{args.rebound_abs:.2f}MiB/min",
            )

    if any(st == "FAIL" for _i, st, _d in checks):
        result, rc = "FAIL", 1
    elif any(st == "UNKNOWN" for _i, st, _d in checks):
        result, rc = "UNKNOWN", 2
    else:
        result, rc = "PASS", 0
    return rc, checks, result


# ---------------------------------------------------------------------------
# Canary traffic evidence log (control-plane eth0 60 s pairs)
# ---------------------------------------------------------------------------

def parse_eth0_evidence(text: str) -> tuple[list[tuple[datetime, int, int]], list[str]]:
    """Parse timestamp/rx/tx triples from the documented eth0 capture log."""
    lines = [ln.strip() for ln in text.splitlines() if ln.strip() and not ln.strip().startswith("#")]
    samples: list[tuple[datetime, int, int]] = []
    problems: list[str] = []
    i = 0
    while i < len(lines):
        ln = lines[i]
        if not EVIDENCE_TS_RE.match(ln):
            problems.append(f"line {i + 1}: malformed timestamp")
            break
        try:
            ts = datetime.fromisoformat(ln.replace("Z", "+00:00"))
        except ValueError:
            problems.append(f"line {i + 1}: invalid timestamp")
            break
        if i + 2 >= len(lines):
            problems.append(f"line {i + 1}: incomplete sample (need timestamp, rx, tx)")
            break
        try:
            rx = int(lines[i + 1])
            tx = int(lines[i + 2])
        except ValueError:
            problems.append(f"line {i + 2}: non-integer byte counter")
            break
        if rx < 0 or tx < 0:
            problems.append(f"line {i + 2}: negative byte counter")
            break
        samples.append((ts, rx, tx))
        i += 3
    return samples, problems


def median(values: list[float]) -> float | None:
    if not values:
        return None
    ordered = sorted(values)
    mid = len(ordered) // 2
    if len(ordered) % 2:
        return ordered[mid]
    return (ordered[mid - 1] + ordered[mid]) / 2.0


def evaluate_traffic_evidence(
    text: str,
    baseline: str = "rate-limited",
    min_samples: int = 10,
    min_pass: int = 8,
    min_drop_pct: float = DEFAULT_MIN_DROP_PCT,
) -> dict:
    target = TRAFFIC_EVIDENCE.target_mib_per_min(baseline, min_drop_pct)
    samples, problems = parse_eth0_evidence(text)
    rows: list[dict] = []
    for (t0, rx0, tx0), (t1, rx1, tx1) in zip(samples, samples[1:]):
        dt = (t1 - t0).total_seconds()
        if dt <= 0:
            problems.append("non-increasing sample timestamp")
            break
        if rx1 < rx0 or tx1 < tx0:
            problems.append("byte counter reset")
            break
        rows.append({
            "ts": t1.strftime("%Y-%m-%dT%H:%M:%SZ"),
            "dt_s": dt,
            "rx_mib_per_min": (rx1 - rx0) / MIB * 60.0 / dt,
            "tx_mib_per_min": (tx1 - tx0) / MIB * 60.0 / dt,
            "rx_raw": rx1,
            "tx_raw": tx1,
        })
    rx = [r["rx_mib_per_min"] for r in rows]
    tx = [r["tx_mib_per_min"] for r in rows]
    base_doc = {
        "schema": "cred-traffic-evidence/v1",
        "status": "UNKNOWN",
        "baseline": baseline,
        "baseline_mib_per_min": TRAFFIC_EVIDENCE.BASELINES[baseline]["bytes_per_min"],
        "min_drop_pct": min_drop_pct,
        "target_mib_per_min": target,
        "cap_mib_per_min": EVIDENCE_CAP_MIB_PER_MIN,
        "required_samples": min_samples,
        "required_pass": min_pass,
        "samples": len(rows),
        "pass_samples": sum(1 for v in rx if v <= target + 1e-9),
        "mean_rx_mib_per_min": round(sum(rx) / len(rx), 4) if rx else None,
        "median_rx_mib_per_min": round(median(rx), 4) if rx else None,
        "mean_tx_mib_per_min": round(sum(tx) / len(tx), 4) if tx else None,
        "median_tx_mib_per_min": round(median(tx), 4) if tx else None,
        "problems": problems,
        "rows": rows,
    }
    if problems:
        base_doc["reason"] = "untrustworthy evidence: " + "; ".join(problems[:3])
        return base_doc
    if len(rows) < min_samples:
        base_doc["reason"] = f"need at least {min_samples} samples, got {len(rows)}"
        return base_doc
    low = [v for v in rx if v <= target + 1e-9]
    remaining_ok = all(v < EVIDENCE_CAP_MIB_PER_MIN for v in rx if v > target + 1e-9)
    passed = len(low) >= min_pass and remaining_ok
    base_doc["status"] = "PASS" if passed else "FAIL"
    base_doc["reason"] = (
        f"samples<=target {len(low)}/{len(rows)} (need {min_pass}), "
        f"remainder<{EVIDENCE_CAP_MIB_PER_MIN:g} {remaining_ok}"
    )
    return base_doc


def run_evidence(args, log_path: str | None) -> int:
    if not log_path:
        doc = {
            "schema": "cred-traffic-evidence/v1", "status": "UNKNOWN",
            "reason": "missing evidence log path", "problems": ["missing log path"],
        }
        if args.json:
            print(sanitize(json.dumps(redact_obj(doc), sort_keys=True)))
        else:
            print("STATUS=UNKNOWN reason=missing evidence log path")
            print("EVIDENCE_RC=2")
        return 2
    try:
        text = Path(log_path).read_text(encoding="utf-8", errors="replace")
    except OSError as exc:
        doc = {
            "schema": "cred-traffic-evidence/v1", "status": "UNKNOWN",
            "reason": f"cannot read evidence: {type(exc).__name__}",
            "problems": [f"cannot read evidence: {type(exc).__name__}"],
        }
        if args.json:
            print(sanitize(json.dumps(redact_obj(doc), sort_keys=True)))
        else:
            print(f"STATUS=UNKNOWN reason=cannot read evidence: {type(exc).__name__}")
            print("EVIDENCE_RC=2")
        return 2
    doc = evaluate_traffic_evidence(text, args.baseline, args.min_samples, args.min_pass, args.min_drop_pct)
    rc = {"PASS": 0, "FAIL": 1, "UNKNOWN": 2}[doc["status"]]
    if args.json:
        print(sanitize(json.dumps(redact_obj(doc), sort_keys=True)))
        return rc
    print(f"STATUS={doc['status']} reason={doc['reason']}")
    print(
        f"baseline={doc['baseline']} baseline_mib_per_min={doc['baseline_mib_per_min']:.1f} "
        f"target_mib_per_min={doc['target_mib_per_min']:.2f} cap_mib_per_min={doc['cap_mib_per_min']:.1f} "
        f"samples={doc['samples']} pass_samples={doc['pass_samples']} "
        f"required_samples={doc['required_samples']} required_pass={doc['required_pass']}"
    )
    for row in doc["rows"]:
        print(
            f"sample ts={row['ts']} dt_s={row['dt_s']:.1f} "
            f"rx_mib_per_min={row['rx_mib_per_min']:.4f} tx_mib_per_min={row['tx_mib_per_min']:.4f}"
        )
    print(
        f"mean_rx={doc['mean_rx_mib_per_min']} median_rx={doc['median_rx_mib_per_min']} "
        f"mean_tx={doc['mean_tx_mib_per_min']} median_tx={doc['median_tx_mib_per_min']}"
    )
    for problem in doc["problems"]:
        print(f"problem: {problem}")
    print(f"EVIDENCE_RC={rc}")
    return rc


def build_parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(description=__doc__)
    sub = p.add_subparsers(dest="cmd", required=True)
    s = sub.add_parser("snapshot", help="collect one redacted traffic evidence snapshot")
    s.add_argument("--stage", choices=["pre_deploy", "post_deploy", "post_limit_removed"], required=True)
    s.add_argument("--out", required=True)
    s.add_argument("--iface", default="eth0")
    s.add_argument("--sample-seconds", type=float, default=10.0)
    s.add_argument("--repo-root", default="/work/bridge")
    s.add_argument("--disk-path", default=None)
    s.add_argument("--min-free-gib", type=float, default=20.0)
    s.add_argument("--skip-gate0", action="store_true")
    s.add_argument("--json", action="store_true")
    s.add_argument("--net-dev-before")
    s.add_argument("--net-dev-after")
    s.add_argument("--ss-before")
    s.add_argument("--ss-after")
    s.add_argument("--ss-bin", default="ss")
    s.add_argument("--nft-file")
    s.add_argument("--nft-bin", default="nft")
    s.add_argument("--nft-table", default=None)
    s.add_argument("--nft-table-pattern", default=r"(?i)cred")
    s.add_argument("--broker-host", default="code.stickland.top")
    s.add_argument("--broker-port", type=int, default=443)
    s.add_argument("--broker-ip", action="append", default=[])
    s.add_argument("--broker-local-port", action="append", default=[])
    s.add_argument("--cred-db")
    s.add_argument("--cred-db-before")
    s.add_argument("--cred-db-after")
    s.add_argument("--canary-cmd", default=None)
    s.add_argument("--canary-timeout", type=float, default=120.0)

    v = sub.add_parser("verify", help="compare post-deploy and post-limit-removal snapshots")
    v.add_argument("--post-deploy", required=True)
    v.add_argument("--post-remove", required=True)
    v.add_argument("--downstream-metric", choices=METRIC_KEYS, default="broker_rx")
    v.add_argument("--drop-reference", choices=["pre_limit", "limited", "both"], default="pre_limit")
    v.add_argument("--baseline-unlimited", type=float, default=BASELINE_PRE_LIMIT)
    v.add_argument("--baseline-limited", type=float, default=BASELINE_LIMITED)
    v.add_argument("--min-drop-pct", type=float, default=DEFAULT_MIN_DROP_PCT)
    v.add_argument("--rebound-tolerance-pct", type=float, default=DEFAULT_REBOUND_TOL_PCT)
    v.add_argument("--rebound-abs", type=float, default=DEFAULT_REBOUND_ABS)

    e = sub.add_parser("evidence", help="evaluate a 60 s eth0 rx/tx traffic evidence log")
    e.add_argument("log_pos", nargs="?", help="sample log path (timestamp, rx_bytes, tx_bytes triples)")
    e.add_argument("--log", dest="evidence_log", help="sample log path")
    e.add_argument("--baseline", choices=sorted(EVIDENCE_BASELINES), default="rate-limited")
    e.add_argument("--min-samples", type=int, default=10)
    e.add_argument("--min-pass", type=int, default=8)
    e.add_argument("--min-drop-pct", type=float, default=DEFAULT_MIN_DROP_PCT)
    e.add_argument("--json", action="store_true")
    return p


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    if args.cmd == "snapshot":
        rc, _snap, summary = capture_snapshot(args)
        print(sanitize(summary))
        return rc
    if args.cmd == "evidence":
        return run_evidence(args, args.evidence_log or args.log_pos)
    rc, checks, result = verify_snapshots(args)
    for cid, status, detail in checks:
        print(sanitize(f"CHECK {cid}={status} {detail}"))
    print(sanitize(f"RESULT={result} rc={rc} baseline_pre_limit={args.baseline_unlimited:.1f} baseline_limited={args.baseline_limited:.1f} metric={args.downstream_metric}"))
    return rc


if __name__ == "__main__":
    sys.exit(main())


