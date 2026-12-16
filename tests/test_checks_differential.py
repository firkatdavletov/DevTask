"""Compare mandatory checks and repair checkpoints with the Python workflow."""
from contextlib import contextmanager
import json
import os
import sys
import unittest

from test_branch_review_differential import TRACE
from test_check_repairs import CHECK_SCRIPT, FAKE_CODEX
from test_differential import INPUT_ARGS, PYTHON_CLI
from test_run_differential import RUN, RunComparison, fixture


CHECK_MUTATIONS = """
if name == "second":
    mode = os.environ.get("CHECK_MODE")
    if mode == "new-file":
        Path("app/generated.txt").write_text("generated")
    if mode == "branch":
        subprocess.run([os.environ["REAL_GIT"], "switch", "-c", "unexpected"], check=True)
    if mode == "head":
        subprocess.run([os.environ["REAL_GIT"], "commit", "--allow-empty", "-m", "unexpected"], check=True)
    if mode == "interrupt":
        import signal
        os.kill(os.getppid(), signal.SIGINT)
        time.sleep(3)
"""


def check_fixture(root, key, *, budget=3, check_timeout=10, **options):
    fixture(root, key, **(options | {"empty_setup": True}))
    script = root / "check.py"
    script.write_text(CHECK_SCRIPT.replace('if name in ("setup", "first"):', CHECK_MUTATIONS + '\nif name in ("setup", "first"):'))
    path = root / "settings/config.json"
    config = json.loads(path.read_text())
    commands = [{"name": name, "argv": [sys.executable, str(script), name], "timeout_seconds": check_timeout}
                for name in ("setup", "first", "second")]
    config.update(setup=commands[:1], checks=commands[1:], max_check_fix_iterations=budget, allow_paths=["app/**"])
    path.write_text(json.dumps(config))
    fake = FAKE_CODEX.replace("if context_path.exists():", """if context_path.exists():
    saved, = (root / "runs").glob("*/DEMO-1/state.json")
    (context_path.parent / "checkpoint.json").write_bytes(saved.read_bytes())""")
    fake = fake.replace('if mode == "interrupt":\n    os.kill', '''if mode == "interrupt":
    if os.environ.get("ADD_REPAIR_FILE"):
        Path("app/new.txt").write_text("partially repaired\\n")
    os.kill''')
    (root / "bin/codex").write_text(f"#!{sys.executable}\n" + TRACE + fake)


class CheckComparison(RunComparison):
    prepare_fixture = staticmethod(check_fixture)

    @contextmanager
    def capture_worktree(self, root):
        with super().capture_worktree(root):
            yield
            for name in ("check-calls.jsonl", "rpc-calls.jsonl"):
                path = root / name
                if path.exists():
                    (root / "runs" / name).write_bytes(path.read_bytes())

    def check_names(self, observation):
        return [row["name"] for row in observation["runs/check-calls.jsonl"]]


@unittest.skipUnless(os.getenv("DEV_TASK_GO_BINARY"), "set DEV_TASK_GO_BINARY for check parity")
class CheckDifferentialTest(CheckComparison):
    run_flags = ("--skip-review",)

    def test_repair_saves_evidence_and_runs_all_checks_again(self):
        result = self.compare(outcome=0, phase="verified", env={
            "USAGE_MODE": "complete", "AGENT_LIMITS": '{"coding":["SDK","network"],"check_fix":["SDK","JDK"]}',
        })
        self.assertEqual(self.check_names(result), ["setup", "first", "second", "first", "second"])
        run = result[RUN + "state.json"]
        self.assertEqual(run["check_fix_attempts"], 1)
        self.assertEqual(run["review_fix_attempts"], 0)
        self.assertEqual(run["result"]["manual_checks"], ["Original manual check", "Repair manual check"])
        self.assertEqual(run["result"]["verification_limits"], ["SDK", "network", "JDK"])
        self.assertEqual(run["result"]["summary"], "Original implementation\n\nИсправления checks: Repair summary")
        checkpoint = result[RUN + "attempt-1/check-fix-1/checkpoint.json"]
        self.assertTrue(checkpoint["pending_check_fix"])
        self.assertEqual(checkpoint["check_fix_attempts"], 1)
        self.assertEqual(checkpoint["check_fix_history"][0]["status"], "running")
        self.assertNotIn("last_check_failure", run)
        self.assertIn("checked_tree", run)
        self.assertEqual(result["runs/diff"], result["runs/index"])

    def test_repair_receives_whitespace_and_timeout_logs(self):
        for env, expected_code, expected_name, message in (
            ({"INITIAL_WHITESPACE": "1"}, 2, "git diff --check", "trailing whitespace"),
            ({"CHECK_MODE": "timeout"}, 124, "second", "unresolved BrokenSymbol"),
        ):
            with self.subTest(name=expected_name):
                result = self.compare(outcome=0, phase="verified", check_timeout=1, env=env)
                repair = result["codex-calls.jsonl"][-1]
                self.assertEqual(repair["context"]["checks"][-1]["exit_code"], expected_code)
                self.assertEqual(repair["context"]["checks"][-1]["name"], expected_name)
                self.assertIn(message, repair["logs"][-1])
                if expected_name == "git diff --check":
                    self.assertNotIn("seconds", repair["context"]["checks"][-1])
                    self.assertEqual(self.check_names(result), ["setup", "first", "second"])

    def test_interrupted_partial_repair_resumes_with_original_result(self):
        result = self.compare(outcome=0, phase="verified", earlier=[
            ({"FIX_MODE": "interrupt", "ADD_REPAIR_FILE": "1"}, [], 130, None),
        ])
        saved, stopped = result[RUN + "state.json"], result["runs/step-1.json"]
        self.assertEqual(stopped["check_fix_attempts"], 1)
        self.assertEqual(stopped["result"]["summary"], "Original implementation")
        self.assertEqual(stopped["session_id"], "session-2")
        self.assertEqual(stopped["check_fix_history"][0]["status"], "interrupted")
        self.assertTrue(stopped["pending_check_fix"])
        self.assertEqual(saved["check_fix_attempts"], 2)
        self.assertEqual(saved["check_fix_history"][0], stopped["check_fix_history"][0])
        self.assertIn("app/new.txt", result["codex-calls.jsonl"][-1]["diff"])
        self.assertEqual(self.check_names(result), ["setup", "first", "second", "first", "second"])
        self.assertFalse(saved["pending_check_fix"])
        self.assertNotIn("last_error", saved)

    def test_interrupted_check_keeps_prior_evidence_without_consuming_repair(self):
        result = self.compare(phase="implemented", outcome=130, env={"CHECK_MODE": "interrupt"})
        rows = result[RUN + "attempt-1/checks-0/check.json"]
        self.assertEqual([row["name"] for row in rows], ["first"])
        self.assertNotIn("last_check_failure", result[RUN + "state.json"])
        self.assertEqual(result[RUN + "state.json"]["check_fix_attempts"], 0)

    def test_unchanged_candidate_can_retry_after_environment_fix(self):
        result = self.compare(outcome=0, phase="verified", budget=1, earlier=[
            ({"INITIAL_GOOD": "1", "CHECK_MODE": "always", "FIX_MODE": "blocked"}, [], 1, None),
        ])
        saved, stopped = result[RUN + "state.json"], result["runs/step-1.json"]
        self.assertEqual(saved["check_fix_attempts"], 1)
        self.assertEqual(saved["check_fix_history"], stopped["check_fix_history"])
        self.assertEqual(stopped["check_fix_history"][0]["result"]["blockers"], ["Need SDK configuration"])
        self.assertEqual(stopped["result"]["blockers"], [])
        self.assertEqual([call["stage"] for call in result["codex-calls.jsonl"]], ["planning", "coding", "check_fix"])
        self.assertIn("Повтор обязательных проверок".encode(), result["stdout"])

    def test_exhaustion_keeps_budget_and_latest_logs(self):
        result = self.compare(phase="implemented", budget=1, env={"FIX_MODE": "noop"}, earlier=[
            ({"FIX_MODE": "noop"}, [], 1, None),
        ])
        saved, stopped = result[RUN + "state.json"], result["runs/step-1.json"]
        self.assertEqual(saved["check_fix_attempts"], 1)
        self.assertEqual(saved["check_fix_history"], stopped["check_fix_history"])
        self.assertIn("1/1", saved["last_error"])
        self.assertIn("attempt-2/checks-0/check-2.log", saved["last_check_failure"][-1]["log"])

    def test_rerun_resets_budget_and_keeps_history(self):
        result = self.compare(outcome=0, phase="verified", budget=1, flags=("--rerun",), earlier=[
            ({"FIX_MODE": "noop"}, [], 1, None),
        ])
        saved = result[RUN + "state.json"]
        self.assertEqual(saved["check_fix_attempts"], 1)
        self.assertEqual(len(saved["check_fix_history"]), 2)
        self.assertEqual(saved["cycle_history"][0]["check_fix_attempts"], 1)

    def test_repairs_disabled_and_unavailable_after_commit(self):
        stopped = self.compare(phase="implemented", budget=0)
        self.assertIn("отключено", stopped[RUN + "state.json"]["last_error"])
        self.assertEqual([call["stage"] for call in stopped["codex-calls.jsonl"]], ["planning", "coding"])

        committed = self.compare(phase="committed", budget=1, env={"CHECK_MODE": "always"}, earlier=[
            ({"FIX_MODE": "noop"}, [], 1, "commit"),
        ])
        saved = committed[RUN + "state.json"]
        self.assertIn("После коммита", saved["last_error"])
        self.assertEqual(saved["check_fix_attempts"], 1)
        self.assertNotIn("checked_tree", saved)

    def test_source_and_git_mutations_prevent_repairs(self):
        for mode, message in (
            ("mutate-source", "Проверки изменили"),
            ("mutate-source-fail", "Проверки изменили"),
            ("mutate-index", "Проверки изменили"),
            ("new-file", "Проверки изменили"),
            ("branch", "изменилась рабочая ветка"),
            ("head", "HEAD изменился"),
        ):
            with self.subTest(mode=mode):
                result = self.compare(phase="implemented", env={"CHECK_MODE": mode, "INITIAL_GOOD": "1"})
                saved = result[RUN + "state.json"]
                self.assertIn(message, saved["last_error"])
                self.assertEqual(saved["check_fix_attempts"], 0)
                self.assertNotIn("checked_tree", saved)
                self.assertNotIn("last_check_failure", saved)

    def test_repair_handoff_in_both_directions(self):
        args = (*INPUT_ARGS, "--local-only", "--skip-review")
        for earlier, command in ((PYTHON_CLI, self.go), (self.go, PYTHON_CLI)):
            with self.subTest(command=command):
                result, stderr = self.launch(command, args, [
                    (earlier, {"FIX_MODE": "interrupt", "ADD_REPAIR_FILE": "1"}, [], 130, None),
                ], {}, complexity="medium", timeout=10)
                self.assertEqual(result["exit code"], 0, stderr)
                saved, stopped = result[RUN + "state.json"], result["runs/step-1.json"]
                self.assertEqual(saved["phase"], "verified")
                self.assertEqual(saved["worktree"], stopped["worktree"])
                self.assertEqual(saved["plan_sha256"], stopped["plan_sha256"])
                self.assertEqual(saved["check_fix_attempts"], 2)
                self.assertEqual(saved["check_fix_history"][0], stopped["check_fix_history"][0])
                self.assertEqual(self.check_names(result), ["setup", "first", "second", "first", "second"])
