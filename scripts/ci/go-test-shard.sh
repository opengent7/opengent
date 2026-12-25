#!/usr/bin/env bash
# CI Go 集成测试分片：scripts/ci/go-test-shard.sh <分片数> <序号>
# 将 server/test 与 server/internal/service 拆至测试函数，并与其余包按 CI 实测耗时做 LPT 均衡分配（Linux 无需 macOS 的 -p 1 限制）。
set -euo pipefail
total=$1 index=$2
cd "$(dirname "$0")/../../server"
long_test=github.com/opengent7/opengent/server/test
long_service=github.com/opengent7/opengent/server/internal/service
declare -A weight=(
  [github.com/opengent7/opengent/server/internal/store]=123
  [github.com/opengent7/opengent/server/internal/lifecycle]=81
  [github.com/opengent7/opengent/server/internal/tools/factoryctl]=37
  [github.com/opengent7/opengent/server/internal/provider/docker]=35
  [github.com/opengent7/opengent/server/internal/version]=23
  [github.com/opengent7/opengent/server/internal/http/handler]=19
  [github.com/opengent7/opengent/server/internal/pubsub]=15
  [github.com/opengent7/opengent/server/internal/provider/sandbox/vercel]=12
  [github.com/opengent7/opengent/server/internal/gateway]=11
  [github.com/opengent7/opengent/server/internal/oginit]=10
  [github.com/opengent7/opengent/server/internal/nodeagent]=10
  [github.com/opengent7/opengent/server/internal/provider/k8s]=9
  [github.com/opengent7/opengent/server/internal/modelgateway/replay]=8
  [github.com/opengent7/opengent/server/internal/eval]=5
  [github.com/opengent7/opengent/server/internal/domain]=5
  [github.com/opengent7/opengent/server/internal/provider/sandbox/e2bwire]=5
  [github.com/opengent7/opengent/server/internal/operator]=5
  [github.com/opengent7/opengent/server/internal/modelgateway/wire]=5
  [github.com/opengent7/opengent/server/internal/cache]=5
  [github.com/opengent7/opengent/server/internal/objectstore]=4
  [github.com/opengent7/opengent/server/internal/ratelimit]=4
  [github.com/opengent7/opengent/server/internal/provider/sandbox/opensandbox]=3
  [github.com/opengent7/opengent/server/internal/provider/providertest]=3
  [github.com/opengent7/opengent/server/internal/tunnel]=3
  [github.com/opengent7/opengent/server/internal/http]=3
)
declare -A duration=()
while read -r secs name; do
  [ -n "$name" ] || continue
  duration[$name]=$secs
done < <(grep -vE '^\s*(#|$)' ../scripts/ci/go-test-durations.txt)

# 分别枚举并校验三个来源，避免命令替换内前序 pipeline 失败被后续成功命令静默覆盖。
raw_test_list=$(go test -tags=integration -list '.*' ./test)
test_names=$(grep -E '^Test' <<<"$raw_test_list")
[ -n "$test_names" ] || { echo "ERROR: failed to enumerate tests in ./test" >&2; exit 1; }

raw_svc_list=$(go test -tags=integration -list '.*' ./internal/service)
svc_names=$(grep -E '^Test' <<<"$raw_svc_list")
[ -n "$svc_names" ] || { echo "ERROR: failed to enumerate tests in ./internal/service" >&2; exit 1; }

raw_pkg_list=$(go list -tags=integration ./...)
other_pkgs=$(grep -vxF "$long_test" <<<"$raw_pkg_list" | grep -vxF "$long_service")
[ -n "$other_pkgs" ] || { echo "ERROR: failed to enumerate server packages" >&2; exit 1; }

# 条目：“耗时 类型 名称”，类型 t 为 server/test 的测试，s 为 server/internal/service 的测试，p 为其余包。
items=$(
  while read -r t; do [ -n "$t" ] && echo "${duration[$t]:-1} t $t"; done <<<"$test_names"
  while read -r t; do [ -n "$t" ] && echo "${duration[$t]:-1} s $t"; done <<<"$svc_names"
  while read -r p; do [ -n "$p" ] && echo "${weight[$p]:-1} p $p"; done <<<"$other_pkgs"
)
sorted_items=$(sort -k1,1nr -k2,2 -k3 <<<"$items")
[ -n "$sorted_items" ] || { echo "ERROR: empty sorted shard item list" >&2; exit 1; }

declare -a load
for ((i = 0; i < total; i++)); do load[i]=0; done
pkgs=() svc_tests=() tests=()
while read -r w kind name; do
  [ -n "$name" ] || continue
  best=0
  for ((i = 1; i < total; i++)); do ((load[i] < load[best])) && best=$i; done
  load[best]=$((load[best] + w))
  if ((best == index)); then
    case "$kind" in
      t) tests+=("$name") ;;
      s) svc_tests+=("$name") ;;
      *) pkgs+=("$name") ;;
    esac
  fi
done <<<"$sorted_items"
echo "shard $index/$total: ${#pkgs[@]} packages + ${#svc_tests[@]} internal/service tests + ${#tests[@]} server/test tests (estimated ${load[index]}s; all shards: ${load[*]})"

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
