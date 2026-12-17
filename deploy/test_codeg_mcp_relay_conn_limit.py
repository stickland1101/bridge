#!/usr/bin/python3
"""mcp-relay 连接上限单测（MCP-RELAY-CONN-LIMIT-0100）。

覆盖：上限解析（默认 64/非法回落/硬顶）、槽位上限边界、回收与幂等释放、
拒绝日志带 active/limit、handle 早退（bad secret）回收槽位、以及泄漏场景——
child 先退出而 client 保持连接不断开时，pump 必须被 shutdown 唤醒回收，
槽位与线程都必须归零（旧版 close() 唤不醒阻塞 recv 的 pump，会虚占名额）。
另覆盖 MAX_CONN=24 的连接口径边界：24 条不拒 / 第 25 条拒 / 断开回收后再准入，
并证明无关线程数不影响准入（旧 active_count() 口径的回归锚点）。

Run:  python3 deploy/test_codeg_mcp_relay_conn_limit.py
  or: python3 -m unittest discover -s deploy -p 'test_codeg_mcp_relay_conn_limit.py'
"""
import errno
import importlib.util
import json
import os
import socket
import subprocess
import tempfile
import threading
import time
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
spec = importlib.util.spec_from_file_location(
    "relay", os.path.join(HERE, "codeg-mcp-relay.py"))
m = importlib.util.module_from_spec(spec)
spec.loader.exec_module(m)

SECRET = "test-secret-for-conn-limit"
VALID_ARGS = ["--parent-connection-id", "conn-1",
              "--socket-path", "/tmp/codeg-delegation-test",
              "--token", "12345678", "--parent-pid", "4242"]


class ParseMaxConnTest(unittest.TestCase):
    def test_default_64_for_empty(self):
        self.assertEqual(m.parse_max_conn(None), 64)
        self.assertEqual(m.parse_max_conn(""), 64)
        self.assertEqual(m.parse_max_conn("   "), 64)
        self.assertEqual(m.DEFAULT_MAX_CONN, 64)
        self.assertGreaterEqual(m.MAX_CONN, 1)

    def test_explicit_value(self):
        self.assertEqual(m.parse_max_conn("32"), 32)
        self.assertEqual(m.parse_max_conn(" 18 "), 18)
        self.assertEqual(m.parse_max_conn("1"), 1)

    def test_invalid_falls_back_to_default(self):
        for raw in ("abc", "0", "-5", "3.5", "12x"):
            self.assertEqual(m.parse_max_conn(raw), 64, raw)

    def test_hard_cap(self):
        self.assertEqual(m.parse_max_conn("99999"), m.MAX_CONN_HARD_CAP)


class ReadLineTest(unittest.TestCase):
    def test_exact_limit_and_oversize(self):
        srv, cli = socket.socketpair()
        try:
            cli.sendall(b"abc\nxyz")
            frame, rest = m.read_line(srv, b"", 4, 2.0, 16)
            self.assertEqual(frame, b"abc\n")
            self.assertEqual(rest, b"xyz")
        finally:
            srv.close()
            cli.close()
        srv, cli = socket.socketpair()
        try:
            cli.sendall(b"abcd\n")
            with self.assertRaises(ValueError):
                m.read_line(srv, b"", 4, 2.0, 2)
        finally:
            srv.close()
            cli.close()


class ConnLimiterTest(unittest.TestCase):
    def test_boundary(self):
        lim = m.ConnLimiter(3)
        tokens = [lim.acquire() for _ in range(3)]
        self.assertTrue(all(t is not None for t in tokens))
        self.assertIsNone(lim.acquire())  # 第 4 条必须被拒
        self.assertEqual(lim.snapshot(), (3, 3))
        self.assertEqual(lim.limit, 3)

    def test_boundary_24_connections_admitted_25th_rejected(self):
        """MAX_CONN 语义是连接数：24 条不拒，第 25 条才拒。

        旧线程口径下 1+2*N > 26 即拒，第 13 条就没了；本测试锁住新口径。
        """
        lim = m.ConnLimiter(24)
        tokens = [lim.acquire() for _ in range(24)]
        self.assertTrue(all(t is not None for t in tokens))
        self.assertIsNone(lim.acquire())
        st = lim.stats()
        self.assertEqual((st["active"], st["limit"], st["denied_total"]),
                         (24, 24, 1))
        for t in tokens:
            self.assertTrue(lim.release(t))
        self.assertEqual(lim.snapshot(), (0, 24))

    def test_disconnect_recycles_slot_at_24_boundary(self):
        lim = m.ConnLimiter(24)
        tokens = [lim.acquire() for _ in range(24)]
        self.assertIsNone(lim.acquire())
        dropped = tokens.pop(0)
        self.assertTrue(lim.release(dropped))  # 客户端断开 -> handle finally 回收
        self.assertEqual(lim.snapshot(), (23, 24))
        replacement = lim.acquire()  # 断开后下一条立即可以准入
        self.assertIsNotNone(replacement)
        self.assertIsNone(lim.acquire())
        for t in tokens + [replacement]:
            lim.release(t)
        self.assertEqual(lim.snapshot(), (0, 24))

    def test_thread_budget_is_observability_only(self):
        self.assertEqual(m.RELAY_BASE_THREADS, 1)
        self.assertEqual(m.THREADS_PER_CONN, 1)
        self.assertEqual(m.relay_thread_budget(24), 25)  # 1 + 1*24
        self.assertEqual(m.relay_thread_budget(64), 65)  # 1 + 1*64

    def test_release_recycles_slot(self):
        lim = m.ConnLimiter(1)
        t1 = lim.acquire()
        self.assertIsNone(lim.acquire())
        self.assertTrue(lim.release(t1))
        self.assertEqual(lim.snapshot(), (0, 1))
        t2 = lim.acquire()
        self.assertIsNotNone(t2)
        self.assertEqual(lim.snapshot(), (1, 1))

    def test_double_release_does_not_free_others(self):
        lim = m.ConnLimiter(2)
        t1, t2 = lim.acquire(), lim.acquire()
        self.assertTrue(lim.release(t1))
        self.assertFalse(lim.release(t1))  # 重复回收：no-op，不误放 t2 的槽位
        self.assertEqual(lim.snapshot(), (1, 2))
        self.assertTrue(lim.release(t2))
        self.assertEqual(lim.snapshot(), (0, 2))

    def test_release_none_and_unknown_token(self):
        lim = m.ConnLimiter(2)
        t1 = lim.acquire()
        self.assertFalse(lim.release(None))
        self.assertFalse(lim.release(object()))
        self.assertEqual(lim.snapshot(), (1, 2))
        lim.release(t1)

    def test_no_leak_over_many_cycles(self):
        lim = m.ConnLimiter(4)
        for _ in range(200):
            toks = [lim.acquire() for _ in range(4)]
            self.assertIsNone(lim.acquire())
            for t in toks:
                lim.release(t)
        self.assertEqual(lim.snapshot(), (0, 4))

    def test_concurrent_acquire_never_exceeds_limit(self):
        lim = m.ConnLimiter(8)
        got = []
        lock = threading.Lock()

        def worker():
            t = lim.acquire()
            if t is not None:
                with lock:
                    got.append(t)
                time.sleep(0.02)
                lim.release(t)

        threads = [threading.Thread(target=worker) for _ in range(64)]
        for th in threads:
            th.start()
        for th in threads:
            th.join(10)
        self.assertLessEqual(len(got), 64)
        self.assertEqual(lim.snapshot(), (0, 8))

    def test_non_positive_limit_rejected(self):
        with self.assertRaises(ValueError):
            m.ConnLimiter(0)


class AdmitConnectionTest(unittest.TestCase):
    def setUp(self):
        # RelayMetrics 是模块级全局：每个用例前重置窗口/计数，避免上一个用例
        # 触发的 too-many-connections 聚合窗口吞掉本用例的首条详打日志。
        m.METRICS.reset()

    def tearDown(self):
        m.METRICS.reset()

    def test_reject_logs_active_and_limit_and_closes(self):
        lines = []
        orig_log = m.log
        m.log = lines.append
        try:
            lim = m.ConnLimiter(2)
            t1, t2 = lim.acquire(), lim.acquire()
            srv, cli = socket.socketpair()
            try:
                self.assertIsNone(m.admit_connection(lim, ("127.0.0.1", 9999), srv))
                # 被拒的连接应被关闭：对端 recv 立即 EOF。
                cli.settimeout(2)
                self.assertEqual(cli.recv(16), b"")
            finally:
                cli.close()
                lim.release(t1)
                lim.release(t2)
        finally:
            m.log = orig_log
        self.assertEqual(len(lines), 1)
        self.assertIn("too many connections", lines[0])
        self.assertIn("active=2", lines[0])
        self.assertIn("limit=2", lines[0])

    def test_admit_within_limit_returns_token(self):
        lim = m.ConnLimiter(1)
        srv, cli = socket.socketpair()
        try:
            tok = m.admit_connection(lim, ("127.0.0.1", 9998), srv)
            self.assertIsNotNone(tok)
            self.assertEqual(lim.snapshot(), (1, 1))
            lim.release(tok)
        finally:
            srv.close()
            cli.close()


    def test_24_connections_admitted_25th_rejected_with_count_log(self):
        lines = []
        orig_log = m.log
        m.log = lines.append
        lim = m.ConnLimiter(24)
        socks = []
        tokens = []
        try:
            for i in range(24):
                srv, cli = socket.socketpair()
                socks.append((srv, cli))
                tok = m.admit_connection(lim, ("127.0.0.1", 50000 + i), srv)
                self.assertIsNotNone(tok, "第 %d 条连接不得被拒" % (i + 1))
                tokens.append(tok)
            srv, cli = socket.socketpair()
            socks.append((srv, cli))
            self.assertIsNone(m.admit_connection(lim, ("127.0.0.1", 59999), srv))
            cli.settimeout(2)
            self.assertEqual(cli.recv(16), b"")  # 被拒连接必须关闭
        finally:
            m.log = orig_log
            for srv, cli in socks:
                srv.close()
                cli.close()
            for t in tokens:
                lim.release(t)
        self.assertEqual(lim.snapshot(), (0, 24))
        self.assertEqual(len(lines), 1)
        self.assertIn("too many connections", lines[0])
        self.assertIn("active=24", lines[0])
        self.assertIn("limit=24", lines[0])
        self.assertIn("thread_budget=25", lines[0])

    def test_default_64_admitted_65th_rejected_and_disconnect_readmits(self):
        """默认上限 64：64 条准入、第 65 条拒绝，断开一条后新的立即准入。"""
        lines = []
        orig_log = m.log
        m.log = lines.append
        lim = m.ConnLimiter(m.DEFAULT_MAX_CONN)
        socks = []
        tokens = []
        try:
            for i in range(64):
                srv, cli = socket.socketpair()
                socks.append((srv, cli))
                tok = m.admit_connection(lim, ("127.0.0.1", 52000 + i), srv)
                self.assertIsNotNone(tok, "第 %d 条连接不得被拒" % (i + 1))
                tokens.append(tok)
            srv65, cli65 = socket.socketpair()
            socks.append((srv65, cli65))
            self.assertIsNone(m.admit_connection(lim, ("127.0.0.1", 52999), srv65))
            cli65.settimeout(2)
            self.assertEqual(cli65.recv(16), b"")
            self.assertEqual(lim.snapshot(), (64, 64))
            # 模拟一条连接断开回收：空出的槽位必须立刻可再次准入。
            dropped = tokens.pop(0)
            self.assertTrue(lim.release(dropped))
            srv66, cli66 = socket.socketpair()
            socks.append((srv66, cli66))
            replacement = m.admit_connection(lim, ("127.0.0.1", 53000), srv66)
            self.assertIsNotNone(replacement, "断开回收后新连接应可准入")
            tokens.append(replacement)
            self.assertEqual(lim.snapshot(), (64, 64))
            srv67, cli67 = socket.socketpair()
            socks.append((srv67, cli67))
            self.assertIsNone(m.admit_connection(lim, ("127.0.0.1", 53001), srv67))
        finally:
            m.log = orig_log
            for srv, cli in socks:
                srv.close()
                cli.close()
            for t in tokens:
                lim.release(t)
        self.assertEqual(lim.snapshot(), (0, 64))
        self.assertIn("active=64", lines[0])
        self.assertIn("limit=64", lines[0])
        self.assertIn("headroom=0", lines[0])
        self.assertIn("reason=too-many-connections", lines[0])

    def test_dispatch_thread_start_failure_releases_slot_without_join(self):
        """回归：线程启动失败必须归还槽位并关闭连接，不得 join 未启动线程。"""
        class FailingThread:
            def __init__(self, *args, **kwargs):
                pass

            def start(self):
                raise RuntimeError("fixture: thread budget exhausted")

        lines = []
        orig_log = m.log
        orig_thread = m.threading.Thread
        m.log = lines.append
        m.threading.Thread = FailingThread
        lim = m.ConnLimiter(1)
        srv, cli = socket.socketpair()
        snap = None
        try:
            ok = m.dispatch_connection(lim, srv, ("127.0.0.1", 54000), None)
            self.assertFalse(ok)
            self.assertEqual(lim.snapshot(), (0, 1), "启动失败也必须回收槽位")
            self.assertEqual(lim.stats()["released_total"], 1)
            cli.settimeout(2)
            self.assertEqual(cli.recv(16), b"", "启动失败的连接必须关闭")
            # 回收后下一条仍能准入（旧版会永久漏槽）。
            again = lim.acquire()
            self.assertIsNotNone(again)
            lim.release(again)
            snap = m.METRICS.snapshot()
        finally:
            m.threading.Thread = orig_thread
            m.log = orig_log
            srv.close()
            cli.close()
        self.assertEqual(snap["rejects_by_reason"].get("cannot-start-handler"), 1)
        self.assertTrue(any("reason=cannot-start-handler" in line for line in lines))


    def test_admission_counts_connections_not_unrelated_threads(self):
        """起 40 个无关线程后仍恰好准入 24 条：准入不得看 active_count()。"""
        lim = m.ConnLimiter(24)
        stop = threading.Event()
        noise = [threading.Thread(target=stop.wait, daemon=True)
                 for _ in range(40)]
        for th in noise:
            th.start()
        socks = []
        tokens = []
        try:
            for i in range(24):
                srv, cli = socket.socketpair()
                socks.append((srv, cli))
                tok = m.admit_connection(lim, ("127.0.0.1", 51000 + i), srv)
                self.assertIsNotNone(
                    tok, "第 %d 条不得因无关线程数被拒" % (i + 1))
                tokens.append(tok)
            srv, cli = socket.socketpair()
            socks.append((srv, cli))
            self.assertIsNone(m.admit_connection(lim, ("127.0.0.1", 51999), srv))
        finally:
            stop.set()
            for th in noise:
                th.join(2)
            for srv, cli in socks:
                srv.close()
                cli.close()
            for t in tokens:
                lim.release(t)
        self.assertEqual(lim.snapshot(), (0, 24))


class _HandleFixture(unittest.TestCase):
    """handle 集成测试基座：真实 subprocess 做假 MCP_BIN，socketpair 做连接。"""

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix="relay-conn-limit-")
        self.addCleanup(self.tmp.cleanup)
        self._saved = (m.SECRET_FILE, m.LOG_FILE, m.MCP_BIN, m.resolve_executor,
                       m.FIRST_FRAME_TIMEOUT, m.LAZY_SPAWN)
        self.addCleanup(self._restore)
        secret_path = os.path.join(self.tmp.name, "secret")
        with open(secret_path, "w") as f:
            f.write(SECRET + "\n")
        m.SECRET_FILE = secret_path
        m.LOG_FILE = os.path.join(self.tmp.name, "relay.log")
        m.resolve_executor = lambda: ""
        # 假 MCP：读一行、原样回一行、然后退出（模拟 child 先于 client 结束）。
        fake = os.path.join(self.tmp.name, "fake-mcp")
        with open(fake, "w") as f:
            f.write("#!/usr/bin/env python3\n"
                    "import sys\n"
                    "line = sys.stdin.readline()\n"
                    "if line:\n"
                    "    sys.stdout.write(line); sys.stdout.flush()\n")
        os.chmod(fake, 0o755)
        m.MCP_BIN = fake
        self.errlog = open(os.path.join(self.tmp.name, "child.log"), "ab", buffering=0)
        self.addCleanup(self.errlog.close)

    def _restore(self):
        (m.SECRET_FILE, m.LOG_FILE, m.MCP_BIN, m.resolve_executor,
         m.FIRST_FRAME_TIMEOUT, m.LAZY_SPAWN) = self._saved

    def _run_handle(self, header, payload=b""):
        """起一对 socketpair，跑 handle 线程；返回 (client, limiter, thread)。"""
        cli, srv = socket.socketpair()
        lim = m.ConnLimiter(1)
        tok = lim.acquire()
        self.assertIsNotNone(tok)
        real_popen = subprocess.Popen

        def popen_no_cwd(*a, **kw):
            kw.pop("cwd", None)  # handle 写死 cwd=/home/collin，测试机不一定有
            return real_popen(*a, **kw)

        orig_popen = subprocess.Popen
        subprocess.Popen = popen_no_cwd
        self.addCleanup(lambda: setattr(subprocess, "Popen", orig_popen))
        cli.sendall(json.dumps(header).encode() + b"\n" + payload)
        th = threading.Thread(target=m.handle,
                              args=(srv, ("127.0.0.1", 40000), self.errlog, lim, tok),
                              daemon=True)
        th.start()
        return cli, lim, th

    def _wait_threads_back(self, baseline, timeout=5):
        deadline = time.time() + timeout
        while time.time() < deadline:
            if threading.active_count() <= baseline:
                return True
            time.sleep(0.05)
        return threading.active_count() <= baseline


class HandleRecycleTest(_HandleFixture):
    def test_bad_secret_releases_slot(self):
        baseline = threading.active_count()
        cli, lim, th = self._run_handle(
            {"secret": "wrong", "args": VALID_ARGS})
        try:
            th.join(5)
            self.assertFalse(th.is_alive(), "handle 早退路径应迅速结束")
            self.assertEqual(lim.snapshot(), (0, 1), "bad secret 也必须回收槽位")
            self.assertTrue(self._wait_threads_back(baseline))
        finally:
            cli.close()

    def test_child_exit_client_stays_open_releases_slot_and_pump(self):
        """泄漏核心场景：child 回一行后退出，client 不断开也不再发数据。

        旧版：pump 阻塞在 conn.recv，handle join(2s) 超时后仅 conn.close()，
        唤不醒 pump，线程与名额滞留。新版 shutdown(RDWR) 必须唤醒并回收。
        """
        baseline = threading.active_count()
        cli, lim, th = self._run_handle(
            {"secret": SECRET, "args": VALID_ARGS}, payload=b"hello-mcp\n")
        try:
            cli.settimeout(5)
            got = b""
            while b"\n" not in got:
                chunk = cli.recv(4096)
                self.assertTrue(chunk, "child 应先回 echo")
                got += chunk
            self.assertEqual(got, b"hello-mcp\n")
            # client 故意保持打开；handle 必须自己收尾而不是等 client 关。
            th.join(5)
            self.assertFalse(th.is_alive(), "child 退出后 handle 应收尾（pump 被唤醒）")
            self.assertEqual(lim.snapshot(), (0, 1), "槽位必须及时回收")
            self.assertTrue(self._wait_threads_back(baseline),
                            "pump 线程不得滞留（active_count=%d baseline=%d）"
                            % (threading.active_count(), baseline))
        finally:
            cli.close()
            th.join(5)

    def test_child_spawn_resource_limit_releases_slot(self):
        baseline = threading.active_count()
        m.METRICS.reset()
        cli, srv = socket.socketpair()
        lim = m.ConnLimiter(1)
        tok = lim.acquire()
        cli.sendall(json.dumps({"secret": SECRET, "args": VALID_ARGS}).encode() +
                    b"\nhello\n")
        with mock.patch.object(subprocess, "Popen",
                               side_effect=OSError(errno.EMFILE, "Too many open files")):
            th = threading.Thread(
                target=m.handle,
                args=(srv, ("127.0.0.1", 56000), self.errlog, lim, tok),
                daemon=True)
            th.start()
            try:
                th.join(5)
                self.assertFalse(th.is_alive())
                self.assertEqual(lim.snapshot(), (0, 1))
                self.assertTrue(self._wait_threads_back(baseline))
            finally:
                cli.close()
                srv.close()
                th.join(2)
        snap = m.METRICS.snapshot()
        self.assertEqual(snap["rejects_by_reason"].get("child-spawn-resource-limit"), 1)

    def test_partial_first_frame_times_out_without_spawning_child(self):
        baseline = threading.active_count()
        self.tmp_marker = os.path.join(self.tmp.name, "partial-spawned")
        fake = os.path.join(self.tmp.name, "marker-mcp")
        with open(fake, "w") as f:
            f.write("#!/usr/bin/env python3\nopen(%r,'w').write('x')\n" % self.tmp_marker)
        os.chmod(fake, 0o755)
        m.MCP_BIN = fake
        m.FIRST_FRAME_TIMEOUT = 0.25
        m.LAZY_SPAWN = True
        cli, srv = socket.socketpair()
        lim = m.ConnLimiter(1)
        tok = lim.acquire()
        th = threading.Thread(
            target=m.handle,
            args=(srv, ("127.0.0.1", 55000), self.errlog, lim, tok),
            daemon=True)
        th.start()
        try:
            cli.sendall(json.dumps({"secret": SECRET, "args": VALID_ARGS}).encode() +
                        b"\n{\"jsonrpc\":" )  # 半行首帧
            started = time.monotonic()
            th.join(2)
            self.assertFalse(th.is_alive(), "半行首帧必须按累计期限回收")
            self.assertLess(time.monotonic() - started, 1.3)
            self.assertEqual(lim.snapshot(), (0, 1))
            self.assertFalse(os.path.exists(self.tmp_marker), "半行首帧不得启动 child")
            self.assertTrue(self._wait_threads_back(baseline))
        finally:
            cli.close()
            srv.close()
            th.join(2)
        self.assertEqual(
            m.METRICS.snapshot()["rejects_by_reason"].get("first-frame-timeout"), 1)


if __name__ == "__main__":
    unittest.main(verbosity=2)
