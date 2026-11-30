"""Compare Go checkpoints and storage primitives with the Python reference."""
import hashlib
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

from dev_task.card import read_card
from dev_task.config import legacy_text_profile, load_config, resolve_profile
from dev_task.errors import TaskError
from dev_task.models import RunRequest
from dev_task.reports import update_reports
from dev_task.state import archive_cycle, configure_cycle, migrate_state
from dev_task.storage import file_digest, read_json, resolve_path, write_json


@unittest.skipUnless(os.getenv("DEV_TASK_STATE_PROBE"), "set DEV_TASK_STATE_PROBE for state parity")
class StateDifferentialTest(unittest.TestCase):
    def fixture(self, fields, *, config=None):
        temp = tempfile.TemporaryDirectory(prefix="devtask-state-")
        self.addCleanup(temp.cleanup)
        root = Path(temp.name).resolve()
        repo = root / "repositories/active"
        repo.mkdir(parents=True)
        (root / "repo-link").symlink_to("repositories/active")
        repo_key = hashlib.sha256(str(repo).encode()).hexdigest()[:12]
        run = root / "runs" / repo_key / "DEMO-1"
        run.mkdir(parents=True)
        worktree = root / "worktrees/DEMO-1"
        worktree.mkdir(parents=True)
        (worktree / "saved.txt").write_text("old checkout", encoding="utf-8")
        write_json(root / "config.json", {
            "github_repo": "github.test/team/app", "worktrees_root": "worktrees", "runs_root": "runs",
            "checks": [{"name": "check", "argv": ["true"]}], **(config or {}),
        })
        (root / "new-task.md").write_text(
            "---\nissue: DEMO-1\nbase: develop\ntitle: New title\ncomplexity: medium\n---\nНовая задача\n",
            encoding="utf-8",
        )
        (run / "task.md").write_bytes("Старая карточка\r\n\rОставить <историю>\n".encode())
        write_json(run / "state.json", {
            "repo": str(repo), "issue": "DEMO-1", "phase": "prepared", "base_sha": "base",
            "worktree": str(worktree), "extension": {"version": 9007199254740993}, **fields,
        })
        return root, repo, run

    def probe(self, action, root, *flags):
        binary = str(Path(os.environ["DEV_TASK_STATE_PROBE"]).resolve(strict=True))
        return subprocess.run([binary, action, str(root), *flags], env={**os.environ, "HOME": str(root)},
                              capture_output=True, text=True, timeout=10)

    def compare(self, action, root, repo, run, *flags):
        state_path = run / "state.json"
        original = state_path.read_bytes()
        expected = read_json(state_path)
        old_cycle = expected.get("cycle_id")
        try:
            migrate_state(expected)
            if action == "configure":
                config = load_config(root / "config.json", project=repo)
                card, _ = read_card(root / "new-task.md")
                args = RunRequest(root / "new-task.md", rerun="--rerun" in flags,
                                  skip_planning="--skip-planning" in flags, skip_review="--skip-review" in flags)
                configure_cycle(config, expected, resolve_profile(config, card), args, run,
                                legacy_text=legacy_text_profile(config))
                migrate_state(expected)
            if action == "archive":
                archive_cycle(expected, run)
        except TaskError as exc:
            actual = self.probe(action, root, *flags)
            self.assertEqual((actual.returncode, actual.stdout, actual.stderr), (1, "", str(exc) + "\n"))
            self.assertEqual(state_path.read_bytes(), original)
            return None

        actual = self.probe(action, root, *flags)
        self.assertEqual((actual.returncode, actual.stdout, actual.stderr), (0, "", ""))
        written = read_json(state_path)
        if expected.get("cycle_id") != old_cycle:
            self.assertRegex(written["cycle_id"], r"^cycle-\d+$")
            self.assertNotEqual(written["cycle_id"], old_cycle)
            expected["cycle_id"] = written["cycle_id"]
        self.assertEqual(written, expected)
        return written

    def test_path_keys_and_raw_and_normalized_digests(self):
        root, repo, run = self.fixture({})
        result = self.probe("storage", root)
        self.assertEqual(result.returncode, 0, result.stderr)
        card = run / "task.md"
        self.assertEqual(json.loads(result.stdout), {
            "repo": str(resolve_path("repo-link", root)),
            "repo_key": hashlib.sha256(str(repo).encode()).hexdigest()[:12],
            "run_dir": str(run),
            "resolved": str(resolve_path("repo-link/../missing/child", root)),
            "home_path": str(root / "missing/check"),
            "file_digest": file_digest(card),
            "text_digest": hashlib.sha256(card.read_text(encoding="utf-8").encode()).hexdigest(),
        })
        self.assertNotEqual(file_digest(card), hashlib.sha256(card.read_text().encode()).hexdigest())

    def test_migrate_published_v3_and_python_reads_go_checkpoint(self):
        root, repo, run = self.fixture({
            "phase": "published", "workflow_version": 3, "commit_sha": "head",
            "result": {"status": "implemented", "blockers": ["SDK недоступен <локально>"]},
            "cycle_history": [{"cycle_id": "cycle-previous", "commit_sha": "previous"}],
        })
        plan = run / "attempt-1/plan.md"
        plan.parent.mkdir()
        plan.write_text("Сохранённый план", encoding="utf-8")
        path = run / "state.json"
        data = read_json(path)
        data["plan_path"] = str(plan)
        write_json(path, data)
        written = self.compare("migrate", root, repo, run)
        self.assertEqual(written["workflow_version"], 4)
        self.assertEqual(written["last_published_sha"], "head")
        self.assertEqual(written["result"]["verification_limits"], [])
        self.assertEqual(Path(written["worktree"], "saved.txt").read_text(), "old checkout")
        self.assertEqual(Path(written["plan_path"]).read_text(encoding="utf-8"), "Сохранённый план")
        update_reports(read_json(path), run)
        report = read_json(run / "report.json")
        self.assertEqual(report["cycle_history"], data["cycle_history"])
        self.assertEqual(report["plan_path"], str(plan))
        self.assertIn("Завершённый цикл cycle-previous", (run / "report.md").read_text(encoding="utf-8"))

    def test_versions_without_saved_profiles(self):
        for version in (None, 0, 1, 2):
            with self.subTest(version=version):
                fields = {} if version is None else {"workflow_version": version}
                written = self.compare("configure", *self.fixture(fields))
                self.assertEqual(written["workflow_version"], 4)
                self.assertEqual(written["planning_status"], "pending")
                self.assertEqual(written["review_fix_attempts"], 0)

    def test_legacy_attempts_distinguish_previous_current_and_ambiguous_cycles(self):
        for usage, events, defaults, started in (
            ({"stage": "coding", "cycle_id": "cycle-current"}, False, {}, True),
            ({"stage": "coding", "cycle_id": "cycle-previous"}, False, {"result": {"status": "implemented"}}, False),
            ({"stage": "planning"}, True, {}, False),
            (None, True, {}, True),
            (["damaged usage shape"], True, {}, True),
            (None, False, {"result": {"status": "implemented"}}, True),
            ({"cycle_id": "cycle-current"}, True, {"coding_started": False}, False),
        ):
            with self.subTest(usage=usage, events=events, defaults=defaults):
                root, repo, run = self.fixture({
                    "workflow_version": 2, "cycle_id": "cycle-current",
                    "check_fix_attempts": 1, "review_fix_attempts": 2, "pending_review_fix": True, **defaults,
                })
                attempt = run / "attempt-1"
                attempt.mkdir()
                if usage is not None:
                    write_json(attempt / "usage.json", usage)
                if events:
                    (attempt / "events.jsonl").write_text("{}\n")
                written = self.compare("configure", root, repo, run)
                self.assertEqual(written["coding_started"], started)
                self.assertEqual(written["planning_status"], "skipped" if started else "pending")
                self.assertEqual((written["check_fix_attempts"], written["review_fix_attempts"]), (1, 2))

    def test_legacy_setup_and_text_profile_defaults(self):
        setup = [{"name": "prepare", "argv": ["bash", "setup.sh"]}]
        for valid_setup in (True, False):
            with self.subTest(valid_setup=valid_setup):
                root, repo, run = self.fixture({"workflow_version": 2}, config={
                    "setup": setup,
                    "models": {"luna": "legacy-model"},
                })
                state_path = run / "state.json"
                data = read_json(state_path)
                config = load_config(root / "config.json", project=repo)
                card, _ = read_card(root / "new-task.md")
                profile = resolve_profile(config, card)
                data["execution_profile"] = {k: v for k, v in profile.items() if k not in ("planning", "text")}
                attempt = run / "attempt-8"
                attempt.mkdir()
                data["last_attempt"] = str(attempt)
                write_json(state_path, data)
                write_json(attempt / "setup.json", [{**setup[0], "exit_code": 0 if valid_setup else 7}])
                written = self.compare("configure", root, repo, run)
                self.assertEqual(written["setup_completed"], valid_setup)
                self.assertEqual(written["execution_profile"]["text"], {"model": "legacy-model", "effort": "low"})

    def test_modern_resume_preserves_the_persisted_profile_and_skip_guards(self):
        root, repo, run = self.fixture({"workflow_version": 3, "cycle_id": "cycle-existing", "commit_sha": "head"})
        config = load_config(root / "config.json", project=repo)
        card, _ = read_card(root / "new-task.md")
        profile = resolve_profile(config, card)
        profile["text"] = {"model": "old-model", "effort": "low"}
        path = run / "state.json"
        saved = read_json(path)
        saved["execution_profile"] = profile
        write_json(path, saved)
        written = self.compare("configure", root, repo, run)
        self.assertEqual(written["execution_profile"], profile)
        for flag in ("--skip-planning", "--skip-review"):
            with self.subTest(flag=flag):
                self.assertIsNone(self.compare("configure", root, repo, run, flag))

    def test_rerun_archives_the_old_card_and_resets_only_current_cycle(self):
        saved = {
            "workflow_version": 4, "phase": "verified", "cycle_id": "cycle-old", "cycle_base_sha": "parent",
            "cycle_history": [{"cycle_id": "cycle-earlier"}], "cycle_outcome": "no_changes",
            "check_fix_attempts": 2, "review_fix_attempts": 3, "requires_rerun": "check",
            "result": {"status": "implemented"}, "plan_path": "previous-plan.md", "checked_tree": "tree",
        }
        root, repo, run = self.fixture(saved)
        written = self.compare("configure", root, repo, run, "--rerun", "--skip-planning", "--skip-review")
        self.assertEqual(written["cycle_base_sha"], "parent")
        self.assertEqual(written["review_skip_reason"], "--skip-review")
        self.assertEqual(written["planning_skip_reason"], "--skip-planning")
        self.assertNotIn("checked_tree", written)
        self.assertNotIn("plan_path", written)
        self.assertEqual(written["cycle_history"][-1]["card_text"], "Старая карточка\n\nОставить <историю>\n")
        self.assertEqual(written["cycle_history"][-1]["plan_path"], "previous-plan.md")
        self.assertEqual(written["cycle_history"][-1]["check_fix_attempts"], 2)

    def test_missing_card_in_archive_and_state_guards(self):
        root, repo, run = self.fixture({"phase": "published", "cycle_id": "existing", "commit_sha": "head"})
        (run / "task.md").unlink()
        written = self.compare("archive", root, repo, run)
        self.assertEqual(written["cycle_history"][-1]["card_text"], "")
        self.assertEqual(written["cycle_history"][-1]["commit_sha"], "head")
        for fields, flags in (
            ({"workflow_version": 5}, ("--rerun",)),
            ({"commit_sha": "head"}, ("--rerun",)),
            ({"commit_sha": "head"}, ()),
            ({"workflow_version": 4}, ()),
            ({"requires_rerun": "check"}, ()),
        ):
            with self.subTest(fields=fields, flags=flags):
                self.assertIsNone(self.compare("configure", *self.fixture(fields), *flags))
