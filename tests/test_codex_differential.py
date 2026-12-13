"""Compare one live session at a time, with a local Git checkout and fake Codex."""
import contextlib
import json
import os
import re
from pathlib import Path
import subprocess
import sys
import unittest
from unittest.mock import patch

from dev_task import coding, planning, publishing, review
from dev_task.config import load_config
from dev_task.events import ExecutionContext, build_environment
from dev_task.storage import file_digest, write_json
from test_check_repairs import FAKE_CODEX as USAGE_FAKE
from test_differential import observe
from test_workflow import FAKE_CODEX as EXEC_FAKE, REAL_GIT


REFERENCE = """
import json, sys
from pathlib import Path
sys.path.insert(0, sys.argv[1])
from dev_task import contracts
from dev_task.codex import launch_codex
from dev_task.config import load_config
from dev_task.events import ExecutionContext, build_environment
from dev_task.storage import read_json

root = Path.cwd()
cfg = load_config(root / "config.json", project=root / "repo")
assert cfg["codex_bin"] == str(root / "bin/codex")
state, request = read_json("saved.json"), read_json("reference.json")
events = []
def on_event(e):
    events.append(dict(Kind=e.kind, Operation=e.operation, Stage=e.stage or "", Status=e.status or "",
                       Message=e.message, Details=e.details))

code, result = 0, None
with ExecutionContext("test", on_event, build_environment(cfg)).activate():
    try:
        result = launch_codex(cfg, state, Path(request["directory"]), request["stage"], request["prompt"],
                              request["schema"], getattr(contracts, request["validator"]), request["sandbox"])
    except KeyboardInterrupt:
        code = 130
    except Exception:
        code = 1
print(json.dumps([events, result, state], ensure_ascii=False))
sys.exit(code)
"""

# Use the existing RPC and exec fixtures, recording all invocations including
# the in-progress checkpoint seen by the subprocess.
FAKE = r'''
import json, os, sys
from pathlib import Path
root = Path(os.environ["TEST_ROOT"])
mode = os.environ["SESSION_CASE"]
call = dict(argv=sys.argv[1:], cwd=os.getcwd(), env=os.environ["SESSION_ENV"])
if sys.argv[1] == "exec":
    directory = Path(sys.argv[sys.argv.index("-o") + 1]).parent
    call["record"] = json.loads((directory / "usage.json").read_text())
with (root / "runs/invocations.jsonl").open("a") as f:
    print(json.dumps(call), file=f)
print("diagnostic " + sys.argv[1], file=sys.stderr)
if sys.argv[1] == "app-server":
    if mode == "eof":
        sys.exit(0)
    exec(USAGE_FAKE)
if mode in ("interrupt", "timeout"):
    print(json.dumps({"type":"turn.completed", "usage":{"input_tokens":7,"output_tokens":2,"cached_input_tokens":3}}), flush=True)
exec(EXEC_FAKE)
if mode == "invalid_json":
    result_path.write_text("{")
if mode == "missing":
    result_path.unlink()
'''


def capture_request(root, cfg, saved, stage):
    """Stop the actual Python stage at its session boundary, before any Codex call."""
    attempt = root / "runs/attempt-1"
    attempt.mkdir(parents=True)
    card = root / "task.md"
    card.write_text("Задача <пример>\n")
    checks = [{"name": "Тест", "argv": ["test", "<x>"], "exit_code": 2}]
    checkpoint = root / "preparation.json"
    module = {"planning": planning, "review": review, "review_fix": review,
              "commit_message": publishing}.get(stage, coding)
    args = (cfg, saved, card.read_text(), card, attempt)
    title = "Изменение имени"
    with patch.object(module, "launch_codex", side_effect=StopIteration) as launch, \
            patch.object(planning, "readonly_snapshot", return_value={}), \
            patch.object(publishing, "time", **{"time_ns.return_value": 1}), \
            patch.object(review, "time", **{"monotonic.return_value": 0}), contextlib.suppress(StopIteration):
        if stage == "planning":
            planning.planning_once(*args, checkpoint)
        elif stage == "review":
            review.review_once(*args, checkpoint)
        elif stage == "review_fix":
            review.fix_review_findings(*args, checkpoint)
        elif stage == "commit_message":
            publishing.commit_message(cfg, saved, {"issue": saved["issue"], "title": title}, checkpoint)
        else:
            coding.implement(*args, check_failure=checks if stage == "check_fix" else None)
    _, _, directory, actual, prompt, schema, validator, sandbox = launch.call_args.args
    assert stage == actual
    write_json(root / "reference.json", dict(directory=str(directory), stage=stage, prompt=prompt,
                                              schema=schema, validator=validator.__name__, sandbox=sandbox))
    write_json(root / "request.json", dict(Directory=str(directory), Stage=stage, CardPath=str(card),
                                            TaskText=card.read_text(), Title=title, CheckFailure=checks))


def prepare(root, stage, mode):
    fake = root / "bin/codex"
    fake.write_text(f"#!{sys.executable}\nUSAGE_FAKE = {USAGE_FAKE!r}\nEXEC_FAKE = {EXEC_FAKE!r}\n" + FAKE)
    env = {"SESSION_CASE": mode, "SESSION_ENV": "проверка", "REVIEW_ROUNDS": '[["P1", "P3"]]'}
    if mode in ("timeout", "interrupt", "fail", "malformed", "block"):
        env[mode.upper() + "_STAGE"] = stage
    if mode == "same":
        env["FORCE_SESSION_ID"] = "plan-id"
    if mode == "unavailable":
        env.update(NO_USAGE="1", LIMIT_MODE="unavailable")
    if mode == "slow_limits":
        env["LIMIT_TIMEOUT_CALL"] = "1"
    if mode == "legacy":
        env.update(MISSING_CACHE_USAGE="1", LIMIT_MODE="legacy")
    write_json(root / "config.json", {
        "github_repo": "github.test/team/app", "runs_root": "runs", "worktrees_root": "worktrees",
        "checks": [{"name": "test", "argv": ["false"]}], "codex_bin": str(fake), "env": env,
        "allow_paths": ["app/**", "путь/<a>"], "deny_paths": ["*.key"], "codex_timeout_seconds": 1 if mode == "timeout" else 10,
        "codex_args": ["--add-dir", "extra dir", "--enable", "feature", "-c", 'x="y"', "--color=never", "--ephemeral"],
    })
    repo = root / "repo"
    cfg = load_config(root / "config.json", project=repo)
    def git(*args):
        return subprocess.check_output([REAL_GIT, *args], cwd=repo, text=True).strip()

    plan = root / "plan.md"
    plan.write_text("Test plan\n")
    saved = dict(issue="DEMO-1", phase="prepared", cycle_id="cycle", branch="develop", base="main",
                 base_sha=git("rev-parse", "HEAD"), worktree=str(repo), checked_tree=git("write-tree"),
                 checks=[], last_attempt=str(root / "runs/attempt-1"), result={"summary": "Результат"},
                 execution_profile={role: {"effort": effort, "model": "fake-" + role} for role, effort in
                                    (("coding", "high"), ("planning", "medium"), ("review", "low"), ("text", "max"))},
                 review_result={"findings": [{"priority": "P2"}]}, planning_status="pending")
    if stage != "planning":
        saved.update(planning_status="planned", plan_path=str(plan), plan_sha256=file_digest(plan),
                     planning_history=[dict(session_id="plan-id", cycle_id="cycle", status="planned")])
    if stage == "review_fix":
        saved["review_history"] = [{"directory": "prior"}]
    if stage == "check_fix":
        saved.update(continuation=True, cycle_base_sha=saved["base_sha"], previous_card_text="Предыдущая задача")
    (repo / "app").mkdir()
    # Go checkpoints sort object keys. Use the same saved key order in both live profiles.
    (root / "saved.json").write_text(json.dumps(saved, sort_keys=True))
    with ExecutionContext("prepare", env=build_environment(cfg)).activate():
        capture_request(root, cfg, saved, stage)


@unittest.skipUnless(os.getenv("DEV_TASK_CODEX_PROBE"), "set DEV_TASK_CODEX_PROBE for Codex parity")
class CodexDifferentialTest(unittest.TestCase):
    maxDiff = 3000

    def session(self, driver, stage, mode, code):
        observed = observe(driver, (), lambda root, _: prepare(root, stage, mode))
        self.assertEqual(observed["exit code"], code, observed["stderr"])
        self.assertEqual(observed["stderr"], b"")
        if mode == "timeout":
            # communicate() reports the remaining deadline after writing stdin.
            for name, data in observed.items():
                if name.endswith(("report.json", "report.md", "usage.json")):
                    observed[name] = re.sub(rb"timed out after 0\.9[0-9]+ seconds", b"timed out after 1 seconds", data)
        events, result, saved = json.loads(observed["stdout"])
        ids = {}
        for event in events:
            if event["Kind"] == "step":
                details = event["Details"]
                details["step_id"] = ids.setdefault(details["step_id"], len(ids))
                if details["parent_id"] is not None:
                    details["parent_id"] = ids[details["parent_id"]]
        observed["stdout"] = events, result, saved
        for path, content in observed.items():
            if path.endswith(".json") and not path.endswith("result.json"):
                observed[path] = json.loads(content)
            elif path.endswith("invocations.jsonl"):
                observed[path] = [json.loads(line) for line in content.splitlines()]
        usage = next(value for path, value in observed.items() if path.endswith("/usage.json"))
        before, after = usage["limits_before"], usage["limits_after"]
        if mode == "slow_limits":
            self.assertIn("10 секунд", before["reason"])
        elif mode not in ("unavailable", "eof"):
            self.assertEqual(before["status"], "available")
        if mode not in ("unavailable", "eof"):
            self.assertEqual(after["status"], "available")
        if mode in ("interrupt", "timeout"):
            self.assertEqual(usage["tokens"]["status"], "partial")
            self.assertEqual(usage["tokens"]["total_tokens"], 9)
        times = [usage["started_at"], usage["limits_before"]["captured_at"],
                 usage["finished_at"], usage["limits_after"]["captured_at"]]
        self.assertEqual(times, sorted(times))
        self.assertEqual(observed["runs/report.json"]["total"], saved["usage"]["total"])
        self.assertEqual(observed["runs/report.json"]["sessions"][0]["status"], usage["status"])
        # Replace all copies of a timestamp together, preserving their relationships.
        def normalize(value):
            if isinstance(value, (list, tuple)):
                return [normalize(x) for x in value]
            if isinstance(value, dict):
                return {k: normalize(v) for k, v in value.items()}
            return times.index(value) if isinstance(value, float) and value in times else value
        return normalize(observed)

    def compare(self, stage, mode="normal", code=0):
        python = [sys.executable, "-c", REFERENCE, str(Path(__file__).resolve().parents[1])]
        go = [str(Path(os.environ["DEV_TASK_CODEX_PROBE"]).resolve(strict=True))]
        expected = self.session(python, stage, mode, code)
        actual = self.session(go, stage, mode, code)
        self.assertEqual(actual.keys(), expected.keys())
        for key in expected:
            self.assertEqual(expected[key], actual[key], key)

    def test_stage_prompts_schemas_profiles_and_logs(self):
        for stage in ("planning", "coding", "review", "check_fix", "review_fix", "commit_message"):
            with self.subTest(stage=stage):
                self.compare(stage)

    def test_accounting_on_unavailable_and_legacy_limits(self):
        for mode in ("unavailable", "legacy", "eof"):
            with self.subTest(mode=mode):
                self.compare("coding", mode)

    def test_limit_timeout_is_nonfatal(self):
        self.compare("coding", "slow_limits")

    def test_invalid_results_and_failed_exec(self):
        for mode in ("malformed", "invalid_json", "missing", "fail"):
            with self.subTest(mode=mode):
                self.compare("review", mode, 1)

    def test_blocked_result_is_returned_to_the_caller(self):
        self.compare("planning", "block")

    def test_coding_cannot_reuse_the_planning_session(self):
        self.compare("coding", "same", 1)

    def test_timeout_and_interruption_preserve_partial_usage(self):
        self.compare("coding", "timeout", 1)
        self.compare("coding", "interrupt", 130)
