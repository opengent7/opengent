#!/usr/bin/env bash
# CI Go 竞态单元测试分片：scripts/ci/go-race-shard.sh <分片数> <序号>
# 按 CI 实测 -race 包耗时做 LPT 均衡分配；当 factory-check 同轮已执行 make test-factory-race 时可通过 SKIP_FACTORYCTL=1 去重。
set -euo pipefail
total=$1 index=$2
cd "$(dirname "$0")/../../server"

declare -A weight=(
  [github.com/opengent7/opengent/server/internal/tools/factoryctl]=1400
  [github.com/opengent7/opengent/server/internal/http/handler]=227
  [github.com/opengent7/opengent/server/internal/domain]=205
  [github.com/opengent7/opengent/server/internal/http]=127
  [github.com/opengent7/opengent/server/internal/operator]=69
  [github.com/opengent7/opengent/server/internal/nodeagent]=58
  [github.com/opengent7/opengent/server/internal/modelgateway/wire]=43
  [github.com/opengent7/opengent/server/internal/version]=30
  [github.com/opengent7/opengent/server/internal/provider/sandbox/vercel]=27
  [github.com/opengent7/opengent/server/internal/oginit]=25
  [github.com/opengent7/opengent/server/internal/provider/k8s]=23
  [github.com/opengent7/opengent/server/internal/modelgateway/native]=22
  [github.com/opengent7/opengent/server/internal/gateway]=20
  [github.com/opengent7/opengent/server/internal/modelgateway/translate]=20
  [github.com/opengent7/opengent/server/cmd/ogctl]=19
  [github.com/opengent7/opengent/server/internal/modelgateway/meter]=10
  [github.com/opengent7/opengent/server/internal/modelgateway/pii]=9
  [github.com/opengent7/opengent/server/internal/service]=9
  [github.com/opengent7/opengent/server/internal/modelgateway/modelmeta]=8
  [github.com/opengent7/opengent/server/internal/tunnel]=8
)

skip_factoryctl=${SKIP_FACTORYCTL:-0}
raw_pkg_list=$(go list ./...)
[ -n "$raw_pkg_list" ] || { echo "ERROR: failed to enumerate server packages" >&2; exit 1; }

items=$(
  while read -r p; do
    [ -n "$p" ] || continue
    if [ "$skip_factoryctl" = "1" ] && [ "$p" = "github.com/opengent7/opengent/server/internal/tools/factoryctl" ]; then
      continue
    fi
    echo "${weight[$p]:-2} $p"
  done <<<"$raw_pkg_list"
)
sorted_items=$(sort -k1,1nr -k2 <<<"$items")
[ -n "$sorted_items" ] || { echo "ERROR: empty sorted race package list" >&2; exit 1; }

declare -a load
for ((i = 0; i < total; i++)); do load[i]=0; done
pkgs=()
while read -r w pkg; do
  [ -n "$pkg" ] || continue
  best=0
  for ((i = 1; i < total; i++)); do ((load[i] < load[best])) && best=$i; done
  load[best]=$((load[best] + w))
  if ((best == index)); then
    pkgs+=("$pkg")
  fi
done <<<"$sorted_items"

echo "go-race shard $index/$total: ${#pkgs[@]} packages (skip_factoryctl=$skip_factoryctl; estimated ${load[index]}s; all shards: ${load[*]})"

timeout=${TEST_RACE_TIMEOUT:-25m}
status=0
if [ ${#pkgs[@]} -gt 0 ]; then
  go test -race -timeout "$timeout" "${pkgs[@]}" || status=$?
fi
if [ "$index" = 0 ]; then
  (cd ../sdk/go && go test -race ./...) || status=$?
fi
exit "$status"
