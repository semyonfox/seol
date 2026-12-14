#!/usr/bin/env bash
set -euo pipefail

# Compare two seol benchmark JSON files produced by tools/bench/run.sh.
# Usage: tools/bench/compare.sh <baseline.json> <candidate.json> [--threshold PCT] [--fail-on-regression]

THRESHOLD="5.0"
FAIL_ON_REGRESSION="0"
POSITIONAL=()

usage() {
  cat <<'EOF'
Usage: tools/bench/compare.sh <baseline.json> <candidate.json> [--threshold PCT] [--fail-on-regression]

Options:
  --threshold PCT       Percentage change threshold to flag improved/regressed (default: 5.0)
  --fail-on-regression  Exit with status 1 if any evaluated metric regresses beyond threshold
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --threshold)
      THRESHOLD="${2:-5.0}"
      shift 2
      ;;
    --fail-on-regression)
      FAIL_ON_REGRESSION="1"
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      POSITIONAL+=("$1")
      shift
      ;;
  esac
done

if [[ ${#POSITIONAL[@]} -ne 2 ]]; then
  usage >&2
  exit 2
fi

BASELINE="${POSITIONAL[0]}"
CANDIDATE="${POSITIONAL[1]}"

python3 - "$BASELINE" "$CANDIDATE" "$THRESHOLD" "$FAIL_ON_REGRESSION" <<'PY'
import json
import signal
import sys

signal.signal(signal.SIGPIPE, signal.SIG_DFL)

base_path, cand_path, threshold_str, fail_flag = sys.argv[1:5]
threshold = float(threshold_str)
fail_on_regression = fail_flag == '1'

with open(base_path, 'r', encoding='utf-8') as f:
    base = json.load(f)
with open(cand_path, 'r', encoding='utf-8') as f:
    cand = json.load(f)

def fmt_meta(doc):
    commit = doc.get('commit', '?')
    branch = doc.get('branch')
    dirty = doc.get('dirty')
    tag = doc.get('variant') or doc.get('tag')
    ts = doc.get('timestamp', '?')
    parts = [commit]
    if branch:
        parts.append(f'branch={branch}')
    if dirty is True:
        parts.append('dirty')
    if tag:
        parts.append(f'tag={tag}')
    parts.append(ts)
    return ' '.join(parts)

def check_load(label, doc):
    host = doc.get('host') or {}
    cores = host.get('cores')
    l_start = host.get('load1_start')
    l_end = host.get('load1_end')
    if cores and (l_start is not None or l_end is not None):
        peak = max(v for v in (l_start, l_end) if v is not None)
        if peak > cores:
            return f"{label}: load1={l_start}->{l_end} exceeds {cores} cores"
    return None

print(f"Baseline : {fmt_meta(base)}")
print(f"Candidate: {fmt_meta(cand)}")
print(f"Threshold: +/-{threshold:.1f}%")

load_warnings = [w for w in (check_load('Baseline', base), check_load('Candidate', cand)) if w]
loaded = len(load_warnings) > 0
if loaded:
    print()
    print("WARNING: High host load detected during benchmark run:")
    for w in load_warnings:
        print(f"  - {w}")
    print("  Wall-clock p50/p95/max/mean/ns_per_op metrics may be noisy; evaluating latency on min metrics + deterministic counters.")
print()

HIGHER_IS_BETTER = {'MB_per_s', 'ops_per_sec', 'req_per_sec', 'throughput_mb_s'}
NON_COMPARED = {'n'}
NOISY_WHEN_LOADED = {'p50_ms', 'median_ms', 'p95_ms', 'max_ms', 'mean_ms', 'ns_per_op', 'MB_per_s'}

def normalize_metrics(metrics):
    out = dict(metrics)
    if 'median_ms' in out and 'p50_ms' not in out:
        out['p50_ms'] = out.pop('median_ms')
    return out

base_scenarios = base.get('scenarios', {})
cand_scenarios = cand.get('scenarios', {})
all_scenarios = sorted(set(base_scenarios.keys()) | set(cand_scenarios.keys()))

rows = []
regressions = 0
improvements = 0
noisy_skipped = 0

for sc in all_scenarios:
    b_metrics = normalize_metrics(base_scenarios.get(sc, {}))
    c_metrics = normalize_metrics(cand_scenarios.get(sc, {}))
    has_min_metric = ('min_ms' in b_metrics and 'min_ms' in c_metrics) or (
        'min_ns_per_op' in b_metrics and 'min_ns_per_op' in c_metrics
    )
    for metric in sorted(set(b_metrics.keys()) | set(c_metrics.keys())):
        bv = b_metrics.get(metric)
        cv = c_metrics.get(metric)
        if metric in NON_COMPARED:
            status = 'info'
            delta_str = '-'
        elif bv is None or cv is None:
            status = 'missing'
            delta_str = 'n/a'
        else:
            diff = cv - bv
            if bv == 0:
                pct = 0.0 if cv == 0 else float('inf')
            else:
                pct = (diff / bv) * 100.0
            delta_str = f'{pct:+.2f}%'
            higher_better = metric in HIGHER_IS_BETTER
            regressed = (pct <= -threshold) if higher_better else (pct >= threshold)
            improved = (pct >= threshold) if higher_better else (pct <= -threshold)
            if loaded and metric in NOISY_WHEN_LOADED and has_min_metric:
                status = 'noisy (loaded)'
                noisy_skipped += 1
            elif regressed:
                status = 'REGRESSED'
                regressions += 1
            elif improved:
                status = 'improved'
                improvements += 1
            else:
                status = 'unchanged'
        rows.append((
            sc,
            metric,
            'n/a' if bv is None else f'{bv:g}',
            'n/a' if cv is None else f'{cv:g}',
            delta_str,
            status,
        ))

headers = ('Scenario', 'Metric', 'Baseline', 'Candidate', 'Delta', 'Status')
widths = [len(h) for h in headers]
for r in rows:
    for i, col in enumerate(r):
        widths[i] = max(widths[i], len(col))

def fmt_row(cols):
    return ' | '.join(
        cols[i].ljust(widths[i]) if i in (0, 1, 5) else cols[i].rjust(widths[i])
        for i in range(len(cols))
    )

print(fmt_row(headers))
print('-+-'.join('-' * w for w in widths))
for r in rows:
    print(fmt_row(r))

print()
evaluated = len(rows) - noisy_skipped
unchanged = evaluated - improvements - regressions
summary = f'Summary: {improvements} improved, {regressions} regressed, {unchanged} unchanged'
if noisy_skipped:
    summary += f', {noisy_skipped} noisy (loaded, evaluated via min)'
print(summary)

if fail_on_regression and regressions > 0:
    sys.exit(1)
PY
