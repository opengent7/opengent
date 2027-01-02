#!/usr/bin/env bash
# 运行 server 中的 Fuzz 目标（go test -fuzz 一次只接受单目标）：scripts/go-fuzz.sh [时长，默认 20s]。
# 可选 FUZZ_JOBS=<1..999> 并行执行多个 Fuzz 目标（默认 1 串行；>1 时按 CPU 核数平分 -parallel 避免过度争用）。
set -euo pipefail
fuzztime=${1:-20s}
fuzz_jobs=${FUZZ_JOBS:-1}
if ! [[ "$fuzz_jobs" =~ ^[1-9][0-9]{0,2}$ ]]; then
  echo "invalid FUZZ_JOBS: $fuzz_jobs (must be an integer between 1 and 999)" >&2
  exit 2
fi
cd "$(dirname "$0")/../server"

targets=()
while read -r dir; do
  for name in $(grep -hoE '^func Fuzz[A-Za-z0-9_]+' "$dir"/*_test.go | awk '{print $2}' | sort -u); do
    targets+=("$dir|$name")
  done
done < <(grep -rlE '^func Fuzz[A-Za-z0-9_]+\(f \*testing\.F\)' --include='*_test.go' . | xargs -n1 dirname | sort -u)

total=${#targets[@]}
if [ "$total" -eq 0 ]; then
  echo "no Fuzz targets found"
  exit 0
fi

cpu_count=4
if command -v nproc >/dev/null 2>&1; then
  cpu_count=$(nproc)
elif command -v sysctl >/dev/null 2>&1; then
  cpu_count=$(sysctl -n hw.ncpu 2>/dev/null || echo 4)
fi
if ! [[ "$cpu_count" =~ ^[1-9][0-9]*$ ]]; then
  cpu_count=4
fi

effective_jobs=$fuzz_jobs
if [ "$effective_jobs" -gt "$total" ]; then
  effective_jobs=$total
fi
if [ "$effective_jobs" -gt "$cpu_count" ]; then
  effective_jobs=$cpu_count
fi

tmpdir=$(mktemp -d)
active_pids=()

terminate_active_workers() {
  local pid
  if [ "${#active_pids[@]}" -eq 0 ]; then
    return 0
  fi
  for pid in "${active_pids[@]}"; do
    if [ -n "$pid" ]; then
      if command -v pkill >/dev/null 2>&1; then
        pkill -TERM -P "$pid" 2>/dev/null || true
      fi
      kill -TERM "$pid" 2>/dev/null || true
    fi
  done
  for pid in "${active_pids[@]}"; do
    if [ -n "$pid" ]; then
      wait "$pid" 2>/dev/null || true
    fi
  done
  active_pids=()
}

cleanup_exit() {
  rm -rf "$tmpdir"
}

handle_signal() {
  local sig_num=$1
  trap - INT TERM HUP
  terminate_active_workers
  cleanup_exit
  exit $((128 + sig_num))
}

trap cleanup_exit EXIT
trap 'handle_signal 2' INT
trap 'handle_signal 15' TERM
trap 'handle_signal 1' HUP

if [ "$effective_jobs" -eq 1 ]; then
  status=0
  for item in "${targets[@]}"; do
    dir=${item%%|*}
    name=${item#*|}
    echo "== $dir $name ($fuzztime)"
    (
      exec go test "$dir" -run '^$' -fuzz "^$name\$" -fuzztime "$fuzztime"
    ) &
    pid=$!
    active_pids=("$pid")
    rc=0
    wait "$pid" || rc=$?
    active_pids=()
    if [ "$rc" -ne 0 ]; then
      status=1
    fi
  done
  exit "$status"
fi

per_job_parallel=$(( cpu_count / effective_jobs ))
[ "$per_job_parallel" -ge 1 ] || per_job_parallel=1

status=0
idx=0
while [ "$idx" -lt "$total" ]; do
  batch_pids=()
  batch_labels=()
  batch_logs=()
  active_pids=()
  slot=0
  while [ "$slot" -lt "$effective_jobs" ] && [ "$idx" -lt "$total" ]; do
    item="${targets[$idx]}"
    dir=${item%%|*}
    name=${item#*|}
    log="$tmpdir/fuzz_${idx}.log"
    batch_labels+=("$dir $name")
    batch_logs+=("$log")
    (
      exec go test "$dir" -run '^$' -fuzz "^$name\$" -fuzztime "$fuzztime" -parallel "$per_job_parallel"
    ) >"$log" 2>&1 &
    pid=$!
    batch_pids+=("$pid")
    active_pids+=("$pid")
    idx=$((idx + 1))
    slot=$((slot + 1))
  done
  for ((i = 0; i < ${#batch_pids[@]}; i++)); do
    rc=0
    wait "${batch_pids[$i]}" || rc=$?
    active_pids[$i]=""
    echo "== ${batch_labels[$i]} ($fuzztime, exit $rc)"
    cat "${batch_logs[$i]}"
    if [ "$rc" -ne 0 ]; then
      status=1
    fi
  done
  active_pids=()
done
exit "$status"
