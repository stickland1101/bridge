#!/usr/bin/env python3
"""Acceptance for CHANNEL-PROBE-TICKER-DONE.

Fail-first checks, in order:
  1. row_growth   real binary writes channel_probe_ticks/results rows (12-24 total)
  2. decision_log persisted per-class decisions + a real transition event row
  3. keeper_read  real `bridge snapshot` consumes the latest tick read-only,
                  with no INET connect syscall (strace) and an unchanged DB hash
  4. shadow_exit  lifecycle row declares the 2026-12-24 shadow exit and validates

Uses only the local fake OpenAI-compatible upstream; never contacts a real model.
"""
from __future__ import annotations

import argparse
import hashlib
import json
import os
import pathlib
import shutil
import sqlite3
import subprocess
import sys
import tempfile
import time
import urllib.request

ROOT = pathlib.Path(__file__).resolve().parents[3]
MARKER = "CHANNEL-PROBE-TICKER-DONE"
REGISTRY_NAME = "channel-probe-ticker-db-shadow"
SHADOW_EXIT = "2026-12-24"


class CheckError(RuntimeError):
    pass


def require(cond, msg):
    if not cond:
        raise CheckError(msg)


def run(cmd, *, env=None, cwd=None):
    p = subprocess.run(cmd, cwd=cwd or ROOT, env=env, text=True,
                       stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    return p


def counts(db: pathlib.Path):
    if not db.exists():
        return {"ticks": 0, "results": 0}
    conn = sqlite3.connect(f"file:{db}?mode=ro", uri=True, timeout=5)
    try:
        return {
            "ticks": conn.execute("SELECT COUNT(*) FROM channel_probe_ticks").fetchone()[0],
            "results": conn.execute("SELECT COUNT(*) FROM channel_probe_results").fetchone()[0],
        }
    finally:
        conn.close()


def sha256(path: pathlib.Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as f:
        for chunk in iter(lambda: f.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest()


def ctl(port: int, key: str, mode: str):
    urllib.request.urlopen(
        f"http://127.0.0.1:{port}/__control?key={key}&mode={mode}", timeout=5
    ).read()


class Acceptance:
    def __init__(self, binary: pathlib.Path | None, keep: bool):
        self.binary = binary
        self.keep = keep
        self.tmp = pathlib.Path(tempfile.mkdtemp(prefix="cptdb-"))
        self.server: subprocess.Popen | None = None
        self.failures: list[str] = []
        self.skipped: list[str] = []
        self.db = self.tmp / "bridge.db"
        self.state = self.tmp / "state"
        self.inbox = self.tmp / "inbox"
        self.cfg = self.tmp / "config.json"
        self.env = os.environ.copy()
        for key in ("STABLE", "SUBQ", "TEMP"):
            self.env[f"SMOKE_{key}_KEY"] = f"accept-dummy-{key.lower()}-{os.getpid()}-{time.time_ns()}"

    def check(self, name, fn):
        print(f"=== {name}")
        try:
            detail = fn()
        except Exception as e:  # noqa: BLE001 - acceptance reports every failure
            self.failures.append(f"{name}: {e}")
            print(f"CHECK FAIL {name}: {e}")
            return False
        print(f"CHECK OK {name}: {detail}")
        return True

    def setup(self):
        self.state.mkdir(parents=True, exist_ok=True)
        self.inbox.mkdir(parents=True, exist_ok=True)
        port_file = self.tmp / "port"
        self.server = subprocess.Popen(
            [sys.executable, str(ROOT / "test/channel_health_fake_upstream.py"), str(port_file)]
        )
        for _ in range(200):
            if port_file.exists() and port_file.read_text().strip():
                break
            time.sleep(0.025)
        require(port_file.exists(), "fake upstream did not publish a port")
        self.port = int(port_file.read_text().strip())
        base = f"http://127.0.0.1:{self.port}"
        channels = [
            {"id": "STABLE_MODEL", "provider": "gptload", "base_url": f"{base}/stable",
             "model": "deepseek-v4.1-flash", "api_key_ref": "$SMOKE_STABLE_KEY", "paid": True},
            {"id": "subq", "provider": "subq", "base_url": f"{base}/subq",
             "model": "accept-subq-model", "api_key_ref": "$SMOKE_SUBQ_KEY"},
            {"id": "TEMP_MODEL", "provider": "temp", "base_url": f"{base}/temp",
             "model": "accept-temp-model", "api_key_ref": "$SMOKE_TEMP_KEY", "placeholder": True},
            {"id": "openrouter/free", "provider": "openrouter", "base_url": f"{base}/openrouter",
             "model": "openrouter/free", "api_key_ref": "$SMOKE_SUBQ_KEY"},
            {"id": "gemini-lite", "provider": "gemini-lite", "base_url": f"{base}/gemini",
             "model": "gemini-lite-model", "api_key_ref": "$SMOKE_SUBQ_KEY"},
            {"id": "hy", "provider": "hy", "base_url": f"{base}/hy",
             "model": "hy-model", "api_key_ref": "$SMOKE_SUBQ_KEY"},
            {"id": "claude", "provider": "claude", "base_url": f"{base}/claude",
             "model": "claude-model", "api_key_ref": "$SMOKE_SUBQ_KEY"},
            {"id": "minimax", "provider": "minimax", "base_url": f"{base}/minimax",
             "model": "minimax-model", "api_key_ref": "$SMOKE_SUBQ_KEY"},
        ]
        chain = ["subq", "TEMP_MODEL", "openrouter/free", "gemini-lite", "hy", "claude", "minimax"]
        cfg = {
            "lane_id": "channel-probe-ticker-acceptance",
            "freshness_s": 300,
            "auth_cooldown_s": 21600,
            "short_cooldown_s": 5,
            "max_cooldown_s": 20,
            "probe_timeout_s": 5,
            "state_path": str(self.state / "main.json"),
            "inbox_root": str(self.inbox),
            "channels": channels,
            "chains": {c: chain for c in ("p0", "normal", "volume")},
        }
        self.cfg.write_text(json.dumps(cfg), encoding="utf-8")

    def ticker(self, *args):
        cmd = [str(self.binary), "channel-health-ticker", "-config", str(self.cfg),
               "-db", str(self.db), "-state", str(self.state / "main.json"),
               "-inbox-root", str(self.inbox), "-lane-id", "channel-probe-ticker-acceptance"]
        cmd += list(args)
        p = run(cmd, env=self.env)
        require(p.returncode == 0, f"ticker rc={p.returncode} stderr={p.stderr.strip()[:500]}")
        return p

    def row_growth(self):
        before = counts(self.db)
        p = self.ticker("-ticks", "2", "-interval", "10ms", "-tick-id", "accept")
        after = counts(self.db)
        dt, dr = after["ticks"] - before["ticks"], after["results"] - before["results"]
        require(dt == 2, f"tick rows grew by {dt}, want 2 (before={before} after={after})")
        require(dr == 16, f"result rows grew by {dr}, want 16 (8 channels x 2) (after={after})")
        require(12 <= dt + dr <= 24, f"shadow outlet total {dt + dr} outside 12-24")
        return f"ticks +{dt} results +{dr} total +{dt + dr} (12-24); {p.stdout.strip().splitlines()[-1]}"

    def decision_log(self):
        conn = sqlite3.connect(f"file:{self.db}?mode=ro", uri=True, timeout=5)
        try:
            summary = conn.execute(
                "SELECT summary_json FROM channel_probe_ticks ORDER BY finished_at_ms DESC, tick_id DESC LIMIT 1"
            ).fetchone()[0]
            doc = json.loads(summary)
            dec = doc.get("decisions") or []
            require(len(dec) == 3, f"latest tick decisions={len(dec)}, want 3: {summary}")
            require({d.get("class") for d in dec} == {"p0", "normal", "volume"},
                    f"decision classes={[d.get('class') for d in dec]}")
            require(all(d.get("action") and d.get("reason") for d in dec),
                    f"decision missing action/reason: {dec}")
        finally:
            conn.close()

        ctl(self.port, "subq", "payment")
        self.ticker("-ticks", "1", "-interval", "10ms", "-tick-id", "accept-fail")
        conn = sqlite3.connect(f"file:{self.db}?mode=ro", uri=True, timeout=5)
        try:
            row = conn.execute(
                "SELECT state,classification,event_path FROM channel_probe_results "
                "WHERE tick_id='accept-fail-1' AND channel_id='subq'"
            ).fetchone()
        finally:
            conn.close()
        require(row is not None, "subq failure row missing")
        st, cls, ev = row
        require(st == "open" and cls == "auth_disabled",
                f"subq 402 row state={st} class={cls}, want open/auth_disabled")
        require(ev and pathlib.Path(ev).is_file(), f"transition event path missing/not a file: {ev!r}")
        event = json.loads(pathlib.Path(ev).read_text(encoding="utf-8"))
        require(event.get("channel") == "subq", f"event channel={event.get('channel')}")
        require(event.get("from_state") == "closed" and event.get("to_state") == "open",
                f"event transition={event.get('from_state')}->{event.get('to_state')}")
        require(event.get("reason"), "event reason empty")
        return f"3 decisions persisted; 402 event {event.get('from_state')}->{event.get('to_state')} reason={event.get('reason')}"

    def keeper_read(self):
        before_hash, before = sha256(self.db), counts(self.db)
        transcripts = self.tmp / "transcripts"
        transcripts.mkdir(exist_ok=True)
        cmd = [str(self.binary), "snapshot", "-json", "-bridge-db", str(self.db),
               "-state-dir", str(self.state), "-inbox", str(self.inbox),
               "-transcripts", str(transcripts), "-disk-path", str(self.tmp),
               "-meminfo", "/proc/meminfo"]
        trace = self.tmp / "strace.network"
        traced = shutil.which("strace") is not None
        if traced:
            cmd = ["strace", "-f", "-e", "trace=network", "-o", str(trace)] + cmd
        p = run(cmd, env=self.env)
        require(p.returncode == 0, f"snapshot rc={p.returncode} stderr={p.stderr.strip()[:500]}")
        snap = json.loads(p.stdout)
        cp = snap.get("channel_probe") or {}
        require(cp.get("status") == "ok", f"channel_probe status={cp.get('status')} row={cp}")
        require(cp.get("tick_id") == "accept-fail-1", f"keeper tick_id={cp.get('tick_id')}")
        require(len(cp.get("decisions") or []) == 3, f"keeper decisions={cp.get('decisions')}")
        require(cp.get("channels"), "keeper channel rows empty")
        after_hash, after = sha256(self.db), counts(self.db)
        require(before_hash == after_hash and before == after,
                f"keeper changed DB: hash {before_hash[:12]}->{after_hash[:12]} counts {before}->{after}")
        if traced:
            text = trace.read_text(errors="replace") if trace.exists() else ""
            bad = [ln for ln in text.splitlines()
                   if ("connect(" in ln and ("AF_INET" in ln or "sin_port" in ln))
                   or "socket(AF_INET" in ln]
            require(not bad, f"keeper opened an INET socket: {bad[:3]}")
            net = "no INET connect in strace"
        else:
            self.skipped.append("keeper_read: strace unavailable; Go guard test still forbids net imports")
            net = "strace SKIP"
        return f"status=ok tick={cp.get('tick_id')} decisions={len(cp.get('decisions') or [])} db-unchanged {net}"

    def shadow_exit(self):
        text = (ROOT / "docs/lifecycle-registry.md").read_text(encoding="utf-8")
        row = None
        for line in text.splitlines():
            if line.startswith(f"| {REGISTRY_NAME} |"):
                row = [c.strip() for c in line.strip().strip("|").split("|")]
                break
        require(row is not None, f"registry row {REGISTRY_NAME} missing")
        require(len(row) == 9, f"registry row has {len(row)} cells, want 9")
        name, typ, owner, status, found, expires, exit_path, evidence, signal = row
        require(typ == "shadow", f"type={typ}, want shadow")
        require(expires.startswith(SHADOW_EXIT), f"Expires={expires}, want {SHADOW_EXIT}")
        require("delete" in exit_path.lower() or "cut over" in exit_path.lower(),
                f"exit path has no cutover/delete: {exit_path}")
        require(":" in evidence, f"evidence lacks file:line: {evidence}")
        p = run([sys.executable, "scripts/validate-lifecycle-registry.py",
                 "docs/lifecycle-registry.md"])
        require(p.returncode == 0, f"registry validator rc={p.returncode}: {p.stdout.strip()[-500:]}")
        return f"{name} shadow expires {expires}; validator rc=0"

    def run(self):
        print(f"MARKER {MARKER}")
        if self.binary is None:
            out = self.tmp / "bridge"
            p = run(["go", "build", "-o", str(out), "./cmd/bridge"], env=self.env)
            require(p.returncode == 0, f"build rc={p.returncode} stderr={p.stderr[:800]}")
            self.binary = out
        print(f"BIN {self.binary}")
        self.setup()
        self.check("row_growth", self.row_growth)
        self.check("decision_log", self.decision_log)
        self.check("keeper_read", self.keeper_read)
        self.check("shadow_exit", self.shadow_exit)
        for s in self.skipped:
            print(f"CHECK SKIP {s}")
        if self.failures:
            print(f"RESULT FAIL {len(self.failures)} check(s)")
            for f in self.failures:
                print(f"FAIL {f}")
            return 1
        print(f"RESULT PASS {MARKER} rc=0")
        return 0

    def cleanup(self):
        if self.server is not None:
            self.server.kill()
            self.server.wait(timeout=5)
        if self.keep:
            print(f"KEEP {self.tmp}")
        else:
            shutil.rmtree(self.tmp, ignore_errors=True)


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--bin", type=pathlib.Path, default=None, help="existing bridge binary")
    ap.add_argument("--keep", action="store_true", help="keep the temp fixture directory")
    args = ap.parse_args(argv)
    acc = Acceptance(args.bin, args.keep)
    try:
        return acc.run()
    finally:
        acc.cleanup()


if __name__ == "__main__":
    sys.exit(main())
