#!/usr/bin/env bash
set -euo pipefail

# Unified dev-only benchmark harness for seol.
# Wraps internal/app/perf_bench_test.go plus end-to-end HTTP upload/serve/render
# latency, transfer sizes, startup time, CPU time, and memory.
# Outputs standard JSON:
#   {commit, branch, dirty, variant, tag, timestamp, host: {...}, scenarios: {name: {metric: value}}}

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
RESULT_JSON="$(python3 - \
  "$BIN_PATH" "$GOBENCH_OUT" "$TMP_DIR" \
  "$COMMIT" "$BRANCH" "$DIRTY" "$TAG" "$TIMESTAMP" \
  "$LOAD1_START" "$KERNEL" "$RUNTIME" \
  "$E2E_ITERS" "$STARTUP_ITERS" <<'PY'
import io
import json
import os
import re
import resource
import signal
import socket
import statistics
import subprocess
import sys
import time
import urllib.request
import zipfile

(
    bin_path,
    gobench_path,
    tmp_dir,
    commit,
    branch,
    dirty_str,
    tag,
    timestamp,
    load1_start_str,
    kernel,
    runtime_str,
    e2e_iters_str,
    startup_iters_str,
) = sys.argv[1:14]

dirty = dirty_str == 'true'
load1_start = float(load1_start_str)
e2e_iters = int(e2e_iters_str)
startup_iters = int(startup_iters_str)

scenarios = {}

# 1. Parse Go microbenchmarks (median across -count runs, plus min_ns_per_op)
bench_samples = {}
bench_re = re.compile(r'^(Benchmark\S+?)(?:-\d+)?\s+\d+\s+(.*)$')
with open(gobench_path, 'r', encoding='utf-8') as f:
    for line in f:
        m = bench_re.match(line.strip())
        if not m:
            continue
        name = m.group(1).removeprefix('Benchmark')
        rest = m.group(2)
        pairs = re.findall(r'([0-9]+(?:\.[0-9]+)?)\s+(\S+)', rest)
        bucket = bench_samples.setdefault(name, {})
        for val_str, unit in pairs:
            key = {
                'ns/op': 'ns_per_op',
                'B/op': 'bytes_per_op',
                'allocs/op': 'allocs_per_op',
                'wire_B': 'wire_bytes',
            }.get(unit, unit.replace('/', '_per_'))
            bucket.setdefault(key, []).append(float(val_str))

for name, metrics in sorted(bench_samples.items()):
    entry = {}
    for k, v in sorted(metrics.items()):
        entry[k] = round(statistics.median(v), 2)
        if k == 'ns_per_op':
            entry['min_ns_per_op'] = round(min(v), 2)
    scenarios[f'go_bench/{name}'] = entry

# 2. Binary size
scenarios['binary/size'] = {
    'bytes': os.path.getsize(bin_path),
}


def free_port():
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
        s.bind(('127.0.0.1', 0))
        return s.getsockname()[1]


def read_proc_mem_kb(pid):
    rss_kb = None
    hwm_kb = None
    status_path = f'/proc/{pid}/status'
    if os.path.exists(status_path):
        with open(status_path, 'r', encoding='utf-8') as f:
            for line in f:
                if line.startswith('VmRSS:'):
                    rss_kb = int(line.split()[1])
                elif line.startswith('VmHWM:'):
                    hwm_kb = int(line.split()[1])
    return rss_kb, hwm_kb


def wait_health(port, timeout=10.0):
    url = f'http://127.0.0.1:{port}/health'
    deadline = time.perf_counter() + timeout
    while time.perf_counter() < deadline:
        try:
            with urllib.request.urlopen(url, timeout=1.0) as resp:
                if resp.status == 200:
                    resp.read()
                    return True
        except Exception:
            time.sleep(0.005)
    return False


def start_server(data_dir, port, token):
    env = os.environ.copy()
    env.update({
        'SEOL_LISTEN_ADDR': f'127.0.0.1:{port}',
        'SEOL_DATA_DIR': data_dir,
        'SEOL_PUBLIC_BASE_URL': f'http://127.0.0.1:{port}',
        'SEOL_TOKEN': token,
        'SEOL_UPLOADS_PER_MINUTE': '100000',
        'SEOL_MAX_CONCURRENT_UPLOADS': '32',
    })
    t0 = time.perf_counter()
    proc = subprocess.Popen(
        [bin_path, 'serve'],
        env=env,
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
    )
    if not wait_health(port):
        proc.terminate()
        raise RuntimeError('seol server failed to become healthy')
    startup_ms = (time.perf_counter() - t0) * 1000.0
    return proc, startup_ms


def stop_server(proc):
    if proc.poll() is None:
        proc.send_signal(signal.SIGTERM)
        try:
            proc.wait(timeout=5)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait()


def percentile(values, p):
    if not values:
        return 0.0
    ordered = sorted(values)
    idx = int(round((p / 100.0) * (len(ordered) - 1)))
    return ordered[max(0, min(idx, len(ordered) - 1))]


def timing_stats(values, extra=None):
    stats = {
        'min_ms': round(min(values), 2),
        'p50_ms': round(statistics.median(values), 2),
        'p95_ms': round(percentile(values, 95), 2),
        'max_ms': round(max(values), 2),
        'mean_ms': round(statistics.fmean(values), 2),
        'n': len(values),
    }
    if extra:
        stats.update(extra)
    return stats


def make_html(kb):
    head = (
        '<!doctype html><html><head><meta charset="utf-8">'
        '<title>Bench Report</title>'
        '<style>body{background:#000;color:#fff;font-family:sans-serif}</style>'
        '</head><body><h1>Bench Report</h1>'
    )
    chunk = (
        '<p>Seol compiles Markdown and serves passive static HTML artifacts '
        'with zero client-side JavaScript and instant loads across devices.</p>\n'
    )
    parts = [head]
    size = len(head)
    target = kb * 1024
    while size < target:
        parts.append(chunk)
        size += len(chunk)
    parts.append('</body></html>')
    return ''.join(parts).encode('utf-8')


def make_zip(num_files):
    buf = io.BytesIO()
    html_body = make_html(8)
    with zipfile.ZipFile(buf, 'w', compression=zipfile.ZIP_DEFLATED) as zf:
        zf.writestr('index.html', html_body)
        for i in range(1, num_files):
            zf.writestr(f'pages/section-{i:02d}.html', html_body)
    return buf.getvalue()


def make_multipart(filename, content, content_type='application/octet-stream'):
    boundary = '----SeolBenchBoundary7MA4YWxkTrZu0gW'
    body = (
        f'--{boundary}\r\n'
        f'Content-Disposition: form-data; name="file"; filename="{filename}"\r\n'
        f'Content-Type: {content_type}\r\n\r\n'
    ).encode('utf-8') + content + f'\r\n--{boundary}--\r\n'.encode('utf-8')
    return body, f'multipart/form-data; boundary={boundary}'


def http_request(method, url, headers=None, data=None):
    req = urllib.request.Request(url, data=data, headers=headers or {}, method=method)
    t0 = time.perf_counter()
    with urllib.request.urlopen(req, timeout=30.0) as resp:
        body = resp.read()
        elapsed_ms = (time.perf_counter() - t0) * 1000.0
        return resp.status, body, elapsed_ms


def child_cpu_ms():
    ru = resource.getrusage(resource.RUSAGE_CHILDREN)
    return (ru.ru_utime + ru.ru_stime) * 1000.0


token = 't' * 32

# 3. Cold-start latency
startup_times = []
for i in range(startup_iters):
    d = os.path.join(tmp_dir, f'startup-{i}')
    os.makedirs(d, exist_ok=True)
    port = free_port()
    proc, ms = start_server(d, port, token)
    startup_times.append(ms)
    stop_server(proc)

scenarios['server/startup'] = timing_stats(startup_times)

# 4. Live E2E server scenarios + memory
e2e_data_dir = os.path.join(tmp_dir, 'e2e-data')
os.makedirs(e2e_data_dir, exist_ok=True)
port = free_port()
base_url = f'http://127.0.0.1:{port}'
proc, _ = start_server(e2e_data_dir, port, token)

try:
    idle_rss_kb, _ = read_proc_mem_kb(proc.pid)

    # Landing page raw & gzip
    for label, enc in [('landing_raw', 'identity'), ('landing_gzip', 'gzip')]:
        latencies = []
        wire_bytes = 0
        for _ in range(e2e_iters):
            status, body, ms = http_request('GET', f'{base_url}/', {'Accept-Encoding': enc})
            assert status == 200, f'{label} status={status}'
            latencies.append(ms)
            wire_bytes = len(body)
        scenarios[f'e2e/{label}'] = timing_stats(latencies, {'wire_bytes': wire_bytes})

    # Upload 50KB HTML
    html_50kb = make_html(50)
    mp_html, ct_html = make_multipart('report.html', html_50kb, 'text/html')
    upload_html_ms = []
    html_page_id = None
    for _ in range(e2e_iters):
        status, body, ms = http_request(
            'POST',
            f'{base_url}/api/v1/pages',
            {'Authorization': f'Bearer {token}', 'Content-Type': ct_html},
            mp_html,
        )
        assert status == 201, f'upload_html status={status}'
        upload_html_ms.append(ms)
        html_page_id = json.loads(body.decode('utf-8'))['id']

    scenarios['e2e/upload_html_50kb'] = timing_stats(
        upload_html_ms, {'payload_bytes': len(html_50kb)}
    )

    # Upload 20-file ZIP
    zip_20 = make_zip(20)
    mp_zip, ct_zip = make_multipart('site.zip', zip_20, 'application/zip')
    upload_zip_ms = []
    for _ in range(e2e_iters):
        status, body, ms = http_request(
            'POST',
            f'{base_url}/api/v1/pages',
            {'Authorization': f'Bearer {token}', 'Content-Type': ct_zip},
            mp_zip,
        )
        assert status == 201, f'upload_zip status={status}'
        upload_zip_ms.append(ms)

    scenarios['e2e/upload_zip_20files'] = timing_stats(
        upload_zip_ms, {'payload_bytes': len(zip_20)}
    )

    # Serve 50KB HTML raw & gzip
    for label, enc in [('serve_html_raw', 'identity'), ('serve_html_gzip', 'gzip')]:
        latencies = []
        wire_bytes = 0
        for _ in range(e2e_iters):
            status, body, ms = http_request(
                'GET',
                f'{base_url}/p/{html_page_id}/',
                {'Accept-Encoding': enc},
            )
            assert status == 200, f'{label} status={status}'
            latencies.append(ms)
            wire_bytes = len(body)
        scenarios[f'e2e/{label}'] = timing_stats(latencies, {'wire_bytes': wire_bytes})

    # CLI Markdown render + upload + serve (also tracks load-independent CPU time)
    md_path = os.path.join(tmp_dir, 'sample.md')
    out_html_path = os.path.join(tmp_dir, 'rendered.html')
    md_content = (
        '---\n'
        'title: Benchmark Architecture Notes\n'
        '---\n\n'
        '# Benchmark Architecture Notes\n\n'
        'Seol compiles Markdown documents into passive static HTML with syntax '
        'highlighting and server-rendered Mermaid diagrams.\n\n'
        '## Pipeline\n\n'
        '```mermaid\n'
        'flowchart TD\n'
        '  A[Markdown Input] --> B[Goldmark Parser]\n'
        '  B --> C[Chroma Highlight]\n'
        '  B --> D[Mermaid SVG]\n'
        '  C --> E[Static HTML]\n'
        '  D --> E\n'
        '```\n\n'
        '## Code Sample\n\n'
        '```go\n'
        'package main\n\n'
        'import "fmt"\n\n'
        'func main() {\n'
        '    fmt.Println("hello seol")\n'
        '}\n'
        '```\n\n'
        '| Stage | Budget | Notes |\n'
        '| --- | --- | --- |\n'
        '| Parse | < 2ms | Goldmark AST |\n'
        '| Render | < 10ms | Zero JS output |\n'
    )
    with open(md_path, 'w', encoding='utf-8') as f:
        f.write(md_content)

    render_ms = []
    render_cpu_ms = []
    for _ in range(e2e_iters):
        c0 = child_cpu_ms()
        t0 = time.perf_counter()
        subprocess.run(
            [bin_path, 'render', '-o', out_html_path, md_path],
            check=True,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        )
        render_ms.append((time.perf_counter() - t0) * 1000.0)
        render_cpu_ms.append(max(0.0, child_cpu_ms() - c0))

    with open(out_html_path, 'rb') as f:
        rendered_html = f.read()

    scenarios['e2e/cli_render_markdown'] = timing_stats(
        render_ms,
        {
            'cpu_ms': round(statistics.median(render_cpu_ms), 2),
            'output_bytes': len(rendered_html),
        },
    )

    mp_md, ct_md = make_multipart('rendered.html', rendered_html, 'text/html')
    status, body, _ = http_request(
        'POST',
        f'{base_url}/api/v1/pages',
        {'Authorization': f'Bearer {token}', 'Content-Type': ct_md},
        mp_md,
    )
    assert status == 201
    md_page_id = json.loads(body.decode('utf-8'))['id']

    md_serve_ms = []
    md_wire_bytes = 0
    for _ in range(e2e_iters):
        status, body, ms = http_request(
            'GET',
            f'{base_url}/p/{md_page_id}/',
            {'Accept-Encoding': 'gzip'},
        )
        assert status == 200
        md_serve_ms.append(ms)
        md_wire_bytes = len(body)

    scenarios['e2e/serve_rendered_md_gzip'] = timing_stats(
        md_serve_ms, {'wire_bytes': md_wire_bytes}
    )

    post_rss_kb, peak_rss_kb = read_proc_mem_kb(proc.pid)
    mem_metrics = {}
    if idle_rss_kb is not None:
        mem_metrics['idle_rss_kb'] = idle_rss_kb
    if post_rss_kb is not None:
        mem_metrics['post_workload_rss_kb'] = post_rss_kb
    if peak_rss_kb is not None:
        mem_metrics['peak_rss_kb'] = peak_rss_kb
    if mem_metrics:
        scenarios['server/memory'] = mem_metrics
finally:
    stop_server(proc)

try:
    load1_end = round(os.getloadavg()[0], 2)
except OSError:
    load1_end = 0.0

output = {
    'commit': commit,
    'branch': branch,
    'dirty': dirty,
    'variant': tag,
    'tag': tag,
    'timestamp': timestamp,
    'host': {
        'cores': os.cpu_count() or 1,
        'load1_start': round(load1_start, 2),
        'load1_end': load1_end,
        'kernel': kernel,
        'runtime': runtime_str,
    },
    'scenarios': scenarios,
}
print(json.dumps(output, indent=2, sort_keys=True))
PY
)"

if [[ -n "$OUT_FILE" ]]; then
  mkdir -p "$(dirname "$OUT_FILE")"
  printf '%s\n' "$RESULT_JSON" > "$OUT_FILE"
  echo "[bench] wrote results to $OUT_FILE" >&2
fi

printf '%s\n' "$RESULT_JSON"
