#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"

OUT_FILE=""
TAG=""
BENCH_COUNT="${BENCH_COUNT:-3}"
E2E_ITERS="${E2E_ITERS:-15}"
STARTUP_ITERS="${STARTUP_ITERS:-3}"

usage() {
  cat <<'EOF'
Usage: tools/bench/run.sh [--out FILE] [--tag NAME] [--count N] [--e2e-iters N] [--startup-iters N]

Options:
  --out FILE         Also write JSON output to FILE (always prints JSON to stdout)
  --tag NAME         Label/variant name for this run (alias: --variant)
  --count N          go test -bench -count value (default: 3)
  --e2e-iters N      Iterations per end-to-end HTTP/CLI scenario (default: 15)
  --startup-iters N  Cold-start iterations for server startup latency (default: 3)
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --out)
      OUT_FILE="${2:-}"
      shift 2
      ;;
    --tag|--variant)
      TAG="${2:-}"
      shift 2
      ;;
    --count)
      BENCH_COUNT="${2:-3}"
      shift 2
      ;;
    --e2e-iters)
      E2E_ITERS="${2:-15}"
      shift 2
      ;;
    --startup-iters)
      STARTUP_ITERS="${2:-3}"
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "Unknown option: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

TMP_DIR="$(mktemp -d "${TMPDIR:-/tmp}/seol-bench.XXXXXX")"
cleanup() {
  rm -rf "$TMP_DIR"
}
trap cleanup EXIT

cd "$REPO_ROOT"

read_load1() {
  if [[ -r /proc/loadavg ]]; then
    awk '{print $1}' /proc/loadavg
  else
    python3 -c 'import os; print(f"{os.getloadavg()[0]:.2f}")' 2>/dev/null || echo "0.00"
  fi
}

LOAD1_START="$(read_load1)"
COMMIT="$(git rev-parse --short HEAD 2>/dev/null || echo "unknown")"
BRANCH="$(git rev-parse --abbrev-ref HEAD 2>/dev/null || echo "unknown")"
DIRTY="false"
if ! git diff --quiet 2>/dev/null || ! git diff --cached --quiet 2>/dev/null; then
  DIRTY="true"
fi
TIMESTAMP="$(date -u +"%Y-%m-%dT%H:%M:%SZ")"
KERNEL="$(uname -sr 2>/dev/null || echo "unknown")"
RUNTIME="$(go version 2>/dev/null || echo "unknown")"

BIN_PATH="$TMP_DIR/seol"
echo "[bench] building seol binary..." >&2
go build -trimpath -o "$BIN_PATH" ./cmd/seol

GOBENCH_OUT="$TMP_DIR/gobench.txt"
echo "[bench] running Go microbenchmarks (count=$BENCH_COUNT)..." >&2
go test -run='^$' -bench='.' -benchmem -count="$BENCH_COUNT" ./internal/app > "$GOBENCH_OUT"

echo "[bench] running startup, memory, and E2E HTTP/CLI scenarios (iters=$E2E_ITERS)..." >&2
RESULT_JSON="$(python3 "$SCRIPT_DIR/scenarios.py" \
  "$BIN_PATH" "$GOBENCH_OUT" "$TMP_DIR" \
  "$COMMIT" "$BRANCH" "$DIRTY" "$TAG" "$TIMESTAMP" \
  "$LOAD1_START" "$KERNEL" "$RUNTIME" \
  "$E2E_ITERS" "$STARTUP_ITERS")"

if [[ -n "$OUT_FILE" ]]; then
  mkdir -p "$(dirname "$OUT_FILE")"
  printf '%s\n' "$RESULT_JSON" > "$OUT_FILE"
  echo "[bench] wrote results to $OUT_FILE" >&2
fi

printf '%s\n' "$RESULT_JSON"
