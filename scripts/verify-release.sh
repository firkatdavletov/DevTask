#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/.."
binary="$PWD/build/release/dev-task"

go version
git --version

go test ./...
go vet ./...

CGO_ENABLED=0 go build -trimpath -o "$binary" ./cmd/dev-task

"$binary" --help
for command in run publish report review; do
    "$binary" "$command" --help >/dev/null
done
