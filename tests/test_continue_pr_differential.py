"""Compare Draft PR continuation with a bare remote and fake services."""
import json
import os
import unittest

from test_differential import INPUT_ARGS, PYTHON_CLI, differences, observe, setup_inputs
from test_publish_differential import GOOD, PUBLISH, PublicationComparison, publish_fixture
from test_run_differential import DRIVER, RUN


CONTINUE = ("--continue-pr",)
REVISION = GOOD | {"EXTRA_CONTENT": "Continuation edit\n"}
CONTINUATION_EDITS = '''    if edit in ("revise", "manual", "v3", "forbidden-revert"):
        with (root / "card.md").open("a") as card:
            card.write("New criteria.\\n")
    if edit == "manual":
        Path(saved["worktree"], "app", "manual.txt").write_text("Manual edit\\n")
        prs_path = root / "github-prs.json"
        prs = json.loads(prs_path.read_text())
        prs[0].update(title="Manual title", body="Manual body")
        prs_path.write_text(json.dumps(prs))
    elif edit == "v3":
        saved["workflow_version"] = 3
        for key in ("last_published_sha", "cycle_base_sha"):
            del saved[key]
        path.write_text(json.dumps(saved))
    elif edit == "diverge":
        subprocess.run([os.environ["REAL_GIT"], "--git-dir", str(root / "remote.git"),
                        "update-ref", "refs/heads/" + saved["branch"], saved["base_sha"]], check=True)
    elif edit == "remove-pr":
        (root / "github-prs.json").write_text("[]")
    elif edit == "replace-pr-without-identity":
        del saved["pr"]
        path.write_text(json.dumps(saved))
        prs_path = root / "github-prs.json"
        prs = json.loads(prs_path.read_text())
        prs[0].update(number=99, url="https://github.test/team/app/pull/99")
        prs_path.write_text(json.dumps(prs))
    elif edit in ("stage-forbidden", "stage-conflict"):
        target = "name.txt" if edit == "stage-forbidden" else "app/name.txt"
        file = Path(saved["worktree"], target)
        original = file.read_bytes()
        file.write_bytes(b"user staged version\\n")
        git = [os.environ["REAL_GIT"], "-C", saved["worktree"]]
        subprocess.run([*git, "add", "--", target], check=True)
        file.write_bytes(original)
        (root / "runs" / "user-index").write_bytes(subprocess.check_output([*git, "diff", "--cached"]))
    elif edit == "edit-after-checks":
        Path(saved["worktree"], "app", "extra.txt").write_text("Edited after checks\\n")
    elif edit == "forbidden-revert":
        config_path = root / "settings/config.json"
        config = json.loads(config_path.read_text())
        config["allow_paths"] = ["app/extra.txt"]
        config_path.write_text(json.dumps(config))
        Path(saved["worktree"], "app", "name.txt").write_text("base\\n")
'''


def continuation_fixture(root, key, **options):
    publish_fixture(root, key, **options)
    codex = root / "bin/codex"
    codex.write_text(codex.read_text().replace('    if os.environ.get("INITIAL_WHITESPACE"):', '''    if "EXTRA_CONTENT" in os.environ:
        Path("app/extra.txt").write_text(os.environ["EXTRA_CONTENT"])
    if os.environ.get("REVERT_CODE"):
        Path("app/name.txt").write_text("base\\n")
    if os.environ.get("INITIAL_WHITESPACE"):'''))
    check = root / "check.py"
    check.write_text(check.read_text().replace('if mode == "accept-hook"', '''if os.environ.get("REVERT_CODE") and content == "base\\n":
    sys.exit(0)
if mode == "accept-hook"'''))
    git = root / "bin/git"
    git.write_text(git.read_text().replace('if args[:1] == ["push"] and os.environ.get("FAIL_PUSH"):', '''if args[:1] == ["push"] and os.environ.get("CHANGE_REMOTE_AT_PUSH"):
    git = [os.environ["REAL_GIT"], "--git-dir", str(root / "remote.git")]
    ref = "refs/heads/feature/DEMO-1"
    if os.environ["CHANGE_REMOTE_AT_PUSH"] == "delete":
        subprocess.run([*git, "update-ref", "-d", ref], check=True)
    else:
        base = subprocess.check_output([*git, "rev-parse", "refs/heads/develop"], text=True).strip()
        subprocess.run([*git, "update-ref", ref, base], check=True)
if args[:1] == ["push"] and os.environ.get("LOSE_PUSH"):
    subprocess.run([os.environ["REAL_GIT"], *args], check=True, capture_output=True)
    sys.exit(17)
if args[:1] == ["push"] and os.environ.get("FAIL_PUSH"):'''))
    gh = root / "bin/gh"
    gh.write_text(gh.read_text().replace('if sys.argv[1:3] == ["pr", "list"]:', '''if sys.argv[1:3] == ["pr", "list"] and os.environ.get("CLOSE_BEFORE_PUSH"):
    state_path, = (root / "runs").glob("*/DEMO-1/state.json")
    if json.loads(state_path.read_text())["phase"] == "committed":
        prs = [{**pr, "state": "CLOSED"} for pr in prs]
        path.write_text(json.dumps(prs))
if sys.argv[1:3] == ["pr", "list"]:'''))


@unittest.skipUnless(os.getenv("DEV_TASK_GO_BINARY"), "set DEV_TASK_GO_BINARY for continuation parity")
class ContinuePRDifferentialTest(PublicationComparison):
    prepare_fixture = staticmethod(continuation_fixture)
    driver = DRIVER.replace('    if edit == "plan":', CONTINUATION_EDITS + '    if edit == "plan":')

    def assert_only_original_pr(self, result):
        self.assertEqual(sum(row[2:4] == ["pr", "create"] for row in self.commands(result, "gh")), 1)
        self.assertEqual(len(result["github-prs.json"]), 1)

    def assert_continued(self, result):
        initial = result["runs/step-1.json"]
        saved = result[RUN + "state.json"]
        self.assertNotEqual(initial["cycle_id"], saved["cycle_id"])
        self.assertEqual(saved["base_sha"], initial["base_sha"])
        self.assertEqual(saved["cycle_base_sha"], initial["commit_sha"])
        self.assertEqual(saved["last_published_sha"], saved["commit_sha"])
        self.assertEqual(saved["cycle_history"][-1]["commit_sha"], initial["commit_sha"])
        self.assertEqual(saved["cycle_history"][-1]["card_text"], saved["previous_card_text"])
        self.assertEqual(saved["pr"]["number"], initial["pr"]["number"])
        self.assertIn(saved["commit_sha"].encode() + b" commit\trefs/heads/feature/DEMO-1", result["remote refs"])
        self.assertEqual(result["runs/status"], b"")
        self.assert_only_original_pr(result)
        return saved

    def test_local_only_then_publish_keeps_edits_and_uses_both_diff_scopes(self):
        result = self.compare_publication(earlier=[
            (GOOD, ["run"], 0, "manual"),
            (REVISION, ["run", "--continue-pr", "--local-only"], 0, None),
        ])
        saved = self.assert_continued(result)
        local = result["runs/step-2.json"]
        self.assertEqual(local["phase"], "reviewed")
        self.assertNotIn("commit_sha", local)
        self.assertEqual(local["last_published_sha"], saved["cycle_base_sha"])
        review = result[RUN + "attempt-2/review-2/checked.diff"]
        delta = result[RUN + "attempt-3/commit-message-2/checked.diff"]
        self.assertIn(b"app/name.txt", review)
        self.assertNotIn(b"app/name.txt", delta)
        for path in (b"app/extra.txt", b"app/manual.txt"):
            self.assertIn(path, review)
            self.assertIn(path, delta)
        self.assertIn(saved["previous_card_text"].encode(), result[RUN + "attempt-2/prompt.md"])
        self.assertEqual(result["github-prs.json"][0]["title"], "Manual title")
        self.assertEqual(result["github-prs.json"][0]["body"], "Manual body")
        self.assertEqual(len(result["runs/commit-history"].splitlines()), 2)

    def test_no_change_cycle_reads_legacy_published_state(self):
        result = self.compare_publication(args=INPUT_ARGS, flags=CONTINUE, earlier=[(GOOD, ["run"], 0, "v3")])
        saved = self.assert_continued(result)
        initial = result["runs/step-1.json"]
        self.assertEqual(saved["workflow_version"], 4)
        self.assertEqual(saved["cycle_outcome"], "no_changes")
        self.assertEqual(saved["commit_sha"], initial["commit_sha"])
        self.assertEqual(saved["cycle_history"][-1]["cycle_base_sha"], initial["base_sha"])
        self.assertEqual(len(result["runs/commit-history"].splitlines()), 1)
        self.assertEqual(sum(cmd[2] == "push" for cmd in self.commands(result, "git")), 1)
        self.assertNotIn(RUN + "attempt-2/commit.log", result)
        self.assertIn("Изменений нет".encode(), result["stdout"])

    def test_remote_divergence_stops_a_new_cycle_and_a_resume(self):
        for steps in (
            [(GOOD, ["run"], 0, "diverge")],
            [(GOOD, ["run"], 0, "revise"),
             (REVISION, ["run", "--continue-pr", "--local-only"], 0, "diverge")],
        ):
            with self.subTest(resume=len(steps) > 1):
                phase = "published" if len(steps) == 1 else "reviewed"
                result = self.compare_publication(args=INPUT_ARGS, flags=CONTINUE, earlier=steps, outcome=1, phase=phase)
                self.assert_only_original_pr(result)
                before = result[f"runs/step-{len(steps)}.json"]
                after = result[RUN + "state.json"]
                self.assertEqual(after, before | {"last_error": after["last_error"]})
                self.assertIn("Удалённая ветка изменилась".encode(), result["stderr"])

    def test_missing_pr_during_publish_never_creates_a_replacement(self):
        result = self.compare_publication(earlier=[
            (GOOD, ["run"], 0, "revise"),
            (REVISION, ["run", "--continue-pr", "--local-only"], 0, "remove-pr"),
        ], outcome=1, phase="reviewed")
        self.assertEqual(result["github-prs.json"], [])
        self.assertNotIn("commit_sha", result[RUN + "state.json"])
        self.assertIn("Сохранённый PR не найден".encode(), result["stderr"])
        self.assertEqual(sum(row[2:4] == ["pr", "create"] for row in self.commands(result, "gh")), 1)

    def test_publish_requires_the_saved_pr_identity(self):
        result = self.compare_publication(args=PUBLISH, earlier=[
            (GOOD, ["run"], 0, "revise"),
            (REVISION, ["run", "--continue-pr", "--local-only"], 0, "replace-pr-without-identity"),
        ], outcome=1, phase="reviewed")
        self.assertIn("номер или URL сохранённого PR".encode(), result["stderr"])
        self.assertNotIn("commit_sha", result[RUN + "state.json"])
        self.assertEqual(result["github-prs.json"][0]["number"], 99)
        self.assertEqual(sum(row[2] == "push" for row in self.commands(result, "git")), 1)
        self.assertEqual(self.check_names(result).count("second"), 2)

    def test_remote_change_between_validation_and_push_is_rejected(self):
        for binary in (PYTHON_CLI, self.go):
            for change in ("rewind", "delete"):
                with self.subTest(binary=binary[0], change=change):
                    result, stderr = self.launch(binary, INPUT_ARGS, [(binary, GOOD, ["run"], 0, "revise")],
                                                 REVISION | {"CHANGE_REMOTE_AT_PUSH": change}, CONTINUE,
                                                 complexity="medium", timeout=10)
                    self.assertEqual(result["exit code"], 1, stderr)
                    saved = result[RUN + "state.json"]
                    self.assertEqual(saved["phase"], "committed")
                    self.assertNotEqual(saved["commit_sha"], saved["last_published_sha"])
                    branch = b" commit\trefs/heads/feature/DEMO-1"
                    if change == "rewind":
                        self.assertIn(saved["base_sha"].encode() + branch, result["remote refs"])
                    else:
                        self.assertNotIn(branch, result["remote refs"])
                    self.assert_only_original_pr(result)

    def test_new_cycle_preserves_staged_edits_on_failure(self):
        for edit, message in (
            ("stage-forbidden", "Путь вне allow_paths: name.txt"),
            ("stage-conflict", "Staged и unstaged изменения различаются: app/name.txt"),
        ):
            with self.subTest(edit=edit):
                result = self.compare_publication(args=INPUT_ARGS, flags=CONTINUE,
                                                  earlier=[(GOOD, ["run"], 0, edit)], outcome=1)
                self.assertIn(message.encode(), result["stderr"])
                self.assertEqual(result["runs/index"], result["runs/user-index"])
                self.assertNotIn("cycle_history", result[RUN + "state.json"])

    def test_resume_can_update_files_staged_by_dev_task(self):
        result = self.compare_publication(args=INPUT_ARGS, earlier=[
            (GOOD, ["run"], 0, "revise"),
            (REVISION, ["run", "--continue-pr", "--local-only"], 0, "edit-after-checks"),
        ])
        self.assert_continued(result)
        self.assertIn(b"+Edited after checks", result[RUN + "attempt-3/commit-message-2/checked.diff"])

    def test_closed_pr_after_commit_stops_the_push(self):
        result = self.compare_publication(args=INPUT_ARGS, flags=CONTINUE, env=REVISION | {"CLOSE_BEFORE_PUSH": "1"}, earlier=[
            (GOOD, ["run"], 0, "revise"),
        ], outcome=1, phase="committed")
        self.assert_only_original_pr(result)
        self.assertEqual(result["github-prs.json"][0]["state"], "CLOSED")
        saved = result[RUN + "state.json"]
        self.assertNotEqual(saved["commit_sha"], saved["last_published_sha"])
        self.assertIn(saved["last_published_sha"].encode() + b" commit\trefs/heads/feature/DEMO-1", result["remote refs"])
        self.assertEqual(sum(cmd[2] == "push" for cmd in self.commands(result, "git")), 1)

    def test_interrupted_review_resumes_in_either_cli(self):
        results = []
        for first, last in ((PYTHON_CLI, self.go), (self.go, PYTHON_CLI)):
            result, stderr = self.launch(last, INPUT_ARGS, [
                (first, GOOD, ["run"], 0, "revise"),
                (first, REVISION | {"REVIEW_MODE": "interrupt"}, ["run", "--continue-pr"], 130, None),
            ], REVISION, complexity="medium", timeout=10)
            self.assertEqual(result["exit code"], 0, stderr)
            saved = self.assert_continued(result)
            stopped = result["runs/step-2.json"]
            self.assertEqual(stopped["phase"], "verified")
            self.assertEqual(saved["cycle_id"], stopped["cycle_id"])
            self.assertEqual(saved["plan_path"], stopped["plan_path"])
            self.assertEqual([call["stage"] for call in result["codex-calls.jsonl"]],
                             ["planning", "coding", "review", "planning", "coding", "review", "review"])
            results.append(result)
        # Compare the persisted outcome in both directions. The command traces
        # contain one commit from each implementation in different orders.
        left, right = results
        self.assertEqual(left[RUN + "state.json"], right[RUN + "state.json"])
        self.assertEqual(left["remote refs"], right["remote refs"])

    def test_lost_push_response_reuses_the_continuation_commit(self):
        result = self.compare_publication(earlier=[
            (GOOD, ["run"], 0, "revise"),
            (REVISION | {"LOSE_PUSH": "1"}, ["run", "--continue-pr"], 1, None),
        ])
        saved = self.assert_continued(result)
        stopped = result["runs/step-2.json"]
        self.assertEqual(stopped["phase"], "committed")
        self.assertEqual(stopped["commit_sha"], saved["commit_sha"])
        self.assertNotIn(RUN + "attempt-3/commit.log", result)
        self.assertEqual(len(result["runs/commit-history"].splitlines()), 2)

    def test_full_revert_creates_a_delta_commit(self):
        result = self.compare_publication(args=INPUT_ARGS, flags=CONTINUE, env=GOOD | {"REVERT_CODE": "1"}, earlier=[
            (GOOD, ["run"], 0, "revise"),
        ])
        saved = self.assert_continued(result)
        self.assertEqual(saved["cycle_outcome"], "published")
        self.assertEqual(result[RUN + "attempt-2/review-2/checked.diff"], b"")
        self.assertIn(b"+base", result[RUN + "attempt-2/commit-message-2/checked.diff"])
        self.assertEqual(result["runs/name.txt"], b"base\n")

    def test_rerun_archives_the_failed_continuation_and_keeps_its_base(self):
        result = self.compare_publication(args=INPUT_ARGS, flags=("--rerun",), env=REVISION, earlier=[
            (GOOD, ["run"], 0, "revise"),
            (REVISION | {"INITIAL_MODE": "fail"}, ["run", "--continue-pr"], 1, "revise"),
            (REVISION, ["run", "--continue-pr"], 1, None),
        ])
        self.assert_only_original_pr(result)
        saved = result[RUN + "state.json"]
        first, failed = saved["cycle_history"]
        self.assertEqual(first["commit_sha"], saved["cycle_base_sha"])
        self.assertEqual(failed["cycle_base_sha"], saved["cycle_base_sha"])
        self.assertEqual(failed["cycle_id"], result["runs/step-2.json"]["cycle_id"])
        self.assertEqual(saved["previous_card_text"], first["card_text"])
        self.assertIn("Карточка изменилась".encode(), result["runs/step-3.stderr"])

    def test_reverted_path_must_pass_scope_before_new_cycle(self):
        result = self.compare_publication(args=INPUT_ARGS, flags=CONTINUE, earlier=[
            (GOOD, ["run"], 0, "forbidden-revert"),
        ], outcome=1, phase="published")
        self.assertNotIn("cycle_history", result[RUN + "state.json"])
        self.assertIn("Путь вне allow_paths: app/name.txt".encode(), result["stderr"])

    def test_missing_state_fails_before_creating_worktree(self):
        reference = observe(PYTHON_CLI, (*INPUT_ARGS, *CONTINUE), setup_inputs)
        candidate = observe(self.go, (*INPUT_ARGS, *CONTINUE), setup_inputs)
        self.assertEqual(differences(reference, candidate), {})
        self.assertEqual(candidate["exit code"], 1)
        self.assertIn("сохранённое состояние".encode(), candidate["stderr"])
