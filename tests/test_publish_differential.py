"""Compare publication with Python using a bare remote and fake GitHub."""
from contextlib import contextmanager
import json
import os
import subprocess
import unittest

from test_branch_review_differential import TRACE
from test_checks_differential import CheckComparison
from test_differential import INPUT_ARGS, PYTHON_CLI, differences, observe, setup_inputs
from test_run_differential import RUN
from test_task_review_differential import GOOD as REVIEW_GOOD, review_fixture
from test_workflow import REAL_GIT


PUBLISH = ("publish", *INPUT_ARGS[1:])
GOOD = REVIEW_GOOD | {"AGENT_LIMITS": '{"coding":["SDK unavailable"]}'}
HOOK = """#!/bin/sh
if [ "$HOOK_FAIL" = "1" ]; then
    echo 'hook stdout'
    echo 'hook stderr' >&2
    exit 1
fi
if [ "$HOOK_MUTATE" = "1" ]; then
    echo 'changed by hook' > app/name.txt
    git add app/name.txt
fi
"""
REPO_HOOK = """
expected="$(git rev-parse --show-toplevel)/githooks"
actual="$(git config --get core.hooksPath)"
[ "$actual" = "$expected" ] || exit 2
echo "Verified worktree hooks: $actual"
"""
PUSH_FAULTS = r"""
import subprocess

args = sys.argv[1:]
if args[:1] == ["push"] and os.environ.get("FAIL_PUSH"):
    sys.exit(17)
if (root / "worktrees") in Path.cwd().parents:
    def real_git(*argv):
        subprocess.run([os.environ["REAL_GIT"], *argv], check=True, capture_output=True)

    if args == ["rev-parse", "--git-common-dir"] and os.environ.get("WORKTREE_PUSH_URL"):
        alternate = str(root / "alternate.git")
        real_git("init", "--bare", alternate)
        real_git("config", "extensions.worktreeConfig", "true")
        real_git("config", "--worktree", "remote.origin.pushurl", alternate)
    if args == ["remote", "get-url", "--push", "--all", "origin"] and os.environ.get("WORKTREE_PUSH_URL"):
        os.execv(os.environ["REAL_GIT"], [os.environ["REAL_GIT"], *args])
    change_head = os.environ.get("CHANGE_HEAD")
    if ((change_head == "lock" and args == ["rev-parse", "--git-common-dir"])
            or (change_head == "push" and args[:1] == ["push"])):
        prior_head = subprocess.check_output([os.environ["REAL_GIT"], "rev-parse", "HEAD"], text=True).strip()
        Path("app/name.txt").write_text("unchecked change\n")
        real_git("commit", "-am", "Concurrent commit")
        if change_head == "push":
            # Git can resolve an unqualified push source to a branch named like a SHA.
            real_git("branch", prior_head)
"""


def publish_fixture(root, key, *, hooks=None, **options):
    review_fixture(root, key, **options)
    config_path = root / "settings/config.json"
    config = json.loads(config_path.read_text())
    config["agents"] = {"text": {"model": "fixture-writer", "effort": "high"}}
    config_path.write_text(json.dumps(config))
    card = root / "card.md"
    card.write_text(card.read_text().replace("title: Task", "title: Task\njira: https://jira.test/browse/DEMO-1"))
    git = root / "bin/git"
    remote_check = 'if sys.argv[1:3] == ["remote", "get-url"]:'
    git.write_text(git.read_text().replace(remote_check, PUSH_FAULTS + "\n" + remote_check))
    gh = root / "bin/gh"
    shebang, script = gh.read_text().split("\n", 1)
    script = script.replace('if sys.argv[1:3] == ["pr", "list"]:', '''
if sys.argv[1:3] == ["pr", "list"] and os.environ.get("BAD_PR_LIST"):
    print("{")
    sys.exit(0)
if sys.argv[1:3] == ["pr", "list"]:''')
    script = script.replace('    print(pr["url"])', '''    if os.environ.get("INTERRUPT_PR_CREATE"):
        import signal, time
        os.kill(os.getppid(), signal.SIGINT)
        time.sleep(3)
    print(pr["url"])''')
    gh.write_text(shebang + "\n" + TRACE + script)
    fake = root / "bin/codex"
    fake.write_text(fake.read_text().replace('if "subject" in schema["properties"]:\n    sys.stdin.read()', r"""
if "subject" in schema["properties"]:
    sys.stdin.read()
    if os.environ.get("MUTATE_COMMIT"):
        Path("app/name.txt").write_text("changed during message generation\n")
    if os.environ.get("FAIL_COMMIT_MODEL"):
        sys.exit(9)"""))
    check = root / "check.py"
    check.write_text(check.read_text().replace('if mode == "always" or content != "fixed\\n":', '''
if mode == "accept-hook" and content == "changed by hook\\n":
    sys.exit(0)
if mode == "always" or content != "fixed\\n":'''))
    if hooks is None:
        return
    repo = root / "repo"
    hooks_path = repo / "githooks" if hooks == "repo" else root / "hooks"
    hooks_path.mkdir()
    hook = hooks_path / "pre-commit"
    hook.write_text(HOOK + (REPO_HOOK if hooks == "repo" else "exit 0\n"))
    hook.chmod(0o755)

    def git_command(*args):
        subprocess.run([REAL_GIT, *args], cwd=repo, check=True, capture_output=True, env=os.environ | {
            "GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_NOSYSTEM": "1", "GIT_ALLOW_PROTOCOL": "file",
            "GIT_AUTHOR_DATE": "2024-01-03T00:00:00Z", "GIT_COMMITTER_DATE": "2024-01-03T00:00:00Z",
        })

    if hooks == "repo":
        git_command("add", "githooks")
        git_command("commit", "-m", "Add hooks")
        git_command("push", "origin", "develop")
    git_command("config", "core.hooksPath", str(hooks_path))


class PublicationComparison(CheckComparison):
    prepare_fixture = staticmethod(publish_fixture)

    @contextmanager
    def capture_worktree(self, root):
        with super().capture_worktree(root):
            yield
            state_path, = (root / "runs").glob("*/DEMO-1/state.json")
            saved = json.loads(state_path.read_text())
            for name, cwd, args in (
                ("commit-history", saved["worktree"], ("log", "--format=%s", saved["base_sha"] + "..HEAD")),
                ("hooks-config", root / "repo", ("config", "--get", "core.hooksPath")),
                ("upstream", saved["worktree"], ("for-each-ref", "--format=%(upstream:short)", "refs/heads/" + saved["branch"])),
            ):
                data = subprocess.run([REAL_GIT, *args], cwd=cwd, capture_output=True).stdout
                (root / "runs" / name).write_bytes(data)
            alternate = root / "alternate.git"
            if alternate.is_dir():
                data = subprocess.check_output([REAL_GIT, "-C", str(alternate), "for-each-ref"])
                (root / "runs" / "alternate-refs").write_bytes(data)

    def compare_publication(self, *, args=PUBLISH, flags=(), earlier=(), env=GOOD, outcome=0, phase="published", **fixture):
        options = dict(complexity="medium", timeout=10, **fixture)
        observations = []
        for command in (PYTHON_CLI, self.go):
            steps = [(command, *step) for step in earlier]
            observation, stderr = self.launch(command, args, steps, env, flags, **options)
            self.assertEqual(observation["exit code"], outcome, stderr)
            self.assertEqual(observation[RUN + "state.json"]["phase"], phase)
            observations.append(observation)
        reference, candidate = observations
        self.assertEqual(differences(reference, candidate | {"calls": self.comparable_go_calls(candidate)}), {})
        return candidate

    def comparable_go_calls(self, result):
        # Compare the full trace after accounting for the Go push safeguards
        # and the explicit upstream setup needed when pushing a commit SHA.
        saved = result[RUN + "state.json"]
        checkpoints = [saved, *(value for name, value in result.items()
                                if name.startswith("runs/step-") and name.endswith(".json"))]
        commits = {value["commit_sha"] for value in checkpoints if value.get("commit_sha")}
        bases = {value.get("cycle_base_sha") for value in checkpoints}
        branch, remote = saved["branch"], saved["remote"]
        ref = "refs/heads/" + branch

        def git(*args):
            return (json.dumps([saved["worktree"], "git", *args]) + "\n").encode()

        lock = git("rev-parse", "--git-common-dir")
        push_checks = b"".join((
            git("rev-parse", "--show-toplevel"),
            git("branch", "--show-current"),
            git("rev-parse", "HEAD"),
            git("remote", "get-url", "--push", "--all", remote),
        ))
        remote_tip = (json.dumps([saved["repo"], "git", "ls-remote", "--heads", remote, ref]) + "\n").encode()
        upstream = (git("config", "--local", "branch." + branch + ".remote", remote)
                    + git("config", "--local", "--replace-all", "branch." + branch + ".merge", ref))
        calls = result["calls"]
        for commit in sorted(commits):
            push = lock + push_checks + git("push", remote, commit + "^{commit}:" + ref)
            calls = calls.replace(push + upstream, push)
            calls = calls.replace(push, lock + git("push", "-u", remote, "HEAD:" + ref))
            # A continuation can read a previous commit's tree to detect a
            # no-change cycle. A successful check of HEAD's tree reads status next.
            suffix = git("status", "--porcelain") if commit in bases else b""
            calls = calls.replace(git("rev-parse", commit + "^{tree}") + suffix, git("rev-parse", "HEAD^{tree}") + suffix)
        calls = calls.replace(lock + push_checks + remote_tip, lock + remote_tip)
        return calls

    def commands(self, result, executable):
        return [args for line in result["calls"].splitlines()
                if line.startswith(b"[") and (args := json.loads(line))[1] == executable]


@unittest.skipUnless(os.getenv("DEV_TASK_GO_BINARY"), "set DEV_TASK_GO_BINARY for publication parity")
class PublishDifferentialTest(PublicationComparison):
    def assert_published_once(self, result):
        state = result[RUN + "state.json"]
        self.assertEqual(state["phase"], "published")
        self.assertEqual(state["last_published_sha"], state["commit_sha"])
        self.assertEqual(state["commit_message_tree"], state["checked_tree"])
        self.assertEqual(result["runs/commit-history"].decode().splitlines(), [state["commit_message"]])
        self.assertEqual(result["runs/status"], b"")
        self.assertEqual(result["runs/upstream"], b"origin/feature/DEMO-1\n")
        self.assertIn(state["commit_sha"].encode() + b" commit\trefs/heads/feature/DEMO-1", result["remote refs"])
        self.assertEqual(result["github-prs.json"], [state["pr"]])
        self.assertEqual(sum(row[2:4] == ["pr", "create"] for row in self.commands(result, "gh")), 1)
        self.assertEqual(result[RUN + "report.json"]["stages"]["commit_message"]["tokens"]["total_tokens"], 30)

    def test_run_publishes_and_repeated_publish_only_checks_pr_identity(self):
        result = self.compare_publication(earlier=[(GOOD, ["run"], 0, None)])
        self.assert_published_once(result)
        self.assertEqual(result["runs/step-1.json"], result[RUN + "state.json"])
        self.assertEqual(self.check_names(result), ["setup", "first", "second"])
        self.assertIn("Draft PR уже существует".encode(), result["stdout"])
        self.assertEqual([argv[3] for argv in self.commands(result, "gh")], ["list", "create", "list", "list"])
        self.assertIn("Задача: https://jira.test/browse/DEMO-1".encode(), result[RUN + "pr-body.md"])
        self.assertIn(b"- SDK unavailable", result[RUN + "pr-body.md"])

    def test_explicit_publish_rechecks_and_creates_the_pr(self):
        result = self.compare_publication(earlier=[(GOOD, ["run", "--local-only"], 0, None)])
        self.assert_published_once(result)
        self.assertEqual(self.check_names(result), ["setup", "first", "second", "first", "second"])
        self.assertNotIn("commit_sha", result["runs/step-1.json"])
        commit, = [argv for argv in self.commands(result, "codex") if any("commit-message-1" in arg for arg in argv)]
        self.assertEqual(commit[commit.index("--model") + 1], "fixture-writer")
        self.assertEqual(commit[commit.index("--sandbox") + 1], "read-only")
        self.assertNotIn("--add-dir", commit)
        self.assertIn(b"+fixed", result[RUN + "attempt-2/commit-message-1/checked.diff"])

    def test_failed_push_and_lost_pr_response_reuse_the_commit(self):
        for fault in ("FAIL_PUSH", "GH_LOST_RESPONSE"):
            with self.subTest(fault=fault):
                result = self.compare_publication(earlier=[(GOOD | {fault: "1"}, ["run"], 1, None)])
                self.assert_published_once(result)
                stopped = result["runs/step-1.json"]
                self.assertEqual(stopped["phase"], "committed")
                self.assertEqual(stopped["commit_sha"], result[RUN + "state.json"]["commit_sha"])
                self.assertNotIn(RUN + "attempt-2/commit.log", result)

    def test_worktree_push_url_is_checked_before_push(self):
        result, stderr = self.launch(self.go, INPUT_ARGS, [], GOOD | {"WORKTREE_PUSH_URL": "1"},
                                     complexity="medium", timeout=10)
        self.assertEqual(result["exit code"], 1, stderr)
        self.assertIn("remote должен указывать на GitHub", stderr)
        self.assertEqual(result[RUN + "state.json"]["phase"], "committed")
        self.assertEqual(result["runs/alternate-refs"], b"")
        self.assertNotIn(b"refs/heads/feature/DEMO-1", result["remote refs"])
        self.assertNotIn("github-prs.json", result)

    def test_head_change_at_push_lock_stops_publication(self):
        result, stderr = self.launch(self.go, INPUT_ARGS, [], GOOD | {"CHANGE_HEAD": "lock"},
                                     complexity="medium", timeout=10)
        self.assertEqual(result["exit code"], 1, stderr)
        self.assertIn("HEAD изменился вне dev-task", stderr)
        self.assertIn(b"Concurrent commit\n", result["runs/commit-history"])
        self.assertEqual(result[RUN + "state.json"]["phase"], "committed")
        self.assertNotIn(b"refs/heads/feature/DEMO-1", result["remote refs"])
        self.assertNotIn("github-prs.json", result)

    def test_push_uses_saved_commit_even_if_head_moves_after_validation(self):
        result, stderr = self.launch(self.go, INPUT_ARGS, [], GOOD | {"CHANGE_HEAD": "push"},
                                     complexity="medium", timeout=10)
        self.assertEqual(result["exit code"], 1, stderr)
        self.assertIn("HEAD изменился вне dev-task", stderr)
        self.assertIn(b"Concurrent commit\n", result["runs/commit-history"])
        saved = result[RUN + "state.json"]
        self.assertEqual(saved["last_published_sha"], saved["commit_sha"])
        self.assertIn(saved["commit_sha"].encode() + b" commit\trefs/heads/feature/DEMO-1", result["remote refs"])

    def test_git_hook_failure_keeps_the_message_and_retries_without_codex(self):
        result = self.compare_publication(hooks="custom", earlier=[
            (GOOD | {"HOOK_FAIL": "1"}, ["run"], 1, None),
        ])
        self.assert_published_once(result)
        stopped = result["runs/step-1.json"]
        self.assertNotIn("commit_sha", stopped)
        self.assertEqual(stopped["commit_message"], result[RUN + "state.json"]["commit_message"])
        self.assertEqual(result[RUN + "attempt-1/commit.log"], b"hook stdout\nhook stderr\n")
        self.assertNotIn(b"hook stderr", result["runs/step-1.stderr"])
        self.assertEqual(result["runs/hooks-config"], b"<fixture>/hooks\n")

    def test_repository_hooks_run_from_the_worktree(self):
        result = self.compare_publication(args=INPUT_ARGS, hooks="repo")
        self.assert_published_once(result)
        self.assertIn(b"Verified worktree hooks: <fixture>/worktrees/<repo-key>/DEMO-1/githooks",
                      result[RUN + "attempt-1/commit.log"])
        self.assertEqual(result["runs/hooks-config"], b"<fixture>/repo/githooks\n")

    def test_hook_and_commit_message_failures_block_publication(self):
        for fault, phase in (("HOOK_MUTATE", "committed"), ("MUTATE_COMMIT", "reviewed"), ("FAIL_COMMIT_MODEL", "reviewed")):
            with self.subTest(fault=fault):
                result = self.compare_publication(args=INPUT_ARGS, hooks="repo", env=GOOD | {fault: "1"}, outcome=1, phase=phase)
                self.assertNotIn("github-prs.json", result)
                self.assertNotIn(b"refs/heads/feature/DEMO-1", result["remote refs"])
                self.assertEqual([argv[3] for argv in self.commands(result, "gh")], ["list"])

    def test_rechecking_a_hook_modified_commit_cannot_publish_it_with_review_skipped(self):
        result, stderr = self.launch(self.go, PUBLISH, [
            (self.go, GOOD | {"HOOK_MUTATE": "1"}, ["run", "--skip-review"], 1, None),
        ], GOOD | {"CHECK_MODE": "accept-hook"}, complexity="medium", timeout=10, hooks="repo")
        self.assertEqual(result["exit code"], 1, stderr)
        self.assertIn("Git hook изменил проверенный снимок", stderr)
        self.assertNotIn("github-prs.json", result)
        self.assertNotIn(b"refs/heads/feature/DEMO-1", result["remote refs"])

    def test_publish_cannot_repair_checks_or_approve_changed_code(self):
        for env, edit, phase, error in (
            (GOOD | {"CHECK_MODE": "always"}, None, "implemented", "Автоисправление доступно через run"),
            (GOOD, "source", "verified", "Нет актуального успешного review"),
        ):
            with self.subTest(edit=edit):
                result = self.compare_publication(earlier=[(GOOD, ["run", "--local-only"], 0, edit)],
                                                  env=env, outcome=1, phase=phase)
                self.assertIn(error.encode(), result["stderr"])
                self.assertNotIn("commit_sha", result[RUN + "state.json"])
                self.assertNotIn("github-prs.json", result)
                self.assertEqual(self.commands(result, "gh"), [])

    def test_publish_handoffs_after_lost_pr_response(self):
        for first, last in ((PYTHON_CLI, self.go), (self.go, PYTHON_CLI)):
            with self.subTest(last=last):
                result, stderr = self.launch(last, PUBLISH, [
                    (first, GOOD | {"GH_LOST_RESPONSE": "1"}, ["run"], 1, None),
                ], GOOD, complexity="medium", timeout=10)
                self.assertEqual(result["exit code"], 0, stderr)
                self.assert_published_once(result)
                self.assertEqual(result["runs/step-1.json"]["commit_sha"], result[RUN + "state.json"]["commit_sha"])

    def test_interrupted_pr_creation_handoffs_reuse_the_commit_and_pr(self):
        for first, last in ((PYTHON_CLI, self.go), (self.go, PYTHON_CLI)):
            with self.subTest(resume=last):
                result, stderr = self.launch(last, PUBLISH, [
                    (first, GOOD | {"INTERRUPT_PR_CREATE": "1"}, ["run"], 130, None),
                ], GOOD, complexity="medium", timeout=10)
                self.assertEqual(result["exit code"], 0, stderr)
                self.assert_published_once(result)
                saved, stopped = result[RUN + "state.json"], result["runs/step-1.json"]
                self.assertEqual(stopped["phase"], "committed")
                self.assertNotIn("pr", stopped)
                for field in ("cycle_id", "worktree", "commit_sha", "checked_tree"):
                    self.assertEqual(saved[field], stopped[field], field)
                self.assertNotIn(RUN + "attempt-2/commit.log", result)

    def test_publish_without_state(self):
        reference = observe(PYTHON_CLI, PUBLISH, setup_inputs)
        candidate = observe(self.go, PUBLISH, setup_inputs)
        self.assertEqual(differences(reference, candidate), {})
        self.assertIn("Сначала выполните run.".encode(), candidate["stderr"])

    def test_malformed_pr_lookup_stops_before_commit(self):
        result = self.compare_publication(args=INPUT_ARGS, env=GOOD | {"BAD_PR_LIST": "1"}, outcome=1, phase="reviewed")
        saved = result[RUN + "state.json"]
        self.assertIn("JSONDecodeError: ", saved["last_error"])
        self.assertNotIn("commit_sha", saved)
        self.assertEqual([argv[3] for argv in self.commands(result, "gh")], ["list"])
