#!/usr/bin/python3
"""mcp-relay 第二部署内存优化单测：缓冲/线程栈/懒 spawn。

Run: python3 deploy/test_codeg_mcp_relay_memtune.py
"""
import importlib.util
import json
import os
import socket
import tempfile
import threading
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
spec = importlib.util.spec_from_file_location(
    "relay", os.path.join(HERE, "codeg-mcp-relay.py"))
m = importlib.util.module_from_spec(spec)
spec.loader.exec_module(m)

SECRET = "test-secret-for-memtune"
VALID_ARGS = ["--parent-connection-id", "conn-1",
              "--socket-path", "/tmp/codeg-delegation-test",
              "--token", "12345678", "--parent-pid", "4242"]


class ParseMemtuneTest(unittest.TestCase):
    def test_io_buf_default_and_bounds(self):
        self.assertEqual(m.IO_BUF, 32 * 1024)
        self.assertEqual(m.parse_io_buf(None), 32 * 1024)
        self.assertEqual(m.parse_io_buf(""), 32 * 1024)
        self.assertEqual(m.parse_io_buf("bad"), 32 * 1024)
        self.assertEqual(m.parse_io_buf("0"), 32 * 1024)
        self.assertEqual(m.parse_io_buf("1"), 4096)
        self.assertEqual(m.parse_io_buf("65536"), 65536)
        self.assertEqual(m.parse_io_buf("99999999"), 1024 * 1024)

    def test_thread_stack_default_and_bounds(self):
        self.assertEqual(m.parse_thread_stack(None), 512 * 1024)
        self.assertEqual(m.parse_thread_stack("1"), 128 * 1024)
        self.assertEqual(m.parse_thread_stack("1048576"), 1024 * 1024)
        self.assertEqual(m.parse_thread_stack("99999999"), 8 * 1024 * 1024)

    def test_bool_flag(self):
        self.assertTrue(m.parse_bool_flag(None, True))
        self.assertFalse(m.parse_bool_flag(None, False))
        for v in ("0", "false", "NO", "off"):
            self.assertFalse(m.parse_bool_flag(v, True), v)
        for v in ("1", "true", "YES", "on"):
            self.assertTrue(m.parse_bool_flag(v, False), v)
        self.assertTrue(m.parse_bool_flag("junk", True))


class LazySpawnTest(unittest.TestCase):
    def test_client_close_before_first_frame_does_not_spawn(self):
        tmp = tempfile.TemporaryDirectory(prefix="relay-memtune-")
        self.addCleanup(tmp.cleanup)
        secret_path = os.path.join(tmp.name, "secret")
        with open(secret_path, "w") as f:
            f.write(SECRET + "\n")
        marker = os.path.join(tmp.name, "spawned")
        fake = os.path.join(tmp.name, "fake-mcp")
        with open(fake, "w") as f:
            f.write("#!/usr/bin/env python3\n"
                    "open(%r, 'w').write('spawned')\n"
                    "import sys\n"
                    "sys.stdin.read()\n" % marker)
        os.chmod(fake, 0o755)
        saved = (m.SECRET_FILE, m.LOG_FILE, m.MCP_BIN, m.resolve_executor,
                 m.LAZY_SPAWN, m.log)
        self.addCleanup(lambda: setattr(m, "SECRET_FILE", saved[0]))
        self.addCleanup(lambda: setattr(m, "LOG_FILE", saved[1]))
        self.addCleanup(lambda: setattr(m, "MCP_BIN", saved[2]))
        self.addCleanup(lambda: setattr(m, "resolve_executor", saved[3]))
        self.addCleanup(lambda: setattr(m, "LAZY_SPAWN", saved[4]))
        self.addCleanup(lambda: setattr(m, "log", saved[5]))
        m.SECRET_FILE = secret_path
        m.LOG_FILE = os.path.join(tmp.name, "relay.log")
        m.MCP_BIN = fake
        m.resolve_executor = lambda: ""
        m.LAZY_SPAWN = True
        m.log = lambda *a, **kw: None
        cli, srv = socket.socketpair()
        lim = m.ConnLimiter(1)
        tok = lim.acquire()
        th = threading.Thread(target=m.handle,
                              args=(srv, ("127.0.0.1", 41000), None, lim, tok),
                              daemon=True)
        cli.sendall(json.dumps({"secret": SECRET, "args": VALID_ARGS}).encode() + b"\n")
        th.start()
        cli.close()
        th.join(5)
        self.assertFalse(th.is_alive(), "lazy spawn 遇客户端 EOF 应退出")
        self.assertEqual(lim.snapshot(), (0, 1), "槽位必须回收")
        self.assertFalse(os.path.exists(marker), "首帧前不得 spawn 子进程")


if __name__ == "__main__":
    unittest.main(verbosity=2)
