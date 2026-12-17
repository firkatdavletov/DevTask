"""Compare task workflow stages through the verified checkpoint."""
from contextlib import contextmanager
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import unittest

from test_branch_review_differential import TRACE
from test_differential import INPUT_ARGS, PROGRESS_DURATION, PYTHON_CLI, observe, setup_inputs
from test_workflow import REAL_GIT


RUN = "runs/<repo-key>/DEMO-1/"
LIMIT = "JDK unavailable in the agent sandbox"

DRIVER = """
import json, os, subprocess, sys
from pathlib import Path
earlier, command, final_env, final_flags = map(json.loads, sys.argv[1:5])
root = Path(os.environ["TEST_ROOT"])
for i, (previous, env, flags, code, edit) in enumerate(earlier, 1):
    args = sys.argv[5:]
    if flags and flags[0] in ("run", "publish"):
        args[0], *flags = flags
    result = subprocess.run([*previous, *args, *flags],
                            env=os.environ | env, capture_output=True)
    assert result.returncode == code, (result.returncode, result.stdout, result.stderr)
    path, = (root / "runs").glob("*/DEMO-1/state.json")
    saved = json.loads(path.read_text())
    for suffix, data in (("json", path.read_bytes()), ("stdout", result.stdout), ("stderr", result.stderr)):
        (root / "runs" / f"step-{i}.{suffix}").write_bytes(data)
    if edit in ("remove-review-findings", "source-and-remove-review-findings"):
        del saved["review_result"]["findings"]
        path.write_text(json.dumps(saved))
    if edit == "plan":
        Path(saved["plan_path"]).write_text("changed plan")
    elif edit == "card":
        with (root / "card.md").open("a") as card:
            card.write("New criteria.\\n")
    elif edit in ("source", "source-and-remove-review-findings"):
        Path(saved["worktree"], "app", "extra.txt").write_text("manual improvement\\n")
    elif edit == "commit":
        git = [os.environ["REAL_GIT"], "-C", saved["worktree"]]
        subprocess.run([*git, "commit", "-m", "Candidate"], check=True, capture_output=True)
        saved.update(phase="committed", commit_sha=subprocess.check_output([*git, "rev-parse", "HEAD"], text=True).strip())
        path.write_text(json.dumps(saved))
raise SystemExit(subprocess.call([*command, *sys.argv[5:], *final_flags], env=os.environ | final_env))
"""

SETUP = """
import os, sys, time
from pathlib import Path
assert os.environ["SETUP_ENV"] == "configured"
path = Path("app")
path.mkdir(exist_ok=True)
(path / "name.txt").touch()
print(sys.argv[1], flush=True)
print("setup stderr", file=sys.stderr, flush=True)
if sys.argv[1] == "second" and os.getenv("FAIL_SETUP"):
    sys.exit(7)
if os.getenv("TIMEOUT_SETUP"):
    time.sleep(5)
"""

CHECKPOINT = r"""
saved, = (root / "runs").glob("*/DEMO-1/state.json")
(result_path.parent / "checkpoint.json").write_bytes(saved.read_bytes())
if os.getenv("MUTATE_AND_INTERRUPT") and stage == "planning":
    Path("app/name.txt").write_text("changed during planning")
if os.getenv("INTERRUPT_STAGE") == "coding" and stage == "coding":
    Path("app/partial.txt").write_text("partial implementation\n")
"""


def fixture(root, key, *, complexity, timeout, empty_setup, setup_command):
    setup_inputs(root, key, {
        "env": {"SETUP_ENV": "configured"},
        "setup": [] if empty_setup else [
            {"name": name, "argv": [setup_command, name], "timeout_seconds": timeout}
            for name in ("first", "second")
        ],
        "checks": [{"name": "mandatory", "argv": ["fixture-check"]}],
        "codex_timeout_seconds": timeout,
    }, yaml=f"issue: DEMO-1\nbase: develop\ntitle: Task\ncomplexity: {complexity}")
    check = "import os\nfrom pathlib import Path\n(Path(os.environ['TEST_ROOT']) / 'runs/checked').touch()\n"
    for name, body in (("fixture-setup", SETUP), ("fixture-check", check)):
        path = root / "bin" / name
        path.write_text(f"#!{sys.executable}\n" + body)
        path.chmod(0o755)
    if empty_setup:
        # No setup command is needed because the tracked directory already exists.
        (root / "repo/app").mkdir()
        (root / "repo/app/name.txt").write_text("base\n")
        for args in (("add", "app"), ("commit", "-m", "Add app"), ("push", "origin", "develop")):
            subprocess.run([REAL_GIT, *args], cwd=root / "repo", check=True, capture_output=True,
                           env=os.environ | {"GIT_AUTHOR_DATE": "2024-01-02T00:00:00Z",
                                             "GIT_COMMITTER_DATE": "2024-01-02T00:00:00Z"})
    for name in ("git", "codex"):
        fake = root / "bin" / name
        shebang, body = fake.read_text().split("\n", 1)
        if name == "codex":
            body = body.replace("prompt = sys.stdin.read()", CHECKPOINT + "\nprompt = sys.stdin.read()")
            body = body.replace("result_path.write_text", f"""
if stage == "coding" and "verification_limits" in result:
    result["verification_limits"] = [{LIMIT!r}]
if stage == "planning" and result.get("status") == "planned":
    result["plan"] += "\\n \\t"
result_path.write_text""")
        fake.write_text(shebang + "\n" + TRACE + body)


class RunComparison(unittest.TestCase):
    maxDiff = 2500
    prepare_fixture = staticmethod(fixture)
    run_flags = ()
    driver = DRIVER

    @property
    def go(self):
        return (str(Path(os.environ["DEV_TASK_GO_BINARY"]).resolve(strict=True)),)

    @contextmanager
    def capture_worktree(self, root):
        yield
        path, = (root / "runs").glob("*/DEMO-1/state.json")
        saved = json.loads(path.read_text())
        worktree = Path(saved["worktree"])
        for name, args in (
            ("diff", ("diff", "--binary", "HEAD")),
            ("index", ("diff", "--cached", "--binary", "HEAD")),
            ("status", ("status", "--porcelain", "--untracked-files=all")),
        ):
            data = subprocess.check_output([REAL_GIT, *args], cwd=worktree)
            (root / "runs" / name).write_bytes(data)
        file = worktree / "app/name.txt"
        if file.is_file():
            (root / "runs" / file.name).write_bytes(file.read_bytes())

    def launch(self, command, args, earlier, env, flags=(), **options):
        driver = (sys.executable, "-c", self.driver, json.dumps(earlier), json.dumps(command), json.dumps(env), json.dumps(flags))
        options.setdefault("setup_command", "fixture-setup")
        observed = observe(driver, args, lambda root, key: self.prepare_fixture(root, key, **options),
                           before_run=self.capture_worktree)
        attempts = sorted({match for value in observed.values() if isinstance(value, bytes)
                           for match in re.findall(rb"attempt-\d+", value)})
        messages = sorted({match for value in observed.values() if isinstance(value, bytes)
                           for match in re.findall(rb"commit-message-\d+", value)})
        state = json.loads(observed[RUN + "state.json"])
        cycles = sorted({state["cycle_id"], *(cycle["cycle_id"] for cycle in state.get("cycle_history", []))})

        def normalize(data):
            for i, value in enumerate(attempts, 1):
                data = data.replace(value, f"attempt-{i}".encode())
            for i, value in enumerate(messages, 1):
                data = data.replace(value, f"commit-message-{i}".encode())
            for i, value in enumerate(cycles, 1):
                data = data.replace(value.encode(), f"cycle-{i}".encode())
            data = re.sub(rb"timed out after 0\.9[0-9]+ seconds", b"timed out after 1 seconds", data)
            return data

        def without_timing(value):
            if isinstance(value, list):
                return [without_timing(item) for item in value]
            if isinstance(value, dict):
                return {k: "<elapsed>" if k in ("seconds", "started_at", "finished_at", "captured_at")
                        else without_timing(v) for k, v in value.items()}
            if isinstance(value, str):
                return re.sub(r'("seconds": )\d+(?:\.\d+)?', r'\1"<elapsed>"', value)
            return value

        normalized = {}
        for name, data in observed.items():
            key = normalize(name.encode()).decode()
            if name == "exit code":
                normalized[key] = data
                continue
            value = normalize(data)
            if name.endswith("/prompt.md"):
                value = re.sub(rb'("seconds": )\d+(?:\.\d+)?', rb'\1"<elapsed>"', value)
            if name in ("codex-calls.jsonl", "runs/check-calls.jsonl", "runs/rpc-calls.jsonl"):
                value = [without_timing(json.loads(line)) for line in value.splitlines()]
            if name.endswith(".json"):
                value = json.loads(value)
                if name.endswith("/usage.json"):
                    self.assertLessEqual(value["started_at"], value["finished_at"])
                if name.endswith("/snapshot-before.json"):
                    # The raw Git index includes fixture-specific file timestamps.
                    self.assertRegex(value["index"], r"^[0-9a-f]{64}$")
                    value["index"] = "<index>"
                value = without_timing(value)
            if name in ("stdout", RUN + "report.md") or name.endswith(".stdout"):
                # Reports render JSON using the key order in each implementation's state.
                value = re.sub(rb"(?m)^(" + "Профиль: ".encode() + rb"|- [^\n]+/review-\d+: )(\{[^\n]*\}|\[[^\n]*\])$",
                               lambda m: m[1] + json.dumps(json.loads(m[2]), sort_keys=True, ensure_ascii=False).encode(),
                               value)
                value = PROGRESS_DURATION.sub(rb"\1 <elapsed>", value)
            normalized[key] = value
        return normalized, observed["stderr"].decode()

    def compare(self, *, outcome=1, phase="prepared", flags=(), earlier=(), env=None, complexity="medium",
                timeout=10, empty_setup=False, **fixture_options):
        args = (*INPUT_ARGS, "--local-only", *self.run_flags)
        options = dict(complexity=complexity, timeout=timeout, empty_setup=empty_setup, **fixture_options)
        reference_steps = [(PYTHON_CLI, item, overrides, code, edit)
                           for item, overrides, code, edit in earlier]
        candidate_steps = [(self.go, item, overrides, code, edit)
                           for item, overrides, code, edit in earlier]
        reference, _ = self.launch(PYTHON_CLI, args, reference_steps, env or {}, flags, **options)
        candidate, stderr = self.launch(self.go, args, candidate_steps, env or {}, flags, **options)
        self.assertEqual(candidate["exit code"], outcome, stderr)
        self.assertEqual(reference.keys(), candidate.keys())
        for key in reference:
            self.assertEqual(reference[key], candidate[key], key)
        self.assertEqual(candidate[RUN + "state.json"]["phase"], phase)
        self.assertNotIn("github-prs.json", candidate)
        return candidate


@unittest.skipUnless(os.getenv("DEV_TASK_GO_BINARY"), "set DEV_TASK_GO_BINARY for run parity")
class RunDifferentialTest(RunComparison):
    run_flags = ("--skip-review",)

    def test_setup_failure_retries_setup_before_any_agent(self):
        result = self.compare(outcome=0, phase="verified", earlier=[({"FAIL_SETUP": "1"}, [], 1, None)])
        saved = result["runs/step-1.json"]
        self.assertFalse(saved["setup_completed"])
        self.assertFalse(saved["coding_started"])
        self.assertEqual([row["exit_code"] for row in result[RUN + "attempt-1/setup.json"]], [0, 7])
        self.assertEqual(result[RUN + "attempt-2/setup-1.log"], b"first\nsetup stderr\n")

    def test_planning_failures_keep_setup_and_save_history(self):
        for flags, status, code in (
            ({"BLOCK_STAGE": "planning"}, "blocked", 1),
            ({"MALFORMED_STAGE": "planning"}, "failed", 1),
            ({"TIMEOUT_STAGE": "planning"}, "timed_out", 1),
            ({"INTERRUPT_STAGE": "planning"}, "interrupted", 130),
        ):
            with self.subTest(status=status):
                result = self.compare(outcome=0, phase="verified", earlier=[(flags, [], code, None)],
                                      timeout=1 if status == "timed_out" else 10)
                saved = result["runs/step-1.json"]
                self.assertTrue(saved["setup_completed"])
                self.assertFalse(saved["coding_started"])
                self.assertEqual(saved["planning_history"][-1]["status"], status)
                self.assertNotIn(RUN + "attempt-2/setup.json", result)

    def test_coding_failure_keeps_plan_and_setup_and_reuses_them(self):
        result = self.compare(outcome=0, phase="verified", earlier=[(
            {"FAIL_STAGE": "coding", "PARTIAL_USAGE": "1"}, [], 1, None)])
        saved, failed = result[RUN + "state.json"], result["runs/step-1.json"]
        self.assertTrue(failed["coding_started"])
        self.assertEqual(saved["plan_path"], failed["plan_path"])
        self.assertEqual(saved["plan_sha256"], failed["plan_sha256"])
        self.assertEqual(len(saved["planning_history"]), 1)
        self.assertEqual(result[RUN + "attempt-1/planning-1/plan.md"], b"# Test plan\nImplement name editing.\n")
        self.assertNotIn("last_error", saved)

    def test_coding_blockers_and_verification_limits_are_distinct(self):
        result = self.compare(outcome=0, phase="verified", earlier=[({"CODEX_BEHAVIOR": "blocked"}, [], 1, None)])
        blocked = result["runs/step-1.json"]
        self.assertEqual(blocked["result"]["status"], "needs_input")
        self.assertEqual(blocked["result"]["blockers"], ["Какой API использовать?"])
        self.assertEqual(blocked["result"]["verification_limits"], [LIMIT])
        self.assertEqual(result[RUN + "state.json"]["result"]["blockers"], [])
        self.assertEqual(result[RUN + "report.json"]["verification_limits"], [LIMIT])

    def test_modified_plan_is_rejected_without_coding_again(self):
        result = self.compare(earlier=[({"FAIL_STAGE": "coding"}, [], 1, "plan")])
        self.assertIn("plan.md потерян или изменён", result[RUN + "state.json"]["last_error"])
        self.assertEqual(len(result["codex-calls.jsonl"]), 2)

    def test_setup_timeout_is_persisted_as_exit_124(self):
        result = self.compare(env={"TIMEOUT_SETUP": "1"}, timeout=1)
        self.assertEqual(result[RUN + "attempt-1/setup.json"][0]["exit_code"], 124)
        self.assertNotIn("codex-calls.jsonl", result)

    def test_missing_setup_executable_keeps_the_worktree_and_log(self):
        result = self.compare(setup_command="fixture-missing")
        self.assertIn("FileNotFoundError: [Errno 2]", result[RUN + "state.json"]["last_error"])
        self.assertEqual(result[RUN + "attempt-1/setup-1.log"], b"")
        self.assertNotIn(RUN + "attempt-1/setup.json", result)
        self.assertNotIn("codex-calls.jsonl", result)

    def test_profile_skips_planning_with_no_setup_commands(self):
        result = self.compare(outcome=0, phase="verified", complexity="trivial", empty_setup=True)
        saved = result[RUN + "state.json"]
        self.assertTrue(saved["setup_completed"])
        self.assertEqual(saved["planning_skip_reason"], "профиль сложности")
        self.assertNotIn(RUN + "attempt-1/setup.json", result)
        self.assertEqual(len(result["codex-calls.jsonl"]), 1)

    def test_mutation_takes_precedence_over_interruption(self):
        result = self.compare(env={"MUTATE_AND_INTERRUPT": "1", "INTERRUPT_STAGE": "planning"})
        self.assertEqual(result[RUN + "state.json"]["requires_rerun"], "Planning")
        self.assertEqual(result[RUN + "attempt-1/planning-1/planning.json"]["status"], "failed")

    def test_saved_planning_skip_and_rerun_after_card_change(self):
        result = self.compare(outcome=0, phase="verified", flags=("--rerun",), earlier=[
            ({"FAIL_STAGE": "coding"}, ["--skip-planning"], 1, None),
            ({"FAIL_STAGE": "coding"}, [], 1, "card"),
        ])
        self.assertEqual(result["runs/step-2.json"]["planning_skip_reason"], "--skip-planning")
        archived, = result[RUN + "state.json"]["cycle_history"]
        self.assertNotIn("New criteria.", archived["card_text"])
        self.assertEqual(result[RUN + "state.json"]["planning_status"], "planned")

    def test_go_and_python_resume_the_same_plan_and_worktree(self):
        args = (*INPUT_ARGS, "--local-only", "--skip-review")
        options = dict(complexity="medium", timeout=10, empty_setup=False)
        for earlier, command in (
            ([(PYTHON_CLI, {"FAIL_STAGE": "coding"}, [], 1, None)], self.go),
            ([(self.go, {}, [], 0, None)], PYTHON_CLI),
        ):
            with self.subTest(command=command):
                result, stderr = self.launch(command, args, earlier, {}, **options)
                self.assertEqual(result["exit code"], 0, stderr)
                saved, previous = result[RUN + "state.json"], result["runs/step-1.json"]
                self.assertEqual(saved["phase"], "verified")
                self.assertEqual(saved["plan_path"], previous["plan_path"])
                self.assertEqual(saved["worktree"], previous["worktree"])
                self.assertNotIn(RUN + "attempt-2/setup.json", result)
                stages = [call["stage"] for call in result["codex-calls.jsonl"]]
                expected = ["planning", "coding", "coding"] if command == self.go else ["planning", "coding"]
                self.assertEqual(stages, expected)
                self.assertIn("runs/checked", result)

    def test_interrupted_coding_handoffs_preserve_the_plan_and_edits(self):
        args = (*INPUT_ARGS, "--local-only", "--skip-review")
        for first, last in ((PYTHON_CLI, self.go), (self.go, PYTHON_CLI)):
            with self.subTest(resume=last):
                result, stderr = self.launch(last, args, [
                    (first, {"INTERRUPT_STAGE": "coding"}, [], 130, None),
                ], {}, complexity="medium", timeout=10, empty_setup=False)
                self.assertEqual(result["exit code"], 0, stderr)
                saved, stopped = result[RUN + "state.json"], result["runs/step-1.json"]
                self.assertEqual(stopped["phase"], "prepared")
                self.assertTrue(stopped["coding_started"])
                self.assertEqual(saved["phase"], "verified")
                for field in ("cycle_id", "worktree", "plan_path", "plan_sha256", "planning_history"):
                    self.assertEqual(saved[field], stopped[field], field)
                self.assertNotIn(RUN + "attempt-2/setup.json", result)
                self.assertEqual([call["stage"] for call in result["codex-calls.jsonl"]],
                                 ["planning", "coding", "coding"])
                self.assertIn(b"+partial implementation\n", result["runs/index"])
