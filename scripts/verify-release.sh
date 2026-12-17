#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/.."
output="$PWD/build/release"
mkdir -p "$output"

go version
python3 --version
git --version

go test ./...
go vet ./...

export DEV_TASK_GO_BINARY="$output/dev-task"
export DEV_TASK_PROCESS_PROBE="$output/process-probe"
export DEV_TASK_STATE_PROBE="$output/state-probe"
export DEV_TASK_REPOSITORY_PROBE="$output/repository-probe"
export DEV_TASK_CODEX_PROBE="$output/codex-probe"

CGO_ENABLED=0 go build -trimpath -o "$DEV_TASK_GO_BINARY" ./cmd/dev-task
go build -o "$DEV_TASK_PROCESS_PROBE" ./internal/processes/testdata/probe
go build -o "$DEV_TASK_STATE_PROBE" ./internal/state/testdata/probe
go build -o "$DEV_TASK_REPOSITORY_PROBE" ./internal/repository/testdata/probe
go build -o "$DEV_TASK_CODEX_PROBE" ./internal/codex/testdata/probe

"$DEV_TASK_GO_BINARY" --help
for command in run publish report review; do
    "$DEV_TASK_GO_BINARY" "$command" --help
done

GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_ALLOW_PROTOCOL=file \
    python3 -m unittest discover -s tests -v
