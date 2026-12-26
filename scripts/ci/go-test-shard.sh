#!/usr/bin/env bash
# CI Go 集成测试分片：scripts/ci/go-test-shard.sh <分片数> <序号>
# 通过单次 go list + scripts/ci/list-go-tests.mjs 零编译枚举 server/test 与 server/internal/service
# 的测试/模糊/示例函数，与其余包按估计耗时做 LPT 分配。
# 兼容 macOS Bash 3.2 与 Linux Bash 5+，所有枚举与排序步骤显式检查退出码，杜绝静默漏跑。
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
DURATIONS_FILE="${GO_TEST_DURATIONS_FILE:-$REPO_ROOT/scripts/ci/go-test-durations.txt}"

cd "$REPO_ROOT/server"

long="github.com/opengent7/opengent/server/test"
svc="github.com/opengent7/opengent/server/internal/service"

tmpdir="$(mktemp -d)"
trap 'rm -rf "$tmpdir"' EXIT

# 1) 单次 go list 枚举 -tags=integration 下的全仓包与活跃测试文件，再由 list-go-tests.mjs 零编译提取
#    server/test 与 server/internal/service 的测试函数；任一步失败立即退出（不吞错）。
go_list_fmt='{{.ImportPath}}{{"\t"}}{{.Dir}}{{"\t"}}{{range $i, $f := .TestGoFiles}}{{if $i}},{{end}}{{$f}}{{end}}{{"\t"}}{{range $i, $f := .XTestGoFiles}}{{if $i}},{{end}}{{$f}}{{end}}'
"$GO_BIN" list -tags=integration -f "$go_list_fmt" ./... >"$tmpdir/pkg_meta.tsv"

if [ ! -s "$tmpdir/pkg_meta.tsv" ]; then
  echo "go list -tags=integration ./... returned empty package list" >&2
  exit 1
fi

cut -f1 "$tmpdir/pkg_meta.tsv" >"$tmpdir/pkg_list.raw"

# 零编译枚举单包测试函数；若遇到 list-go-tests.mjs 无法静态证明的签名（退出码 65）或结果为空，
# 自动回退到原生 `go test -tags=integration -list '.*'`，既保证健全性也确保畸形测试函数 fail-closed。
discover_pkg_tests() {
  local import_path=$1 rel_pkg=$2 out_file=$3 rc=0
  "$NODE_BIN" "$LIST_GO_TESTS" --pkg "$import_path" "$tmpdir/pkg_meta.tsv" >"$out_file" || rc=$?
  if [ "$rc" -eq 65 ]; then
    echo "fallback to go test -list for $rel_pkg (signature requires Go compiler verification)" >&2
    "$GO_BIN" test -tags=integration -list '.*' "$rel_pkg" >"$out_file"
  elif [ "$rc" -ne 0 ]; then
    return "$rc"
  elif [ ! -s "$out_file" ]; then
    "$GO_BIN" test -tags=integration -list '.*' "$rel_pkg" >"$out_file"
  fi
}

discover_pkg_tests "$long" "./test" "$tmpdir/test_list.raw"
discover_pkg_tests "$svc" "./internal/service" "$tmpdir/svc_list.raw"

# 2) 用 awk 为每项打权（包含 Test*、Fuzz* 与 Example*，避免遗漏模糊种子语料与可执行示例），
#    随后使用 sort + awk 做确定性 LPT 分片，全部通过临时文件显式传播退出码。
awk -v long_pkg="$long" -v svc_pkg="$svc" '
  FILENAME == ARGV[1] {
    sub(/#.*/, "")
    if (NF >= 2) dur[$2] = int($1)
    next
  }
  FILENAME == ARGV[2] {
    if ($0 ~ /^(Test|Fuzz|Example)/) {
      has_t = 1
      w = ($0 in dur) ? dur[$0] : 1
      printf "%d t %s\n", w, $0
    }
    next
  }
  FILENAME == ARGV[3] {
    if ($0 ~ /^(Test|Fuzz|Example)/) {
      has_s = 1
      if ($0 in dur) {
        w = dur[$0]
      } else if ($0 ~ /[Ii]ntegration/) {
        w = 10
      } else {
        w = 1
      }
      printf "%d s %s\n", w, $0
    }
    next
  }
  FILENAME == ARGV[4] {
    if ($0 == "" || (has_t && $0 == long_pkg) || (has_s && $0 == svc_pkg)) next
    w = 1
    if ($0 == "github.com/opengent7/opengent/server/internal/store") w = 231
    else if ($0 == "github.com/opengent7/opengent/server/internal/lifecycle") w = 74
    else if ($0 == "github.com/opengent7/opengent/server/internal/provider/docker") w = 35
    else if ($0 == "github.com/opengent7/opengent/server/internal/version") w = 33
    else if ($0 == "github.com/opengent7/opengent/server/internal/tools/factoryctl") w = 25
    else if ($0 == "github.com/opengent7/opengent/server/internal/provider/sandbox/vercel") w = 18
    else if ($0 == "github.com/opengent7/opengent/server/internal/http/handler") w = 15
    else if ($0 == "github.com/opengent7/opengent/server/internal/pubsub") w = 15
    else if ($0 == "github.com/opengent7/opengent/server/internal/modelgateway/replay") w = 13
    else if ($0 == "github.com/opengent7/opengent/server/internal/operator") w = 11
    else if ($0 == "github.com/opengent7/opengent/server/internal/eval") w = 10
    else if ($0 == "github.com/opengent7/opengent/server/internal/gateway") w = 10
    else if ($0 == "github.com/opengent7/opengent/server/internal/oginit") w = 9
    else if ($0 == "github.com/opengent7/opengent/server/internal/nodeagent") w = 9
    else if ($0 == "github.com/opengent7/opengent/server/internal/provider/k8s") w = 9
    else if ($0 == "github.com/opengent7/opengent/server/internal/objectstore") w = 8
    else if ($0 == "github.com/opengent7/opengent/server/internal/cache") w = 7
    else if ($0 == "github.com/opengent7/opengent/server/internal/domain") w = 6
    else if ($0 == "github.com/opengent7/opengent/server/internal/provider/providertest") w = 5
    else if ($0 == "github.com/opengent7/opengent/server/internal/ratelimit") w = 5
    printf "%d p %s\n", w, $0
  }
' "$DURATIONS_FILE" "$tmpdir/test_list.raw" "$tmpdir/svc_list.raw" "$tmpdir/pkg_list.raw" >"$tmpdir/items.raw"

if [ ! -s "$tmpdir/items.raw" ]; then
  echo "no integration packages or tests discovered" >&2
  exit 1
fi

LC_ALL=C sort -k1,1nr -k2,2 -k3,3 "$tmpdir/items.raw" >"$tmpdir/items.sorted"

awk -v total="$total" -v target="$index" \
    -v pkg_out="$tmpdir/shard_pkgs.txt" \
    -v svc_out="$tmpdir/shard_svc.txt" \
    -v tst_out="$tmpdir/shard_tests.txt" '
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
      if (kind == "t") print name > tst_out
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
tests=()
if [ -f "$tmpdir/shard_tests.txt" ]; then
  while IFS= read -r line; do [ -n "$line" ] && tests+=("$line"); done <"$tmpdir/shard_tests.txt"
fi

read -r shard_load all_loads <"$tmpdir/load_summary.txt"
echo "shard $index/$total: ${#pkgs[@]} packages + ${#svc_tests[@]} service tests + ${#tests[@]} server/test tests (estimated ${shard_load}s; all shards: $all_loads)"

if [ "${GO_SHARD_DRY_RUN:-0}" = "1" ]; then
  if [ "${#pkgs[@]}" -gt 0 ]; then for p in "${pkgs[@]}"; do echo "PKG $p"; done; fi
  if [ "${#svc_tests[@]}" -gt 0 ]; then for t in "${svc_tests[@]}"; do echo "SVC $t"; done; fi
  if [ "${#tests[@]}" -gt 0 ]; then for t in "${tests[@]}"; do echo "TST $t"; done; fi
  if [ "$index" = "0" ]; then echo "SDK sdk/go"; fi
  exit 0
fi

log="$tmpdir/go-test.log"
set +e
{
  status=0
  if [ "${#pkgs[@]}" -gt 0 ]; then
    "$GO_BIN" test -tags=integration -timeout 20m -v "${pkgs[@]}" || status=$?
  fi
  if [ "${#svc_tests[@]}" -gt 0 ]; then
    "$GO_BIN" test -tags=integration -timeout 20m -v -run "^($(IFS='|'; echo "${svc_tests[*]}"))\$" ./internal/service || status=$?
  fi
  if [ "${#tests[@]}" -gt 0 ]; then
    "$GO_BIN" test -tags=integration -timeout 30m -v -run "^($(IFS='|'; echo "${tests[*]}"))\$" ./test || status=$?
  fi
  if [ "$index" = "0" ]; then
    (cd ../sdk/go && "$GO_BIN" test ./...) || status=$?
  fi
  exit "$status"
} 2>&1 | tee "$log" | sed -E '/^\s*(=== (RUN|PAUSE|CONT|NAME)|--- PASS)/d'
status=${PIPESTATUS[0]}
set -e
echo "::group::test durations (seconds)"
grep -E '^--- (PASS|FAIL): ' "$log" | sed -E 's/^--- (PASS|FAIL): (\S+) \(([0-9.]+)s\)/\3 \2/' | sort -rn 2>/dev/null || true
echo "::endgroup::"
exit "$status"
