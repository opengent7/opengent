#!/usr/bin/env bash
# CI：把 Go 测试（-tags=integration，包含全部单元测试）分到多台 runner：scripts/ci/go-test-shard.sh <分片数> <序号>
# 最慢的 server/test 包按测试函数轮流分配；其余包按估计耗时贪心分配（重的包先分到当前最轻的分片）。
# 每个分片结束时打印本分片最慢的测试，用来调整权重。macOS 上的 -p 1 限制（Makefile test-int）对 Linux 不适用。
set -euo pipefail
total=$1 index=$2
cd "$(dirname "$0")/../../server"
long=github.com/opengent7/opengent/server/test
# 估计耗时（秒，CI 实测）；未列出的包按 1 秒计。
declare -A weight=(
  [$long]=0
  [github.com/opengent7/opengent/server/internal/store]=130
  [github.com/opengent7/opengent/server/internal/tunnel]=42
  [github.com/opengent7/opengent/server/internal/provider/docker]=20
  [github.com/opengent7/opengent/server/internal/provider/providertest]=13
  [github.com/opengent7/opengent/server/internal/provider/providertest/egressprobe]=10
  [github.com/opengent7/opengent/server/internal/gateway]=9
  [github.com/opengent7/opengent/server/internal/http]=8
)
# server/test 的测试先按名字轮流分配；每个分片因此先承担 1/分片数 的 server/test 时间（CI 实测约 25 分钟 / 分片数）。
mapfile -t tests < <(go test -tags=integration -list '.*' ./test | grep -E '^Test' | sort)
declare -a load
for ((i = 0; i < total; i++)); do load[i]=$((1500 / total)); done
mine=()
mapfile -t pkgs < <(go list -tags=integration ./... | grep -vxF "$long" \
  | while read -r p; do echo "${weight[$p]:-1} $p"; done | sort -k1,1nr -k2)
for line in "${pkgs[@]}"; do
  w=${line%% *} p=${line#* } best=0
  for ((i = 1; i < total; i++)); do ((load[i] < load[best])) && best=$i; done
  load[best]=$((load[best] + w))
  ((best == index)) && mine+=("$p")
done
sel=()
for ((i = index; i < ${#tests[@]}; i += total)); do sel+=("${tests[i]}"); done
echo "shard $index/$total: ${#mine[@]} packages + ${#sel[@]} of ${#tests[@]} server/test tests (estimated ${load[index]}s)"

log=$(mktemp)
set +e
{
  status=0
  if [ ${#mine[@]} -gt 0 ]; then go test -tags=integration -timeout 20m -v "${mine[@]}" || status=$?; fi
  if [ ${#sel[@]} -gt 0 ]; then
    go test -tags=integration -timeout 30m -v -run "^($(IFS='|'; echo "${sel[*]}"))\$" ./test || status=$?
  fi
  if [ "$index" = 0 ]; then (cd ../sdk/go && go test ./...) || status=$?; fi
  exit $status
} 2>&1 | tee "$log" | sed -E '/^\s*(=== (RUN|PAUSE|CONT|NAME)|--- PASS)/d'
status=${PIPESTATUS[0]}
set -e
echo "slowest tests in this shard:"
grep -E '^\s*--- (PASS|FAIL): ' "$log" | sed -E 's/.*--- (PASS|FAIL): (\S+) \(([0-9.]+)s\)/\3 \1 \2/' | sort -rn 2>/dev/null | head -15 || true
exit "$status"
