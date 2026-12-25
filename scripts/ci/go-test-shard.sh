#!/usr/bin/env bash
# CI Go 集成测试分片：scripts/ci/go-test-shard.sh <分片数> <序号>
# 将 server/test 与 server/internal/service 拆至测试函数，与其余包按估计耗时做 LPT 分配（Linux 无需 macOS 的 -p 1 限制）。
set -euo pipefail
total=$1 index=$2
cd "$(dirname "$0")/../../server"
long=github.com/opengent7/opengent/server/test
svc=github.com/opengent7/opengent/server/internal/service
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

# 条目：“耗时 类型 名称”，类型 t 为 server/test 的测试，s 为 server/internal/service 的测试，p 为其余包。
items=$(
  go test -tags=integration -list '.*' ./test | grep -E '^Test' | while read -r t; do echo "${duration[$t]:-1} t $t"; done
  go test -tags=integration -list '.*' ./internal/service | grep -E '^Test' | while read -r t; do
    w=${duration[$t]:-}
    if [ -z "$w" ]; then
      if [[ "$t" == *Integration* || "$t" == *integration* ]]; then w=10; else w=1; fi
    fi
    echo "$w s $t"
  done
  go list -tags=integration ./... | grep -vxF "$long" | grep -vxF "$svc" | while read -r p; do echo "${weight[$p]:-1} p $p"; done
)
declare -a load
for ((i = 0; i < total; i++)); do load[i]=0; done
pkgs=() tests=() svc_tests=()
while read -r w kind name; do
  best=0
  for ((i = 1; i < total; i++)); do ((load[i] < load[best])) && best=$i; done
  load[best]=$((load[best] + w))
  if ((best == index)); then
    if [ "$kind" = t ]; then
      tests+=("$name")
    elif [ "$kind" = s ]; then
      svc_tests+=("$name")
    else
      pkgs+=("$name")
    fi
  fi
done < <(sort -k1,1nr -k3 <<<"$items")
echo "shard $index/$total: ${#pkgs[@]} packages + ${#svc_tests[@]} service tests + ${#tests[@]} server/test tests (estimated ${load[index]}s; all shards: ${load[*]})"

log=$(mktemp)
set +e
{
  status=0
  if [ ${#pkgs[@]} -gt 0 ]; then go test -tags=integration -timeout 20m -v "${pkgs[@]}" || status=$?; fi
  if [ ${#svc_tests[@]} -gt 0 ]; then
    go test -tags=integration -timeout 20m -v -run "^($(IFS='|'; echo "${svc_tests[*]}"))\$" ./internal/service || status=$?
  fi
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
