#!/usr/bin/env bash
# CI Go 竞态检测单元测试分片：scripts/ci/go-race-shard.sh <分片数> <序号>
# 使用单次 go list -race + scripts/ci/list-go-tests.mjs 零编译枚举竞态构建标签下的全部包与重型包
# server/internal/tools/factoryctl 的测试/模糊/示例函数，按实测耗时做确定性 LPT 分配；分片 0 附带 sdk/go。
# 兼容 macOS Bash 3.2 与 Linux Bash 5+，所有枚举、排序与并行阶段显式检查并传播退出码。
set -euo pipefail

if [ "$#" -ne 2 ]; then
  echo "usage: $0 <total-shards> <shard-index>" >&2
  exit 2
fi
total=$1
index=$2
if ! [[ "$total" =~ ^[1-9][0-9]*$ ]] || ! [[ "$index" =~ ^[0-9]+$ ]] || [ "$index" -ge "$total" ]; then
  echo "invalid shard arguments: total=$total index=$index" >&2
  exit 2
fi

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
GO_BIN="${GO_BIN:-go}"
NODE_BIN="${NODE_BIN:-node}"
LIST_GO_TESTS="$SCRIPT_DIR/list-go-tests.mjs"
AFFECTED_PKGS_SCRIPT="$SCRIPT_DIR/go-affected-pkgs.mjs"

cpu_count="${GO_SHARD_CPUS:-}"
if [ -z "$cpu_count" ]; then
  if command -v nproc >/dev/null 2>&1; then
    cpu_count="$(nproc)"
  elif command -v sysctl >/dev/null 2>&1; then
    cpu_count="$(sysctl -n hw.ncpu 2>/dev/null || echo 4)"
  else
    cpu_count=4
  fi
fi
if ! [[ "$cpu_count" =~ ^[1-9][0-9]*$ ]]; then
  echo "invalid GO_SHARD_CPUS: $cpu_count" >&2
  exit 2
fi

cd "$REPO_ROOT/server"

fc_pkg="github.com/opengent7/opengent/server/internal/tools/factoryctl"
svc_pkg="github.com/opengent7/opengent/server/internal/service"

tmpdir="$(mktemp -d)"
trap 'rm -rf "$tmpdir"' EXIT

go_list_fmt='{{.ImportPath}}{{"\t"}}{{.Dir}}{{"\t"}}{{range $i, $f := .TestGoFiles}}{{if $i}},{{end}}{{$f}}{{end}}{{"\t"}}{{range $i, $f := .XTestGoFiles}}{{if $i}},{{end}}{{$f}}{{end}}{{"\t"}}{{range $i, $f := .Imports}}{{if $i}},{{end}}{{$f}}{{end}}{{"\t"}}{{range $i, $f := .TestImports}}{{if $i}},{{end}}{{$f}}{{end}}{{"\t"}}{{range $i, $f := .XTestImports}}{{if $i}},{{end}}{{$f}}{{end}}'
"$GO_BIN" list -race -f "$go_list_fmt" ./... >"$tmpdir/pkg_meta_full.tsv"
if [ ! -s "$tmpdir/pkg_meta_full.tsv" ]; then
  echo "go list -race ./... returned empty package list" >&2
  exit 1
fi

cut -f1-4 "$tmpdir/pkg_meta_full.tsv" >"$tmpdir/pkg_meta.tsv"
cut -f1 "$tmpdir/pkg_meta.tsv" >"$tmpdir/pkg_list.raw"

run_sdk=0
[ "$index" = "0" ] && run_sdk=1

if [ -n "${GO_RACE_CHANGED_BASE:-}" ] || [ -n "${GO_RACE_CHANGED_FILES_FILE:-}" ]; then
  cut -f1,2,5,6,7 "$tmpdir/pkg_meta_full.tsv" >"$tmpdir/pkg_graph.tsv"
  affected_args=(--mode race --pkg-graph "$tmpdir/pkg_graph.tsv" --repo "$REPO_ROOT")
  if [ -n "${GO_RACE_CHANGED_FILES_FILE:-}" ]; then
    affected_args+=(--changed-files-file "$GO_RACE_CHANGED_FILES_FILE")
  else
    affected_args+=(--base "$GO_RACE_CHANGED_BASE")
  fi
  "$NODE_BIN" "$AFFECTED_PKGS_SCRIPT" "${affected_args[@]}" >"$tmpdir/affected.raw"
  if ! grep -qxF "ALL" "$tmpdir/affected.raw"; then
    if [ "$index" = "0" ] && grep -qxF "SDK" "$tmpdir/affected.raw"; then
      run_sdk=1
    else
      run_sdk=0
    fi
    grep -vxF "SDK" "$tmpdir/affected.raw" >"$tmpdir/affected_pkgs.txt" || true
    if [ -s "$tmpdir/affected_pkgs.txt" ]; then
      awk 'NR == FNR { keep[$0] = 1; next } ($0 in keep)' "$tmpdir/affected_pkgs.txt" "$tmpdir/pkg_list.raw" >"$tmpdir/pkg_list.filtered"
      mv "$tmpdir/pkg_list.filtered" "$tmpdir/pkg_list.raw"
    else
      : >"$tmpdir/pkg_list.raw"
    fi
    if [ ! -s "$tmpdir/pkg_list.raw" ] && [ "$run_sdk" -eq 0 ]; then
      echo "race shard $index/$total: 0 affected packages (skipped)"
      exit 0
    fi
  fi
fi

discover_race_pkg_tests() {
  local import_path=$1 rel_pkg=$2 out_file=$3 rc=0
  "$NODE_BIN" "$LIST_GO_TESTS" --pkg "$import_path" "$tmpdir/pkg_meta.tsv" >"$out_file" || rc=$?
  if [ "$rc" -eq 65 ]; then
    echo "fallback to go test -race -list for $rel_pkg (signature requires Go compiler verification)" >&2
    "$GO_BIN" test -race -list '.*' "$rel_pkg" >"$out_file"
  elif [ "$rc" -ne 0 ]; then
    return "$rc"
  elif [ ! -s "$out_file" ]; then
    "$GO_BIN" test -race -list '.*' "$rel_pkg" >"$out_file"
  fi
}

has_fc=0
if [ -s "$tmpdir/pkg_list.raw" ] && grep -qxF "$fc_pkg" "$tmpdir/pkg_list.raw"; then
  has_fc=1
  discover_race_pkg_tests "$fc_pkg" "./internal/tools/factoryctl" "$tmpdir/fc_list.raw"
else
  : >"$tmpdir/fc_list.raw"
fi

has_svc=0
if [ -s "$tmpdir/pkg_list.raw" ] && grep -qxF "$svc_pkg" "$tmpdir/pkg_list.raw" && awk -F'\t' -v p="$svc_pkg" '$1 == p && ($3 != "" || $4 != "") { found = 1 } END { exit !found }' "$tmpdir/pkg_meta.tsv"; then
  has_svc=1
  discover_race_pkg_tests "$svc_pkg" "./internal/service" "$tmpdir/svc_list.raw"
else
  : >"$tmpdir/svc_list.raw"
fi

awk -v fc_pkg="$fc_pkg" -v has_fc="$has_fc" -v svc_pkg="$svc_pkg" -v has_svc="$has_svc" '
  FILENAME == ARGV[1] {
    if (has_fc == 1 && $0 ~ /^(Test|Fuzz|Example)/ && !seen_fc[$0]++) {
      has_fc_funcs = 1
      w = 3
      if ($0 ~ /^TestRound(1[7-9]|2[0-9])/) w = 5
      else if ($0 ~ /^TestRound/) w = 3
      else if ($0 == "TestLedgerGateModeEmptyCycleProjectIsolationAndZeroApplicableNA") w = 5
      printf "%d f %s\n", w, $0
    }
    next
  }
  FILENAME == ARGV[2] {
    if (has_svc == 1 && $0 ~ /^(Test|Fuzz|Example)/ && !seen_svc[$0]++) {
      has_svc_funcs = 1
      w = 1
      printf "%d s %s\n", w, $0
    }
    next
  }
  FILENAME == ARGV[3] {
    if ($0 == "" || (has_fc_funcs == 1 && $0 == fc_pkg) || (has_svc_funcs == 1 && $0 == svc_pkg)) next
    w = 1
    # Weights refreshed from live Blacksmith 8-vCPU go-race durations (Run 53099861178).
    if ($0 == "github.com/opengent7/opengent/server/internal/service") w = 30
    else if ($0 == "github.com/opengent7/opengent/server/internal/http") w = 14
    else if ($0 == "github.com/opengent7/opengent/server/internal/provider/k8s") w = 14
    else if ($0 == "github.com/opengent7/opengent/server/internal/gateway") w = 12
    else if ($0 == "github.com/opengent7/opengent/server/cmd/ogctl") w = 8
    else if ($0 == "github.com/opengent7/opengent/server/internal/domain") w = 7
    else if ($0 == "github.com/opengent7/opengent/server/internal/modelgateway/modelmeta/codec") w = 6
    else if ($0 == "github.com/opengent7/opengent/server/internal/tools/httpopsgen") w = 6
    else if ($0 == "github.com/opengent7/opengent/server/internal/operator") w = 5
    else if ($0 == "github.com/opengent7/opengent/server/internal/snapshot") w = 5
    else if ($0 == "github.com/opengent7/opengent/server/internal/modelgateway/native") w = 4
    else if ($0 == "github.com/opengent7/opengent/server/internal/modelgateway/modelmeta") w = 4
    else if ($0 == "github.com/opengent7/opengent/server/internal/store") w = 4
    else if ($0 == "github.com/opengent7/opengent/server/internal/lifecycle") w = 3
    else if ($0 == "github.com/opengent7/opengent/server/internal/eval") w = 3
    else if ($0 == "github.com/opengent7/opengent/server/internal/http/handler") w = 3
    else if ($0 == "github.com/opengent7/opengent/server/internal/oginit") w = 3
    else if ($0 == "github.com/opengent7/opengent/server/internal/nodeagent") w = 3
    else if ($0 == "github.com/opengent7/opengent/server/internal/provider/sandbox/vercel") w = 3
    else if ($0 == "github.com/opengent7/opengent/server/internal/capability/skillscan") w = 3
    else if ($0 == "github.com/opengent7/opengent/server/internal/modelgateway/pii") w = 3
    else if ($0 == "github.com/opengent7/opengent/server/internal/objectstore") w = 3
    else if ($0 == "github.com/opengent7/opengent/server/internal/provider/systemd") w = 2
    else if ($0 == "github.com/opengent7/opengent/server/internal/modelgateway/meter") w = 2
    else if ($0 == "github.com/opengent7/opengent/server/internal/egress/policy") w = 2
    else if ($0 == "github.com/opengent7/opengent/server/internal/registry") w = 2
    printf "%d p %s\n", w, $0
  }
' "$tmpdir/fc_list.raw" "$tmpdir/svc_list.raw" "$tmpdir/pkg_list.raw" >"$tmpdir/items.raw"

if [ ! -s "$tmpdir/items.raw" ]; then
  if [ "$run_sdk" -eq 1 ]; then
    echo "race shard $index/$total: 0 packages + 0 service tests + 0 factoryctl tests + sdk/go (estimated 0s; all shards: 0)"
    if [ "${GO_SHARD_DRY_RUN:-0}" = "1" ]; then
      echo "SDK sdk/go"
      exit 0
    fi
    (cd ../sdk/go && "$GO_BIN" test -race ./...)
    exit $?
  fi
  echo "no race packages or tests discovered" >&2
  exit 1
fi

LC_ALL=C sort -k1,1nr -k2,2 -k3,3 "$tmpdir/items.raw" >"$tmpdir/items.sorted"

awk -v total="$total" -v target="$index" \
    -v pkg_out="$tmpdir/shard_pkgs.txt" \
    -v svc_out="$tmpdir/shard_svc.txt" \
    -v fc_out="$tmpdir/shard_fc.txt" '
  BEGIN {
    for (i = 0; i < total; i++) load[i] = 0
  }
  {
    w = int($1); kind = $2; name = $3
    best = 0
    for (i = 1; i < total; i++) {
      if (load[i] < load[best]) best = i
    }
    load[best] += w
    if (best == target) {
      if (kind == "f") print name > fc_out
      else if (kind == "s") print name > svc_out
      else print name > pkg_out
    }
  }
  END {
    summary = ""
    for (i = 0; i < total; i++) {
      summary = (i == 0 ? load[i] : summary " " load[i])
    }
    printf "%d %s\n", load[target], summary
  }
' "$tmpdir/items.sorted" >"$tmpdir/load_summary.txt"

pkgs=()
if [ -f "$tmpdir/shard_pkgs.txt" ]; then
  while IFS= read -r line; do [ -n "$line" ] && pkgs+=("$line"); done <"$tmpdir/shard_pkgs.txt"
fi
svc_tests=()
if [ -f "$tmpdir/shard_svc.txt" ]; then
  while IFS= read -r line; do [ -n "$line" ] && svc_tests+=("$line"); done <"$tmpdir/shard_svc.txt"
fi
fc_tests=()
if [ -f "$tmpdir/shard_fc.txt" ]; then
  while IFS= read -r line; do [ -n "$line" ] && fc_tests+=("$line"); done <"$tmpdir/shard_fc.txt"
fi

read -r shard_load all_loads <"$tmpdir/load_summary.txt"
echo "race shard $index/$total: ${#pkgs[@]} packages + ${#svc_tests[@]} service tests + ${#fc_tests[@]} factoryctl tests (estimated ${shard_load}s; all shards: $all_loads)"

if [ "${GO_SHARD_DRY_RUN:-0}" = "1" ]; then
  if [ "${#pkgs[@]}" -gt 0 ]; then for p in "${pkgs[@]}"; do echo "PKG $p"; done; fi
  if [ "${#svc_tests[@]}" -gt 0 ]; then for t in "${svc_tests[@]}"; do echo "SVC $t"; done; fi
  if [ "${#fc_tests[@]}" -gt 0 ]; then for t in "${fc_tests[@]}"; do echo "FC $t"; done; fi
  if [ "$run_sdk" -eq 1 ]; then echo "SDK sdk/go"; fi
  exit 0
fi

# 与 Makefile 的 TEST_RACE_TIMEOUT 默认值保持一致。
timeout_flag="${TEST_RACE_TIMEOUT:-25m}"

active_phases=0
[ "${#pkgs[@]}" -gt 0 ] && active_phases=$((active_phases + 1))
[ "${#svc_tests[@]}" -gt 0 ] && active_phases=$((active_phases + 1))
[ "${#fc_tests[@]}" -gt 0 ] && active_phases=$((active_phases + 1))
[ "$run_sdk" -eq 1 ] && active_phases=$((active_phases + 1))

if [ "$active_phases" -eq 0 ]; then
  exit 0
fi

pkg_parallel_args=()
if [ "$active_phases" -gt 1 ]; then
  if [ "$cpu_count" -ge 8 ]; then
    pkg_parallel_args=(-p 4)
  else
    pkg_parallel_args=(-p 2)
  fi
fi

phase_names=()
phase_pids=()
phase_logs=()

start_phase() {
  local name=$1
  shift
  local plog="$tmpdir/race_phase_${#phase_names[@]}.log"
  phase_names+=("$name")
  phase_logs+=("$plog")
  ("$@" >"$plog" 2>&1) &
  phase_pids+=("$!")
}

run_sdk_race() {
  (cd ../sdk/go && "$GO_BIN" test -race ./...)
}

if [ "${#pkgs[@]}" -gt 0 ]; then
  start_phase "pkgs" "$GO_BIN" test -race "${pkg_parallel_args[@]+"${pkg_parallel_args[@]}"}" -timeout "$timeout_flag" "${pkgs[@]}"
fi
if [ "${#svc_tests[@]}" -gt 0 ]; then
  svc_pattern="^($(IFS='|'; echo "${svc_tests[*]}"))\$"
  start_phase "service" "$GO_BIN" test -race -timeout "$timeout_flag" -run "$svc_pattern" ./internal/service
fi
if [ "${#fc_tests[@]}" -gt 0 ]; then
  fc_pattern="^($(IFS='|'; echo "${fc_tests[*]}"))\$"
  start_phase "factoryctl" "$GO_BIN" test -race -timeout "$timeout_flag" -run "$fc_pattern" ./internal/tools/factoryctl
fi
if [ "$run_sdk" -eq 1 ]; then
  start_phase "sdk/go" run_sdk_race
fi

status=0
for ((i = 0; i < ${#phase_pids[@]}; i++)); do
  phase_rc=0
  wait "${phase_pids[$i]}" || phase_rc=$?
  if [ "$phase_rc" -ne 0 ] && [ "$status" -eq 0 ]; then
    status=$phase_rc
  fi
  plog="${phase_logs[$i]}"
  pname="${phase_names[$i]}"
  if [ "$phase_rc" -eq 0 ]; then
    echo "::group::race phase: $pname (ok)"
    cat "$plog"
    echo "::endgroup::"
  else
    echo "race phase $pname FAILED (exit $phase_rc):" >&2
    cat "$plog"
  fi
done
exit "$status"
