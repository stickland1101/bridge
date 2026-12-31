import importlib.util, io, time, unittest
from contextlib import redirect_stdout
from pathlib import Path
spec = importlib.util.spec_from_file_location("gg", Path(__file__).with_name("green_gate_ci.py"))
gg = importlib.util.module_from_spec(spec); spec.loader.exec_module(gg)
class RunTimeout(unittest.TestCase):
    def test_timeout_bounded_124(self):
        buf = io.StringIO(); t0 = time.time()
        with redirect_stdout(buf):
            r = gg.run("sleep 5", timeout=1, stage="mutation")
        self.assertLess(time.time()-t0, 4)
        self.assertEqual(r["rc"], 124)
        self.assertIn("TIMEOUT", r["out"])
        self.assertIn("mutation", buf.getvalue())
    def test_fast_cmd_ok_and_progress(self):
        buf = io.StringIO()
        with redirect_stdout(buf):
            r = gg.run("echo hi", timeout=10, stage="build")
        self.assertEqual(r["rc"], 0); self.assertIn("hi", r["out"])
        self.assertIn("build", buf.getvalue())
class MutationCmd(unittest.TestCase):
    def test_diff_mode_default(self):
        cmd = gg.mutation_cmd("abc123", 90.0, [], ["./internal/dash"])
        self.assertIn("gremlins unleash --diff abc123", cmd)
        self.assertIn("--timeout-coefficient 2", cmd)
        self.assertIn("--threshold-efficacy 90.0", cmd)
        # diff 模式带改动包 positional 限 walk, 防整仓 coverage 基线被存量红包拖死 rc1
        self.assertTrue(cmd.endswith("./internal/dash"))
    def test_explicit_pkgs_no_diff(self):
        cmd = gg.mutation_cmd("abc123", 85.0, ["./internal/verdict"])
        self.assertNotIn("--diff", cmd)
        self.assertTrue(cmd.endswith("./internal/verdict"))
    def test_exit20_skipped_not_fail(self):
        self.assertEqual(gg.mutation_status(20), "skipped")
        self.assertEqual(gg.mutation_status(0), "pass")
        self.assertEqual(gg.mutation_status(124), "timeout")
        self.assertEqual(gg.mutation_status(1), "fail")
class GateMode(unittest.TestCase):
    def test_fast_skips_mutation(self):
        self.assertFalse(gg.mutation_enabled("fast"))
        self.assertTrue(gg.mutation_enabled("full"))
        self.assertTrue(gg.mutation_enabled(""))
class WorkflowStructure(unittest.TestCase):
    wf = (Path(__file__).parent.parent / "workflows" / "green-gate.yml").read_text()
    def test_fast_job_no_mutation(self):
        fast = self.wf.split("green-gate-full:")[0]
        self.assertIn("green-gate-fast-summary:", fast)
        self.assertIn("GATE_MODE: fast", fast)
        self.assertNotIn("GATE_MODE: full", fast)
    def test_full_job_has_mutation(self):
        full = self.wf.split("green-gate-full:")[1]
        self.assertIn("GATE_MODE: full", full)
        self.assertIn("pull_request", self.wf)
    def test_cache_on(self):
        self.assertIn("cache: true", self.wf)
        self.assertIn("actions/cache@", self.wf)
        self.assertIn("go-build", self.wf)
        self.assertIn("go/pkg/mod", self.wf)
        self.assertIn("go/bin/gremlins", self.wf)
    def test_fast_parallel_jobs_summary(self):
        for stage in ("build", "vet", "test", "property"):
            self.assertIn(f"green-gate-fast-{stage}:", self.wf)
            self.assertIn(f"GATE_STAGE: {stage}", self.wf)
        self.assertIn("green-gate-fast-summary:", self.wf)
        self.assertIn("needs: [green-gate-fast-build, green-gate-fast-vet, green-gate-fast-test, green-gate-fast-property]", self.wf)
class Shard(unittest.TestCase):
    def test_shard_partition_complete_disjoint(self):
        pkgs = [f"./internal/p{i}" for i in range(20)]
        parts = [gg.shard_pkgs(pkgs, f"{i}/4") for i in range(4)]
        self.assertEqual(sorted(sum(parts, [])), sorted(pkgs))
        self.assertEqual(gg.shard_pkgs(pkgs, ""), pkgs)
    def test_workflow_test_matrix(self):
        self.assertIn("shard: [0, 1, 2, 3, 4, 5, 6, 7]", WorkflowStructure.wf)
        self.assertIn("TEST_SHARD:", WorkflowStructure.wf)
class CandFirst(unittest.TestCase):
    def test_needs_base_only_on_findings(self):
        self.assertFalse(gg.needs_base([]))
        self.assertTrue(gg.needs_base(["x"]))
class GateStage(unittest.TestCase):
    def test_stage_valid(self):
        for s in ("build", "vet", "test", "property", ""):
            self.assertTrue(gg.stage_valid(s))
        self.assertFalse(gg.stage_valid("mutation"))
class ExtraGates(unittest.TestCase):
    # trunk-gate-11/tdd-rigor-3: full ci-envelope must carry trunk/skip/python fields
    def test_gate_functions_exist(self):
        for name in ("changed_py_tests","skip_cover_gate","trunk_drills_gate","_wiring"):
            self.assertTrue(hasattr(gg,name),name)
    def test_envelope_fields_wired(self):
        src=Path(__file__).with_name("green_gate_ci.py").read_text()
        for field in ('"python_tests"','"skip_cover"','"trunk_gate_11"','"wiring"'):
            self.assertIn(field,src)
    def test_workflow_enforce_env(self):
        wf=WorkflowStructure.wf
        self.assertIn("SKIP_COVER_ENFORCE",wf)
        self.assertIn("SKIP_COVER_BUDGET",wf)

class ChangedPyTests(unittest.TestCase):
    def test_deleted_files_excluded(self):
        # run52799933838: base...HEAD diff含已删scripts/trunk/test_*.py, 运行rc2误红
        orig=gg.run
        gg.run=lambda *a,**k: {"out":".github/scripts/test_green_gate_ci.py\nscripts/trunk/test_trunk_hook.py\n","rc":0}
        try:
            self.assertEqual(gg.changed_py_tests("base"),
                [".github/scripts/test_green_gate_ci.py"])
        finally:
            gg.run=orig

class BaseDiff(unittest.TestCase):
    def test_base_run_reachable(self):
        # run52806614640: base差分块在return后不可达, flake恒new_fail
        src=Path(__file__).with_name("green_gate_ci.py").read_text()
        self.assertNotIn("return 1\n        with ThreadPoolExecutor",src)
        self.assertIn("base_vet, base_test =",src)

class SerialTestStage(unittest.TestCase):
    def test_cand_test_not_parallel_with_vet_property(self):
        # acp-remote timing测在vet+test+property三路并行负载下flake
        src=Path(__file__).with_name("green_gate_ci.py").read_text()
        self.assertNotIn('"cand_test": ("go test ./..."',src)
        self.assertIn('cand_test = run("go test ./..."',src)

class PropertyStatus(unittest.TestCase):
    # tdd-rigor-4 (pr354重做): go test -run Property ./... 多数包无匹配测,
    # 输出含 "no tests to run" 不等于全 skipped; 任一包真跑过即 pass
    def test_mixed_ok_pass(self):
        out = ("ok  \tgithub.com/x/internal/a\t0.01s [no tests to run]\n"
               "testing: warning: no tests to run\n"
               "ok  \tgithub.com/x/internal/verdict\t1.23s\n")
        self.assertEqual(gg.property_status(0, out), "pass")
    def test_all_no_tests_skipped(self):
        out = ("ok  \tgithub.com/x/internal/a\t0.01s [no tests to run]\n"
               "ok  \tgithub.com/x/internal/b\t0.02s [no tests to run]\n")
        self.assertEqual(gg.property_status(0, out), "skipped")
        self.assertEqual(gg.property_status(0, ""), "skipped")
        self.assertEqual(gg.property_status(0, None), "skipped")
    def test_rc_nonzero_fail(self):
        out = "ok  \tgithub.com/x/internal/verdict\t1.23s\nFAIL\n"
        self.assertEqual(gg.property_status(1, out), "fail")
    def test_wiring_single_point(self):
        src = Path(__file__).with_name("green_gate_ci.py").read_text()
        self.assertIn("property_status(prop", src)
if __name__ == "__main__":
    unittest.main()


class VetFindings(unittest.TestCase):
    def test_vet_prefix_compile_error(self):
        out = ("# github.com/x/internal/sessionguard\n"
               "vet: internal/sessionguard/guard_test.go:9:9: undefined: Redact\n")
        self.assertEqual(gg.vet_findings(out),
            ["internal/sessionguard/guard_test.go: undefined: Redact"])
