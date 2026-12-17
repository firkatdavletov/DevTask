# Migration to Go

DevTask now ships the Go CLI. The four commands (`run`, `publish`, `report`,
and `review`) continue to use the existing project configuration, run state,
reports, and worktrees.

The release checks before retirement passed 334 reference and differential
tests on both macOS arm64 and Debian 12 arm64. They covered resuming work across
implementations after interrupted coding, repairs, and PR publication. That
release also passed Go tests, vet, and native binary smoke tests on both hosts.

The historical migration roadmap and rules are available in Git.

```sh
git show 0875c18:docs/migration/README.md
git show 0875c18:docs/PYTHON_TO_GO_MIGRATION_RULES.md
```

The Python package, entry points, and differential harness were retired with
the old release checks. Local file preparation now runs in Go and still uses
`git check-ignore` to select personal skills and `rsync -a` to preserve their
files and permissions. A failed copy can resume from the saved worktree.

Run `bash scripts/verify-release.sh` for the current release checks on macOS or
Linux. It runs Go tests and vet, builds `build/release/dev-task`, and checks the
compiled CLI's help. [GitHub Actions](../../.github/workflows/verify-release.yml)
runs the same checks on both platforms.
