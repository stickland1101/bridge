#!/usr/bin/env python3
"""Post-deploy canary gate for the bridge control plane.

Four independent probes are judged separately:

  spawn                  external spawn command must exit 0 and make a real
                         transcript (JSONL) grow; a placeholder-only or
                         non-JSON file does not count.
  capability_exact_repo  an exact-repo capability must read its repo and must
                         NOT read a second repo (a denial, not a timeout/401).
  four_repo_read         bridge, colab-lab, one-agent, newapi are each read via
                         their own per-folder/per-repo capability command.  A
                         bridge capability must never be reused for the other
                         repositories (that would misjudge a legitimate 403).
  insteadof              verifies the effective GitHub -> broker rewrite via
                         real git config + `git ls-remote --get-url`; when the
                         rewrite is missing or wrong it auto-injects the
                         broker insteadOf entries once and re-verifies.  An
                         already-correct config is only read, never modified.

Any failed probe triggers exactly one automatic rollback attempt (control image
tag + whole acp-remote cache binary set via the sync rollback manifest) and one
alarm delivery attempt.  Failures are never retried and never masked.
A probe that cannot be judged (exit code 75, EX_TEMPFAIL, or a shape command
marked indeterminate) yields `overall=unknown`: the gate stops, does not
advance, does not roll back, and exits 3.  Definite failures take precedence
over unknown.

The result (time/tag/sha256/four checks/rollback/alarm) is written to the
unified DB through `bridge db deploy-canary-record` (state-owner socket when
configured).  Every command/network operation has an explicit timeout.

Security: command output is redacted and truncated before recording; tokens
are never written to result files or printed.  This script only writes the
broker `insteadOf` rewrite when the `insteadof` probe finds it missing/wrong
(one idempotent auto-inject attempt), only reads an already-correct git config,
and never inspects credential file contents.
"""

from __future__ import annotations

import argparse
import json
import os
import re
import shlex
import signal
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request
from pathlib import Path

CHECK_NAMES = ("spawn", "capability_exact_repo", "four_repo_read", "insteadof")
FOUR_REPOS = ("bridge", "colab-lab", "one-agent", "newapi")
DEFAULT_GITHUB = "https://github.com/stickland1101/bridge.git"
DEFAULT_BROKER_BASE = "https://code.stickland.top/v1/cred/v1/git/git/github/"
DEFAULT_BROKER_URL = "https://code.stickland.top/v1/cred"
DEFAULT_CRED_HELPER = "/usr/local/bin/cred-git-helper"
SYNC_ROLLBACK_SCRIPT = "deploy/sync-acp-remote-from-image.py"

TOKEN_RE = re.compile(
    r"(gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|cbt_[A-Za-z0-9._-]{20,})"
)
HASH_RE = re.compile(r"\b[0-9a-f]{40,64}\b")
DENIAL_RE = re.compile(
    r"(403|forbidden|not[- ]allowed|repo[-_ ]not|repository.*not|denied|scope[-_ ]exceeded|out[- ]of[- ]scope)",
    re.IGNORECASE,
)
MAX_REASON = 1000
MAX_CAPTURE = 65536


class Redactor:
    def __init__(self) -> None:
        self.secrets: list[str] = []

    def add_env_secret(self, name: str) -> None:
        val = os.environ.get(name, "").strip()
        if len(val) >= 8:
            self.secrets.append(val)

    def text(self, value: str) -> str:
        out = TOKEN_RE.sub("<redacted>", value or "")
        for secret in self.secrets:
            out = out.replace(secret, "<redacted>")
        return out

    def reason(self, value: str) -> str:
        clean = self.text(value).replace("\r", " ").replace("\n", " ").strip()
        return clean[:MAX_REASON] if len(clean) > MAX_REASON else clean


def now_ms() -> int:
    return int(time.time() * 1000)


def default_run_id() -> str:
    stamp = time.strftime("%Y%m%dT%H%M%SZ", time.gmtime())
    return f"canary-{stamp}-{os.urandom(3).hex()}"


def read_bounded(path: Path, offset: int, size: int, limit: int = MAX_CAPTURE) -> bytes:
    try:
        with path.open("rb") as fh:
            fh.seek(offset)
            return fh.read(min(size, limit))
    except OSError:
        return b""


def run_command(command: str, timeout: float, redactor: Redactor, *, cwd: str | None = None,
                env_extra: dict[str, str] | None = None) -> tuple[int, str, str, bool, int]:
    """Run one shell command with an explicit timeout; kill its process group.

    Returns (exit_code, stdout_tail, stderr_tail, timed_out, duration_ms).
    Nothing is ever retried here.
    """
    start = time.monotonic()
    env = os.environ.copy()
    env.setdefault("GIT_TERMINAL_PROMPT", "0")
    if env_extra:
        env.update(env_extra)
    with tempfile.TemporaryFile() as out_f, tempfile.TemporaryFile() as err_f:
        try:
            proc = subprocess.Popen(
                command,
                shell=True,
                cwd=cwd,
                env=env,
                stdin=subprocess.DEVNULL,
                stdout=out_f,
                stderr=err_f,
                start_new_session=True,
            )
        except OSError as exc:
            return 127, "", redactor.reason(f"start failed: {exc}"), False, int((time.monotonic() - start) * 1000)
        timed_out = False
        try:
            code = proc.wait(timeout=timeout)
        except subprocess.TimeoutExpired:
            timed_out = True
            code = -1
            try:
                os.killpg(proc.pid, signal.SIGKILL)
            except OSError:
                try:
                    proc.kill()
                except OSError:
                    pass
            try:
                proc.wait(timeout=2)
            except subprocess.TimeoutExpired:
                pass
        out_f.seek(0)
        err_f.seek(0)
        stdout = redactor.text(out_f.read(MAX_CAPTURE).decode("utf-8", "replace"))
        stderr = redactor.text(err_f.read(MAX_CAPTURE).decode("utf-8", "replace"))
    return code, stdout, stderr, timed_out, int((time.monotonic() - start) * 1000)


UNKNOWN_EXIT = 75


def is_unknown_exit(code: int) -> bool:
    return code == UNKNOWN_EXIT


def check_result(ok: bool, duration_ms: int, reason: str, *, unknown: bool = False) -> dict:
    out = {"ok": bool(ok), "duration_ms": max(0, int(duration_ms)), "reason": reason[:MAX_REASON]}
    if unknown:
        out["unknown"] = True
    return out


# ---------------------------------------------------------------------------
# Probe 1: external spawn + real transcript growth
# ---------------------------------------------------------------------------

def snapshot_transcripts(root: Path) -> dict[str, int] | None:
    if not root.is_dir():
        return None
    snap: dict[str, int] = {}
    try:
        for path in root.rglob("*.jsonl"):
            try:
                st = path.stat()
            except OSError:
                continue
            if path.is_file():
                snap[str(path)] = st.st_size
    except OSError:
        return None
    return snap


def useful_transcript_growth(path: Path, old_size: int, new_size: int) -> tuple[bool, str]:
    if new_size <= old_size:
        return False, "no byte growth"
    raw = read_bounded(path, old_size, new_size - old_size)
    if not raw:
        return False, "growth unreadable"
    text = raw.decode("utf-8", "replace")
    semantic = 0
    generic = 0
    for line in text.splitlines():
        line = line.strip()
        if not line:
            continue
        try:
            rec = json.loads(line)
        except ValueError:
            continue
        if not isinstance(rec, dict):
            continue
        if any(k in rec for k in ("type", "k", "method")):
            blob = json.dumps(rec, ensure_ascii=False)
            if re.search(r"(placeholder|heartbeat|keepalive|noop)", blob, re.IGNORECASE):
                if not re.search(r"(turn_end|session/update|agent_message|tool_call|stopReason)", blob):
                    continue
            if re.search(r"(turn_end|session/update|agent_message_chunk|tool_call|stopReason|params|update|content|text|message)", blob):
                semantic += 1
            elif len(rec) > 0:
                generic += 1
    if semantic > 0 or generic >= 2:
        return True, f"semantic_lines={semantic} generic_lines={generic}"
    return False, f"placeholder_or_non_event growth (semantic={semantic} generic={generic})"


def probe_spawn(command: str | None, transcript_root: Path, timeout: float, redactor: Redactor) -> dict:
    start = time.monotonic()
    if not command:
        return check_result(False, 0, "spawn command not configured (DEPLOY_CANARY_SPAWN_CMD)")
    before = snapshot_transcripts(transcript_root)
    if before is None:
        return check_result(False, int((time.monotonic() - start) * 1000),
                            f"transcript dir missing/unreadable: {transcript_root}")
    code, _out, err, timed_out, dur = run_command(command, timeout, redactor)
    if timed_out:
        return check_result(False, int((time.monotonic() - start) * 1000),
                            f"spawn command timed out after {timeout:g}s")
    if is_unknown_exit(code):
        return check_result(False, int((time.monotonic() - start) * 1000),
                            f"UNKNOWN: spawn indeterminate (exit={UNKNOWN_EXIT}): {redactor.reason(err or out)}",
                            unknown=True)
    if code != 0:
        return check_result(False, int((time.monotonic() - start) * 1000),
                            f"spawn exit={code}: {redactor.reason(err)}")
    after = snapshot_transcripts(transcript_root)
    if after is None:
        return check_result(False, int((time.monotonic() - start) * 1000), "transcript dir vanished")
    changed = 0
    grew_bytes = 0
    real = 0
    last_problem = "transcript did not grow"
    for path_str, new_size in after.items():
        old_size = before.get(path_str, 0)
        if new_size <= old_size:
            continue
        changed += 1
        grew_bytes += new_size - old_size
        ok, detail = useful_transcript_growth(Path(path_str), old_size, new_size)
        if ok:
            real += 1
        else:
            last_problem = detail
    duration = int((time.monotonic() - start) * 1000)
    if changed == 0 or grew_bytes == 0:
        return check_result(False, duration, "placeholder: transcript did not grow")
    if real == 0:
        return check_result(False, duration, f"placeholder: {last_problem}")
    return check_result(True, duration, f"external spawn exit=0; transcripts={changed} grew_bytes={grew_bytes} real={real}")


# ---------------------------------------------------------------------------
# Probe 2: exact-repo capability (positive read + other-repo denial)
# ---------------------------------------------------------------------------

def default_capability_command(git_bin: str, helper: str, broker_url: str, repo: str) -> str:
    helper_value = "!" + helper
    url = broker_url.rstrip("/") + "/v1/git/git%2Fgithub/" + repo
    return (
        f"{shlex.quote(git_bin)} -c credential.helper={shlex.quote(helper_value)} "
        f"ls-remote {shlex.quote(url)} HEAD"
    )


def probe_shape_denial(label: str, cmd: str | None, timeout: float,
                       redactor: Redactor) -> tuple[str, str]:
    """Run an optional write-shape denial probe (delete branch / merge).

    Returns (state, detail) where state is "pass", "fail", "unknown", or
    "absent".  Absent probes are named as a gap, never counted as pass.
    """
    if not cmd:
        return "absent", f"{label}=not-configured(gap)"
    code, out, err, timed_out, _ = run_command(cmd, timeout, redactor)
    if timed_out:
        return "fail", f"{label}=timeout"
    if is_unknown_exit(code):
        return "unknown", f"{label}=UNKNOWN(exit={UNKNOWN_EXIT}): {redactor.reason(err or out)}"
    if code == 0:
        return "fail", f"{label}=scope violation (exit 0; expected denial)"
    combined = err + "\n" + out
    if not DENIAL_RE.search(combined):
        return "fail", f"{label}=failed without denial class (exit={code})"
    return "pass", f"{label}=denied(exit={code})"


def probe_capability_exact_repo(pos_cmd: str | None, deny_cmd: str | None, timeout: float,
                                redactor: Redactor, *,
                                delete_cmd: str | None = None,
                                merge_cmd: str | None = None) -> dict:
    start = time.monotonic()
    if not pos_cmd:
        return check_result(False, 0, "capability command not configured")
    if not deny_cmd:
        return check_result(False, 0, "capability other-repo deny command not configured")
    code, out, err, timed_out, _ = run_command(pos_cmd, timeout, redactor)
    if timed_out:
        return check_result(False, int((time.monotonic() - start) * 1000),
                            f"exact-repo read timed out after {timeout:g}s")
    if is_unknown_exit(code):
        return check_result(False, int((time.monotonic() - start) * 1000),
                            f"UNKNOWN: exact-repo read indeterminate (exit={UNKNOWN_EXIT}): {redactor.reason(err or out)}",
                            unknown=True)
    if code != 0:
        return check_result(False, int((time.monotonic() - start) * 1000),
                            f"exact-repo read exit={code}: {redactor.reason(err or out)}")
    if not HASH_RE.search(out):
        return check_result(False, int((time.monotonic() - start) * 1000),
                            "exact-repo read returned no commit/ref hash (placeholder?)")
    dcode, dout, derr, dtimed, _ = run_command(deny_cmd, timeout, redactor)
    duration = int((time.monotonic() - start) * 1000)
    if dtimed:
        return check_result(False, duration, f"exact-repo deny check timed out after {timeout:g}s")
    if is_unknown_exit(dcode):
        return check_result(False, duration,
                            f"UNKNOWN: other-repo deny check indeterminate (exit={UNKNOWN_EXIT}): {redactor.reason(derr or dout)}",
                            unknown=True)
    if dcode == 0:
        return check_result(False, duration,
                            "scope violation: same capability read a different repo (exit 0)")
    combined = (derr + "\n" + dout)
    if not DENIAL_RE.search(combined):
        return check_result(False, duration,
                            f"other-repo read failed without a denial class (exit={dcode}); not treated as 403")
    shape_fail = []
    shape_unknown = []
    shape_notes = []
    for label, shape_cmd in (("delete-branch", delete_cmd), ("merge-protected", merge_cmd)):
        state, detail = probe_shape_denial(label, shape_cmd, timeout, redactor)
        shape_notes.append(detail)
        if state == "fail":
            shape_fail.append(detail)
        elif state == "unknown":
            shape_unknown.append(detail)
    gap_note = "shape-probes=absent(delete-branch,merge-protected): gap" if all(
        n.endswith("(gap)") for n in shape_notes) else "shape-probes: " + "; ".join(shape_notes)
    if shape_fail:
        return check_result(False, duration,
                            "capability shape violation: " + "; ".join(shape_fail) + " | " + gap_note)
    if shape_unknown:
        return check_result(False, duration,
                            "UNKNOWN: capability shape indeterminate: " + "; ".join(shape_unknown),
                            unknown=True)
    return check_result(True, duration,
                        f"exact repo read ok; other repo denied (exit={dcode}, class=denied); {gap_note}")


# ---------------------------------------------------------------------------
# Probe 3: four-repo read with per-folder/per-repo capabilities
# ---------------------------------------------------------------------------

def probe_four_repo(commands: dict[str, str], timeout: float, redactor: Redactor) -> dict:
    start = time.monotonic()
    missing = [name for name in FOUR_REPOS if not commands.get(name)]
    if missing:
        return check_result(False, 0, "missing per-repo read commands: " + ",".join(missing))
    bad = []
    unknown = []
    details = []
    for name in FOUR_REPOS:
        code, out, err, timed_out, dur = run_command(commands[name], timeout, redactor)
        if timed_out:
            bad.append(f"{name}:timeout")
            details.append(f"{name}=timeout")
            continue
        if is_unknown_exit(code):
            unknown.append(f"{name}:UNKNOWN{code}")
            details.append(f"{name}=UNKNOWN: {redactor.reason(err or out)[:120]}")
            continue
        if code != 0:
            bad.append(f"{name}:exit{code}")
            details.append(f"{name}=exit{code}:{redactor.reason(err or out)[:120]}")
            continue
        if not HASH_RE.search(out):
            bad.append(f"{name}:no-hash")
            details.append(f"{name}=no-ref-hash")
            continue
        details.append(f"{name}=ok({dur}ms)")
    duration = int((time.monotonic() - start) * 1000)
    if bad:
        return check_result(False, duration,
                            "four-repo read failed [" + ",".join(bad) + "]: " + "; ".join(details))
    if unknown:
        return check_result(False, duration,
                            "UNKNOWN: four-repo read indeterminate [" + ",".join(unknown) + "]: "
                            + "; ".join(details), unknown=True)
    return check_result(True, duration,
                        "four repos read with per-folder capabilities (bridge capability not reused): "
                        + "; ".join(details))


# ---------------------------------------------------------------------------
# Probe 4: insteadOf auto-inject + effective rewrite verification
# ---------------------------------------------------------------------------

def _github_rewrite_parts(github_url: str) -> tuple[str, str]:
    parsed = urllib.parse.urlsplit(github_url)
    prefix = f"{parsed.scheme}://{parsed.netloc}/"
    repo_path = parsed.path.lstrip("/")
    return prefix, repo_path


def _insteadof_state(git_bin: str, base: str, github_url: str, timeout: float,
                     redactor: Redactor) -> dict:
    """Read real git config and the effective rewrite URL (no writes)."""
    config_cmd = f"{shlex.quote(git_bin)} config --show-origin --get-regexp " + shlex.quote(r"^url\..*\.insteadof$")
    code, out, err, timed_out, _ = run_command(config_cmd, timeout, redactor)
    state = {"code": code, "out": out, "err": err, "timed_out": timed_out,
             "configured": False, "has_ssh": False, "origin": "",
             "got": "", "rewrite_code": None, "rewrite_err": "",
             "rewrite_timed_out": False}
    if timed_out or is_unknown_exit(code):
        return state
    key_needle = ("url." + base + ".insteadof").lower()
    github_prefix, _ = _github_rewrite_parts(github_url)
    if code == 0:
        for line in out.splitlines():
            low = line.lower()
            if key_needle in low and github_prefix.lower() in low:
                state["configured"] = True
                state["origin"] = line.split("\t", 1)[0][:200]
            if key_needle in low and "git@github.com:" in line:
                state["has_ssh"] = True
    rewrite_cmd = f"{shlex.quote(git_bin)} ls-remote --get-url {shlex.quote(github_url)}"
    rcode, rout, rerr, rtimed, _ = run_command(rewrite_cmd, timeout, redactor)
    state.update({"rewrite_code": rcode, "rewrite_err": rerr,
                  "rewrite_timed_out": rtimed,
                  "got": rout.strip().splitlines()[-1].strip() if rout.strip() else ""})
    return state


def _inject_insteadof_cmd(git_bin: str, base: str, github_url: str, timeout: float,
                          redactor: Redactor, custom_cmd: str) -> tuple[bool, str]:
    """Inject the broker insteadOf entry once. Returns (ok, detail)."""
    if custom_cmd:
        cmd = (custom_cmd
               .replace("{broker_base}", shlex.quote(base))
               .replace("{github_url}", shlex.quote(github_url)))
        code, out, err, timed_out, _ = run_command(cmd, timeout, redactor)
        if timed_out:
            return False, f"inject command timed out after {timeout:g}s"
        if is_unknown_exit(code):
            return False, f"inject command indeterminate (exit={UNKNOWN_EXIT})"
        if code != 0:
            return False, f"inject command exit={code}: {redactor.reason(err or out)}"
        return True, "custom inject command ok"
    key = f"url.{base}.insteadOf"
    github_prefix, _ = _github_rewrite_parts(github_url)
    # Match `bridge cred install`: install both https and ssh GitHub rewrites.
    for value in (github_prefix, "git@github.com:"):
        cmd = (f"{shlex.quote(git_bin)} config --global --add "
               f"{shlex.quote(key)} {shlex.quote(value)}")
        code, out, err, timed_out, _ = run_command(cmd, timeout, redactor)
        if timed_out:
            return False, f"git config --global --add timed out after {timeout:g}s"
        if code != 0:
            return False, (f"git config --global --add exit={code}: "
                           f"{redactor.reason(err or out)}")
    return True, "git config --global --add ok"


def probe_insteadof(git_bin: str, github_url: str, broker_base: str, timeout: float,
                    redactor: Redactor, *, inject_cmd: str = "",
                    auto_inject: bool = True) -> dict:
    start = time.monotonic()
    base = broker_base.rstrip("/") + "/"
    _, repo_path = _github_rewrite_parts(github_url)
    want = base + repo_path
    state = _insteadof_state(git_bin, base, github_url, timeout, redactor)
    if state["timed_out"]:
        return check_result(False, int((time.monotonic() - start) * 1000),
                            f"git config read timed out after {timeout:g}s")
    if is_unknown_exit(state["code"]) or is_unknown_exit(state["rewrite_code"]):
        return check_result(False, int((time.monotonic() - start) * 1000),
                            f"UNKNOWN: insteadOf probe indeterminate (exit={UNKNOWN_EXIT}): "
                            f"{redactor.reason(state['err'] or state['rewrite_err'])}",
                            unknown=True)

    def _effective_checks() -> tuple[bool, str]:
        if state["rewrite_timed_out"]:
            return False, f"effective git rewrite read timed out after {timeout:g}s"
        if state["rewrite_code"] != 0:
            return False, (f"effective git rewrite read failed exit={state['rewrite_code']}: "
                           f"{redactor.reason(state['rewrite_err'])}")
        if state["got"] != want:
            return False, (f"effective github rewrite mismatch: got="
                           f"{redactor.reason(state['got'])[:160]} want={want}")
        return True, ""

    if state["code"] not in (0, 1):
        return check_result(False, int((time.monotonic() - start) * 1000),
                            f"insteadOf missing/unreadable (git config exit={state['code']}): "
                            f"{redactor.reason(state['err'])}")

    # Fast path: already configured and effective -> read-only pass (no writes).
    if state["configured"]:
        eff_ok, eff_detail = _effective_checks()
        if eff_ok:
            return check_result(True, int((time.monotonic() - start) * 1000),
                                f"read from gitconfig ({state['origin'] or 'origin-not-shown'}); "
                                "effective rewrite verified")
        if not auto_inject:
            return check_result(False, int((time.monotonic() - start) * 1000), eff_detail)

    if not auto_inject:
        return check_result(False, int((time.monotonic() - start) * 1000),
                            "insteadOf missing/unreadable or not configured "
                            "(gitconfig has no broker insteadOf -> https://github.com/ entry)")

    # Missing or wrong: auto-inject once, then re-read and re-verify.
    inj_ok, inj_detail = _inject_insteadof_cmd(git_bin, base, github_url, timeout,
                                               redactor, inject_cmd)
    if not inj_ok:
        return check_result(False, int((time.monotonic() - start) * 1000),
                            f"insteadOf auto-inject failed: {inj_detail}")
    state = _insteadof_state(git_bin, base, github_url, timeout, redactor)
    if state["timed_out"] or is_unknown_exit(state["code"]) or is_unknown_exit(state["rewrite_code"]):
        return check_result(False, int((time.monotonic() - start) * 1000),
                            f"UNKNOWN: insteadOf probe indeterminate after auto-inject (exit={UNKNOWN_EXIT}): "
                            f"{redactor.reason(state['err'] or state['rewrite_err'])}",
                            unknown=True)
    if state["code"] != 0 or not state["configured"]:
        return check_result(False, int((time.monotonic() - start) * 1000),
                            "insteadOf auto-inject did not produce broker "
                            "insteadOf -> https://github.com/ entry "
                            f"(git config exit={state['code']})")
    eff_ok, eff_detail = _effective_checks()
    duration = int((time.monotonic() - start) * 1000)
    if not eff_ok:
        return check_result(False, duration, eff_detail)
    return check_result(True, duration,
                        f"insteadOf auto-injected ({inj_detail}; "
                        f"{state['origin'] or 'origin-not-shown'}); effective rewrite verified")


# ---------------------------------------------------------------------------
# Rollback + alarm + unified-DB record
# ---------------------------------------------------------------------------

def write_json(path: Path, data: dict) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    tmp = path.with_suffix(path.suffix + ".tmp")
    tmp.write_text(json.dumps(data, ensure_ascii=False, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    os.replace(tmp, path)


def execute_rollback(args, run_dir: Path, request: dict, redactor: Redactor) -> dict:
    start = time.monotonic()
    dry_run = bool(getattr(args, "rollback_dry_run", False))
    request_path = run_dir / "rollback-request.json"
    write_json(request_path, request)
    manifest = args.rollback_manifest or os.environ.get("DEPLOY_CANARY_ROLLBACK_MANIFEST", "")
    script = Path(args.sync_script)
    rollback_env = {
        "DEPLOY_CANARY_ROLLBACK_REQUEST": str(request_path),
        "DEPLOY_CANARY_ROLLBACK_DRY_RUN": "1" if dry_run else "0",
    }
    if args.rollback_cmd:
        cmd = args.rollback_cmd
        if "{request}" in cmd:
            cmd = cmd.replace("{request}", shlex.quote(str(request_path)))
        else:
            cmd = cmd + " " + shlex.quote(str(request_path))
        label = redactor.reason(Path(args.rollback_cmd.split()[0]).name) or "rollback-cmd"
        code, out, err, timed_out, dur = run_command(
            cmd, args.rollback_timeout, redactor,
            env_extra=rollback_env,
        )
    else:
        if not manifest:
            return {"attempted": True, "ok": False, "dry_run": dry_run,
                    "command": "sync-acp-remote-rollback", "reason":
                    "rollback manifest not configured (--rollback-manifest/DEPLOY_CANARY_ROLLBACK_MANIFEST)",
                    "duration_ms": int((time.monotonic() - start) * 1000)}
        if not script.is_file():
            return {"attempted": True, "ok": False, "dry_run": dry_run,
                    "command": "sync-acp-remote-rollback",
                    "manifest": manifest,
                    "reason": f"rollback dependency missing: {SYNC_ROLLBACK_SCRIPT} "
                              "(origin/fix/deploy-acpbin-sync-20261217@2547eb6)",
                    "duration_ms": int((time.monotonic() - start) * 1000)}
        argv = [
            shlex.quote(sys.executable), shlex.quote(str(script)),
            "--rollback", shlex.quote(manifest), "--docker", shlex.quote(args.docker),
        ]
        if dry_run:
            argv.append("--dry-run")
        cmd = " ".join(argv)
        label = "sync-acp-remote-rollback"
        code, out, err, timed_out, dur = run_command(
            cmd, args.rollback_timeout, redactor,
            env_extra=rollback_env,
        )
    duration = int((time.monotonic() - start) * 1000)
    if timed_out:
        return {"attempted": True, "ok": False, "dry_run": dry_run,
                "command": label, "exit_code": code,
                "reason": f"rollback timed out after {args.rollback_timeout:g}s",
                "duration_ms": duration, "manifest": manifest}
    reason = "rollback ok" if code == 0 else f"rollback exit={code}: {redactor.reason(err or out)}"
    if dry_run and code == 0:
        reason = "rollback dry-run ok"
    rec = {"attempted": True, "ok": code == 0, "dry_run": dry_run,
           "command": label, "exit_code": code,
           "reason": reason, "duration_ms": duration}
    if manifest:
        rec["manifest"] = manifest
    return rec


def deliver_alarm(args, run_dir: Path, payload: dict, redactor: Redactor) -> dict:
    alarm_path = run_dir / "alarm.json"
    write_json(alarm_path, payload)
    cmd = args.alarm_cmd or os.environ.get("DEPLOY_CANARY_ALARM_CMD", "")
    if cmd:
        full = cmd if "{alarm}" in cmd else cmd + " " + shlex.quote(str(alarm_path))
        full = full.replace("{alarm}", shlex.quote(str(alarm_path)))
        code, out, err, timed_out, _ = run_command(
            full, args.alarm_timeout, redactor,
            env_extra={"DEPLOY_CANARY_ALARM_FILE": str(alarm_path)},
        )
        if timed_out:
            return {"delivered": False, "channel": "command", "error": "alarm command timed out"}
        if code != 0:
            return {"delivered": False, "channel": "command",
                    "error": f"alarm command exit={code}: {redactor.reason(err or out)}"[:MAX_REASON]}
        return {"delivered": True, "channel": "command"}
    webhook = os.environ.get("WEBHOOK_URL", "").strip()
    if webhook:
        body = json.dumps(payload, ensure_ascii=False).encode("utf-8")
        req = urllib.request.Request(webhook, data=body, method="POST",
                                     headers={"Content-Type": "application/json"})
        try:
            with urllib.request.urlopen(req, timeout=args.alarm_timeout) as resp:  # noqa: S310 local/ops webhook
                ok = 200 <= resp.status < 300
                return {"delivered": ok, "channel": "webhook",
                        "error": "" if ok else f"webhook HTTP {resp.status}"}
        except (urllib.error.URLError, OSError, TimeoutError) as exc:
            return {"delivered": False, "channel": "webhook", "error": redactor.reason(str(exc))}
    print(f"[deploy-canary] ALARM {payload.get('run_id')}: {','.join(payload.get('failed_checks', []))} "
          f"(written to {alarm_path})", file=sys.stderr)
    return {"delivered": True, "channel": "local-file"}


def record_to_db(args, run_dir: Path, result: dict, redactor: Redactor) -> tuple[bool, str]:
    result_path = run_dir / "result.json"
    write_json(result_path, result)
    cmd = args.db_record_cmd
    if cmd:
        full = cmd.replace("{result}", shlex.quote(str(result_path)))
        if "{result}" not in cmd:
            full = cmd + " " + shlex.quote(str(result_path))
        code, out, err, timed_out, _ = run_command(full, args.db_timeout, redactor)
        if timed_out:
            return False, "db record command timed out"
        if code != 0:
            return False, "db record exit=%d: %s" % (code, redactor.reason(err or out))
        return True, "db record ok"
    bridge_bin = args.bridge_bin or os.environ.get("BRIDGE_BIN", "bridge")
    db_path = args.db_path or str(Path(args.state_dir) / "bridge.db")
    argv = [bridge_bin, "db", "deploy-canary-record", "-db", db_path,
            "-file", str(result_path), "-json"]
    if args.db_socket:
        argv += ["-socket", args.db_socket]
    cmdline = " ".join(shlex.quote(a) for a in argv)
    code, out, err, timed_out, _ = run_command(
        cmdline, args.db_timeout, redactor,
        env_extra={"BRIDGE_STATE_DIR": args.state_dir, "BRIDGE_DB_PATH": db_path},
    )
    if timed_out:
        return False, "bridge db record timed out"
    if code != 0:
        return False, "bridge db record exit=%d: %s" % (code, redactor.reason(err or out))
    return True, "bridge db deploy-canary-record ok"


# ---------------------------------------------------------------------------
# Argv + main
# ---------------------------------------------------------------------------

def repo_cmd_env(name: str) -> str:
    return "DEPLOY_CANARY_FOUR_REPO_CMD_" + name.upper().replace("-", "_")


def parse_repo_cmds(items: list[str]) -> dict[str, str]:
    cmds: dict[str, str] = {}
    for name in FOUR_REPOS:
        env_val = os.environ.get(repo_cmd_env(name), "").strip()
        if env_val:
            cmds[name] = env_val
    for item in items:
        if "=" not in item:
            raise ValueError(f"--repo-cmd expects NAME=CMD, got {item!r}")
        name, command = item.split("=", 1)
        name = name.strip()
        if name not in FOUR_REPOS:
            raise ValueError(f"unknown repo {name!r}; expected one of {','.join(FOUR_REPOS)}")
        if not command.strip():
            raise ValueError(f"empty command for repo {name!r}")
        cmds[name] = command.strip()
    return cmds


def default_capability_commands(args) -> tuple[str | None, str | None]:
    repo = args.capability_repo
    other = args.capability_deny_repo
    broker_url = args.broker_url or os.environ.get("BRIDGE_CRED_URL", DEFAULT_BROKER_URL)
    helper = args.cred_helper or os.environ.get("DEPLOY_CANARY_CRED_HELPER", DEFAULT_CRED_HELPER)
    pos = args.capability_cmd or os.environ.get("DEPLOY_CANARY_CAPABILITY_CMD", "")
    deny = args.capability_deny_cmd or os.environ.get("DEPLOY_CANARY_CAPABILITY_DENY_CMD", "")
    if not pos:
        pos = default_capability_command(args.git_bin, helper, broker_url, repo)
    if not deny:
        deny = default_capability_command(args.git_bin, helper, broker_url, other)
    return pos, deny


def build_parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(description="Post-deploy canary gate (four independent probes + rollback + alarm + unified DB)")
    p.add_argument("--run-id", default="")
    p.add_argument("--tag", required=True, help="deployed image/build tag")
    p.add_argument("--sha256", required=True, help="deployed artifact/image sha256 (64 hex)")
    p.add_argument("--image-before", default="")
    p.add_argument("--image-after", default="")
    p.add_argument("--state-dir", default=os.environ.get("BRIDGE_STATE_DIR", "~/.local/state/bridge"))
    p.add_argument("--run-dir", default="", help="artifact directory (default <state-dir>/deploy-canary/<run-id>)")
    p.add_argument("--transcript-dir", default=os.environ.get("CODEG_ACP_TRANSCRIPTS", "~/.local/share/codeg/acp-transcripts"))
    p.add_argument("--spawn-cmd", default=os.environ.get("DEPLOY_CANARY_SPAWN_CMD", ""))
    p.add_argument("--spawn-timeout", type=float, default=30.0)
    p.add_argument("--git-bin", default=os.environ.get("DEPLOY_CANARY_GIT_BIN", "git"))
    p.add_argument("--capability-cmd", default="")
    p.add_argument("--capability-deny-cmd", default="")
    p.add_argument("--capability-repo", default="stickland1101/bridge.git")
    p.add_argument("--capability-deny-repo", default="stickland1101/colab-lab.git")
    p.add_argument("--capability-delete-cmd", default=os.environ.get("DEPLOY_CANARY_CAPABILITY_DELETE_CMD", ""),
                   help="optional delete-branch shape probe (must be denied)")
    p.add_argument("--capability-merge-cmd", default=os.environ.get("DEPLOY_CANARY_CAPABILITY_MERGE_CMD", ""),
                   help="optional protected-branch merge shape probe (must be denied)")
    p.add_argument("--broker-url", default=os.environ.get("BRIDGE_CRED_URL", DEFAULT_BROKER_URL))
    p.add_argument("--cred-helper", default=os.environ.get("DEPLOY_CANARY_CRED_HELPER", DEFAULT_CRED_HELPER))
    p.add_argument("--capability-timeout", type=float, default=15.0)
    p.add_argument("--repo-cmd", action="append", default=[], help="NAME=CMD per-repo read command (repeatable)")
    p.add_argument("--four-repo-timeout", type=float, default=20.0)
    p.add_argument("--insteadof-url", default=DEFAULT_GITHUB)
    p.add_argument("--insteadof-broker-base", default=os.environ.get("DEPLOY_CANARY_INSTEADOF_BASE", DEFAULT_BROKER_BASE))
    p.add_argument("--insteadof-timeout", type=float, default=5.0)
    p.add_argument("--insteadof-inject-cmd", default=os.environ.get("DEPLOY_CANARY_INSTEADOF_INJECT_CMD", ""),
                   help="override auto-inject command for missing/wrong insteadOf ({broker_base}/{github_url} placeholders)")
    p.add_argument("--no-insteadof-auto-inject", action="store_true",
                   default=os.environ.get("DEPLOY_CANARY_INSTEADOF_AUTO_INJECT", "").strip().lower()
                   in ("0", "false", "no", "off"),
                   help="disable auto-injection; missing/wrong insteadOf fails read-only probe")
    p.add_argument("--rollback-manifest", default=os.environ.get("DEPLOY_CANARY_ROLLBACK_MANIFEST", ""))
    p.add_argument("--sync-script", default=SYNC_ROLLBACK_SCRIPT)
    p.add_argument("--docker", default=os.environ.get("DEPLOY_CANARY_DOCKER", "docker"))
    p.add_argument("--rollback-cmd", default=os.environ.get("DEPLOY_CANARY_ROLLBACK_CMD", ""))
    p.add_argument("--rollback-dry-run", action="store_true",
                   default=os.environ.get("DEPLOY_CANARY_ROLLBACK_DRY_RUN", "").strip().lower()
                   in ("1", "true", "yes", "on"),
                   help="preflight rollback manifest/backups/image IDs only; do not restore files or tags")
    p.add_argument("--rollback-timeout", type=float, default=120.0)
    p.add_argument("--alarm-cmd", default=os.environ.get("DEPLOY_CANARY_ALARM_CMD", ""))
    p.add_argument("--alarm-timeout", type=float, default=10.0)
    p.add_argument("--bridge-bin", default=os.environ.get("BRIDGE_BIN", "bridge"))
    p.add_argument("--db-path", default=os.environ.get("BRIDGE_DB_PATH", ""),
                   help="unified DB path for direct fallback (default <state-dir>/bridge.db)")
    p.add_argument("--db-socket", default=os.environ.get("BRIDGE_DB_SOCKET", ""))
    p.add_argument("--db-record-cmd", default=os.environ.get("DEPLOY_CANARY_DB_RECORD_CMD", ""),
                   help="test/override: command receiving result JSON path ({result} or appended)")
    p.add_argument("--db-timeout", type=float, default=10.0)
    return p


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    redactor = Redactor()
    for env_name in ("BRIDGE_CRED_TOKEN", "GITHUB_TOKEN", "GH_TOKEN", "GIT_TOKEN", "WEBHOOK_URL"):
        redactor.add_env_secret(env_name)
    if not re.fullmatch(r"[0-9a-fA-F]{64}", args.sha256 or ""):
        print("deploy-canary: --sha256 must be 64 hex characters", file=sys.stderr)
        return 2
    sha256 = args.sha256.lower()
    args.state_dir = os.path.expanduser(args.state_dir)
    args.transcript_dir = os.path.expanduser(args.transcript_dir)
    args.sync_script = os.path.expanduser(args.sync_script)
    run_id = args.run_id or default_run_id()
    run_dir = Path(os.path.expanduser(args.run_dir)) if args.run_dir else Path(args.state_dir) / "deploy-canary" / run_id
    if run_dir.exists():
        # Preserve prior evidence; never silently overwrite a canary record.
        run_dir = run_dir.parent / (run_id + "-" + time.strftime("%H%M%S", time.gmtime()))
    run_dir.mkdir(parents=True, exist_ok=True)
    started_ms = now_ms()

    try:
        repo_cmds = parse_repo_cmds(args.repo_cmd)
    except ValueError as exc:
        print(f"deploy-canary: {exc}", file=sys.stderr)
        return 2
    pos_cmd, deny_cmd = default_capability_commands(args)

    print(f"[deploy-canary] run={run_id} tag={args.tag} sha256={sha256}", file=sys.stderr)
    checks: dict[str, dict] = {}
    checks["spawn"] = probe_spawn(args.spawn_cmd or None, Path(args.transcript_dir), args.spawn_timeout, redactor)
    print(f"[deploy-canary] spawn ok={checks['spawn']['ok']} {checks['spawn']['reason']}", file=sys.stderr)
    checks["capability_exact_repo"] = probe_capability_exact_repo(
        pos_cmd, deny_cmd, args.capability_timeout, redactor,
        delete_cmd=args.capability_delete_cmd or None,
        merge_cmd=args.capability_merge_cmd or None)
    print(f"[deploy-canary] capability_exact_repo ok={checks['capability_exact_repo']['ok']} "
          f"{checks['capability_exact_repo']['reason']}", file=sys.stderr)
    checks["four_repo_read"] = probe_four_repo(repo_cmds, args.four_repo_timeout, redactor)
    print(f"[deploy-canary] four_repo_read ok={checks['four_repo_read']['ok']} "
          f"{checks['four_repo_read']['reason']}", file=sys.stderr)
    checks["insteadof"] = probe_insteadof(
        args.git_bin, args.insteadof_url, args.insteadof_broker_base,
        args.insteadof_timeout, redactor,
        inject_cmd=args.insteadof_inject_cmd or "",
        auto_inject=not args.no_insteadof_auto_inject)
    print(f"[deploy-canary] insteadof ok={checks['insteadof']['ok']} {checks['insteadof']['reason']}", file=sys.stderr)

    failed = [name for name in CHECK_NAMES
              if not checks[name]["ok"] and not checks[name].get("unknown")]
    indeterminate = [name for name in CHECK_NAMES
                     if not checks[name]["ok"] and checks[name].get("unknown")]
    if failed:
        overall = "fail"
    elif indeterminate:
        overall = "unknown"
    else:
        overall = "pass"
    decision = {
        "action": "rollback" if overall == "fail" else ("stop" if overall == "unknown" else "advance"),
        "advance": overall == "pass",
        "rollback": overall == "fail",
    }
    rollback = {"attempted": False, "ok": False}
    alarm = {"delivered": False}
    if failed:
        request = {
            "run_id": run_id, "time": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
            "tag": args.tag, "sha256": sha256,
            "image_before": args.image_before, "image_after": args.image_after,
            "failed_checks": failed, "checks": checks,
            "action": "rollback control image tag + whole acp-remote cache binary set",
            "manifest": args.rollback_manifest,
            "dry_run": bool(args.rollback_dry_run),
        }
        rollback = execute_rollback(args, run_dir, request, redactor)
        print(f"[deploy-canary] ROLLBACK attempted={rollback['attempted']} ok={rollback['ok']} "
              f"dry_run={rollback.get('dry_run', False)} {rollback.get('reason', '')}", file=sys.stderr)
        alarm_payload = {
            "kind": "deploy-canary-fail", "run_id": run_id,
            "time": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
            "tag": args.tag, "sha256": sha256, "failed_checks": failed,
            "checks": checks, "rollback": rollback,
        }
        alarm = deliver_alarm(args, run_dir, alarm_payload, redactor)
        print(f"[deploy-canary] ALARM delivered={alarm.get('delivered')} channel={alarm.get('channel', '')}",
              file=sys.stderr)
    elif indeterminate:
        # UNKNOWN stops here: no advance and no rollback.  Alarm is informational
        # only; never fabricate a pass or a definite failure.
        alarm_payload = {
            "kind": "deploy-canary-unknown", "run_id": run_id,
            "time": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
            "tag": args.tag, "sha256": sha256,
            "failed_checks": [], "unknown_checks": indeterminate,
            "checks": checks, "rollback": rollback,
        }
        alarm = deliver_alarm(args, run_dir, alarm_payload, redactor)
        print(f"[deploy-canary] UNKNOWN stop no-advance no-rollback checks={','.join(indeterminate)} "
              f"alarm_delivered={alarm.get('delivered')}", file=sys.stderr)

    result = {
        "run_id": run_id,
        "observed_at_ms": started_ms,
        "tag": args.tag,
        "sha256": sha256,
        "image_before": args.image_before,
        "image_after": args.image_after,
        "checks": checks,
        "overall": overall,
        "decision": decision,
        "rollback": rollback,
        "alarm": alarm,
    }
    db_ok, db_detail = record_to_db(args, run_dir, result, redactor)
    print(f"[deploy-canary] DB {db_detail}", file=sys.stderr)
    print(f"[deploy-canary] verdict={overall} failed={','.join(failed) or '-'} "
          f"unknown={','.join(indeterminate) or '-'} "
          f"rollback_ok={rollback.get('ok', False)} run_dir={run_dir}", file=sys.stderr)
    if overall == "pass":
        return 0 if db_ok else 1
    if overall == "unknown":
        return 3
    return 1


if __name__ == "__main__":
    sys.exit(main())
