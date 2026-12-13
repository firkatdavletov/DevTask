"""Compare rebuilt reports and offline behavior against the Python CLI."""
from contextlib import ExitStack, contextmanager
import fcntl
import json
import os
from pathlib import Path
import unittest

from test_differential import PYTHON_CLI, REPORT_ARGS, differences, observe, seed_report


def save(path, value):
    path.write_text(json.dumps(value, ensure_ascii=False), encoding="utf-8")


def events(directory, *records):
    directory.mkdir(parents=True, exist_ok=True)
    lines = [record if isinstance(record, str) else json.dumps(record) for record in records]
    (directory / "events.jsonl").write_text("\n".join(lines) + "\n", encoding="utf-8")


def turn(input_tokens, output_tokens, cached_input_tokens):
    return {"type": "turn.completed", "usage": {
        "input_tokens": input_tokens, "output_tokens": output_tokens, "cached_input_tokens": cached_input_tokens,
    }}


def limits(primary, secondary, *, primary_reset=60):
    def window(minutes, reset, percent):
        return {"windowDurationMins": minutes, "resetsAt": reset, "usedPercent": percent}

    buckets = {"primary": window(5, primary_reset, primary)}
    if secondary is not None:
        buckets["secondary"] = window(60, 3600, secondary)
    return {"buckets": {"codex": buckets}}


def seed_history(root, key):
    seed_report(root, key)
    run = root / "runs" / key / "DEMO-1"
    plan = run / "attempt-3000000000/planning-1/plan.md"
    finding = {"priority": "P2", "file": "name.txt", "line": 1, "explanation": "Проверить <ввод>."}
    historical = {"directory": str(run / "attempt-4000000000/review-1"), "result": {
        "status": "reviewed", "findings": [finding, dict(finding, priority="P3")],
    }}
    save(run / "state.json", {
        "issue": "DEMO-1", "phase": "published", "cycle_id": "latest",
        "last_error": "Историческая ошибка", "last_published_sha": "published", "cycle_base_sha": "base",
        "cycle_history": [{"cycle_id": "old", "commit_sha": "previous"}, {"cycle_id": "partial"}],
        "result": {"verification_limits": ["Проверка требует устройства."]},
        "execution_profile": {"coding": {"model": "sol", "effort": "medium"}, "planning": None},
        "planning_status": "accepted", "plan_path": str(plan),
        "planning_history": [
            {"cycle_id": "old", "status": "accepted", "plan_path": str(plan),
             "result": {"summary": "Готовый план", "blockers": ["Требуется устройство."]}},
            {"cycle_id": "partial", "status": "failed", "error": "Прервано"},
        ],
        "review_history": [
            historical, dict(historical, cycle_id="latest"),
            {"cycle_id": "latest", "result": {"status": "reviewed", "findings": []}},
            {"cycle_id": "partial"},
        ],
        "review_fix_attempts": 2, "review_fix_history": [{"status": "implemented"}, {"status": "interrupted"}],
    })

    planning = plan.parent
    events(planning, {"type": "turn.started"}, turn(12, 6, 2), turn(30, 10, 4))
    plan.write_text("Готовый план\n", encoding="utf-8")
    save(planning / "usage.json", {
        "status": "implemented", "started_at": 1.5, "session_id": "stored",
        "limits_before": limits(10.25, 3), "limits_after": limits(12.5, 6),
        "tokens": {"stale": True}, "limit_usage": ["stale"], "extra": {"kept": True},
    })

    coding = run / "attempt-2000000000"
    events(coding, {"type": "thread.started", "thread_id": "old-coding"}, turn(2**65, 20, 40))
    save(coding / "result.json", {"status": "implemented"})
    (run / "attempt-alias").symlink_to(coding, target_is_directory=True)

    review = run / "attempt-4000000000/review-1"
    events(review, "{truncated", {"type": "turn.started"}, turn(4, None, 2), {"type": "turn.failed"})
    (review / "usage.json").write_text("{truncated", encoding="utf-8")
    save(review / "result.json", {"status": "reviewed"})
    save(review / "fix.json", {"status": "failed"})

    review_fix = run / "attempt-4000000000/review-fix-1"
    events(review_fix, turn(8, 3, 1))
    save(review_fix / "usage.json", {
        "status": "interrupted", "error": "Ctrl+C",
        "limits_before": limits(12.5, 6), "limits_after": limits(4, 5, primary_reset=120),
    })

    check_fix = run / "attempt-4000000000/check-fix-1"
    check_fix.mkdir()
    save(check_fix / "usage.json", {
        "status": "running", "limits_before": limits(20, 7), "limits_after": limits(22, None),
    })

    message = run / "attempt-5000000000/commit-message-1"
    events(message, {"type": "thread.started", "thread_id": "commit"}, turn(14, 3, 9))
    save(message / "usage.json", {"status": "implemented", "limits_after": {"reason": "Нет доступа"}})

    config = root / "config.json"
    save(config, dict(json.loads(config.read_text()), codex_bin="/unavailable/codex",
                      env={"PATH": "/unavailable/bin"}))
    for name in ("git", "gh", "codex"):
        (root / "bin" / name).write_text(
            '#!/bin/sh\nprintf "%s\\n" "$0" >> "$TEST_ROOT/unexpected-tools"\nexit 99\n',
            encoding="utf-8",
        )


def seed_branch_review(root, key):
    seed_report(root, key)
    run = root / "runs" / key / "DEMO-1"
    save(run / "state.json", {
        "mode": "branch_review", "branch": "topic", "base": "develop", "phase": "failed",
        "head_sha": "head", "base_sha": "base", "last_error": "Review обнаружил замечания.",
        "retained_worktree": True, "worktree": str(root / "worktrees/review-example"),
        "execution_profile": {"review": {"model": "astra", "effort": "low"}},
        "review_result": {"status": "reviewed", "summary": "Review завершён", "blockers": ["Блокер"], "findings": [
            {"priority": "P1", "file": "name.txt", "line": 2, "explanation": "Некорректный вывод"},
        ]},
    })
    session = run / "attempt-1/review-1"
    events(session, turn(30, 5, 6))
    save(session / "usage.json", {
        "status": "reviewed", "limits_before": limits(5, 1.0), "limits_after": limits(8, 2.0),
    })


@contextmanager
def without_checkout(root):
    repo = root / "repo"
    moved = root / "removed"
    repo.rename(moved)
    try:
        yield
    finally:
        moved.rename(repo)


@contextmanager
def with_full_slots(root):
    lock_dir = root / "repo/.git/dev-task-locks"
    lock_dir.mkdir()
    with ExitStack() as stack:
        for slot in range(1, 4):
            lock = stack.enter_context((lock_dir / f"slot-{slot}.lock").open("a"))
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        yield


@unittest.skipUnless(os.environ.get("DEV_TASK_GO_BINARY"), "set DEV_TASK_GO_BINARY to test the Go preview")
class GoReportTest(unittest.TestCase):
    def compare(self, fixture, before_run=None):
        binary = Path(os.environ["DEV_TASK_GO_BINARY"]).resolve(strict=True)
        reference = observe(PYTHON_CLI, REPORT_ARGS, fixture, before_run=before_run)
        candidate = observe((str(binary),), REPORT_ARGS, fixture, before_run=before_run)
        for result in (reference, candidate):
            self.assertEqual(result["exit code"], 0, result["stderr"])
            self.assertNotIn("unexpected-tools", result)
            self.assertNotIn("calls", result)
            self.assertNotIn("codex-calls.jsonl", result)
            self.assertNotIn("github-prs.json", result)
            # Go storage sorts JSON keys. Keep byte-for-byte comparisons for
            # Markdown, stdout, stderr, checkpoints and logs.
            path = "runs/<repo-key>/DEMO-1/report.json"
            result[path] = json.loads(result[path])
        self.assertEqual(differences(reference, candidate), {})
        report = candidate["runs/<repo-key>/DEMO-1/report.md"]
        self.assertEqual(candidate["stdout"].count(report), 1)
        self.assertTrue(candidate["stdout"].endswith(report))
        return candidate

    def test_empty_report(self):
        report = self.compare(seed_report)["runs/<repo-key>/DEMO-1/report.json"]
        self.assertEqual(report["total"]["tokens"]["total_tokens"], 0)

    def test_history_recovers_offline_with_checkout_removed(self):
        report = self.compare(seed_history, without_checkout)["runs/<repo-key>/DEMO-1/report.json"]
        self.assertEqual(report["total"]["session_count"], 6)
        self.assertEqual(report["total"]["tokens"]["total_tokens"], 2**65 + 110)
        self.assertEqual(report["total"]["tokens"]["cached_input_tokens"], 58)
        self.assertEqual(report["total"]["tokens"]["status"], "partial")

    def test_report_runs_with_all_workflow_slots_held(self):
        self.compare(seed_report, with_full_slots)

    def test_branch_review_report(self):
        result = self.compare(seed_branch_review)
        self.assertIn("Checks не запускались.".encode(), result["stdout"])
        self.assertNotIn("runs/<repo-key>/DEMO-1/usage.lock", result)

    def test_invalid_checkpoint_reports_error_without_writing_reports(self):
        def invalid_state(root, key):
            seed_report(root, key)
            (root / "runs" / key / "DEMO-1" / "state.json").write_text("{", encoding="utf-8")

        binary = Path(os.environ["DEV_TASK_GO_BINARY"]).resolve(strict=True)
        reference = observe(PYTHON_CLI, REPORT_ARGS, invalid_state)
        candidate = observe((str(binary),), REPORT_ARGS, invalid_state)
        self.assertEqual(candidate["exit code"], 1)
        self.assertEqual(differences(reference, candidate), {})
        self.assertNotIn("runs/<repo-key>/DEMO-1/report.json", candidate)
        self.assertNotIn("runs/<repo-key>/DEMO-1/report.md", candidate)
