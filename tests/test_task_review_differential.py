"""Compare local task review and review repairs against Python."""
import json
import os
import unittest

from test_checks_differential import CheckComparison, check_fixture
from test_differential import INPUT_ARGS, PYTHON_CLI
from test_run_differential import RUN


GOOD = {"INITIAL_GOOD": "1", "USAGE_MODE": "complete"}
FINDINGS = GOOD | {"REVIEW_ROUNDS": '[["P0", "P1", "P2", "P3"], ["P3"]]'}


def review_fixture(root, key, *, review_budget=3, **options):
    check_fixture(root, key, **options)
    path = root / "settings/config.json"
    config = json.loads(path.read_text())
    config.update(max_fix_iterations=review_budget, codex_args=["--add-dir", str(root)])
    path.write_text(json.dumps(config))
    git = root / "bin/git"
    git.write_text(git.read_text().replace('if sys.argv[1:3] == ["remote", "get-url"]:', '''if sys.argv[1:] == ["write-tree"] and (root / "review-started").exists():
    fault = os.environ.get("REVIEW_SNAPSHOT_FAULT")
    if fault == "invalid-utf8":
        sys.stdout.buffer.write(bytes([255]))
        sys.exit(0)
    if fault == "nonzero":
        sys.exit(128)
if sys.argv[1:3] == ["remote", "get-url"]:'''))
    fake = root / "bin/codex"
    fake.write_text(fake.read_text().replace('if is_review:\n    mode =', '''if is_review or stage == "review_fix":
    saved, = (root / "runs").glob("*/DEMO-1/state.json")
    (result_path.parent / "checkpoint.json").write_bytes(saved.read_bytes())
if is_review:
    (root / "review-started").touch()
    if os.environ.get("MUTATE_AND_INTERRUPT"):
        Path("app/name.txt").write_text("changed during review\\n")
    mode ='''))


@unittest.skipUnless(os.getenv("DEV_TASK_GO_BINARY"), "set DEV_TASK_GO_BINARY for task review parity")
class TaskReviewDifferentialTest(CheckComparison):
    prepare_fixture = staticmethod(review_fixture)

    def stages(self, result):
        return [call["stage"] for call in result["codex-calls.jsonl"]]

    def test_blocking_findings_repair_and_recheck_the_new_snapshot(self):
        result = self.compare(outcome=0, phase="reviewed", env=FINDINGS)
        self.assertEqual(self.stages(result), ["planning", "coding", "review", "review_fix", "review"])
        self.assertEqual(self.check_names(result), ["setup", "first", "second", "first", "second"])
        first = result[RUN + "attempt-1/review-1/review-context.json"]
        second = result[RUN + "attempt-1/review-2/review-context.json"]
        self.assertNotEqual(first["checked_tree"], second["checked_tree"])
        self.assertIn("after-review-fix-1/checks-0", second["checks"][0]["log"])
        self.assertIn(b"app/review.txt", result[RUN + "attempt-1/review-2/checked.diff"])
        review, fix = result["codex-calls.jsonl"][2:4]
        self.assertNotIn("--add-dir", review["argv"])
        self.assertIn("--add-dir", fix["argv"])
        self.assertEqual([finding["priority"] for finding in fix["context"]["findings"]], ["P0", "P1", "P2"])
        checkpoint = result[RUN + "attempt-1/review-fix-1/checkpoint.json"]
        self.assertTrue(checkpoint["pending_review_fix"])
        self.assertEqual(checkpoint["review_fix_attempts"], 1)
        self.assertEqual(checkpoint["review_fix_history"][0]["status"], "running")
        saved = result[RUN + "state.json"]
        self.assertEqual(saved["reviewed_tree"], second["checked_tree"])
        self.assertEqual(saved["review_result"]["findings"][0]["priority"], "P3")
        self.assertEqual(result[RUN + "report.json"]["quality"][0]["last_p1_p2"], 0)

    def test_informational_review_is_reused_only_for_the_same_tree(self):
        p3 = GOOD | {"REVIEW_ROUNDS": '[["P3"], ["P3"]]'}
        result = self.compare(outcome=0, phase="reviewed", env=p3, earlier=[
            (p3, [], 0, None),
            (p3, [], 0, "source"),
        ])
        self.assertEqual(self.stages(result), ["planning", "coding", "review", "review"])
        self.assertEqual(self.check_names(result), ["setup", "first", "second", "first", "second", "first", "second"])
        self.assertEqual(result["runs/step-1.json"]["reviewed_tree"], result["runs/step-2.json"]["reviewed_tree"])
        self.assertNotEqual(result["runs/step-2.json"]["reviewed_tree"], result[RUN + "state.json"]["reviewed_tree"])
        self.assertEqual(result[RUN + "state.json"]["review_fix_attempts"], 0)

    def test_stale_review_with_missing_findings_is_replaced(self):
        result = self.compare(outcome=0, phase="reviewed", env=GOOD, earlier=[
            (GOOD, [], 0, "source-and-remove-review-findings"),
        ])
        saved = result[RUN + "state.json"]
        self.assertEqual(self.stages(result), ["planning", "coding", "review", "review"])
        self.assertNotEqual(saved["reviewed_tree"], result["runs/step-1.json"]["reviewed_tree"])
        self.assertEqual(saved["reviewed_tree"], saved["checked_tree"])

    def test_incomplete_review_cannot_approve_the_same_tree(self):
        result, stderr = self.launch(self.go, (*INPUT_ARGS, "--local-only"), [
            (self.go, GOOD, [], 0, "remove-review-findings"),
        ], GOOD, complexity="medium", timeout=10)
        self.assertEqual(result["exit code"], 0, stderr)
        self.assertEqual(self.stages(result), ["planning", "coding", "review", "review"])
        saved = result[RUN + "state.json"]
        self.assertEqual(saved["reviewed_tree"], result["runs/step-1.json"]["reviewed_tree"])
        self.assertEqual(saved["review_result"]["findings"], [])

    def test_pending_repair_with_missing_findings_preserves_the_attempt(self):
        result, stderr = self.launch(self.go, (*INPUT_ARGS, "--local-only"), [
            (self.go, FINDINGS | {"FIX_MODE": "fail"}, [], 1, "remove-review-findings"),
        ], FINDINGS, complexity="medium", timeout=10)
        self.assertEqual(result["exit code"], 1, stderr)
        self.assertIn("Некорректный сохранённый результат review", stderr)
        self.assertEqual(self.stages(result), ["planning", "coding", "review", "review_fix"])
        saved, previous = result[RUN + "state.json"], result["runs/step-1.json"]
        self.assertTrue(saved["pending_review_fix"])
        for key in ("review_fix_attempts", "review_fix_history", "result"):
            self.assertEqual(saved[key], previous[key])

    def test_check_repairs_after_review_repair_have_their_own_budget(self):
        result = self.compare(outcome=0, phase="reviewed", budget=1, review_budget=1,
                              env=FINDINGS | {"CHECK_MODE": "review-fix-fails"})
        self.assertEqual(self.stages(result), ["planning", "coding", "review", "review_fix", "check_fix", "review"])
        self.assertEqual(self.check_names(result), ["setup", "first", "second", "first", "second", "first", "second"])
        saved = result[RUN + "state.json"]
        self.assertEqual((saved["check_fix_attempts"], saved["review_fix_attempts"]), (1, 1))
        self.assertEqual(saved["reviewed_tree"], saved["checked_tree"])
        self.assertIn("Исправления review", saved["result"]["summary"])
        self.assertIn("Исправления checks", saved["result"]["summary"])

    def test_review_budget_survives_retry_and_resets_with_rerun(self):
        blocking = GOOD | {"REVIEW_ROUNDS": '[["P2"], ["P2"], ["P1"], []]'}
        result = self.compare(outcome=0, phase="reviewed", review_budget=1, env=blocking, flags=("--rerun",), earlier=[
            (blocking, [], 1, None),
            (blocking, [], 1, None),
        ])
        first, retry = result["runs/step-1.json"], result["runs/step-2.json"]
        self.assertIn("(1/1)", retry["last_error"])
        self.assertEqual(first["review_history"], retry["review_history"])
        self.assertEqual(first["review_fix_history"], retry["review_fix_history"])
        saved = result[RUN + "state.json"]
        self.assertEqual(saved["review_fix_attempts"], 1)
        self.assertEqual(len(saved["review_fix_history"]), 2)
        archived, = saved["cycle_history"]
        self.assertEqual(archived["review_fix_attempts"], 1)
        self.assertEqual(archived["review_result"], retry["review_result"])

    def test_explicit_skip_persists_until_rerun_and_profile_can_skip(self):
        result = self.compare(outcome=0, phase="reviewed", env=GOOD, flags=("--rerun",), earlier=[
            (GOOD, ["--skip-review"], 0, None),
            (GOOD, [], 0, None),
        ])
        skipped = result["runs/step-2.json"]
        self.assertEqual(skipped["review_skip_reason"], "--skip-review")
        self.assertEqual(skipped["reviewed_tree"], skipped["checked_tree"])
        self.assertEqual(skipped["phase"], "verified")
        self.assertEqual(self.stages(result), ["planning", "coding", "planning", "coding", "review"])
        trivial = self.compare(outcome=0, phase="verified", env=GOOD, complexity="trivial")
        self.assertEqual(self.stages(trivial), ["coding"])
        self.assertEqual(trivial[RUN + "state.json"]["review_skip_reason"], "профиль сложности")

    def test_invalid_blocked_and_interrupted_reviews_can_resume(self):
        for mode, status, code in (("malformed", "failed", 1), ("blocked", "blocked", 1),
                                   ("timeout", "failed", 1), ("interrupt", "interrupted", 130)):
            with self.subTest(mode=mode):
                result = self.compare(outcome=0, phase="reviewed", env=GOOD, timeout=1 if mode == "timeout" else 10,
                                      earlier=[(GOOD | {"REVIEW_MODE": mode}, [], code, None)])
                stopped = result["runs/step-1.json"]
                self.assertNotIn("reviewed_tree", stopped)
                self.assertEqual(stopped["review_history"][-1]["status"], status)
                self.assertEqual(self.stages(result), ["planning", "coding", "review", "review"])

    def test_review_mutation_takes_precedence_over_interrupt_and_requires_rerun(self):
        result = self.compare(phase="verified", env=GOOD, earlier=[
            (GOOD | {"REVIEW_MODE": "interrupt", "MUTATE_AND_INTERRUPT": "1"}, [], 1, None),
        ])
        stopped = result["runs/step-1.json"]
        self.assertEqual(stopped["review_history"][-1]["status"], "failed")
        self.assertEqual(stopped["requires_rerun"], "Review")
        self.assertIn("run --rerun", result["stderr"].decode())
        self.assertEqual(self.stages(result), ["planning", "coding", "review"])

    def test_review_snapshot_output_error_can_retry_without_rerun(self):
        args = (*INPUT_ARGS, "--local-only")
        for command, diagnostic in ((PYTHON_CLI, "UnicodeDecodeError"), (self.go, "UTF-8")):
            with self.subTest(command=command):
                result, stderr = self.launch(command, args, [
                    (command, GOOD | {"REVIEW_SNAPSHOT_FAULT": "invalid-utf8"}, [], 1, None),
                ], GOOD, complexity="medium", timeout=10)
                self.assertEqual(result["exit code"], 0, stderr)
                saved, stopped = result[RUN + "state.json"], result["runs/step-1.json"]
                self.assertNotIn("requires_rerun", stopped)
                self.assertNotIn("reviewed_tree", stopped)
                self.assertEqual(stopped["review_history"][-1]["status"], "failed")
                self.assertIn(diagnostic, stopped["last_error"])
                self.assertEqual(stopped["cycle_id"], saved["cycle_id"])
                self.assertEqual(saved["reviewed_tree"], saved["checked_tree"])
                self.assertEqual(self.stages(result), ["planning", "coding", "review", "review"])

    def test_review_snapshot_git_exit_keeps_reference_rerun_behavior(self):
        result = self.compare(phase="verified", env=GOOD | {"REVIEW_SNAPSHOT_FAULT": "nonzero"})
        saved = result[RUN + "state.json"]
        self.assertEqual(saved["requires_rerun"], "Review")
        self.assertIn("Команда git write-tree завершилась с кодом 128", saved["last_error"])
        self.assertNotIn("reviewed_tree", saved)

    def test_review_cannot_change_the_index_branch_or_head(self):
        for mode, message in (("mutate-index", "Review изменил исходники или index"),
                              ("branch", "изменилась рабочая ветка"), ("head", "HEAD изменился")):
            with self.subTest(mode=mode):
                result = self.compare(phase="verified", env=GOOD | {"REVIEW_MODE": mode})
                saved = result[RUN + "state.json"]
                self.assertEqual(saved["requires_rerun"], "Review")
                self.assertIn(message, saved["last_error"])
                self.assertNotIn("reviewed_tree", saved)

    def test_run_without_local_only_saves_review_at_the_publication_boundary(self):
        result, stderr = self.launch(self.go, INPUT_ARGS, [], GOOD, complexity="medium", timeout=10)
        self.assertEqual(result["exit code"], 1, stderr)
        self.assertIn("Python dev-task publish", stderr)
        saved = result[RUN + "state.json"]
        self.assertEqual(saved["phase"], "reviewed")
        self.assertEqual(saved["reviewed_tree"], saved["checked_tree"])
        self.assertNotIn("commit_sha", saved)
        self.assertNotIn("github-prs.json", result)

    def test_interrupted_review_repair_handoffs_preserve_attempts_and_edits(self):
        args = (*INPUT_ARGS, "--local-only")
        for earlier, command in ((PYTHON_CLI, self.go), (self.go, PYTHON_CLI)):
            with self.subTest(command=command):
                result, stderr = self.launch(command, args, [
                    (earlier, FINDINGS | {"FIX_MODE": "interrupt", "ADD_REPAIR_FILE": "1"}, [], 130, None),
                ], FINDINGS, complexity="medium", timeout=10)
                self.assertEqual(result["exit code"], 0, stderr)
                saved, stopped = result[RUN + "state.json"], result["runs/step-1.json"]
                self.assertEqual(stopped["result"]["summary"], "Original implementation")
                self.assertTrue(stopped["pending_review_fix"])
                self.assertEqual(stopped["review_fix_history"][0]["status"], "interrupted")
                self.assertEqual(saved["review_fix_history"][0], stopped["review_fix_history"][0])
                self.assertEqual(saved["review_fix_attempts"], 2)
                self.assertFalse(saved["pending_review_fix"])
                self.assertEqual(saved["worktree"], stopped["worktree"])
                self.assertEqual(saved["reviewed_tree"], saved["checked_tree"])
                self.assertIn("app/new.txt", result["codex-calls.jsonl"][-2]["diff"])
                self.assertNotIn("github-prs.json", result)
