# Project overview

`dev-task` is a Go 1.25+ CLI that uses Codex to plan and implement tasks from Markdown task cards in isolated Git worktrees. It runs project checks and a separate Codex review before optionally opening a draft pull request on GitHub.

See [README.md](README.md) for setup and CLI usage, [WORKFLOW.md](WORKFLOW.md) for the task lifecycle, and [examples/](examples/) for sample cards and configuration.

Run `go test ./...` and `go vet ./...` from the repository root. Automated tests use local Git repositories and fake Codex and GitHub commands. Preserve compatibility with saved task state, reports, and worktrees.
