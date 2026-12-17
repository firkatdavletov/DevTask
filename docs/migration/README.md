# Python-to-Go migration roadmap

This roadmap transitions the DevTask CLI to Go incrementally. The Python implementation is the behavioral reference throughout the migration. Follow the [migration rules](../PYTHON_TO_GO_MIGRATION_RULES.md) for every task.

The native Go CLI is the recommended macOS and Linux installation. The Python API, `python -m dev_task`, and pip/pipx installations are supported. Any retirement of those interfaces requires a separate decision.

## Working agreements

- Complete prerequisites before starting a dependent subtask. Several foundational subtasks can proceed independently after the differential harness exists.
- Keep the existing CLI arguments, exit codes, configuration formats, workflow semantics, state, reports, and worktrees compatible. Preserve retry limits, cancellation, and concurrency restrictions.
- Use idiomatic Go, prefer the standard library, use `context.Context` for cancellable operations, and place external processes behind testable interfaces.
- Add unit and compatibility tests for each migrated component. Compare the Go implementation with Python using equivalent fixtures. Automated tests use fake Codex and GitHub commands and never start real Codex sessions or publish real pull requests.
- For each migration task, run the existing Python suite, Go tests, relevant differential tests, and `go vet ./...`. Update this roadmap with the scope completed and any verified differences. Do not remove Python before behavioral parity is verified.
- Compare exit codes, stdout and stderr, progress and final reports, persisted artifacts, Git state, and external command order as applicable. Normalize generated IDs, temporary paths, and timing only where they vary between equivalent runs, while retaining their relationships.

## Subtasks

### 1. Establish the Python baseline

**Prerequisites** None.

**Reference** `tests/`, `README.md`, and the current Python implementation.

Run `python3 -m unittest discover -s tests` with Python 3.10 or newer, PyYAML from `pyproject.toml`, Git, Bash, and rsync. Include `test_workflow.WorkflowTest` in the run. Investigate any failures against the current Python behavior and record the reference revision and results.

**Acceptance** The full Python suite passes. The baseline revision, test command, and results are recorded below.

### 2. Bootstrap Go and differential testing

**Prerequisite** Subtask 1.

**Reference** `pyproject.toml`, `dev_task/cli.py`, and the fake commands and temporary repositories in `tests/test_workflow.py`.

Create a Go module and `cmd/dev-task` entry point. Build a harness that runs Python and Go against equivalent isolated fixtures and compares observable results. Reuse the existing fake Codex and GitHub behavior where practical.

**Acceptance** The harness runs both executables and detects a deliberately changed exit code or artifact. It does not contact real Codex or GitHub services.

**Status** Complete. Go 1.25 or newer builds the preview. See subtask 3 for its current command-line behavior.

Build the preview into a separate directory and run the differential tests with the Python reference environment active.

```sh
go build -o build/dev-task-go ./cmd/dev-task
go test ./...
go vet ./...
DEV_TASK_GO_BINARY="$PWD/build/dev-task-go" python3 -m unittest discover -s tests -p test_differential.py -v
```

The comparison runs each command in a fresh fixture with a local bare Git remote and the Python suite's fake Codex and GitHub commands. It compares exit status, both output streams, checkout status, refs, run files, and recorded fake calls. Go input tests compare help, argument errors, and configuration and card validation. The offline report tests use Python on both sides to verify that equivalent runs match and that deliberate changes to exit status and a saved report are detected.

### 3. Port CLI inputs and configuration

**Prerequisite** Subtask 2.

**Reference** `dev_task/cli.py`, `api.py`, `card.py`, `config.py`, `models.py`, `tests/test_cli.py`, and `tests/test_api.py`.

Port argument parsing, help, task-card YAML, task-ID lookup, project and configuration paths, model profiles, validation, and child environment settings.

**Acceptance** Differential tests cover valid and invalid inputs, relative paths, profile precedence, deprecated configuration, and the Python CLI's exit codes. YAML behavior matches the existing PyYAML parser for supported cards.

**Status** Complete for the input layer. The preview accepts the four command names and validates their inputs. Missing or invalid arguments keep the reference exit codes and diagnostics in the differential suite. Commands whose workflows are pending return the preview diagnostic and exit 1. The input layer performs local Git queries for project and review inputs. See subtask 6 for offline reporting.

The Go card reader uses the Go YAML parser for structure and PyYAML's scalar rules for task fields. Tests cover unquoted booleans, numbers and dates, quoted strings, folded titles, aliases, merges, and repeated keys. Malformed YAML can produce parser-specific diagnostics. The input layer reports an invalid non-string `remote` as a configuration error, where Python can raise a traceback.

Verification on macOS arm64 with Python 3.12.14 and PyYAML 6.0.3: the Python baseline suite completed 222 tests with one Go preview test skipped. The expanded differential suite ran with the Go binary enabled. Go build, tests and vet passed.

### 4. Port process execution and progress

**Prerequisite** Subtask 2.

**Reference** `dev_task/processes.py`, `events.py`, `console.py`, and `tests/test_console.py`.

Implement a testable external-process interface using `context.Context`. Preserve arguments, working directories, child environments, output logs, timeouts, progress events, and terminal rendering.

**Acceptance** Differential tests cover normal and redirected output, failures, and interruption. A cancellation test confirms that a spawned descendant is cleaned up with its process group.

**Status** Complete. Go uses the shared process runner for the preview's Git queries. It captures separate stdout and stderr or writes directly to separate or combined logs. The runner uses the child working directory and environment, honors deadlines and cancellation, and terminates the process group with SIGTERM and a five-second grace period before SIGKILL. It checks the whole group even if the leader exits first. Captured output assumes UTF-8, and Go reports deadlines as context errors.

Progress events carry the operation, nested step IDs, and statuses. The renderer animates the active step in a terminal and keeps a plain history for redirected output, CI, and dumb terminals. Workflow commands will use these packages as they are ported.

Run the process and terminal comparisons alongside the CLI differential suite with the Python reference environment active.

```sh
go build -o build/dev-task-go ./cmd/dev-task
go build -o build/dev-task-process-probe ./internal/processes/testdata/probe
DEV_TASK_GO_BINARY="$PWD/build/dev-task-go" DEV_TASK_PROCESS_PROBE="$PWD/build/dev-task-process-probe" \
  python3 -m unittest discover -s tests -p 'test_*differential.py' -v
```

The comparisons use local fixtures to check arguments, environment, working directory, captured output, raw log bytes, failure diagnostics, deadlines, terminal progress, and the CLI's SIGINT exit code. The Go cancellation test verifies that a descendant that ignores SIGTERM stops after escalation, even when its parent exits first.

Verification on macOS arm64 with Python 3.12.14: the reference run completed 228 tests with seven Go input comparisons skipped. All 12 comparisons passed with both Go binaries enabled. Go tests, vet, and the race detector for the process and progress packages passed. The Linux amd64 cross-build also passed.

### 5. Port storage and workflow state

**Prerequisite** Subtask 2.

**Reference** `dev_task/storage.py`, `state.py`, `workflow.py`, and state compatibility cases in `tests/`.

Port path resolution, repository keys, atomic JSON writes, digests, state upgrades through workflow version 4, and cycle history. Preserve historical fields and their defaults.

**Acceptance** Compatibility tests cover older states, missing fields, rejection of future versions, and Python reading state written by Go. Saved run and worktree paths remain usable.

**Status** Complete for storage and state. Go shares path resolution, repository keys, SHA-256 digests, and JSON I/O across the preview and state code. It upgrades version 3 directly and recovers the execution settings of older cycles before promoting them to version 4. It preserves saved paths, unknown fields, explicit nulls, and repair counts. Reruns archive the previous card and cycle before clearing the current cycle's results. The preview reads and prepares existing task state in memory for `run` and `publish`. Checkpoint writes in the workflow will be connected as its stages are ported.

Go writes JSON with sorted object keys and renames a unique temporary file from the same directory. Python reads the result with the same field values, including large integers. The compatibility tests also generate a Python report from a Go-written checkpoint and reopen its saved plan and legacy worktree paths.

Run the storage and state comparisons with the Python reference environment active.

```sh
go build -o build/dev-task-state-probe ./internal/state/testdata/probe
DEV_TASK_STATE_PROBE="$PWD/build/dev-task-state-probe" \
  python3 -m unittest discover -s tests -p test_state_differential.py -v
```

Verification on macOS arm64 with Python 3.12.14: the reference suite collected 231 tests, with 10 optional Go comparisons skipped. All 20 differential tests passed with the Go binaries enabled. Go build, tests, vet, and race checks for storage and state passed.

### 6. Deliver offline report

**Prerequisites** Subtasks 3, 4, and 5.

**Reference** `dev_task/reports.py`, `usage.py`, `sessions.py`, `tests/test_usage_reports.py`, and `tests/test_cli.py`.

Rebuild `report.json` and `report.md` from existing state and logs, including branch reviews and session usage.

**Acceptance** Differential tests cover historical and partial runs, cached tokens, unavailable usage, and final report output. Reporting succeeds with a removed checkout, unavailable external tools, and all workflow slots occupied.

**Status** Complete. The Go `report` command rebuilds `report.json` and `report.md` from the saved checkpoint and session logs. It recovers historical sessions, preserves planning and review history, and totals cached input within the input token count. It also renders saved branch-review state. The standalone `review` workflow is tracked in subtask 9.

The command leaves `state.json` intact and shares Python's per-run `usage.lock` for task reports. The lock wait can be interrupted. The differential tests compare JSON field values because Go sorts object keys. Markdown and the complete CLI output are compared byte for byte after normalizing fixture paths and progress timings.

```sh
go build -o build/dev-task-go ./cmd/dev-task
DEV_TASK_GO_BINARY="$PWD/build/dev-task-go" \
  python3 -m unittest discover -s tests -p test_report_differential.py -v
```

Verification on macOS arm64 with Python 3.12.16 and PyYAML 6.0.3 collected 239 tests in the reference run. All 221 Python tests passed, with 18 optional Go comparisons skipped. All 25 differential tests passed with the Go binaries enabled. The Python blocked-review test returned `Operation not permitted` in a parallel run and passed both on its own and in the sequential suite. Go build, tests, vet, and race checks for reports and storage passed. The Linux amd64 cross-build passed.

### 7. Port Git worktrees, locks, and snapshots

**Prerequisites** Subtasks 4 and 5.

**Reference** `dev_task/repository.py`, `copy-worktree-local.sh`, `tests/test_copy_worktree_local.py`, and `tests/test_workflow.py`.

Port remote validation, worktree creation and reuse, file and Git snapshots, path restrictions, and repository locking. Package the existing copy helper and retain its retry behavior.

**Acceptance** Tests cover existing and new worktrees, copy failures and retries, and changes to files, index, branch, or HEAD. Concurrent Python and Go processes share the per-issue lock, three repository slots, and Git write lock across linked worktrees.

**Status** Complete for repository operations. The Go preview takes the issue lock and a repository slot before reading task state for `run` and `publish`. The locks live in the common Git directory shared by all worktrees. Waiting for the Git write lock is cancellable. Offline reports still use only the per-run usage lock.

`internal/repository` validates fetch and push URLs, fetches the base, and creates or reopens the saved worktree. Go embeds the same Bash helper that ships with Python. It saves `local_files_copied: false` before launching the helper and retries a failed copy on the next preparation. After a successful copy, or when a legacy state lacks the flag, it preserves local edits. Copy failure diagnostics name the temporary script path in Go and the installed script path in Python.

Read-only snapshots capture HEAD, branch, the worktree's index digest, file digests, modes and symlink targets without staging changes. Path checks include both sides of renames and changes relative to both task and cycle bases. The repository probe exercises these operations in local Git fixtures. The preview leaves worktree creation to the workflow integration in subtask 10.

```sh
go build -o build/dev-task-go ./cmd/dev-task
go build -o build/dev-task-repository-probe ./internal/repository/testdata/probe
DEV_TASK_GO_BINARY="$PWD/build/dev-task-go" DEV_TASK_REPOSITORY_PROBE="$PWD/build/dev-task-repository-probe" \
  python3 -m unittest discover -s tests -p test_repository_differential.py -v
```

Verification on macOS arm64 with Python 3.12.16 and PyYAML 6.0.3 passed all 221 Python reference tests. All 33 differential tests passed with the Go binaries enabled, including the eight new repository and CLI comparisons. Go tests, race detection, vet, and Linux amd64 cross-builds of the CLI and repository probe passed.

### 8. Port Codex sessions

**Prerequisites** Subtasks 3, 4, 6, and 7.

**Reference** `dev_task/codex.py`, `sessions.py`, `contracts.py`, `usage.py`, and the planning, review, and usage tests.

Port stage-specific arguments, prompts, sandboxes, result schemas and validation, session logs, and usage snapshots.

**Acceptance** Fake-session differential tests cover successful and malformed results, unavailable usage, timeout, interruption, and the resulting persisted artifacts. Planning and coding use distinct sessions.

**Status** Complete for individual sessions. `internal/codex.Client.Launch` checks the worktree and runs a fresh `codex exec` with the saved model and effort. Planning, review and commit subjects use the read-only sandbox. Coding and both repair stages use workspace-write. Coding rejects the last accepted planning session ID. The caller supplies the card and any prepared evidence, owns checkpoint writes, and decides how to handle blocked results. CLI workflow integration remains in subtasks 9–14.

Each session saves the prompt, schema, event and stderr logs, and usage record. Go reads subscription limits through a separate `app-server` before and after execution. The protocol requests account metadata only. Missing limits and the ten-second snapshot timeout are nonfatal. Finalization accounts for partial tokens and refreshes the reports from the live state even after a failed or interrupted execution.

The differential probe uses the Python stages to capture reference prompts and contracts. It compares fake calls, progress events, results, state changes and saved files. JSON objects are compared by value. The timeout diagnostic uses the configured seconds in Go. Python can report the remaining fraction after sending stdin, so the comparison normalizes that duration.

```sh
go build -o build/dev-task-codex-probe ./internal/codex/testdata/probe
DEV_TASK_CODEX_PROBE="$PWD/build/dev-task-codex-probe" \
  python3 -m unittest discover -s tests -p test_codex_differential.py -v
```

Verification on macOS arm64 with Python 3.12.16 and Go 1.27.4 passed all 221 Python reference tests and all 40 differential tests with the Go binaries enabled. The seven new session tests cover all six stages, invalid and missing results, unavailable usage, subscription timeouts, repeated session IDs, exec timeouts and SIGINT. Go tests, vet, race checks for Codex, processes and reports, and Linux amd64 cross-builds of the CLI and session probe passed.

### 9. Deliver standalone branch review

**Prerequisite** Subtask 8.

**Reference** `dev_task/branch_review.py` and `tests/test_branch_review.py`.

Port remote-ref fetching, merge-base selection, detached worktree handling, review execution, findings, and reports.

**Acceptance** Differential tests cover empty diffs, blocking and nonblocking findings, interruption, and clean and modified worktree cleanup. Exit codes and saved review artifacts match Python.

**Status** Complete. The Go command `review <branch> --base <base>` fetches both remote tips into private refs and compares the head with their unique merge base. It shares a repository slot and Git write locks with Python. The original checkout, tracking refs and `FETCH_HEAD` stay intact.

An empty diff succeeds without creating a worktree or starting Codex. Otherwise the command runs one read-only review in a detached worktree. P0–P2 findings and blocked reviews exit 1 without repairs. P3 findings are informational. SIGINT exits 130 unless the final snapshot reveals a mutation, which takes precedence and exits 1. Cleanup removes the temporary refs and clean worktree. It retains a worktree with changed files, ignored output, a moved HEAD or an attached branch.

The run directory under `runs_root/<repo-key>/reviews/<id>` holds the diff, review context, session files, state and reports. The comparisons check the in-progress checkpoint, final artifacts, CLI output, command order and Git state. They normalize generated paths, IDs, timestamps and the timeout duration described in subtask 8.

```sh
go build -o build/dev-task-go ./cmd/dev-task
DEV_TASK_GO_BINARY="$PWD/build/dev-task-go" \
  python3 -m unittest discover -s tests -p test_branch_review_differential.py -v
```

Verification on macOS arm64 with Python 3.12.16 and Go 1.27.4 passed all 221 Python reference tests and all 49 differential tests, including nine new branch review comparisons. Go tests, race detection, vet and a Linux amd64 cross-build of the CLI passed. The Python suite used Git from the installed Command Line Tools because the system shim looked for a missing Xcode installation.

### 10. Port setup, planning, and coding

**Prerequisite** Subtask 8.

**Reference** `dev_task/workflow.py`, `planning.py`, `plan_context.py`, `coding.py`, `tests/test_planning.py`, and `tests/test_verification_limits.py`.

Implement the initial stages of `run`, including setup reuse, planning skips, plan integrity, coding results, blockers, and verification limits.

**Acceptance** Tests resume after failure at each stage, preserve completed setup and planning, reject a modified plan, and keep blockers separate from verification limits.

**Status** Complete through the `implemented` checkpoint. Go `run` holds the issue lock and repository slot while it prepares or restores the worktree and saves the attempt. Setup saves command logs and outcomes. A failed setup restarts on retry. Once setup completes, retries reuse it.

Planning honors the saved skip decision and uses a separate read-only Codex session. Go checks the worktree and index even when planning fails or is interrupted. A mutation requires `--rerun`. The accepted `plan.md` is saved with a SHA-256 digest. A retry reuses that plan, and a missing or modified plan requires a new cycle. Coding saves blockers and verification limits in their original fields. A blocked or invalid coding result leaves the cycle ready for another coding attempt.

Subtask 10 introduced the `implemented` checkpoint. The Python CLI can resume with the saved worktree and plan. The differential tests exercise both implementations through coding and cover handoffs in both directions. They normalize generated names, timings, Git index digests that depend on checkout timestamps, and the order of JSON keys within the Markdown profile.

```sh
go build -o build/dev-task-go ./cmd/dev-task
DEV_TASK_GO_BINARY="$PWD/build/dev-task-go" \
  python3 -m unittest discover -s tests -p test_run_differential.py -v
```

Verification on macOS arm64 with Python 3.12.16 and Go 1.27.4 covered all 221 Python reference tests and passed all 60 differential tests, including 11 new workflow comparisons. The reference tests for invalid repair results and independent skip flags passed on isolated reruns after transient failures in the sharded and sequential runs. Both suites used Git and its repository templates from the installed Command Line Tools. Go tests, the race detector, vet, and a Linux amd64 cross-build of the CLI also passed.

### 11. Port checks and check repairs

**Prerequisite** Subtask 10.

**Reference** `dev_task/checks.py`, `tests/test_check_repairs.py`, and `tests/test_check_resume.py`.

Port checks, staging and snapshot validation, logs, and the independent check-repair budget.

**Acceptance** Tests interrupt and resume a repair, preserve its attempt count and completed coding result, and rerun all required checks. Source or Git-state changes made by checks stop the workflow as in Python.

**Status** Complete through the `verified` checkpoint. Go stages the candidate, checks the staged diff for whitespace errors and conflict markers, and runs the configured checks in order. It saves combined command logs and exit codes, including 124 for a timeout. Checks that change source, add non-ignored files, change the staged tree, or move the branch or HEAD stop verification. Passing checks save `checked_tree` and the check results.

The workflow saves each repair attempt before launching Codex. Failed and interrupted repairs consume the separate check-repair budget and preserve the previous implementation result. A retry compares the current diff to the saved repair input. An unchanged candidate can rerun checks after an environment fix. A partial repair requires another repair attempt, including any new files in its input. After a successful repair, Go runs all required checks again. Python and Go can resume each other's interrupted repairs.

The workflow saves the verified checkpoint before task review. Subtask 12 completes the local run from that checkpoint.

```sh
go build -o build/dev-task-go ./cmd/dev-task
DEV_TASK_GO_BINARY="$PWD/build/dev-task-go" \
  python3 -m unittest discover -s tests -p test_checks_differential.py -v
```

On macOS arm64 with Python 3.12.16 and Go 1.27.4, all 70 differential tests passed, including 10 check and repair comparisons. Go tests, the race detector, vet, and a Linux amd64 cross-build also passed. The Python reference suite covered 221 tests. One PR continuation test hit `Operation not permitted` during a fake Codex limit snapshot and passed on its own.

### 12. Complete local runs

**Prerequisite** Subtask 11.

**Reference** `dev_task/review.py`, `workflow.py`, `tests/test_code_review.py`, and `tests/test_workflow.py`.

Port task review, review repairs, and the remaining `run --local-only` orchestration.

**Acceptance** P0–P2 findings trigger the appropriate fixes and fresh checks, P3 findings are recorded, and review remains tied to the checked snapshot. Tests cover skipped review, independent repair budgets, and `--rerun` history.

**Status** Complete for local runs. Go `run --local-only` saves the checked tree, runs a read-only review, and exits successfully when review passes or the saved profile or flag skips it. It reuses a successful review only when the checked tree still matches. P3 findings stay in the report. Review verifies the snapshot even after a failed or interrupted session. Changes to the source, staged tree, branch, or HEAD require `--rerun`.

Go validates saved review results before reusing them. If a saved result is incomplete, an uncommitted run can review the checked tree again. An unfinished repair with an invalid result stops and reports how to recover while preserving the repair history and budget.

If the post-review snapshot check cannot start Git, times out, or cannot decode Git's output, the review is rejected and a normal `run` can retry it. Detected snapshot changes and nonzero Git exit statuses during verification still require `--rerun`, matching Python.

P0–P2 findings consume the separate review-repair budget. Go saves each repair attempt before starting Codex. On success it invalidates the previous checks and review, runs all required checks, and reviews the new checked tree. A failed or interrupted repair preserves the accepted implementation result and can resume in either CLI with the same worktree and remaining budget. `--rerun` archives the previous cycle and resets both repair budgets.

Subtask 13 connects the completed local cycle to publication when `run` omits `--local-only`.

The differential tests compare exit codes, console output, checked diffs, review and repair checkpoints, reports, Git state, and command order. They compare the JSON embedded in Markdown by value because Go sorts object keys. The interruption cases verify that Python and Go can resume each other's review repairs.

```sh
go build -o build/dev-task-go ./cmd/dev-task
DEV_TASK_GO_BINARY="$PWD/build/dev-task-go" \
  python3 -m unittest discover -s tests -p test_task_review_differential.py -v
```

Verification on macOS arm64 with Python 3.12.16 and Go 1.27.4 passed all 221 Python reference tests and 80 distinct differential tests, including the ten task-review tests. Go tests, race detection, vet, and a Linux amd64 cross-build of the CLI passed.

### 13. Deliver publication

**Prerequisite** Subtask 12.

**Reference** `dev_task/publishing.py`, `github.py`, `tests/test_commit_messages.py`, and publication cases in `tests/test_workflow.py`.

Port checked-tree validation, commit-message generation and reuse, Git hooks, push, and Draft PR lookup and creation. Support both `publish` and automatic publication after `run`.

**Acceptance** Tests use a local bare remote and fake GitHub commands. Failed push, commit hook failure, and a lost PR response can be retried without duplicate commits or PRs. Changes to the checked snapshot prevent publication.

**Status** Complete. Go publishes automatically after `run` and supports `publish` from a saved local cycle. Standalone publication reruns the configured checks and requires current review approval or a saved review skip. It uses the saved text profile to generate a Russian commit subject from the checked diff and reuses the validated message for the same issue, tree, and cycle base.

Go runs Git hooks and records their combined output in `commit.log`. It relocates the repository's own absolute `githooks` path to the task worktree for the commit. It saves the commit before pushing and looks up an existing open, same-repository Draft PR before creating one. Retries reuse the saved commit after a push failure and recover the existing PR after a lost create response. A repeated command checks the saved PR identity and returns the existing URL.

Go retains the commit message's checked tree as a publication guard across retries. If a hook commits a different tree, fresh checks and a saved review skip in Python can let that commit through on retry. Go continues to block publication of that commit. PR continuation is tracked in subtask 14.

Under the Git write lock, Go rechecks the worktree's branch and HEAD and validates every effective push URL from that worktree. It pushes the saved commit SHA and sets the branch's upstream after the push succeeds.

The publication tests compare exit codes, progress output, PR bodies, commit and session logs, checkpoints, reports, Git refs, and command order. They also resume publication in both directions between the Python and Go CLIs after a lost PR response.

```sh
go build -o build/dev-task-go ./cmd/dev-task
DEV_TASK_GO_BINARY="$PWD/build/dev-task-go" \
  python3 -m unittest discover -s tests -p test_publish_differential.py -v
```

Verification on macOS arm64 with Python 3.12.16 and Go 1.27.4 passed all 95 tests in the differential suite, including 11 publication cases. Go tests, race detection, vet, and a Linux amd64 cross-build passed. The Python reference suite covered 221 tests. One continuation test hit `Operation not permitted` during a fake Codex limit snapshot and passed on an isolated rerun.

### 14. Deliver PR continuation

**Prerequisite** Subtask 13.

**Reference** `dev_task/workflow.py`, `publishing.py`, `state.py`, and `tests/test_continue_pr.py`.

Port `--continue-pr`, including the existing Draft PR, worktree edits, cycle history, and the different diff scopes for review and the current commit.

**Acceptance** Tests cover a no-change cycle, remote divergence, interrupted continuation, and local-only continuation followed by `publish`. Both implementations can resume the same persisted continuation.

**Status** Complete. Go `run --continue-pr` starts from the last published commit in the existing worktree. Before archiving the cycle, it checks the saved Draft PR identity, the remote branch tip, the local HEAD, and the scope of existing edits. The new cycle uses the updated card and saves the previous card and results in the cycle history. Review uses the original PR base. The commit message uses the diff from the start of the current cycle.

An unfinished cycle can resume with `run` or `run --continue-pr`. `run --local-only --continue-pr` pauses before committing, and `publish` reruns checks before updating the existing PR branch. Publication rechecks the PR and remote before pushing. If a previous push reached the remote, the next attempt reuses the saved commit. When the checked tree matches the current cycle's starting tree, the cycle records `no_changes` and returns the existing PR URL without a commit or push.

Both CLIs validate staged paths separately and stop if a manually staged version would be overwritten by the working copy. Active cycles record the last tree staged by DevTask so users can edit those files and resume. Resuming requires the saved PR number and URL. Pushes require a fast-forward and use an explicit lease on the validated remote tip to reject concurrent branch rewinds or deletion.

The continuation comparisons use an isolated bare Git remote and fake GitHub and Codex commands. They compare exit codes, progress, checkpoints, reports, diffs, Git refs, and command order. They cover staged edits, remote branch changes during push, missing PR identity, and interrupted review resumed in both directions between Python and Go.

```sh
go build -o build/dev-task-go ./cmd/dev-task
DEV_TASK_GO_BINARY="$PWD/build/dev-task-go" \
  python3 -m unittest discover -s tests -p test_continue_pr_differential.py -v
```

Verification on macOS arm64 with Python 3.12.16 and Go 1.27.4 covered all 221 Python reference tests and 109 differential tests. The hook-mutation and no-change cases passed on rerun after a correction to the Git trace comparison. Go tests, race detection, vet, and a Linux amd64 cross-build passed.

### 15. Verify interoperability and release

**Prerequisites** Subtasks 9 and 14.

**Reference** The preceding compatibility tests, `README.md`, and `WORKFLOW.md`.

Run the complete parity matrix on macOS and Linux. Build and smoke-test native binaries, document installation and rollback, and make the native CLI the recommended installation after the gates pass.

**Acceptance** Python-to-Go and Go-to-Python handoffs succeed after interrupted coding, repair, and publication, using the same saved state and worktree. Full Python, Go, differential, and `go vet` checks pass on supported platforms. Existing Python installations and the importable API remain supported.

**Status** Complete. All 334 Python and differential tests passed on each host, along with `go test ./...`, `go vet ./...`, and the native binary smoke tests. The installed Python command, module, and public API also passed smoke tests on both hosts.

| Verification host | Go | Python |
| --- | --- | --- |
| macOS 27.2.1 arm64 | 1.27.4 | 3.12.16 |
| Debian 12 arm64 in Docker | 1.25.14 | 3.11.2 |

The release checks build and run the native CLI on each host. The full Python test discovery includes the differential suite with all four probes enabled. The handoff cases interrupt coding after a partial edit, both kinds of repair, and publication after the fake GitHub command records the Draft PR. In each direction the other CLI resumes the same cycle and worktree. A resumed publication reuses the saved commit and the existing PR.

The unknown-command comparison accounts for the quotes around individual choices in older Python `argparse` diagnostics. The Go CLI uses the Python 3.12 format.

Run the same gate on macOS or Linux from the source checkout with Go 1.25 or newer, Python 3.10 or newer, Git, Bash, and rsync installed. Activate a Python virtual environment before installing the reference package.

```sh
python3 -m pip install .
bash scripts/verify-release.sh
```

GitHub Actions runs the gate on macOS and Linux and smoke-tests the installed Python command, module, and API. The local gate writes the native executable to `build/release/dev-task`. [Workflow](../../.github/workflows/verify-release.yml)

See the instructions for [native installation](../../README.md#установка-на-macos-и-linux) and [rolling back to Python](../../README.md#возврат-к-версии-python).

## Baseline status

The reference source and test revision is `62c9577cd24a2aa6705fed3bc36c250112481b1b`. The reference run uses Python 3.12.14 and PyYAML 6.0.3 on macOS 15.6.1 (arm64).

```sh
GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 python3 -m unittest discover -s tests -v
```

**Result** All 219 tests passed. An earlier run hit a transient permission error in the fake Codex app-server during PR continuation. The affected test passed on its own and in the full rerun.

Commit `6fc1081b34b3a8f156e3fe726ec702eebead9e77` reconciled the historical `WorkflowTest` expectations with the current Python workflow, including the persisted state and report formats. The reference run includes that class.
