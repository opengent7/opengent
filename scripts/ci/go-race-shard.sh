#!/usr/bin/env bash
# CI Go 竞态检测单元测试分片：scripts/ci/go-race-shard.sh <分片数> <序号>
# 使用单次 go list -race + scripts/ci/list-go-tests.mjs 零编译枚举竞态构建标签下的全部包与重型包
# server/internal/tools/factoryctl 的测试/模糊/示例函数，按实测耗时做确定性 LPT 分配；分片 0 附带 sdk/go。
# 兼容 macOS Bash 3.2 与 Linux Bash 5+，所有枚举与排序步骤显式检查退出码。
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

cd "$REPO_ROOT/server"

fc_pkg="github.com/opengent7/opengent/server/internal/tools/factoryctl"

tmpdir="$(mktemp -d)"
trap 'rm -rf "$tmpdir"' EXIT

go_list_fmt='{{.ImportPath}}{{"\t"}}{{.Dir}}{{"\t"}}{{range $i, $f := .TestGoFiles}}{{if $i}},{{end}}{{$f}}{{end}}{{"\t"}}{{range $i, $f := .XTestGoFiles}}{{if $i}},{{end}}{{$f}}{{end}}'
"$GO_BIN" list -race -f "$go_list_fmt" ./... >"$tmpdir/pkg_meta.tsv"
if [ ! -s "$tmpdir/pkg_meta.tsv" ]; then
  echo "go list -race ./... returned empty package list" >&2
  exit 1
fi

cut -f1 "$tmpdir/pkg_meta.tsv" >"$tmpdir/pkg_list.raw"

has_fc=0
if grep -qxF "$fc_pkg" "$tmpdir/pkg_list.raw"; then
  has_fc=1
  rc=0
  "$NODE_BIN" "$LIST_GO_TESTS" --pkg "$fc_pkg" "$tmpdir/pkg_meta.tsv" >"$tmpdir/fc_list.raw" || rc=$?
  if [ "$rc" -eq 65 ]; then
    echo "fallback to go test -race -list for ./internal/tools/factoryctl (signature requires Go compiler verification)" >&2
    "$GO_BIN" test -race -list '.*' ./internal/tools/factoryctl >"$tmpdir/fc_list.raw"
  elif [ "$rc" -ne 0 ]; then
    exit "$rc"
  elif [ ! -s "$tmpdir/fc_list.raw" ]; then
    "$GO_BIN" test -race -list '.*' ./internal/tools/factoryctl >"$tmpdir/fc_list.raw"
  fi
else
  : >"$tmpdir/fc_list.raw"
fi

awk -v fc_pkg="$fc_pkg" -v has_fc="$has_fc" '
  FILENAME == ARGV[1] {
    if (has_fc == 1 && $0 ~ /^(Test|Fuzz|Example)/) {
      has_fc_funcs = 1
      w = 18
      if ($0 ~ /^TestRound(1[7-9]|2[0-9])/) w = 30
      else if ($0 ~ /^TestRound/) w = 15
      else if ($0 == "TestLedgerGateModeEmptyCycleProjectIsolationAndZeroApplicableNA") w = 30
      printf "%d f %s\n", w, $0
    }
    next
  }
  FILENAME == ARGV[2] {
    if ($0 == "" || (has_fc_funcs == 1 && $0 == fc_pkg)) next
    w = 2
    if ($0 == "github.com/opengent7/opengent/server/internal/operator") w = 57
    else if ($0 == "github.com/opengent7/opengent/server/internal/nodeagent") w = 50
    else if ($0 == "github.com/opengent7/opengent/server/internal/modelgateway/wire") w = 39
    else if ($0 == "github.com/opengent7/opengent/server/internal/version") w = 26
    else if ($0 == "github.com/opengent7/opengent/server/internal/provider/k8s") w = 25
    else if ($0 == "github.com/opengent7/opengent/server/internal/oginit") w = 25
    else if ($0 == "github.com/opengent7/opengent/server/internal/provider/sandbox/vercel") w = 24
    else if ($0 == "github.com/opengent7/opengent/server/internal/gateway") w = 22
    else if ($0 == "github.com/opengent7/opengent/server/internal/http") w = 20
    else if ($0 == "github.com/opengent7/opengent/server/internal/modelgateway/native") w = 19
    else if ($0 == "github.com/opengent7/opengent/server/cmd/ogctl") w = 17
    else if ($0 == "github.com/opengent7/opengent/server/internal/modelgateway/translate") w = 16
    else if ($0 == "github.com/opengent7/opengent/server/internal/domain") w = 12
    else if ($0 == "github.com/opengent7/opengent/server/internal/provider/systemd") w = 12
    else if ($0 == "github.com/opengent7/opengent/server/internal/provider/sandbox/e2bwire") w = 10
    else if ($0 == "github.com/opengent7/opengent/server/internal/service") w = 10
    else if ($0 == "github.com/opengent7/opengent/server/internal/tunnel") w = 8
    else if ($0 == "github.com/opengent7/opengent/server/internal/snapshot") w = 8
    else if ($0 == "github.com/opengent7/opengent/server/internal/http/handler") w = 8
    printf "%d p %s\n", w, $0
  }
' "$tmpdir/fc_list.raw" "$tmpdir/pkg_list.raw" >"$tmpdir/items.raw"

if [ ! -s "$tmpdir/items.raw" ]; then
  echo "no race packages or tests discovered" >&2
  exit 1
fi

LC_ALL=C sort -k1,1nr -k2,2 -k3,3 "$tmpdir/items.raw" >"$tmpdir/items.sorted"

awk -v total="$total" -v target="$index" \
    -v pkg_out="$tmpdir/shard_pkgs.txt" \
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
fc_tests=()
if [ -f "$tmpdir/shard_fc.txt" ]; then
  while IFS= read -r line; do [ -n "$line" ] && fc_tests+=("$line"); done <"$tmpdir/shard_fc.txt"
fi

read -r shard_load all_loads <"$tmpdir/load_summary.txt"
echo "race shard $index/$total: ${#pkgs[@]} packages + ${#fc_tests[@]} factoryctl tests (estimated ${shard_load}s; all shards: $all_loads)"

if [ "${GO_SHARD_DRY_RUN:-0}" = "1" ]; then
  if [ "${#pkgs[@]}" -gt 0 ]; then for p in "${pkgs[@]}"; do echo "PKG $p"; done; fi
  if [ "${#fc_tests[@]}" -gt 0 ]; then for t in "${fc_tests[@]}"; do echo "FC $t"; done; fi
  if [ "$index" = "0" ]; then echo "SDK sdk/go"; fi
  exit 0
fi

# 与 Makefile 的 TEST_RACE_TIMEOUT 默认值保持一致。
timeout_flag="${TEST_RACE_TIMEOUT:-25m}"
status=0
if [ "${#pkgs[@]}" -gt 0 ]; then
  "$GO_BIN" test -race -timeout "$timeout_flag" "${pkgs[@]}" || status=$?
fi
if [ "${#fc_tests[@]}" -gt 0 ]; then
  "$GO_BIN" test -race -timeout "$timeout_flag" -run "^($(IFS='|'; echo "${fc_tests[*]}"))\$" ./internal/tools/factoryctl || status=$?
fi
if [ "$index" = "0" ]; then
  (cd ../sdk/go && "$GO_BIN" test -race ./...) || status=$?
fi
exit "$status"
