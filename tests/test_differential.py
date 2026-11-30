"""Compare CLI behavior using independent local repositories and fake services."""
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import unittest

import test_workflow as workflow


PYTHON_CLI = (sys.executable, str(workflow.SCRIPT))
REPORT_ARGS = ("report", "task.md", "--project", "repo", "--config", "config.json")
PROGRESS_DURATION = re.compile(r"(?m)^(\[(?:Готово|Ошибка|Прервано)\] [^\n]+) — \d+\.\d+ с$".encode())


def observe(executable, args, prepare=None, *, cwd="."):
    with tempfile.TemporaryDirectory(prefix="devtask-diff-") as directory:
        root = Path(directory).resolve()
        repo = root / "repo"
        remote = root / "remote.git"
        bin_path = root / "bin"
        workflow.install_fake_commands(bin_path)
        env = {
            "HOME": str(root),
            "PATH": str(bin_path) + os.pathsep + os.environ["PATH"],
            "TEST_ROOT": str(root),
            "REAL_GIT": workflow.REAL_GIT,
            "GIT_CONFIG_GLOBAL": os.devnull,
            "GIT_CONFIG_NOSYSTEM": "1",
            "GIT_ALLOW_PROTOCOL": "file",
            "GIT_AUTHOR_DATE": "2024-01-01T00:00:00Z",
            "GIT_COMMITTER_DATE": "2024-01-01T00:00:00Z",
            "PYTHONUTF8": "1",
        }

        def git(cwd, *argv):
            return subprocess.run([workflow.REAL_GIT, *argv], cwd=cwd, env=env,
                                  capture_output=True, check=True, timeout=30).stdout

        git(root, "init", "--bare", str(remote))
        git(root, "init", "-b", "develop", str(repo))
        (repo / "name.txt").write_text("original\n", encoding="utf-8")
        git(repo, "add", "name.txt")
        git(repo, "config", "user.name", "Test Developer")
        git(repo, "config", "user.email", "test@example.invalid")
        git(repo, "commit", "-m", "Initial")
        git(repo, "remote", "add", "origin", str(remote))
        git(repo, "push", "origin", "develop")
        repo_key = hashlib.sha256(os.fsencode(repo)).hexdigest()[:12]
        if prepare:
            prepare(root, repo_key)

        def normalize(value):
            return value.replace(os.fsencode(root), b"<fixture>").replace(
                f"/{repo_key}/".encode(), b"/<repo-key>/")

        result = subprocess.run([*executable, *args], cwd=root / cwd, env=env, capture_output=True, timeout=30)
        observation = {
            "exit code": result.returncode,
            "stdout": PROGRESS_DURATION.sub(rb"\1 <elapsed>", normalize(result.stdout)),
            "stderr": normalize(result.stderr),
            "checkout status": git(repo, "status", "--porcelain=v1", "--untracked-files=all"),
            "local refs": git(repo, "for-each-ref"),
            "remote refs": git(remote, "for-each-ref"),
        }
        for path in (root / "runs").rglob("*"):
            if path.is_file():
                name = normalize(b"/" + os.fsencode(path.relative_to(root)))[1:].decode()
                observation[name] = normalize(path.read_bytes())
        for name in ("calls", "codex-calls.jsonl", "github-prs.json"):
            path = root / name
            if path.is_file():
                observation[name] = normalize(path.read_bytes())
        return observation


def differences(reference, candidate):
    return {name: (reference.get(name), candidate.get(name))
            for name in sorted(reference.keys() | candidate.keys())
            if reference.get(name) != candidate.get(name)}


def seed_report(root, repo_key):
    (root / "config.json").write_text(json.dumps({
        "github_repo": "github.test/team/app",
        "runs_root": "runs",
        "worktrees_root": "worktrees",
        "checks": [{"name": "unused", "argv": ["false"]}],
    }), encoding="utf-8")
    (root / "task.md").write_text(
        "---\nissue: DEMO-1\nbase: develop\ntitle: Report fixture\ncomplexity: trivial\n---\nRead the report.\n",
        encoding="utf-8",
    )
    run = root / "runs" / repo_key / "DEMO-1"
    run.mkdir(parents=True)
    (run / "state.json").write_text('{"issue": "DEMO-1", "phase": "verified"}\n', encoding="utf-8")


class DifferentialTest(unittest.TestCase):
    def test_equivalent_report_runs_match(self):
        reference = observe(PYTHON_CLI, REPORT_ARGS, seed_report)
        candidate = observe(PYTHON_CLI, REPORT_ARGS, seed_report)
        self.assertEqual(reference["exit code"], 0, reference["stderr"])
        self.assertIn("runs/<repo-key>/DEMO-1/report.md", reference)
        self.assertNotIn("calls", reference)
        self.assertEqual(differences(reference, candidate), {})

    def test_detects_exit_and_artifact_changes(self):
        wrapper = """
import subprocess
import sys
from pathlib import Path

subprocess.run(sys.argv[1:], check=True)
report, = Path("runs").glob("*/*/report.md")
with report.open("ab") as stream:
    stream.write(b"changed report")
sys.exit(42)
"""
        reference = observe(PYTHON_CLI, REPORT_ARGS, seed_report)
        changed = observe((sys.executable, "-c", wrapper, *PYTHON_CLI), REPORT_ARGS, seed_report)
        diff = differences(reference, changed)
        self.assertEqual(set(diff), {"exit code", "runs/<repo-key>/DEMO-1/report.md"})
        self.assertEqual(diff["exit code"], (0, 42))

@unittest.skipUnless(os.environ.get("DEV_TASK_GO_BINARY"), "set DEV_TASK_GO_BINARY to test the Go preview")
class GoInputsTest(unittest.TestCase):
    def compare(self, args, prepare=None, *, cwd=".", code=1, python_diagnostic=None):
        binary = Path(os.environ["DEV_TASK_GO_BINARY"]).resolve(strict=True)
        reference = observe(PYTHON_CLI, args, prepare, cwd=cwd)
        preview = observe((str(binary),), args, prepare, cwd=cwd)
        self.assertEqual(reference["exit code"], code, reference["stderr"])
        delta = differences(reference, preview)
        if python_diagnostic is None:
            self.assertEqual(delta, {})
        else:
            self.assertEqual(delta, {"stderr": (
                ("dev-task: " + python_diagnostic + "\n").encode(),
                b"dev-task: Go preview does not implement commands yet\n",
            )})
        self.assertNotIn("calls", preview)
        return preview

    def test_arguments_and_help(self):
        cases = (
            (("--help",), 0), (("run", "-h"), 0), ((), 2), (("run",), 2),
            (("unknown", "card.md"), 2), (("run", "card.md", "--oops"), 2),
            (("run", "card.md", "--skip"), 2), (("run", "card.md", "--config"), 2),
            (("run", "card.md", "--local-only=yes"), 2),
            (("review", "topic"), 2), (("run", "card.md", "--base=main"), 2),
            (("review", "topic", "--base", "main", "--local-only"), 2),
            (("publish", "card.md", "--local-only"), 1),
            (("report", "card.md", "--skip-review"), 1),
            (("run", "card.md", "--rerun", "--continue-pr"), 1),
        )
        for args, code in cases:
            with self.subTest(args=args):
                self.compare(args, code=code)

    def test_project_and_config_paths(self):
        def default_config(root, key):
            setup_inputs(root, key)
            (root / "repo/subdir").mkdir()
            (root / "repo/.dev-task").mkdir()
            config = json.loads((root / "settings/config.json").read_text())
            config.update(runs_root="../../runs", worktrees_root="../../worktrees")
            (root / "repo/.dev-task/config.json").write_text(json.dumps(config), encoding="utf-8")

        self.compare(("run", "card.md", "--project", "missing"))
        self.compare(("run", "card.md", "--project", ".", "--config", "absent.json"))
        self.compare(("run", "card.md", "--project", "repo"))
        self.compare(("run", "missing.md", *INPUT_ARGS[2:]), setup_inputs)
        self.compare(("report", "../../card.md"), default_config, cwd="repo/subdir",
                     python_diagnostic="Состояние задачи не найдено; сначала выполните run.")
        self.compare(("report", "../card.md", "--project", "../repo", "--conf=config.json"),
                     setup_inputs, cwd="settings",
                     python_diagnostic="Состояние задачи не найдено; сначала выполните run.")
        self.compare(("report", "--project", "removed-checkout", "--config", "settings/config.json", "--", "-card.md"),
                     setup_inputs, python_diagnostic="Состояние задачи не найдено; сначала выполните run.")

    def test_configuration_errors_and_deprecation(self):
        invalid_configs = (
            {"env": {"A=B": "x"}}, {"env": {"X": 2}}, {"github_repo": "owner/repo"},
            {"runs_root": "../repo/runs"}, {"runs_root": "../worktrees/runs"},
            {"tasks_root": " "}, {"android_home": False}, {"remote": "-origin"},
            {"checks": []}, {"checks": [{"name": "blank", "argv": [""]}]},
            {"checks": [{"name": "float timeout", "argv": ["true"], "timeout_seconds": 1.0}]},
            {"max_check_fix_iterations": True}, {"codex_timeout_seconds": 0},
            {"codex_args": ["-c", "model=test"]}, {"codex_args": ["--add-dir"]},
            {"agents": {"review": {"model": "sol", "effort": "invalid"}}},
        )
        for config in invalid_configs:
            with self.subTest(config=config):
                self.compare(INPUT_ARGS, lambda root, key: setup_inputs(root, key, config))
        preview = self.compare(INPUT_ARGS, lambda root, key: setup_inputs(
            root, key, {"repo": 42, "env": {"X": 2}}))
        self.assertIn("config.repo устарел".encode(), preview["stdout"])

    def test_yaml_card_validation(self):
        cases = (
            "issue: yes\nbase: main\ntitle: Card",
            "issue: 0123\nbase: main\ntitle: Card",
            "issue: 0xFF\nbase: main\ntitle: Card",
            "issue: 1:23\nbase: main\ntitle: Card",
            "issue: TASK-1\nbase: main\ntitle: 2000-01-01",
            "issue: TASK-1\nbase: main\ntitle: on",
            "issue: TASK-1\nbase: feature/TASK-1\ntitle: Card",
            'issue: "TASK-1"\nbase: main\ntitle: "first\\nsecond"',
            "issue: TASK-1\nbase: main\ntitle: Card\njira: On",
            "[TASK-1, main, Card]",
        )
        for yaml in cases:
            with self.subTest(yaml=yaml):
                self.compare(INPUT_ARGS, lambda root, key: setup_inputs(root, key, yaml=yaml))

    def test_yaml_aliases_duplicate_keys_and_scalars(self):
        metadata = (
            "left: &left {issue: '123', base: develop, title: Fallback}\n"
            "right: &right {base: feature/123}\n"
            "<<: [*left, *right]\n"
            "title: no\ntitle: >-\n  Folded\n  title\n"
            "jira: false\ncomplexity: simple\n"
        )
        for yaml in (metadata, "issue: 1e3\nbase: 0o45\ntitle: 'no'\njira: 0.0"):
            with self.subTest(yaml=yaml):
                self.compare(("report", *INPUT_ARGS[1:]),
                             lambda root, key: setup_inputs(root, key, yaml=yaml),
                             python_diagnostic="Состояние задачи не найдено; сначала выполните run.")

    def test_task_lookup_and_profile_precedence(self):
        for config, diagnostic in (
            ({}, "Укажите tasks_root"),
            ({"tasks_root": "../repo/missing"}, "Карточка задачи не найдена"),
            ({"models": {"luna": False}}, "models:"),
            ({"agents": {"coding": {"model": "sol", "effort": "high"}},
              "complexity_profiles": {"simple": {"coding": None}}}, "Этап coding пропускать нельзя."),
            ({"complexity_profiles": {"simple": {"coding": {"model": "sol", "effort": "bad"}}}},
             "coding.effort"),
        ):
            with self.subTest(config=config):
                by_issue = diagnostic in ("Укажите tasks_root", "Карточка задачи не найдена")
                args = ("run", "DEMO-1", *INPUT_ARGS[2:]) if by_issue else INPUT_ARGS
                preview = self.compare(args, lambda root, key: setup_inputs(root, key, config))
                self.assertIn(diagnostic.encode(), preview["stderr"])

        def card_by_issue(root, key):
            setup_inputs(root, key, {
                "tasks_root": "../repo/tasks",
                "complexity_profiles": {"simple": {"coding": None}},
            })
            card = root / "repo/tasks/DEMO-1/task.md"
            card.parent.mkdir(parents=True)
            (root / "card.md").rename(card)

        preview = self.compare(("run", "DEMO-1", "--project", "../repo", "--config", "../settings/config.json"),
                               card_by_issue, cwd="bin")
        self.assertIn("Этап coding пропускать нельзя.".encode(), preview["stderr"])

    def test_review_and_child_environment(self):
        args = ("review", "origin/topic", "--base", "develop", *INPUT_ARGS[2:])
        for config in ({"review_profile": None},
                       {"review_profile": {"model": "astra", "effort": "low"}},
                       {"env": {"PATH": "/nonexistent-devtask-test-tools"}}):
            with self.subTest(config=config):
                self.compare(args, lambda root, key: setup_inputs(root, key, config, review=True))


INPUT_ARGS = ("run", "card.md", "--project", "repo", "--config", "settings/config.json")
CARD_META = "issue: DEMO-1\nbase: develop\ntitle: Example\ncomplexity: Simple"


def setup_inputs(root, _key, config=None, *, yaml=CARD_META, review=False):
    settings = root / "settings"
    settings.mkdir()
    base = {"runs_root": "../runs", "worktrees_root": "../worktrees"}
    if not review:
        base.update(github_repo="github.test/team/app", checks=[{"name": "test", "argv": ["true"]}])
    (settings / "config.json").write_text(json.dumps(base | (config or {})), encoding="utf-8")
    for name in ("card.md", "-card.md"):
        (root / name).write_text(f"---\n{yaml}\n---\nBody\n", encoding="utf-8")
