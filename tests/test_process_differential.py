"""Compare the process runner and actual terminal CLI with local fixtures."""
import errno
import json
import os
from pathlib import Path
import pty
import re
import select
import signal
import subprocess
import sys
import tempfile
import time
import unittest


ROOT = Path(__file__).resolve().parents[1]
REFERENCE_PROBE = """
import json
from pathlib import Path
import subprocess
import sys

from dev_task.errors import TaskError
from dev_task.events import ExecutionContext
from dev_task.processes import capture, execute

mode, directory, *argv = sys.argv[1:]
with ExecutionContext("test", env={"PATH": "bin:/bin:/usr/bin", "TEST_VALUE": "from child"}).activate():
    try:
        if mode in ("capture", "strict"):
            cp = capture(argv, directory, ok=mode == "strict")
            result = {"exit": cp.returncode, "stdout": cp.stdout, "stderr": cp.stderr}
        else:
            options = {"input_text": "данные\\r\\n", "stderr_log": Path(directory, "err.log")} if mode == "split" else {}
            code = execute(argv, directory, Path(directory, "out.log"), 2 if mode == "timeout" else 10, **options)
            result = {"exit": code}
    except subprocess.TimeoutExpired:
        result = {"error": "timeout"}
    except KeyboardInterrupt:
        result = {"error": "interrupted"}
    except TaskError as exc:
        result = {"error": str(exc)}
print(json.dumps(result))
"""
FIXTURE = r"""#!/bin/sh
if [ "$1" = wait ]; then
    echo ready
    echo ready > ready
    exec /bin/sleep 15
fi
printf '%s|%s|%s|%s|%s\r\n' "$(pwd -P)" "$0" "$1" "$TEST_VALUE" "${PROBE_PARENT-unset}"
printf 'diagnostic\r\n' >&2
if [ "$1" = input ]; then
    cat
fi
exit "$2"
"""


@unittest.skipUnless(os.getenv("DEV_TASK_PROCESS_PROBE"), "set DEV_TASK_PROCESS_PROBE for process parity")
class ProcessDifferentialTest(unittest.TestCase):
    def observe(self, driver, mode, arg, code):
        with tempfile.TemporaryDirectory(prefix="devtask-process-") as directory:
            root = Path(directory).resolve()
            tool = root / "bin/fixture"
            tool.parent.mkdir()
            tool.write_text(FIXTURE, encoding="utf-8")
            tool.chmod(0o755)
            with subprocess.Popen(
                [*driver, mode, str(root), "fixture", arg, str(code)], cwd=ROOT,
                env={**os.environ, "PROBE_PARENT": "should not reach the command"},
                stdout=subprocess.PIPE, stderr=subprocess.PIPE,
            ) as process:
                try:
                    if mode == "interrupt":
                        deadline = time.monotonic() + 5
                        while not (root / "ready").exists():
                            if process.poll() is not None or time.monotonic() >= deadline:
                                self.fail("fixture never became ready")
                            time.sleep(.01)
                        process.send_signal(signal.SIGINT)
                    stdout, stderr = process.communicate(timeout=12)
                finally:
                    if process.poll() is None:
                        process.kill()
            self.assertEqual(process.returncode, 0, stderr)
            self.assertEqual(stderr, b"")
            def normalize(value):
                return value.replace(os.fsencode(root), b"<fixture>")

            return {
                "result": json.loads(normalize(stdout)),
                **{path.name: normalize(path.read_bytes()) for path in root.glob("*.log")},
            }

    def test_capture_logs_failure_timeout_and_interruption(self):
        python = [sys.executable, "-c", REFERENCE_PROBE]
        go = [str(Path(os.environ["DEV_TASK_PROCESS_PROBE"]).resolve(strict=True))]
        cases = (
            ("strict", 'text;$(echo *)', 0),
            ("capture", 'text;$(echo *)', 7),
            ("strict", 'text;$(echo *)', 7),
            ("split", "input", 6),
            ("combined", "input", 0),
            ("timeout", "wait", 0),
            ("interrupt", "wait", 0),
        )
        for mode, arg, code in cases:
            with self.subTest(mode=mode, code=code):
                self.assertEqual(self.observe(python, mode, arg, code), self.observe(go, mode, arg, code))


@unittest.skipUnless(os.getenv("DEV_TASK_GO_BINARY"), "set DEV_TASK_GO_BINARY for terminal parity")
class TerminalDifferentialTest(unittest.TestCase):
    def observe(self, driver, ci):
        with tempfile.TemporaryDirectory(prefix="devtask-tty-") as directory:
            root = Path(directory).resolve()
            tool = root / "git"
            tool.write_text('#!/bin/sh\nsleep 0.25\nprintf "%s\\n" "$PWD"\n', encoding="utf-8")
            tool.chmod(0o755)
            env = {**os.environ, "PATH": str(root) + ":/bin:/usr/bin",
                   "TERM": "xterm", "CI": ci, "COLUMNS": "80", "PYTHONIOENCODING": "utf-8"}
            master, slave = pty.openpty()
            try:
                with subprocess.Popen([*driver, "run", "card.md"], cwd=root, env=env,
                                      stdout=slave, stderr=subprocess.PIPE) as process:
                    os.close(slave)
                    slave = None
                    try:
                        chunks = []
                        deadline = time.monotonic() + 10
                        while True:
                            if not select.select([master], [], [], max(0, deadline - time.monotonic()))[0]:
                                self.fail("timed out reading terminal")
                            try:
                                chunk = os.read(master, 4096)
                            except OSError as exc:
                                if exc.errno != errno.EIO:
                                    raise
                                break
                            if not chunk:
                                break
                            chunks.append(chunk)
                        _, stderr = process.communicate(timeout=5)
                    finally:
                        if process.poll() is None:
                            process.kill()
            finally:
                os.close(master)
                if slave is not None:
                    os.close(slave)

            stdout = b"".join(chunks).decode().replace("\r\n", "\n")
            frames = re.findall(r"\r\x1b\[2K[⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏] Загрузка проекта · выполняется \d+:\d+", stdout)
            history = stdout
            for frame in frames:
                history = history.replace(frame, "")
            history = history.replace("\r\x1b[2K", "")
            history = re.sub(r" — \d+\.\d+ с", " <elapsed>", history)
            diagnostics = stderr.replace(os.fsencode(root), b"<fixture>")
            return process.returncode, history, diagnostics, bool(frames), "\x1b" in stdout

    def test_terminal_animation_and_ci_plain_history(self):
        python = [sys.executable, str(ROOT / "dev-task")]
        go = [str(Path(os.environ["DEV_TASK_GO_BINARY"]).resolve(strict=True))]
        for ci in ("", "true"):
            with self.subTest(ci=ci):
                expected = self.observe(python, ci)
                self.assertEqual(expected[0], 1)
                self.assertEqual(expected[3:], (not ci, not ci))
                self.assertEqual(expected, self.observe(go, ci))


    def test_cli_interrupt_reports_exit_130(self):
        python = [sys.executable, str(ROOT / "dev-task")]
        go = [str(Path(os.environ["DEV_TASK_GO_BINARY"]).resolve(strict=True))]

        def interrupt(driver):
            with tempfile.TemporaryDirectory(prefix="devtask-signal-") as directory:
                root = Path(directory)
                tool = root / "git"
                tool.write_text("#!/bin/sh\necho ready > ready\nexec /bin/sleep 15\n", encoding="utf-8")
                tool.chmod(0o755)
                env = {**os.environ, "PATH": str(root) + ":/bin:/usr/bin"}
                with subprocess.Popen([*driver, "run", "card.md"], cwd=root, env=env, start_new_session=True,
                                      stdout=subprocess.PIPE, stderr=subprocess.PIPE) as process:
                    try:
                        deadline = time.monotonic() + 5
                        while not (root / "ready").exists():
                            if process.poll() is not None or time.monotonic() >= deadline:
                                self.fail("Git fixture never became ready")
                            time.sleep(.01)
                        # Deliver terminal-style SIGINT to the CLI's process group.
                        os.killpg(process.pid, signal.SIGINT)
                        stdout, stderr = process.communicate(timeout=10)
                    finally:
                        if process.poll() is None:
                            os.killpg(process.pid, signal.SIGKILL)
                history = re.sub(r" — \d+\.\d+ с", " <elapsed>", stdout.decode())
                return process.returncode, history, stderr

        expected = interrupt(python)
        self.assertEqual(expected[0], 130)
        self.assertIn("[Прервано] Загрузка проекта", expected[1])
        self.assertEqual(expected, interrupt(go))
