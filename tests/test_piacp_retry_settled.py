#!/usr/bin/env python3
"""pi-acp bundle 自动重试收尾回归测试（离线，不触网）。

背景：重试退避期误发 turn_end
----------------------------
pi 1.8.0 对可重试的上游失败自动重试（`Retrying attempt N/8`，退避 10/20/30s）。
退避期间 pi 不产生 `agent_start`/`turn_start`，而 bundle a5d02238 的
`agent_end` 2s 空闲兜底会在这段静默里 settle `session/prompt`，于是监督层在
pi 仍在重试时就看到 `turn_end`（stopReason=end_turn/empty），随后转录继续增长、
工具继续真跑，会话被误判中断。

测试手段
--------
用 ``tests/fixtures/piacp_mock_pi.mjs`` 冒充 `pi --mode rpc`：它按场景文件回放
真实抓取到的 pi 事件流（`agent_end{willRetry}` / `auto_retry_start` /
`auto_retry_end` 的字段名与顺序均取自 pi 1.5.2 与 1.8.0 的实测），bundle 通过
`PI_ACP_PI_COMMAND` 指向它；测试再以 ACP NDJSON 驱动 bundle，测量
`session/prompt` 的完成时机与 ACP 通知内容。

断言（双版本矩阵 × 场景）：

* recover ：退避窗口内零 turn_end（prompt 不提前完成）；恢复后恰好一次正常收尾，
             退避期的 "Retrying (attempt N/M …)" 通知在收尾之前出现。
* exhaust ：重试耗尽时不得静默以 empty/end_turn 收尾——必须产出可见错误文本
             （`_meta.piAcp.error.kind == "auto_retry_exhausted"`）。
* wedged  ：pi 卡在重试里不再有任何事件时，看门狗以可见错误收尾，不永久挂起。
* settled ：退避窗口内到达的 agent_settled（retryPending）不得 settle；
             retry 恢复并再次 agent_settled 后恰好 settle 一次（end_turn）。
* noretry ：普通成功回合行为不变（单次 end_turn，无错误文本）。
* terminal_error ：终局错误（stopReason=error）必须以 JSON-RPC error（code -32603）
             拒绝 session/prompt，message 带供应商错误原文，错误文本 chunk 仍在转录里；
             绝不得以 result {stopReason:"error"} 收尾（codeg 反序列化会崩）。
* empty  ：stopReason=empty 在响应构建处映射 end_turn（empty 不在 ACP 合法集）。
* error_cancel ：终局错误与 session/cancel 并发时 settle 为合法值 cancelled。

bundle 来源：默认取仓内 ``artifacts/piacp-bundle/pi-acp-pkg.cjs``（本分支重建的
修复版），可用环境变量 ``PIACP_BUNDLE`` 指向其它 bundle；``PIACP_BUNDLE_BASE``
给出旧 bundle 时，额外的回归对照会验证旧版确实在退避期提前收尾（证明用例有效）。
"""

from __future__ import annotations

import os
import shutil
import sys
import tempfile
import unittest
from pathlib import Path

REPO = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(Path(__file__).resolve().parent))

from piacp_acp_client import NODE, AcpRun, run_acp_prompt  # noqa: E402

FIXTURES = REPO / "tests" / "fixtures"
SCENARIOS = FIXTURES / "piacp-retry"
MOCK_PI = FIXTURES / "piacp_mock_pi.mjs"
DEFAULT_BUNDLE = REPO / "artifacts" / "piacp-bundle" / "pi-acp-pkg.cjs"

BUNDLE = Path(os.environ.get("PIACP_BUNDLE") or DEFAULT_BUNDLE)
BUNDLE_BASE = os.environ.get("PIACP_BUNDLE_BASE") or ""

# Scenario milestone used by the timing assertions (see the fixture files).
FIRST_BACKOFF_MS = 3000  # longer than the bundle's 2s agent_end idle fallback


def run_mock_scenario(bundle: Path, scenario: Path, **kwargs) -> AcpRun:
    """Run one scripted pi event stream through `bundle` over ACP."""
    env = {"PIACP_MOCK_SCENARIO": str(scenario), **(kwargs.pop("extra_env", None) or {})}
    return run_acp_prompt(bundle, pi_command=MOCK_PI, extra_env=env, **kwargs)


@unittest.skipUnless(NODE, "node is required to drive the pi-acp bundle")
class PiAcpRetrySettledTests(unittest.TestCase):
    """退避期不得收尾 / 耗尽必须可见 / 卡死有看门狗（双版本矩阵）。"""

    def setUp(self) -> None:
        if not BUNDLE.exists():
            self.skipTest(f"bundle not found: {BUNDLE}")
        self.tmp = Path(tempfile.mkdtemp(prefix="piacp-retry-"))

    def tearDown(self) -> None:
        shutil.rmtree(self.tmp, ignore_errors=True)

    def _run(self, bundle: Path, scenario_name: str, **kwargs) -> AcpRun:
        return run_mock_scenario(bundle, SCENARIOS / scenario_name, cwd=str(self.tmp), **kwargs)

    # -- recover: 退避期零 turn_end，恢复后单次正常收尾 ---------------------
    def _assert_recovered(self, run: AcpRun, marker: str) -> None:
        self.assertLess(run.elapsed_ms, 30000, "prompt should not hang")
        self.assertGreaterEqual(
            int(run.elapsed_ms), FIRST_BACKOFF_MS - 200,
            f"session/prompt completed after {run.elapsed_ms:.0f}ms — i.e. inside the "
            "auto-retry backoff window (turn_end leaked mid-retry)",
        )
        self.assertEqual(run.stop_reason, "end_turn")
        self.assertIn(marker, run.transcript, "recovered assistant text missing")
        self.assertIn("Retrying (attempt 1/8", run.transcript,
                      "retry notification missing from the transcript")
        self.assertEqual(run.error_metas(), [], "recovered turn must not report an error")
        self.assertNotIn("auto-retry exhausted", run.transcript)

    def test_retry_recover_pi180(self) -> None:
        self._assert_recovered(self._run(BUNDLE, "recover_180.json"), "STUB-OK-RECOVERED")

    def test_retry_recover_pi152(self) -> None:
        self._assert_recovered(self._run(BUNDLE, "recover_152.json"), "STUB-OK-RECOVERED-152")

    # -- exhaust: 耗尽时错误可见，不得 empty/静默 ---------------------------
    def _assert_exhaust_visible(self, run: AcpRun, attempts: str) -> None:
        self.assertLess(run.elapsed_ms, 30000, "prompt should not hang")
        self.assertGreaterEqual(int(run.elapsed_ms), FIRST_BACKOFF_MS - 200)
        # Exhaustion is a terminal error: the adapter must reject the prompt
        # with a JSON-RPC error (code -32603) instead of a result frame, so
        # codeg never sees an illegal stopReason ("error"). The visible error
        # chunk and the auto_retry_exhausted meta stay in the transcript.
        self.assertIsNone(run.stop_reason,
                          f"exhausted turn must not return a result frame, got {run.raw_response}")
        raw = run.raw_response or {}
        self.assertNotIn("result", raw, "exhausted turn must not carry a result frame")
        err = raw.get("error") or {}
        self.assertEqual(err.get("code"), -32603,
                         f"expected JSON-RPC internal error (-32603), got {err}")
        self.assertIn("auto-retry exhausted", run.transcript,
                      "retry exhaustion must be visible in the transcript")
        self.assertIn(attempts, run.transcript)
        metas = run.error_metas()
        self.assertEqual(len(metas), 1, f"expected exactly one error meta, got {metas}")
        self.assertEqual(metas[0].get("kind"), "auto_retry_exhausted")
        self.assertIn("overloaded", str(metas[0].get("message")))

    def test_retry_exhaust_visible_pi180(self) -> None:
        self._assert_exhaust_visible(self._run(BUNDLE, "exhaust_180.json"), "8/8")

    def test_retry_exhaust_visible_pi152(self) -> None:
        self._assert_exhaust_visible(self._run(BUNDLE, "exhaust_152.json"), "2/2")

    # -- wedged: 重试卡死时看门狗可见收尾，不永久挂起 ----------------------
    def test_wedged_retry_settles_via_watchdog(self) -> None:
        run = self._run(BUNDLE, "wedged_180.json",
                        extra_env={"PI_ACP_RETRY_WATCHDOG_MS": "1200"},
                        hard_timeout_s=15.0)
        self.assertLess(run.elapsed_ms, 10000, "watchdog must break the hang")
        self.assertGreaterEqual(int(run.elapsed_ms), 1200)
        self.assertIn("auto-retry exhausted", run.transcript)
        metas = run.error_metas()
        self.assertEqual(len(metas), 1)
        self.assertEqual(metas[0].get("kind"), "auto_retry_exhausted")

    # -- settled-in-backoff: agent_settled 到达时 retry 尚 pending 必须抑制收尾 --
    def test_settled_inside_retry_backoff_suppressed(self) -> None:
        run = self._run(BUNDLE, "settled_in_backoff_180.json")
        # Spurious agent_settled at ~110ms (inside backoff, retryPending) must
        # not settle: prompt completion must wait for the retry resolution.
        self.assertLess(run.elapsed_ms, 30000, "prompt should not hang")
        self.assertGreaterEqual(
            int(run.elapsed_ms), FIRST_BACKOFF_MS - 200,
            f"session/prompt completed after {run.elapsed_ms:.0f}ms — the "
            "spurious agent_settled inside the backoff window settled the turn",
        )
        # Exactly one settle, and it is the clean end_turn after recovery.
        self.assertEqual(run.stop_reason, "end_turn")
        prompt_responses = [m for m in run.lines if m.get("id") == 3 and "result" in m]
        self.assertEqual(len(prompt_responses), 1,
                         f"expected exactly one session/prompt completion, got {len(prompt_responses)}")
        self.assertIn("STUB-SETTLED-GUARD-OK", run.transcript)
        self.assertIn("Retrying (attempt 1/8", run.transcript,
                      "retry notification missing from the transcript")
        self.assertEqual(run.error_metas(), [], "recovered turn must not report an error")
        self.assertNotIn("auto-retry exhausted", run.transcript)

    # -- control: 无重试的普通回合不受影响 --------------------------------
    def test_plain_turn_unaffected(self) -> None:
        run = self._run(BUNDLE, "noretry_180.json")
        self.assertLess(run.elapsed_ms, 5000)
        self.assertEqual(run.stop_reason, "end_turn")
        self.assertIn("PLAIN-OK", run.transcript)
        self.assertEqual(run.error_metas(), [])

    # -- terminal error: 终局错误必须走 JSON-RPC error，不得走 result -----
    def test_terminal_error_becomes_jsonrpc_error(self) -> None:
        run = self._run(BUNDLE, "terminal_error_180.json")
        self.assertLess(run.elapsed_ms, 10000, "prompt should not hang")
        # No result frame: codeg only accepts the ACP stopReason set, and
        # "error" is not in it.
        self.assertIsNone(run.stop_reason,
                          f"terminal error must not return a result frame, got {run.raw_response}")
        raw = run.raw_response or {}
        self.assertNotIn("result", raw, "terminal error must not carry a result frame")
        err = raw.get("error") or {}
        self.assertEqual(err.get("code"), -32603,
                         f"expected JSON-RPC internal error (-32603), got {err}")
        # Provider error原文 must survive for the pump to classify.
        self.assertIn("inference_blocked", str(err.get("message")),
                      f"error message must carry provider text, got {err.get('message')}")
        # The error text chunk stays visible in the transcript.
        self.assertIn("Pi agent ended with an error", run.transcript)
        self.assertIn("inference_blocked", run.transcript)
        self.assertEqual(run.error_metas(), [],
                         "terminal error path must not emit the auto_retry_exhausted meta")

    # -- empty: 空回合映射 end_turn（empty 不在 ACP 合法集）---------------
    def test_empty_maps_to_end_turn(self) -> None:
        run = self._run(BUNDLE, "empty_180.json")
        self.assertLess(run.elapsed_ms, 10000, "prompt should not hang")
        self.assertEqual(run.stop_reason, "end_turn",
                         f"empty must map to end_turn, got {run.raw_response}")
        self.assertEqual(run.error_metas(), [])

    # -- error+cancel: 并发 cancel 必须以合法值 cancelled 收尾 -------------
    def test_error_with_cancel_settles_cancelled(self) -> None:
        run = self._run(BUNDLE, "error_cancel_180.json", cancel_after_ms=150)
        self.assertLess(run.elapsed_ms, 10000, "prompt should not hang")
        self.assertEqual(run.stop_reason, "cancelled",
                         f"cancel must win the race and settle cancelled, got {run.raw_response}")
        raw = run.raw_response or {}
        self.assertNotIn("error", raw, "cancelled turn must not be a JSON-RPC error")

    # -- 旧 bundle 对照（可选）：证明用例能抓到退避期误收尾 ----------------
    @unittest.skipUnless(BUNDLE_BASE, "set PIACP_BUNDLE_BASE to the pre-fix bundle")
    def test_pre_fix_bundle_settles_inside_backoff(self) -> None:
        base = Path(BUNDLE_BASE)
        self.assertTrue(base.exists(), base)
        run = self._run(base, "recover_180.json")
        # The bug: session/prompt completes within ~2s (agent_end idle fallback),
        # long before the retry actually resumed and produced text.
        self.assertLess(run.elapsed_ms, FIRST_BACKOFF_MS,
                        "pre-fix bundle unexpectedly waited for the retry")
        self.assertNotIn("STUB-OK-RECOVERED", run.transcript,
                         "pre-fix bundle should have settled before the retry output")


if __name__ == "__main__":
    unittest.main(verbosity=2)
