#!/bin/sh
# Builds and runs the bot in the foreground. Stop it with Ctrl+C.
#
# Keep it running after logout:
#   nohup deploy/run.sh >> calcnt.log 2>&1 &
set -eu

cd "$(dirname "$0")/.."

# Without Go, use a binary that was copied here.
if command -v go >/dev/null; then
	go build -o calcnt ./cmd/calcnt
fi

exec ./calcnt
