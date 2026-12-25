#!/usr/bin/env bash
# CI Go 竞态检测单元测试分片：scripts/ci/go-race-shard.sh <分片数> <序号>
# 按 CI 实测 -race 耗时将 server 单元测试包做 LPT 均衡分配；分片 0 附带 sdk/go。
set -euo pipefail
total=$1 index=$2
cd "$(dirname "$0")/../../server"

declare -A weight=(
  [github.com/opengent7/opengent/server/internal/operator]=57
  [github.com/opengent7/opengent/server/internal/nodeagent]=50
  [github.com/opengent7/opengent/server/internal/modelgateway/wire]=39
  [github.com/opengent7/opengent/server/internal/version]=26
  [github.com/opengent7/opengent/server/internal/provider/k8s]=25
  [github.com/opengent7/opengent/server/internal/oginit]=25
  [github.com/opengent7/opengent/server/internal/provider/sandbox/vercel]=24
  [github.com/opengent7/opengent/server/internal/gateway]=22
  [github.com/opengent7/opengent/server/internal/http]=20
  [github.com/opengent7/opengent/server/internal/modelgateway/native]=19
  [github.com/opengent7/opengent/server/cmd/ogctl]=17
  [github.com/opengent7/opengent/server/internal/modelgateway/translate]=16
  [github.com/opengent7/opengent/server/internal/tools/factoryctl]=65
  [github.com/opengent7/opengent/server/internal/domain]=12
  [github.com/opengent7/opengent/server/internal/provider/systemd]=12
  [github.com/opengent7/opengent/server/internal/provider/sandbox/e2bwire]=10
  [github.com/opengent7/opengent/server/internal/service]=10
  [github.com/opengent7/opengent/server/internal/tunnel]=8
  [github.com/opengent7/opengent/server/internal/snapshot]=8
  [github.com/opengent7/opengent/server/internal/http/handler]=8
)

items=$(
  go list ./... | while read -r p; do echo "${weight[$p]:-2} $p"; done
)
declare -a load
for ((i = 0; i < total; i++)); do load[i]=0; done
pkgs=()
while read -r w name; do
  best=0
  for ((i = 1; i < total; i++)); do ((load[i] < load[best])) && best=$i; done
  load[best]=$((load[best] + w))
  if ((best == index)); then
    pkgs+=("$name")
  fi
done < <(sort -k1,1nr -k2 <<<"$items")

echo "race shard $index/$total: ${#pkgs[@]} packages (estimated ${load[index]}s; all shards: ${load[*]})"
timeout_flag="${TEST_RACE_TIMEOUT:-15m}"
status=0
if [ ${#pkgs[@]} -gt 0 ]; then
  go test -race -timeout "$timeout_flag" "${pkgs[@]}" || status=$?
fi
if [ "$index" = 0 ]; then
  (cd ../sdk/go && go test -race ./...) || status=$?
fi
exit "$status"
