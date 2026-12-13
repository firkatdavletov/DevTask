"""Run both standalone review CLIs against local bare remotes and fake Codex."""
from contextlib import contextmanager, ExitStack
import json
import os
from pathlib import Path
import re
import subprocess
import unittest

from dev_task.repository import readonly_snapshot, repository_slot
from test_differential import INPUT_ARGS, PYTHON_CLI, observe, setup_inputs
from test_workflow import REAL_GIT


RUN = "runs/<repo-key>/reviews/<id>/"
TRACE = """
import json, os, sys
from pathlib import Path
root = Path(os.environ["TEST_ROOT"])
with (root / "calls").open("a") as log:
    print(json.dumps([os.getcwd(), Path(sys.argv[0]).name, *sys.argv[1:]]), file=log)
"""
CHECKPOINT = """
if sys.argv[1] == "exec":
    state, = (root / "runs").glob("*/reviews/*/state.json")
    (root / "runs/checkpoint.json").write_bytes(state.read_bytes())
    if os.environ.get("IGNORED_OUTPUT"):
        Path("build").mkdir()
        Path("build/output").write_text("keep")
    if os.environ.get("MUTATE_BEFORE_INTERRUPT"):
        Path("app/name.txt").write_text("changed by review")
"""
REMOVE_RESULT = """
if os.environ.get("MISSING_RESULT"):
    result_path.unlink()
"""


def prepare(root, key, env):
    repo = root / "repo"
    git_env = dict(os.environ, GIT_ALLOW_PROTOCOL="file", GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_NOSYSTEM="1",
                   GIT_AUTHOR_DATE="2024-01-02T00:00:00Z", GIT_COMMITTER_DATE="2024-01-02T00:00:00Z")

    def git(*args):
        subprocess.run([REAL_GIT, *args], cwd=repo, env=git_env, check=True, capture_output=True)

    # The local checkout, tracking ref and both remote tips must be distinguishable.
    git("switch", "-c", "feature/test")
    (repo / "app").mkdir()
    (repo / "app/name.txt").write_text("review me\n")
    (repo / "binary").write_bytes(b"\x00\xff")
    (repo / ".gitignore").write_text("build/\n")
    (repo / "name.txt").unlink()
    git("add", ".")
    git("commit", "-m", "feature")
    git("push", "origin", "feature/test")
    git("switch", "develop")
    (repo / "base-only").write_text("not in review\n")
    git("add", ".")
    git("commit", "-m", "advance base")
    git("push", "origin", "develop")
    git("update-ref", "refs/remotes/origin/feature/test", "HEAD~")
    (repo / "name.txt").write_text("staged")
    git("add", ".")
    (repo / "name.txt").write_text("dirty")
    (repo / "untracked").write_text("keep")
    (repo / ".git/FETCH_HEAD").write_text("keep\n")

    for name in ("git", "codex"):
        fake = root / "bin" / name
        first, body = fake.read_text().split("\n", 1)
        if name == "codex":
            body = CHECKPOINT + body + REMOVE_RESULT
        fake.write_text(first + "\n" + TRACE + body)
    setup_inputs(root, key, {
        "env": env, "codex_bin": str(root / "bin/codex"),
        "models": {"custom": "fixture-reviewer"}, "review_profile": {"model": "custom", "effort": "high"},
        "codex_args": ["--add-dir", "/tmp", "--ephemeral"],
        "codex_timeout_seconds": 1 if "TIMEOUT_STAGE" in env else 10,
    }, review=True)


@unittest.skipUnless(os.getenv("DEV_TASK_GO_BINARY"), "set DEV_TASK_GO_BINARY for branch review parity")
class BranchReviewDifferentialTest(unittest.TestCase):
    maxDiff = 3000

    @contextmanager
    def check_checkout(self, root):
        repo = root / "repo"

        def git(*args):
            return subprocess.check_output([REAL_GIT, *args], cwd=repo)

        before, refs = readonly_snapshot(repo), git("show-ref")
        yield
        self.assertEqual(readonly_snapshot(repo), before)
        self.assertEqual(git("show-ref"), refs)
        self.assertEqual((repo / ".git/FETCH_HEAD").read_text(), "keep\n")
        path, = (root / "runs").glob("*/reviews/*/state.json")
        saved = json.loads(path.read_text())
        tree = Path(saved["worktree"])
        self.assertEqual(tree, root / "worktrees" / ("review-" + path.parent.name))
        retained = saved.get("retained_worktree", False)
        self.assertEqual(tree.exists(), retained)
        self.assertEqual(os.fsencode(tree) in git("worktree", "list", "--porcelain"), retained)
        if retained:
            changed = tree / ("build/output" if saved["phase"] == "reviewed" else "app/name.txt")
            self.assertIn(changed.read_text(), ("keep", "changed by review"))

    def review(self, command, args, env):
        observed = observe(command, args, lambda root, key: prepare(root, key, env), before_run=self.check_checkout)
        path, = [k for k in observed if k.endswith("/state.json")]
        run_id = json.loads(observed[path])["cycle_id"]
        self.assertRegex(run_id, r"^[0-9a-f]{12}4[0-9a-f]{3}[89ab][0-9a-f]{15}$")
        normalized = {}
        for name, data in observed.items():
            if name == "exit code":
                normalized[name] = data
                continue
            data = data.replace(run_id.encode(), b"<id>")
            if "TIMEOUT_STAGE" in env:
                data = re.sub(rb"timed out after 0\.9[0-9]+ seconds", b"timed out after 1 seconds", data)
            normalized[name.replace(run_id, "<id>")] = json.loads(data) if name.endswith(".json") else data
        usage = normalized.get(RUN + "attempt-1/review-1/usage.json")
        if usage:
            times = [usage["started_at"], usage["limits_before"]["captured_at"],
                     usage["finished_at"], usage["limits_after"]["captured_at"]]
            self.assertEqual(times, sorted(times))
            for record in (usage, normalized[RUN + "report.json"]["sessions"][0]):
                for item in (record, record["limits_before"], record["limits_after"]):
                    for key in ("started_at", "finished_at", "captured_at"):
                        if key in item:
                            item[key] = times.index(item[key])
        return normalized

    def compare(self, code=0, *, branch="feature/test", base="develop", **env):
        args = ("review", branch, "--base", base, *INPUT_ARGS[2:])
        binary = str(Path(os.environ["DEV_TASK_GO_BINARY"]).resolve(strict=True))
        expected = self.review(PYTHON_CLI, args, env)
        self.assertEqual(expected["exit code"], code, expected["stderr"])
        actual = self.review((binary,), args, env)
        self.assertEqual(expected.keys(), actual.keys())
        for key in expected:
            self.assertEqual(expected[key], actual[key], key)
        self.assertTrue(actual["stdout"].endswith(actual[RUN + "report.md"]))
        state = actual[RUN + "state.json"]
        self.assertEqual(state["phase"], {0: "reviewed", 1: "failed", 130: "interrupted"}[code])
        return actual

    def test_empty_diff_skips_codex_and_worktree(self):
        result = self.compare(base="feature/test")
        self.assertEqual(result[RUN + "review.diff"], b"")
        self.assertNotIn("codex-calls.jsonl", result)
        self.assertNotIn(b'"worktree", "add"', result["calls"])

    def test_diverged_base_binary_diff_and_nonblocking_findings(self):
        result = self.compare(REVIEW_ROUNDS='[["P3"]]')
        self.assertIn(b"GIT binary patch", result[RUN + "review.diff"])
        self.assertNotIn(b"base-only", result[RUN + "review.diff"])
        self.assertEqual(result["runs/checkpoint.json"]["phase"], "reviewing")
        self.assertEqual(json.loads(result["codex-calls.jsonl"])["sandbox"], "read-only")
        self.assertNotIn("retained_worktree", result[RUN + "state.json"])

    def test_blocking_findings_and_blocked_review_never_repair(self):
        for env in (dict(REVIEW_ROUNDS='[["P0","P1","P2","P3"]]'), dict(BLOCK_STAGE="review")):
            with self.subTest(env=env):
                result = self.compare(1, **env)
                self.assertEqual(len(result["codex-calls.jsonl"].splitlines()), 1)
                self.assertIn("review_result", result[RUN + "report.json"])

    def test_interrupted_review_cleans_worktree_and_reports(self):
        result = self.compare(130, INTERRUPT_STAGE="review")
        self.assertEqual(result[RUN + "state.json"]["last_error"], "")
        self.assertNotIn("retained_worktree", result[RUN + "state.json"])

    def test_mutation_takes_precedence_over_interruption(self):
        result = self.compare(1, INTERRUPT_STAGE="review", MUTATE_BEFORE_INTERRUPT="1")
        self.assertIn("Review изменил", result[RUN + "state.json"]["last_error"])
        self.assertTrue(result[RUN + "state.json"]["retained_worktree"])

    def test_modified_and_ignored_files_are_retained(self):
        for code, env in ((1, dict(MUTATE_STAGE="review")), (0, dict(IGNORED_OUTPUT="1"))):
            with self.subTest(env=env):
                result = self.compare(code, **env)
                self.assertTrue(result[RUN + "state.json"]["retained_worktree"])

    def test_missing_remote_branch(self):
        result = self.compare(1, branch="missing")
        self.assertNotIn(RUN + "review.diff", result)
        self.assertNotIn("codex-calls.jsonl", result)

    def test_failed_session_and_timeout(self):
        for flag in ("MALFORMED_STAGE", "MISSING_RESULT", "TIMEOUT_STAGE"):
            with self.subTest(flag=flag):
                self.compare(1, **{flag: "review"})

    def test_busy_repository_rejects_review_before_fetch(self):
        @contextmanager
        def occupied(root):
            with ExitStack() as stack:
                for _ in range(3):
                    stack.enter_context(repository_slot(root / "repo"))
                yield

        args = ("review", "feature/test", "--base", "develop", *INPUT_ARGS[2:])
        binary = str(Path(os.environ["DEV_TASK_GO_BINARY"]).resolve(strict=True))

        def run(command):
            return observe(command, args, lambda root, key: setup_inputs(root, key, review=True), before_run=occupied)

        expected = run(PYTHON_CLI)
        self.assertEqual(expected["exit code"], 1)
        self.assertIn("заняты все 3 слота".encode(), expected["stderr"])
        self.assertEqual(run((binary,)), expected)
