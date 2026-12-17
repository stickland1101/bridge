#!/usr/bin/python3
"""mcp-relay 连接生命周期/回收/可观测回归（MCP-RELAY-CONN-LIMIT-1303）。

在 e26bfab（显式槽位 + 默认 64 + 退出回收）之后补缺口：
  - 半开连接：header 累计 deadline、lazy-spawn 首帧超时、TCP keepalive；
  - 迁移后旧连接/空闲连接：IDLE_TIMEOUT / MAX_AGE 回收；
  - 子进程不响应 stdin EOF / 工具过滤异常：EOF_GRACE / handler-error 回收；
  - 可观测：slot peak/denied 计数、按原因拒绝计数与日志聚合防刷屏；
  - 并发准入回归：真实 handle 并发下槽位不越限、全部回收。

Run:  python3 deploy/test_codeg_mcp_relay_lifecycle.py
"""
import importlib.util
import json
import os
import queue
import socket
import subprocess
import sys
import tempfile
import threading
import time
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
spec = importlib.util.spec_from_file_location(
    "relay_lifecycle", os.path.join(HERE, "codeg-mcp-relay.py"))
m = importlib.util.module_from_spec(spec)
spec.loader.exec_module(m)

SECRET = "test-secret-for-lifecycle"
VALID_ARGS = ["--parent-connection-id", "conn-1",
              "--socket-path", "/tmp/codeg-delegation-test",
              "--token", "12345678", "--parent-pid", "4242"]
VALID_HEADER = {"secret": SECRET, "args": VALID_ARGS}


class ParseLifecycleConfigTest(unittest.TestCase):
    def test_parse_seconds_defaults_bounds_and_zero(self):
        self.assertEqual(m.parse_seconds(None, 15.0), 15.0)
        self.assertEqual(m.parse_seconds("", 15.0), 15.0)
        self.assertEqual(m.parse_seconds("abc", 15.0), 15.0)
        self.assertEqual(m.parse_seconds("-1", 15.0), 15.0)
        self.assertEqual(m.parse_seconds("0", 15.0), 15.0)
        self.assertEqual(m.parse_seconds("nan", 15.0), 15.0)
        self.assertEqual(m.parse_seconds("inf", 15.0), 15.0)
        self.assertEqual(m.parse_seconds("0", 30.0, allow_zero=True), 0.0)
        self.assertEqual(m.parse_seconds("0.001", 15.0, lo=0.1), 0.1)
        self.assertEqual(m.parse_seconds("9999999999", 15.0),
                         m.TIMEOUT_HARD_CAP)


class PeakAndMetricsTest(unittest.TestCase):
    def setUp(self):
        self._orig_log = m.log
        self.logs = []
        m.log = self.logs.append
        m.METRICS.reset(window=10.0)

    def tearDown(self):
        m.log = self._orig_log
        m.METRICS.reset()

    def test_conn_limiter_tracks_peak_and_denials(self):
        lim = m.ConnLimiter(2)
        t1 = lim.acquire()
        t2 = lim.acquire()
        self.assertIsNone(lim.acquire())
        self.assertEqual(lim.stats()["peak"], 2)
        self.assertEqual(lim.stats()["denied_total"], 1)
        lim.release(t1)
        t3 = lim.acquire()
        self.assertIsNotNone(t3)
        self.assertEqual(lim.stats()["peak"], 2)
        lim.release(t2)
        lim.release(t3)
        st = lim.stats()
        self.assertEqual((st["active"], st["peak"], st["acquired_total"],
                          st["released_total"], st["denied_total"]),
                         (0, 2, 3, 3, 1))
        line = m.format_metrics(lim)
        self.assertIn("peak=2", line)
        self.assertIn("denied=1", line)
        self.assertIn("active=0", line)

    def test_reject_counters_and_log_aggregation_antispam(self):
        m.log_reject("bad-args", "detail-0", now=100)
        m.log_reject("bad-args", "detail-1", now=101)
        m.log_reject("bad-args", "detail-2", now=102)
        m.log_reject("bad-secret", "secret-0", now=102)
        self.assertEqual(self.logs, ["detail-0", "secret-0"])
        snap = m.METRICS.snapshot()
        self.assertEqual(snap["rejected_total"], 4)
        self.assertEqual(snap["rejects_by_reason"],
                         {"bad-args": 3, "bad-secret": 1})
        self.assertEqual(snap["log_suppressed_total"], 2)

        # 窗口结束后的下一条事件：先补旧窗口 summary，再写新详细行。
        m.log_reject("bad-args", "detail-3", now=111)
        self.assertEqual(len(self.logs), 4)
        self.assertIn("reject-summary", self.logs[2])
        self.assertIn("reason=bad-args", self.logs[2])
        self.assertIn("count=3", self.logs[2])
        self.assertIn("suppressed=2", self.logs[2])
        self.assertIn("detail-2", self.logs[2])
        self.assertEqual(self.logs[3], "detail-3")

        # 周期 flush 输出窗口 summary，并清空窗口让下一次立即详细。
        m.log_reject("bad-cwd", "cwd-0", now=112)
        m.log_reject("bad-cwd", "cwd-1", now=113)
        before = len(self.logs)
        m.METRICS.flush_due(now=122.5)
        self.assertEqual(len(self.logs), before + 1)
        self.assertIn("reject-summary reason=bad-cwd count=2 suppressed=1",
                      self.logs[-1])
        m.log_reject("bad-cwd", "cwd-2", now=122.6)
        self.assertEqual(self.logs[-1], "cwd-2")

    def test_metrics_zero_window_logs_every_event(self):
        m.METRICS.reset(window=0.0)
        m.log_reject("bad-args", "zero-reject-1", now=1)
        m.log_reject("bad-args", "zero-reject-2", now=2)
        m.log_reclaim("idle-timeout", "zero-reclaim-1", now=3)
        self.assertEqual(self.logs,
                         ["zero-reject-1", "zero-reject-2", "zero-reclaim-1"])
        snap = m.METRICS.snapshot()
        self.assertEqual(snap["rejected_total"], 2)
        self.assertEqual(snap["reclaimed_total"], 1)
        self.assertEqual(snap["log_suppressed_total"], 0)

    def test_phase_groups_headroom_and_idle_metrics(self):
        lim = m.ConnLimiter(2)
        empty = m.format_metrics(lim)
        for field in ("stats active=0 limit=2 peak=0 headroom=2 peak_headroom=2 "
                      "handshake=0 relaying=0 closing=0"):
            self.assertIn(field, empty)
        t1, t2 = lim.acquire(), lim.acquire()
        lim.set_phase(t1, "relaying")
        lim.set_phase(t2, "closing")
        st = lim.stats()
        self.assertEqual((st["active"], st["handshake"], st["relaying"],
                          st["closing"], st["peak"]), (2, 0, 1, 1, 2))
        busy = m.format_metrics(lim)
        self.assertIn("headroom=0", busy)
        self.assertIn("peak_headroom=0", busy)
        self.assertIn("relaying=1", busy)
        self.assertIn("closing=1", busy)
        lim.release(t1)
        self.assertEqual(lim.stats()["relaying"], 0)
        lim.release(t2)
        self.assertEqual(lim.snapshot(), (0, 2))

    def test_reclaim_counters_and_aggregation(self):
        m.log_reclaim("idle-timeout", "reclaim-0", now=200)
        m.log_reclaim("idle-timeout", "reclaim-1", now=201)
        self.assertEqual(self.logs, ["reclaim-0"])
        snap = m.METRICS.snapshot()
        self.assertEqual(snap["reclaimed_total"], 2)
        self.assertEqual(snap["reclaims_by_reason"], {"idle-timeout": 2})
        m.METRICS.flush_due(now=210.5)
        self.assertIn("reclaim-summary reason=idle-timeout count=2 suppressed=1",
                      self.logs[-1])


class _RelayFixture(unittest.TestCase):
    SAVED_GLOBALS = (
        "SECRET_FILE", "LOG_FILE", "MCP_BIN", "resolve_executor", "log",
        "HEADER_TIMEOUT", "FIRST_FRAME_TIMEOUT", "IDLE_TIMEOUT", "MAX_AGE",
        "EOF_GRACE", "SEND_TIMEOUT", "STATS_INTERVAL", "LAZY_SPAWN",
        "filter_client_line", "filter_server_line",
    )

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix="relay-lifecycle-")
        self.addCleanup(self.tmp.cleanup)
        self._saved = {name: getattr(m, name) for name in self.SAVED_GLOBALS}
        self.addCleanup(self._restore)
        secret_path = os.path.join(self.tmp.name, "secret")
        with open(secret_path, "w") as f:
            f.write(SECRET + "\n")
        m.SECRET_FILE = secret_path
        m.LOG_FILE = os.path.join(self.tmp.name, "relay.log")
        self.logs = []
        m.log = self.logs.append
        m.resolve_executor = lambda: ""
        m.HEADER_TIMEOUT = 5.0
        m.FIRST_FRAME_TIMEOUT = 5.0
        m.IDLE_TIMEOUT = 30.0
        m.MAX_AGE = 0.0
        m.EOF_GRACE = 5.0
        m.SEND_TIMEOUT = 5.0
        m.STATS_INTERVAL = 0.0
        m.LAZY_SPAWN = True
        m.METRICS.reset(window=60.0)
        self._real_popen = subprocess.Popen

        def popen_no_cwd(*a, **kw):
            kw.pop("cwd", None)  # handle 写死 cwd=/home/collin，测试机不一定有
            return self._real_popen(*a, **kw)

        subprocess.Popen = popen_no_cwd
        self.addCleanup(lambda: setattr(subprocess, "Popen", self._real_popen))
        self.errlog = open(os.path.join(self.tmp.name, "child.log"),
                           "ab", buffering=0)
        self.addCleanup(self.errlog.close)

    def _restore(self):
        for name, value in self._saved.items():
            setattr(m, name, value)
        m.METRICS.reset()

    def _fake_mcp(self, body):
        path = os.path.join(self.tmp.name, "fake-mcp")
        with open(path, "w") as f:
            f.write("#!/usr/bin/env python3\n" + body)
        os.chmod(path, 0o755)
        m.MCP_BIN = path
        return path

    def _start_handle(self, limit=1, port=40100):
        cli, srv = socket.socketpair()
        lim = m.ConnLimiter(limit)
        tok = lim.acquire()
        self.assertIsNotNone(tok)
        th = threading.Thread(
            target=m.handle,
            args=(srv, ("127.0.0.1", port), self.errlog, lim, tok),
            daemon=True)
        th.start()
        return cli, srv, lim, th

    @staticmethod
    def _wait_threads_back(baseline, timeout=5.0):
        deadline = time.time() + timeout
        while time.time() < deadline:
            if threading.active_count() <= baseline:
                return True
            time.sleep(0.05)
        return threading.active_count() <= baseline


class LeakPathReclaimTest(_RelayFixture):
    def test_slow_header_total_deadline_releases_slot_without_spawn(self):
        baseline = threading.active_count()
        m.HEADER_TIMEOUT = 0.25
        marker = os.path.join(self.tmp.name, "spawned")
        self._fake_mcp("open(%r, 'w').write('x')\n" % marker)
        cli, _srv, lim, th = self._start_handle()
        try:
            started = time.monotonic()
            cli.sendall(b'{"secret":"')
            # 每 80ms 补一个字节（单次 recv 间隔 < timeout），累计超时必须生效。
            while th.is_alive() and time.monotonic() - started < 1.5:
                time.sleep(0.08)
                try:
                    cli.sendall(b"x")
                except OSError:
                    break
            th.join(2)
            elapsed = time.monotonic() - started
            self.assertFalse(th.is_alive(), "慢速 header 必须按累计 deadline 退出")
            self.assertLess(elapsed, 1.3)
            self.assertEqual(lim.snapshot(), (0, 1))
            self.assertFalse(os.path.exists(marker), "header 未过不得 spawn")
            self.assertEqual(
                m.METRICS.snapshot()["rejects_by_reason"].get("header-timeout"), 1)
            self.assertTrue(self._wait_threads_back(baseline))
        finally:
            cli.close()
            th.join(2)

    def test_lazy_spawn_first_frame_timeout_releases_slot(self):
        baseline = threading.active_count()
        m.FIRST_FRAME_TIMEOUT = 0.25
        marker = os.path.join(self.tmp.name, "spawned")
        self._fake_mcp("open(%r, 'w').write('x')\n" % marker)
        cli, _srv, lim, th = self._start_handle()
        try:
            cli.sendall(json.dumps(VALID_HEADER).encode() + b"\n")
            started = time.monotonic()
            th.join(2)
            self.assertFalse(th.is_alive(), "首帧超时必须回收，不能永久占槽")
            self.assertLess(time.monotonic() - started, 1.3)
            self.assertEqual(lim.snapshot(), (0, 1))
            self.assertFalse(os.path.exists(marker))
            self.assertEqual(
                m.METRICS.snapshot()["rejects_by_reason"].get("first-frame-timeout"), 1)
            self.assertTrue(self._wait_threads_back(baseline))
        finally:
            cli.close()
            th.join(2)

    def test_idle_timeout_reclaims_half_open_or_migrated_connection(self):
        baseline = threading.active_count()
        m.IDLE_TIMEOUT = 0.3
        m.MAX_AGE = 0.0
        m.EOF_GRACE = 5.0
        self._fake_mcp("import sys, time\n"
                       "sys.stdin.readline()\n"
                       "time.sleep(60)\n")
        cli, _srv, lim, th = self._start_handle()
        try:
            cli.sendall(json.dumps(VALID_HEADER).encode() + b"\nhello\n")
            started = time.monotonic()
            th.join(3)
            self.assertFalse(th.is_alive(), "idle 连接必须被回收")
            self.assertLess(time.monotonic() - started, 2.5)
            self.assertEqual(lim.snapshot(), (0, 1))
            snap = m.METRICS.snapshot()
            self.assertEqual(snap["reclaims_by_reason"].get("idle-timeout"), 1)
            self.assertTrue(self._wait_threads_back(baseline, timeout=5))
        finally:
            cli.close()
            th.join(2)

    def test_client_eof_child_ignores_stdin_reclaimed_after_grace(self):
        baseline = threading.active_count()
        m.IDLE_TIMEOUT = 0.0
        m.MAX_AGE = 0.0
        m.EOF_GRACE = 0.25
        self._fake_mcp("import time\ntime.sleep(60)\n")
        cli, _srv, lim, th = self._start_handle()
        try:
            cli.sendall(json.dumps(VALID_HEADER).encode() + b"\nhello\n")
            cli.shutdown(socket.SHUT_WR)  # 客户端 EOF，但保持连接读侧
            started = time.monotonic()
            th.join(3)
            self.assertFalse(th.is_alive(),
                             "客户端 EOF 后子进程不退出也必须按宽限回收")
            self.assertLess(time.monotonic() - started, 2.5)
            self.assertEqual(lim.snapshot(), (0, 1))
            snap = m.METRICS.snapshot()
            self.assertEqual(snap["reclaims_by_reason"].get("client-eof-grace"), 1)
            self.assertTrue(self._wait_threads_back(baseline, timeout=5))
        finally:
            cli.close()
            th.join(2)

    def test_max_age_reclaims_active_connection(self):
        baseline = threading.active_count()
        m.IDLE_TIMEOUT = 0.0
        m.MAX_AGE = 0.35
        m.EOF_GRACE = 5.0
        self._fake_mcp("import sys, time\n"
                       "for _ in range(100):\n"
                       "    sys.stdout.write('tick\\n'); sys.stdout.flush()\n"
                       "    time.sleep(0.05)\n")
        cli, _srv, lim, th = self._start_handle()
        try:
            cli.sendall(json.dumps(VALID_HEADER).encode() + b"\nhello\n")
            started = time.monotonic()
            th.join(3)
            self.assertFalse(th.is_alive(), "到达绝对寿命上限应回收")
            self.assertLess(time.monotonic() - started, 2.5)
            self.assertEqual(lim.snapshot(), (0, 1))
            snap = m.METRICS.snapshot()
            self.assertEqual(snap["reclaims_by_reason"].get("max-age"), 1)
            self.assertTrue(self._wait_threads_back(baseline, timeout=5))
        finally:
            cli.close()
            th.join(2)

    def test_filter_exception_does_not_leak_slot_or_pump(self):
        baseline = threading.active_count()
        m.IDLE_TIMEOUT = 0.0
        m.MAX_AGE = 0.0
        m.EOF_GRACE = 0.2
        self._fake_mcp("import time\ntime.sleep(60)\n")

        orig_filter = m.filter_client_line

        def boom(line):
            if b"hello" in line:
                raise RuntimeError("filter boom")
            return orig_filter(line)

        m.filter_client_line = boom
        cli, _srv, lim, th = self._start_handle()
        try:
            # 首帧（含 header 同包 rest）也经过 filter_client_line；
            # 后续帧 hello 触发过滤异常，必须由 pump 上报并回收槽位。
            cli.sendall(json.dumps(VALID_HEADER).encode() + b"\ninit\n")
            time.sleep(0.15)
            cli.sendall(b"hello\n")
            th.join(3)
            self.assertFalse(th.is_alive(), "过滤异常后必须回收")
            self.assertEqual(lim.snapshot(), (0, 1))
            snap = m.METRICS.snapshot()
            self.assertEqual(snap["reclaims_by_reason"].get("pump-error"), 1)
            self.assertTrue(self._wait_threads_back(baseline, timeout=5))
        finally:
            cli.close()
            th.join(2)

    def test_server_filter_exception_reclaims_and_terminates_child(self):
        baseline = threading.active_count()
        m.IDLE_TIMEOUT = 0.0
        m.MAX_AGE = 0.0
        m.EOF_GRACE = 5.0
        self._fake_mcp("import sys, time\n"
                       "sys.stdin.readline()\n"
                       "sys.stdout.write('resp\\n'); sys.stdout.flush()\n"
                       "time.sleep(60)\n")

        def boom(_line):
            raise RuntimeError("server filter boom")

        m.filter_server_line = boom
        cli, _srv, lim, th = self._start_handle()
        try:
            cli.sendall(json.dumps(VALID_HEADER).encode() + b"\nhello\n")
            started = time.monotonic()
            th.join(3)
            self.assertFalse(th.is_alive(), "handler 异常必须走回收路径")
            self.assertLess(time.monotonic() - started, 2.5)
            self.assertEqual(lim.snapshot(), (0, 1))
            snap = m.METRICS.snapshot()
            self.assertEqual(snap["reclaims_by_reason"].get("handler-error"), 1)
            self.assertTrue(self._wait_threads_back(baseline, timeout=5))
        finally:
            cli.close()
            th.join(2)


class ProcessGroupCleanupTest(_RelayFixture):
    @staticmethod
    def _pid_gone(pid):
        try:
            with open("/proc/%d/stat" % pid) as f:
                state = f.read().rsplit(")", 1)[1].split()[0]
            return state == "Z"
        except (FileNotFoundError, ProcessLookupError):
            return True

    def test_stop_child_kills_group_descendants_without_cross_group(self):
        leader_file = os.path.join(self.tmp.name, "leader.pid")
        desc_file = os.path.join(self.tmp.name, "desc.pid")
        script = os.path.join(self.tmp.name, "group-leader.py")
        with open(script, "w") as f:
            f.write(
                "import os, signal, subprocess, sys, time\n"
                "signal.signal(signal.SIGTERM, signal.SIG_IGN)\n"
                "p = subprocess.Popen([sys.executable, '-c',\n"
                "  'import signal,time; signal.signal(signal.SIGTERM, signal.SIG_IGN); time.sleep(60)'])\n"
                "open(%r, 'w').write(str(os.getpid()))\n"
                "open(%r, 'w').write(str(p.pid))\n"
                "time.sleep(60)\n" % (leader_file, desc_file))
        child = subprocess.Popen([sys.executable, script],
                                 stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                                 stderr=self.errlog, start_new_session=True)
        unrelated = subprocess.Popen(
            [sys.executable, "-c", "import time; time.sleep(60)"])
        old_grace = m.CHILD_EXIT_GRACE
        try:
            deadline = time.time() + 5
            while time.time() < deadline and not (
                    os.path.exists(leader_file) and os.path.exists(desc_file)):
                time.sleep(0.05)
            self.assertTrue(os.path.exists(leader_file), "leader 未就绪")
            self.assertTrue(os.path.exists(desc_file), "descendant 未就绪")
            with open(leader_file) as f:
                leader_pid = int(f.read().strip())
            with open(desc_file) as f:
                desc_pid = int(f.read().strip())
            self.assertEqual(leader_pid, child.pid)
            m.CHILD_EXIT_GRACE = 0.25
            started = time.monotonic()
            rc = m.stop_child(child, graceful=False)
            self.assertIsNotNone(rc)
            self.assertLess(time.monotonic() - started, 2.0)
            deadline = time.time() + 3
            while time.time() < deadline and not self._pid_gone(desc_pid):
                time.sleep(0.05)
            self.assertTrue(self._pid_gone(desc_pid),
                            "子进程组后代必须随组回收，不能残留占 pids/管道")
            self.assertIsNone(unrelated.poll(),
                              "killpg 不得误杀其他进程组的进程")
        finally:
            m.CHILD_EXIT_GRACE = old_grace
            if unrelated.poll() is None:
                unrelated.terminate()
                try:
                    unrelated.wait(timeout=2)
                except subprocess.TimeoutExpired:
                    unrelated.kill()
                    unrelated.wait(timeout=2)
            if child.poll() is None:
                try:
                    os.killpg(child.pid, 9)
                except ProcessLookupError:
                    pass
                try:
                    child.wait(timeout=2)
                except subprocess.TimeoutExpired:
                    pass


class ConcurrentAdmissionTest(_RelayFixture):
    def test_parallel_handles_respect_limit_reject_and_reclaim_all(self):
        baseline = threading.active_count()
        gate = os.path.join(self.tmp.name, "gate")
        self._fake_mcp(
            "import os, sys, time\n"
            "line = sys.stdin.readline()\n"
            "for _ in range(250):\n"
            "    if os.path.exists(%r): break\n"
            "    time.sleep(0.02)\n"
            "sys.stdout.write(line)\n"
            "sys.stdout.flush()\n" % gate)
        limit = 4
        total = 16
        lim = m.ConnLimiter(limit)
        attempts = queue.Queue()
        lock = threading.Lock()
        results = {"acquired": 0, "denied": 0, "errors": []}
        header = json.dumps(VALID_HEADER).encode() + b"\n"

        def worker(idx):
            cli, srv = socket.socketpair()
            try:
                tok = m.admit_connection(lim, ("127.0.0.1", 41000 + idx), srv)
                attempts.put(True)
                if tok is None:
                    try:
                        cli.settimeout(1)
                        if cli.recv(16) != b"":
                            with lock:
                                results["errors"].append("rejected conn not closed")
                    except Exception as exc:
                        with lock:
                            results["errors"].append("reject recv: %r" % exc)
                    with lock:
                        results["denied"] += 1
                    return
                with lock:
                    results["acquired"] += 1
                th = threading.Thread(
                    target=m.handle,
                    args=(srv, ("127.0.0.1", 42000 + idx), self.errlog, lim, tok),
                    daemon=True)
                th.start()
                payload = b"hello-%d\n" % idx
                cli.sendall(header + payload)
                cli.settimeout(3)
                got = b""
                while b"\n" not in got:
                    chunk = cli.recv(4096)
                    if not chunk:
                        break
                    got += chunk
                if got != payload:
                    with lock:
                        results["errors"].append(
                            "echo mismatch idx=%d got=%r" % (idx, got))
                cli.close()
                th.join(4)
                if th.is_alive():
                    with lock:
                        results["errors"].append("handler alive idx=%d" % idx)
            except Exception as exc:
                with lock:
                    results["errors"].append("worker %d: %r" % (idx, exc))
            finally:
                try:
                    srv.close()
                except Exception:
                    pass
                try:
                    cli.close()
                except Exception:
                    pass

        workers = [threading.Thread(target=worker, args=(i,), daemon=True)
                   for i in range(total)]
        for th in workers:
            th.start()
        # 等 16 个连接都尝试过准入（4 个已占槽在子进程 gate 上等待），再放行。
        for _ in range(total):
            self.assertTrue(attempts.get(timeout=5))
        with open(gate, "w") as f:
            f.write("go\n")
        for th in workers:
            th.join(10)
            self.assertFalse(th.is_alive())
        self.assertEqual(results["errors"], [])
        self.assertEqual(results["acquired"], limit)
        self.assertEqual(results["denied"], total - limit)
        st = lim.stats()
        self.assertEqual(st["peak"], limit)
        self.assertEqual(st["active"], 0)
        self.assertEqual(st["acquired_total"], limit)
        self.assertEqual(st["released_total"], limit)
        self.assertEqual(st["denied_total"], total - limit)
        self.assertEqual(lim.snapshot(), (0, limit))
        snap = m.METRICS.snapshot()
        self.assertEqual(snap["accepted_total"], limit)
        self.assertEqual(
            snap["rejects_by_reason"].get("too-many-connections"),
            total - limit)
        self.assertTrue(self._wait_threads_back(baseline, timeout=8))


if __name__ == "__main__":
    unittest.main(verbosity=2)
