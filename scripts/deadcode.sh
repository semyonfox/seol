#!/bin/sh
set -eu

unreachable="$(go run golang.org/x/tools/cmd/deadcode@v0.54.0 ./cmd/seol)"
if [ -n "$unreachable" ]; then
  echo "$unreachable" >&2
  echo "The seol binary never calls these. Delete them, and point any test that used them at the function the binary does call." >&2
  exit 1
fi
