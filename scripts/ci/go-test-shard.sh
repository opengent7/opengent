#!/usr/bin/env bash
# CI：把 Go 测试（-tags=integration，包含全部单元测试）分到多台 runner：scripts/ci/go-test-shard.sh <分片数> <序号>
# 最慢的 server/test 包拆到测试函数，与其余各包一起按估计耗时从大到小分给当前最轻的分片（最长处理时间优先）。
# 耗时取自 scripts/ci/go-test-durations.txt（server/test 的测试）与下方的包权重；未知的测试与包按 1 秒计。
# 结束时打印本分片全部测试的耗时，用来刷新耗时文件。macOS 上的 -p 1 限制（Makefile test-int）对 Linux 不适用。
set -euo pipefail
total=$1 index=$2
cd "$(dirname "$0")/../../server"
long=github.com/opengent7/opengent/server/test
declare -A weight=(
  [github.com/opengent7/opengent/server/internal/store]=110
  [github.com/opengent7/opengent/server/internal/provider/docker]=20
  [github.com/opengent7/opengent/server/internal/tunnel]=15
  [github.com/opengent7/opengent/server/internal/lifecycle]=13
  [github.com/opengent7/opengent/server/internal/provider/providertest]=11
  [github.com/opengent7/opengent/server/internal/provider/providertest/egressprobe]=10
  [github.com/opengent7/opengent/server/internal/http]=10
  [github.com/opengent7/opengent/server/internal/gateway]=9
  [github.com/opengent7/opengent/server/internal/objectstore]=6
  [github.com/opengent7/opengent/server/internal/cache]=6
  [github.com/opengent7/opengent/server/internal/provider/k8s]=5
  [github.com/opengent7/opengent/server/internal/nodeagent]=5
)
declare -A duration=()
while read -r secs name; do duration[$name]=$secs; done < <(grep -vE '^\s*(#|$)' ../scripts/ci/go-test-durations.txt)

# 条目：“耗时 类型 名称”，类型 t 为 server/test 的测试，p 为包。
items=$(
  go test -tags=integration -list '.*' ./test | grep -E '^Test' | while read -r t; do echo "${duration[$t]:-1} t $t"; done
  go list -tags=integration ./... | grep -vxF "$long" | while read -r p; do echo "${weight[$p]:-1} p $p"; done
)
declare -a load
for ((i = 0; i < total; i++)); do load[i]=0; done
pkgs=() tests=()
while read -r w kind name; do
  best=0
  for ((i = 1; i < total; i++)); do ((load[i] < load[best])) && best=$i; done
  load[best]=$((load[best] + w))
  if ((best == index)); then
    if [ "$kind" = t ]; then tests+=("$name"); else pkgs+=("$name"); fi
  fi
done < <(sort -k1,1nr -k3 <<<"$items")
echo "shard $index/$total: ${#pkgs[@]} packages + ${#tests[@]} server/test tests (estimated ${load[index]}s; all shards: ${load[*]})"

log=$(mktemp)
set +e
{
  status=0
  if [ ${#pkgs[@]} -gt 0 ]; then go test -tags=integration -timeout 20m -v "${pkgs[@]}" || status=$?; fi
  if [ ${#tests[@]} -gt 0 ]; then
    go test -tags=integration -timeout 30m -v -run "^($(IFS='|'; echo "${tests[*]}"))\$" ./test || status=$?
  fi
  if [ "$index" = 0 ]; then (cd ../sdk/go && go test ./...) || status=$?; fi
  exit $status
} 2>&1 | tee "$log" | sed -E '/^\s*(=== (RUN|PAUSE|CONT|NAME)|--- PASS)/d'
status=${PIPESTATUS[0]}
set -e
echo "::group::test durations (seconds)"
grep -E '^--- (PASS|FAIL): ' "$log" | sed -E 's/^--- (PASS|FAIL): (\S+) \(([0-9.]+)s\)/\3 \2/' | sort -rn 2>/dev/null || true
echo "::endgroup::"
exit "$status"
