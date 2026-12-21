#!/usr/bin/env python3
"""Minimal ACP (NDJSON JSON-RPC) client used by the pi-acp regression tests.

It spawns a pi-acp bundle (``node <bundle>``), performs `initialize` →
`session/new` → `session/prompt`, and records every `session/update` notification
with the wall-clock time at which `session/prompt` completed.

Only what the bundle actually needs is implemented: no filesystem, terminal or
permission support (server→client requests are answered with "method not found",
which the bundle tolerates for the tests' synthetic pi streams).
"""

from __future__ import annotations

import json
import os
import queue
import shutil
import subprocess
import threading
import time
from pathlib import Path

NODE = shutil.which("node")


class AcpRun:
    """Result of one ACP session/prompt round trip."""

    def __init__(self, elapsed_ms: float, stop_reason: str | None, raw: dict | None,
                 updates: list[dict], lines: list[dict], stderr: str):
        self.elapsed_ms = elapsed_ms
        self.stop_reason = stop_reason
        self.raw_response = raw
        self.updates = updates  # session/update payloads, in arrival order
        self.lines = lines  # every JSON-RPC message received
        self.stderr = stderr

    @property
    def timed_updates(self) -> list[tuple[float, dict]]:
        """Updates tagged with their arrival time relative to `session/prompt`."""
        return [(msg["_t_ms"], msg["update"]) for msg in self.lines
                if msg.get("_kind") == "update"]

    @property
    def texts(self) -> list[str]:
        out = []
        for upd in self.updates:
            content = upd.get("content")
            if isinstance(content, dict) and content.get("type") == "text":
                out.append(str(content.get("text") or ""))
        return out

    @property
    def transcript(self) -> str:
        return "\n".join(self.texts)

    def error_metas(self) -> list[dict]:
        out = []
        for upd in self.updates:
            pi_acp = (upd.get("_meta") or {}).get("piAcp") or {}
            if isinstance(pi_acp.get("error"), dict):
                out.append(pi_acp["error"])
        return out


class _LinePump:
    """Read the child's stdout on a thread and hand out newline-delimited messages.

    A plain `select()` on the pipe is unreliable here: Python buffers ahead, so a
    message can sit in the TextIOWrapper while the fd looks idle. A reader thread
    keeps blocking reads out of the caller's timing path.
    """

    def __init__(self, proc: subprocess.Popen):
        self.proc = proc
        self.lines: queue.Queue[str | None] = queue.Queue()
        self._thread = threading.Thread(target=self._pump, daemon=True)
        self._thread.start()

    def _pump(self) -> None:
        assert self.proc.stdout is not None
        for line in self.proc.stdout:
            self.lines.put(line)
        self.lines.put(None)

    def pop(self, timeout: float) -> str | None:
        try:
            return self.lines.get(timeout=max(timeout, 0.0))
        except queue.Empty:
            return ""


def _send(proc: subprocess.Popen, obj: dict) -> None:
    assert proc.stdin is not None
    proc.stdin.write(json.dumps(obj) + "\n")
    proc.stdin.flush()


def run_acp_prompt(bundle: Path | str, *, pi_command: str | Path, cwd: str | Path,
                   extra_env: dict | None = None,
                   prompt_text: str = "say hi",
                   hard_timeout_s: float = 60.0,
                   after_done_s: float = 1.0,
                   cancel_after_ms: float | None = None) -> AcpRun:
    """Run one prompt through `bundle` and return what the ACP client observed.

    When `cancel_after_ms` is set, a `session/cancel` notification is sent that
    many milliseconds after the prompt (used to exercise the error+cancel race).
    """
    if NODE is None:
        raise RuntimeError("node is required to drive the pi-acp bundle")
    env = {
        **os.environ,
        "PI_ACP_PI_COMMAND": str(pi_command),
        **(extra_env or {}),
    }
    proc = subprocess.Popen(
        [NODE, str(bundle)],
        stdin=subprocess.PIPE,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
        bufsize=1,
        cwd=str(cwd),
        env=env,
    )
    pump = _LinePump(proc)
    lines: list[dict] = []
    updates: list[dict] = []
    stop_reason = None
    raw_response = None
    elapsed_ms = None
    t_prompt = time.monotonic()
    deadline = t_prompt + hard_timeout_s

    def record(msg: dict) -> None:
        msg = dict(msg)
        msg["_t_ms"] = (time.monotonic() - t_prompt) * 1000.0
        lines.append(msg)
        if msg.get("method") == "session/update":
            msg["_kind"] = "update"
            updates.append((msg.get("params") or {}).get("update") or {})

    try:
        _send(proc, {"jsonrpc": "2.0", "id": 1, "method": "initialize",
                     "params": {"protocolVersion": 1, "clientCapabilities": {}}})
        _send(proc, {"jsonrpc": "2.0", "id": 2, "method": "session/new",
                     "params": {"cwd": str(cwd), "mcpServers": []}})
        session_id = None
        while time.monotonic() < deadline:
            line = pump.pop(deadline - time.monotonic())
            if line is None:
                break
            if not line.strip():
                continue
            try:
                msg = json.loads(line)
            except json.JSONDecodeError:
                continue
            if msg.get("id") == 2:
                record(msg)
                session_id = (msg.get("result") or {}).get("sessionId")
                break
        if not session_id:
            detail = ""
            try:
                if proc.stderr is not None:
                    detail = proc.stderr.read() or ""
            except Exception:
                pass
            raise AssertionError(
                f"session/new failed: {json.dumps(lines[-3:])[:800]} stderr={detail[:1500]}"
            )

        t_prompt = time.monotonic()
        deadline = t_prompt + hard_timeout_s
        _send(proc, {"jsonrpc": "2.0", "id": 3, "method": "session/prompt",
                     "params": {"sessionId": session_id,
                                "prompt": [{"type": "text", "text": prompt_text}]}})
        if cancel_after_ms is not None:
            def _cancel_later() -> None:
                time.sleep(max(cancel_after_ms, 0.0) / 1000.0)
                try:
                    _send(proc, {"jsonrpc": "2.0", "method": "session/cancel",
                                 "params": {"sessionId": session_id}})
                except Exception:
                    pass
            threading.Thread(target=_cancel_later, daemon=True).start()
        while time.monotonic() < deadline:
            line = pump.pop(deadline - time.monotonic())
            if line is None:
                break
            if not line.strip():
                continue
            try:
                msg = json.loads(line)
            except json.JSONDecodeError:
                continue
            if "method" in msg and msg.get("id") is not None:
                record(msg)
                _send(proc, {"jsonrpc": "2.0", "id": msg["id"],
                             "error": {"code": -32601, "message": "unsupported"}})
                continue
            record(msg)
            if msg.get("id") == 3:
                elapsed_ms = (time.monotonic() - t_prompt) * 1000.0
                stop_reason = (msg.get("result") or {}).get("stopReason")
                raw_response = msg
                break
        # Keep listening briefly: anything the bundle emits after completing the
        # prompt (e.g. a second turn_end) must show up in the transcript too.
        settle_until = time.monotonic() + after_done_s
        while time.monotonic() < settle_until and proc.poll() is None:
            line = pump.pop(settle_until - time.monotonic())
            if line is None or not line.strip():
                continue
            try:
                record(json.loads(line))
            except json.JSONDecodeError:
                continue
    finally:
        try:
            proc.kill()
        except Exception:
            pass
        stderr = ""
        try:
            if proc.stderr is not None:
                stderr = proc.stderr.read() or ""
        except Exception:
            pass
        for stream in (proc.stdin, proc.stdout, proc.stderr):
            try:
                stream.close()  # type: ignore[union-attr]
            except Exception:
                pass
    return AcpRun(elapsed_ms if elapsed_ms is not None else float("inf"),
                  stop_reason, raw_response, updates, lines, stderr)
