"""Python/Go handoffs in local repositories with a file-only Git transport."""
import contextlib
import hashlib
import json
import os
from pathlib import Path
import select
import subprocess
import unittest

from dev_task import repository
from dev_task.card import read_card
from dev_task.config import load_config
from dev_task.errors import TaskError
from dev_task.events import ExecutionContext
from dev_task.storage import read_json, write_json
from test_differential import INPUT_ARGS, PYTHON_CLI, differences, observe, setup_inputs
import test_workflow


@unittest.skipUnless(os.getenv("DEV_TASK_GO_BINARY"), "set DEV_TASK_GO_BINARY for CLI lock parity")
class WorkflowLockDifferentialTest(unittest.TestCase):
    def test_busy_issue_and_full_repository_stop_before_preparation(self):
        binary = str(Path(os.environ["DEV_TASK_GO_BINARY"]).resolve(strict=True))

        @contextlib.contextmanager
        def occupied(root):
            with contextlib.ExitStack() as stack:
                for _ in range(3):
                    stack.enter_context(repository.repository_slot(root / "repo"))
                if duplicate:
                    stack.enter_context(repository.task_lock(root / "repo", "demo-1"))
                yield

        for duplicate, command, message in ((True, "run", "уже выполняется"), (False, "publish", "заняты все 3 слота")):
            with self.subTest(command=command):
                args = (command, *INPUT_ARGS[1:])
                reference = observe(PYTHON_CLI, args, setup_inputs, before_run=occupied)
                candidate = observe((binary,), args, setup_inputs, before_run=occupied)
                self.assertEqual(reference["exit code"], 1)
                self.assertIn(message.encode(), reference["stderr"])
                self.assertEqual(differences(reference, candidate), {})


@unittest.skipUnless(os.getenv("DEV_TASK_REPOSITORY_PROBE"), "set DEV_TASK_REPOSITORY_PROBE for repository parity")
class RepositoryDifferentialTest(unittest.TestCase):
    def setUp(self):
        self.binary = str(Path(os.environ["DEV_TASK_REPOSITORY_PROBE"]).resolve(strict=True))
        fixture = test_workflow.WorkflowTest()
        self.addCleanup(fixture.doCleanups)
        fixture.setUp()
        self.root = fixture.root.resolve()
        self.repo = self.root / "repo"
        self.git = fixture.g
        self.env = dict(fixture.env, GIT_ALLOW_PROTOCOL="file")
        self.run_dir = self.root / "run"
        self.run_dir.mkdir()
        self.path = self.run_dir / "state.json"
        self.config = load_config(fixture.config, project=self.repo)
        self.card, _ = read_card(fixture.card)
        self.issue = self.card["issue"]
        key = hashlib.sha256(str(self.repo).encode()).hexdigest()[:12]
        self.tree = self.root / "worktrees" / key / self.issue

    def go(self, action, *args, directory=None, code=0):
        result = subprocess.run([self.binary, action, directory or self.root, *args], env=self.env,
                                text=True, input="", capture_output=True, timeout=20)
        self.assertEqual(result.returncode, code, result.stdout + result.stderr)
        if code == 0:
            self.assertEqual(result.stderr, "")
        return result

    def python_prepare(self):
        events = []

        def record(event):
            events.append(f"{event.status} {event.details['name']}\n")

        with ExecutionContext("run", record, self.env).activate():
            with repository.task_lock(self.repo, self.issue), repository.repository_slot(self.repo):
                repository.prepare(self.config, self.card, self.run_dir, self.path)
        return "".join(events)

    def assert_same_error(self, action, reference, *args, directory=None):
        with self.assertRaises(TaskError) as failure:
            reference()
        result = self.go(action, *args, code=1, directory=directory)
        self.assertEqual(result.stderr, str(failure.exception) + "\n")

    def test_create_resume_and_retry_copy_in_both_directions(self):
        (self.repo / ".codex").mkdir()
        config = Path(".codex/config.toml")
        (self.repo / config).write_text("original")
        skill = Path(".agents/skills/my skill/SKILL.md")
        (self.repo / skill).parent.mkdir(parents=True)
        (self.repo / skill).write_text("personal")
        with (self.repo / ".git/info/exclude").open("a") as stream:
            stream.write("\n.codex/\n.agents/\n")
        rsync = self.root / "bin/rsync"
        rsync.write_text("#!/bin/sh\nexit 7\n")
        rsync.chmod(0o755)

        result = self.go("prepare", code=1)
        self.assertIn("completed Создание worktree", result.stdout)
        self.assertIn("failed Копирование локальных файлов", result.stdout)
        self.assertRegex(result.stderr, r"Команда bash .*/copy-worktree-local.sh завершилась с кодом 7\.")
        saved = read_json(self.path)
        self.assertEqual(saved, {
            "base": "develop", "base_sha": self.git(self.repo, "rev-parse", "HEAD"),
            "branch": "feature/" + self.issue, "repo": str(self.repo), "issue": self.issue,
            "remote": "origin", "github_repo": self.config["github_repo"], "phase": "prepared",
            "worktree": str(self.tree), "local_files_copied": False,
        })
        self.assertEqual(repository.assert_worktree(saved), self.tree)
        with self.assertRaisesRegex(TaskError, "кодом 7"):
            self.python_prepare()
        self.assertEqual(saved, read_json(self.path))

        rsync.unlink()
        retry = self.go("prepare")
        self.assertEqual(read_json(self.path), dict(saved, local_files_copied=True))
        self.assertEqual((self.tree / skill).read_text(), "personal")
        self.assertEqual((self.tree / config).read_text(), "original")
        (self.tree / config).write_text("edited")
        self.assertEqual(retry.stdout, self.python_prepare())
        self.assertEqual(self.go("prepare").stdout, retry.stdout)
        self.assertEqual((self.tree / config).read_text(), "edited")

    def test_resume_python_checkpoint_after_base_advances_and_keep_legacy_edits(self):
        self.python_prepare()
        # A changed worktrees_root must not relocate an existing checkout.
        config_path = self.root / "config.json"
        new_root = self.root / "new worktrees"
        write_json(config_path, dict(read_json(config_path), worktrees_root=str(new_root)))
        self.config["worktrees_root"] = new_root
        saved = read_json(self.path)
        saved.pop("local_files_copied")
        saved["extra"] = {"number": 9007199254740993}
        write_json(self.path, saved)
        before = self.path.read_bytes()
        (self.tree / "app/name.txt").write_text("edited")
        self.git(self.repo, "commit", "--allow-empty", "-m", "advance")
        self.git(self.repo, "push", "origin", "develop")

        # Record argv before the fixture replaces the displayed remote URLs.
        trace = self.root / "trace"
        trace.mkdir()
        wrapper = trace / "git"
        wrapper.write_text(
            '#!/bin/sh\nprintf "%s\\0" git "$@" >> "$TEST_ROOT/trace/commands"\n'
            'exec "$TEST_ROOT/bin/git" "$@"\n'
        )
        wrapper.chmod(0o755)
        self.env["PATH"] = str(trace) + os.pathsep + self.env["PATH"]
        commands = trace / "commands"
        progress = self.go("prepare").stdout
        actual = commands.read_bytes()
        commands.write_bytes(b"")
        self.assertEqual(progress, self.python_prepare())
        self.assertEqual(actual, commands.read_bytes())
        self.assertEqual(self.path.read_bytes(), before)
        self.assertFalse(new_root.exists())
        self.assertEqual(self.git(self.tree, "rev-parse", "HEAD"), saved["base_sha"])
        self.assertEqual((self.tree / "app/name.txt").read_text(), "edited")
        write_json(self.path, dict(saved, remote="other"))
        self.assert_same_error("prepare", self.python_prepare)

    def test_reject_wrong_remote_and_existing_branches_without_state(self):
        self.env["DISPLAY_REMOTE"] = "https://user:private@github.test/team/other.git"
        self.assert_same_error("prepare", self.python_prepare)
        del self.env["DISPLAY_REMOTE"]
        self.git(self.repo, "push", "origin", "HEAD:refs/heads/feature/" + self.issue)
        self.assert_same_error("prepare", self.python_prepare)
        self.git(self.repo, "branch", "feature/" + self.issue)
        self.assert_same_error("prepare", self.python_prepare)
        self.tree.mkdir(parents=True)
        self.assert_same_error("prepare", self.python_prepare)
        self.assertFalse(self.path.exists())

    def test_snapshot_and_check_invariants_in_linked_worktree(self):
        self.go("prepare")
        saved = read_json(self.path)
        tree = self.git(self.tree, "write-tree")

        def snapshot():
            before = repository.readonly_snapshot(self.tree)
            result = self.go("snapshot", directory=self.tree)
            self.assertEqual(json.loads(result.stdout), before)
            self.assertEqual(repository.readonly_snapshot(self.tree), before)
            return before

        def changed():
            self.assert_same_error("checks", lambda: repository.assert_unchanged_checks(saved, self.tree, tree), tree)

        self.go("checks", tree)
        clean = snapshot()
        (self.tree / "local.properties").write_text("ignored")
        self.assertEqual(snapshot(), clean)
        extra = self.tree / "app/new\nfile"
        extra.symlink_to("missing")
        changed()
        self.assertEqual(snapshot()["files"][extra.relative_to(self.tree).as_posix()]["target"], "missing")
        extra.unlink()
        tracked = self.tree / "app/name.txt"
        tracked.write_bytes(b"dirty\x00bytes")
        tracked.chmod(0o755)
        dirty = snapshot()
        self.assertNotEqual(dirty["files"], clean["files"])
        changed()
        self.git(self.tree, "add", ".")
        staged = snapshot()
        self.assertNotEqual(staged["index"], dirty["index"])
        self.assertEqual(staged["files"], dirty["files"])
        changed()
        tracked.unlink()
        self.assertEqual(snapshot()["files"]["app/name.txt"], {"kind": "missing"})
        self.git(self.tree, "switch", "-c", "other")
        changed()
        self.assertEqual(snapshot()["branch"], "other")
        self.git(self.tree, "switch", saved["branch"])
        self.git(self.tree, "commit", "-m", "new head")
        changed()
        head = snapshot()["head"]
        self.assertNotEqual(head, saved["base_sha"])
        # A saved commit takes precedence over the cycle base, which in turn
        # takes precedence over the original task base.
        self.git(self.tree, "restore", "app/name.txt")
        current = self.git(self.tree, "write-tree")
        for fields in ({"cycle_base_sha": head}, {"cycle_base_sha": saved["base_sha"], "commit_sha": head}):
            write_json(self.path, dict(saved, **fields))
            self.go("checks", current)
        self.git(self.tree, "switch", "--detach")
        write_json(self.path, dict(saved, cycle_base_sha=head, worktree_branch=""))
        self.go("checks", current)
        self.assertEqual(snapshot()["branch"], "")

    def test_cycle_paths_rename_scope_and_published_head(self):
        self.python_prepare()
        saved = read_json(self.path)
        base = saved["base_sha"]
        saved["last_published_sha"] = base
        write_json(self.path, saved)
        self.assert_same_error("published", lambda: repository.assert_published_remote(self.config, saved))
        self.git(self.tree, "push", "origin", saved["branch"])
        self.go("published")
        (self.tree / "app/previous").write_text("previous cycle")
        (self.tree / "app/kept").write_text("task-only change")
        self.git(self.tree, "add", ".")
        self.git(self.tree, "commit", "-m", "previous")
        saved["cycle_base_sha"] = self.git(self.tree, "rev-parse", "HEAD")
        self.git(self.tree, "push", "origin", saved["branch"])
        self.assert_same_error("published", lambda: repository.assert_published_remote(self.config, saved))
        saved["commit_sha"] = saved["cycle_base_sha"]
        write_json(self.path, saved)
        self.go("published")
        (self.tree / "app/previous").unlink()
        self.git(self.tree, "mv", ".gitignore", "app/moved")
        (self.tree / "app/ new\n").write_text("untracked")
        paths = repository.task_changed_paths(self.tree, saved)
        self.assertEqual(json.loads(self.go("paths").stdout), paths)
        self.assertEqual(paths, [".gitignore", "app/ new\n", "app/kept", "app/moved", "app/previous"])
        self.go("scope", *paths[1:])
        for names in (paths, ["app/nested/key.jks"]):
            self.assert_same_error("scope", lambda: repository.assert_scope(self.config, names), *names)

    @contextlib.contextmanager
    def holding(self, action, directory, *args):
        with subprocess.Popen([self.binary, action, directory, *args], env=self.env, text=True,
                              stdout=subprocess.PIPE, stdin=subprocess.PIPE, stderr=subprocess.PIPE) as child:
            try:
                self.assertTrue(select.select([child.stdout], [], [], 10)[0])
                self.assertEqual(child.stdout.readline(), "acquired\n")
                yield
            finally:
                _, stderr = child.communicate(timeout=10)
                self.assertEqual(child.returncode, 0, stderr)

    def test_shared_task_and_three_slots_across_checkouts(self):
        self.python_prepare()
        with self.holding("task", self.tree, self.issue.lower()):
            with self.assertRaisesRegex(TaskError, "уже выполняется"):
                with repository.task_lock(self.repo, self.issue):
                    self.fail("Python acquired the same task")
        with repository.task_lock(self.repo, self.issue):
            result = self.go("task", self.issue.lower(), directory=self.tree, code=1)
            self.assertIn("уже выполняется", result.stderr)
            self.go("task", "DIFFERENT", directory=self.tree)
        with repository.repository_slot(self.repo), repository.repository_slot(self.tree):
            with self.holding("slot", self.tree):
                with self.assertRaises(TaskError) as error:
                    with repository.repository_slot(self.repo):
                        self.fail("Python acquired a fourth slot")
                result = self.go("slot", directory=self.repo, code=1)
                self.assertEqual(result.stderr, str(error.exception) + "\n")
            self.go("slot", directory=self.repo)

    def test_git_writer_waits_for_python_across_checkouts(self):
        self.python_prepare()
        with repository.git_write_lock(self.repo):
            child = subprocess.Popen([self.binary, "write", self.tree], env=self.env,
                                     stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
            self.addCleanup(child.kill)
            self.addCleanup(child.communicate, timeout=10)
            with self.assertRaises(subprocess.TimeoutExpired):
                child.wait(timeout=0.5)
        self.assertEqual(child.communicate(timeout=10), (b"acquired\n", b""))
        self.assertEqual(child.returncode, 0)
