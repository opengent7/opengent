#!/usr/bin/env bash
# CI Go 集成测试分片：scripts/ci/go-test-shard.sh <分片数> <序号>
# 通过单次 go list + scripts/ci/list-go-tests.mjs 零编译枚举 server/test、server/internal/service、
# server/internal/lifecycle 与 server/internal/store 的测试/模糊/示例函数，与其余包按实测耗时做确定性 LPT 分配。
# 当设置了 OPENGENT_TEST_DATABASE_URL（如 CI 共享 tmpfs postgres service）时，为每个并发阶段预先创建
# 独立数据库并并行运行各阶段（并将单核串行的 server/test 预编译一次后按子批并行执行），既避免跨阶段
# 表/迁移冲突又充分利用多核；同时兼容 macOS Bash 3.2 与 Linux Bash 5+。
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
default_sub_batches=3
if [ "$cpu_count" -ge 8 ]; then
  default_sub_batches=8
fi
test_sub_batches="${GO_TEST_SUB_BATCHES:-$default_sub_batches}"
if ! [[ "$test_sub_batches" =~ ^[1-9][0-9]*$ ]]; then
  echo "invalid GO_TEST_SUB_BATCHES: $test_sub_batches" >&2
  exit 2
fi
test_scope="${GO_TEST_SCOPE:-full}"
if [ "$test_scope" != "full" ] && [ "$test_scope" != "pr-fast" ]; then
  echo "invalid GO_TEST_SCOPE: $test_scope (must be full or pr-fast)" >&2
  exit 2
fi

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
GO_BIN="${GO_BIN:-go}"
NODE_BIN="${NODE_BIN:-node}"
LIST_GO_TESTS="$SCRIPT_DIR/list-go-tests.mjs"
AFFECTED_PKGS_SCRIPT="$SCRIPT_DIR/go-affected-pkgs.mjs"
DURATIONS_FILE="${GO_TEST_DURATIONS_FILE:-$REPO_ROOT/scripts/ci/go-test-durations.txt}"

cd "$REPO_ROOT/server"

long="github.com/opengent7/opengent/server/test"
svc="github.com/opengent7/opengent/server/internal/service"
lc="github.com/opengent7/opengent/server/internal/lifecycle"
st="github.com/opengent7/opengent/server/internal/store"
fc="github.com/opengent7/opengent/server/internal/tools/factoryctl"

tmpdir="$(mktemp -d)"
base_db_url=""
created_dbs=()

run_pg_admin_sql() {
  local base_url=$1
  shift
  [ "$#" -gt 0 ] || return 0
  if command -v psql >/dev/null 2>&1; then
    psql -X "$base_url" -v ON_ERROR_STOP=1 "$@" >/dev/null
  elif command -v docker >/dev/null 2>&1; then
    docker run --rm --network host "${OPENGENT_TEST_PG_IMAGE:-postgres:18-alpine}" \
      psql -X "$base_url" -v ON_ERROR_STOP=1 "$@" >/dev/null
  else
    echo "go-test-shard.sh: psql or docker is required to manage isolated phase databases when OPENGENT_TEST_DATABASE_URL is set" >&2
    return 1
  fi
}

run_pg_admin_sql_capture() {
  local base_url=$1
  shift
  [ "$#" -gt 0 ] || return 0
  if command -v psql >/dev/null 2>&1; then
    psql -X "$base_url" -v ON_ERROR_STOP=1 -qAt "$@"
  elif command -v docker >/dev/null 2>&1; then
    docker run --rm --network host "${OPENGENT_TEST_PG_IMAGE:-postgres:18-alpine}" \
      psql -X "$base_url" -v ON_ERROR_STOP=1 -qAt "$@"
  else
    echo "go-test-shard.sh: psql or docker is required to manage isolated phase databases when OPENGENT_TEST_DATABASE_URL is set" >&2
    return 1
  fi
}

drop_phase_dbs() {
  local base_url=$1
  shift
  [ "$#" -gt 0 ] || return 0
  if [ -n "${PG_DROP_DB_CMD:-}" ]; then
    "$PG_DROP_DB_CMD" "$base_url" "$@"
    return 0
  fi
  if [ -n "${PG_CREATE_DB_CMD:-}" ]; then
    return 0
  fi
  local sql_args=() db
  for db in "$@"; do
    sql_args+=(-c "DROP DATABASE IF EXISTS \"$db\" WITH (FORCE)")
  done
  run_pg_admin_sql "$base_url" "${sql_args[@]}"
}

cleanup_shard() {
  local exit_rc=$?
  if [ -n "${base_db_url:-}" ] && [ "${#created_dbs[@]}" -gt 0 ]; then
    drop_phase_dbs "$base_db_url" "${created_dbs[@]}" || true
  fi
  rm -rf "$tmpdir"
  return "$exit_rc"
}
trap cleanup_shard EXIT

# 1) 单次 go list 枚举 -tags=integration 下的全仓包、活跃测试文件与依赖图，再由 list-go-tests.mjs 零编译提取
#    重型包的测试函数；任一步失败立即退出（不吞错）。
go_list_fmt='{{.ImportPath}}{{"\t"}}{{.Dir}}{{"\t"}}{{range $i, $f := .TestGoFiles}}{{if $i}},{{end}}{{$f}}{{end}}{{"\t"}}{{range $i, $f := .XTestGoFiles}}{{if $i}},{{end}}{{$f}}{{end}}{{"\t"}}{{range $i, $f := .Imports}}{{if $i}},{{end}}{{$f}}{{end}}{{"\t"}}{{range $i, $f := .TestImports}}{{if $i}},{{end}}{{$f}}{{end}}{{"\t"}}{{range $i, $f := .XTestImports}}{{if $i}},{{end}}{{$f}}{{end}}'
"$GO_BIN" list -tags=integration -f "$go_list_fmt" ./... >"$tmpdir/pkg_meta_full.tsv"

if [ ! -s "$tmpdir/pkg_meta_full.tsv" ]; then
  echo "go list -tags=integration ./... returned empty package list" >&2
  exit 1
fi

cut -f1-4 "$tmpdir/pkg_meta_full.tsv" >"$tmpdir/pkg_meta.tsv"
cut -f1 "$tmpdir/pkg_meta.tsv" >"$tmpdir/pkg_list.raw"

run_sdk=0
[ "$index" = "0" ] && run_sdk=1
pkg_list_filtered_by_diff=0

if [ "$test_scope" = "pr-fast" ] && { [ -n "${GO_TEST_CHANGED_BASE:-}" ] || [ -n "${GO_TEST_CHANGED_FILES_FILE:-}" ]; }; then
  cut -f1,2,5,6,7 "$tmpdir/pkg_meta_full.tsv" >"$tmpdir/pkg_graph.tsv"
  affected_args=(--mode test --pkg-graph "$tmpdir/pkg_graph.tsv" --repo "$REPO_ROOT")
  if [ -n "${GO_TEST_CHANGED_FILES_FILE:-}" ]; then
    affected_args+=(--changed-files-file "$GO_TEST_CHANGED_FILES_FILE")
  else
    affected_args+=(--base "$GO_TEST_CHANGED_BASE")
  fi
  "$NODE_BIN" "$AFFECTED_PKGS_SCRIPT" "${affected_args[@]}" >"$tmpdir/affected.raw"
  if ! grep -qxF "ALL" "$tmpdir/affected.raw"; then
    pkg_list_filtered_by_diff=1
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
      echo "shard $index/$total: 0 affected packages in pr-fast scope (skipped)"
      exit 0
    fi
  fi
fi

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

if [ "$pkg_list_filtered_by_diff" -eq 0 ] || grep -qxF "$long" "$tmpdir/pkg_list.raw"; then
  discover_pkg_tests "$long" "./test" "$tmpdir/test_list.raw"
else
  : >"$tmpdir/test_list.raw"
fi
if [ "$pkg_list_filtered_by_diff" -eq 0 ] || grep -qxF "$svc" "$tmpdir/pkg_list.raw"; then
  discover_pkg_tests "$svc" "./internal/service" "$tmpdir/svc_list.raw"
else
  : >"$tmpdir/svc_list.raw"
fi
if [ -s "$tmpdir/pkg_list.raw" ] && grep -qxF "$lc" "$tmpdir/pkg_list.raw"; then
  discover_pkg_tests "$lc" "./internal/lifecycle" "$tmpdir/lc_list.raw"
else
  : >"$tmpdir/lc_list.raw"
fi
if [ -s "$tmpdir/pkg_list.raw" ] && grep -qxF "$st" "$tmpdir/pkg_list.raw" && awk -F'\t' -v p="$st" '$1 == p && ($3 != "" || $4 != "") { found = 1 } END { exit !found }' "$tmpdir/pkg_meta.tsv"; then
  discover_pkg_tests "$st" "./internal/store" "$tmpdir/st_list.raw"
else
  : >"$tmpdir/st_list.raw"
fi
if [ -s "$tmpdir/pkg_list.raw" ] && grep -qxF "$fc" "$tmpdir/pkg_list.raw" && awk -F'\t' -v p="$fc" '$1 == p && ($3 != "" || $4 != "") { found = 1 } END { exit !found }' "$tmpdir/pkg_meta.tsv"; then
  discover_pkg_tests "$fc" "./internal/tools/factoryctl" "$tmpdir/fc_list.raw"
else
  : >"$tmpdir/fc_list.raw"
fi

# pr-fast 模式下跳过 15 个重型容器/K8s/MinIO/Vercel 基础设施测试（改动重型路径或推送 main 时走 full 全量跑）。
filtered_long_in_pr_fast=0
if [ "$test_scope" = "pr-fast" ] && [ -s "$tmpdir/test_list.raw" ]; then
  filtered_long_in_pr_fast=1
  awk '
    BEGIN {
      heavy["TestInstanceSnapshotAndRebuildOnDocker"] = 1
      heavy["TestInstanceLifecycleOnDocker"] = 1
      heavy["TestEvalForkSnapshotROMinIOEndToEnd"] = 1
      heavy["TestSnapshotRoundTripInInstance"] = 1
      heavy["TestRuntimeProcessesInHardenedContainer"] = 1
      heavy["TestProviderConformanceDockerNode"] = 1
      heavy["TestInstanceSnapshotAndRebuildOnOpenSandbox"] = 1
      heavy["TestOpenSandboxConformance"] = 1
      heavy["TestProviderConformanceKubernetesAPI"] = 1
      heavy["TestProviderConformanceKubernetesOperator"] = 1
      heavy["TestKubernetesAPIMode"] = 1
      heavy["TestCustomImageBuildOnKubernetesBuilder"] = 1
      heavy["TestImageSwitchesVerification"] = 1
      heavy["TestCustomImageScanVerifyPublish"] = 1
      heavy["TestSandboxCustomImageOnVercel"] = 1
    }
    !($0 in heavy) { print }
  ' "$tmpdir/test_list.raw" >"$tmpdir/test_list.filtered"
  mv "$tmpdir/test_list.filtered" "$tmpdir/test_list.raw"
fi

# 2) 用 awk 为每项打权（包含 Test*、Fuzz* 与 Example*，避免遗漏模糊种子语料与可执行示例），
#    随后使用 sort + awk 做确定性 LPT 分片，全部通过临时文件显式传播退出码。
awk -v long_pkg="$long" -v svc_pkg="$svc" -v lc_pkg="$lc" -v st_pkg="$st" -v fc_pkg="$fc" -v filtered_long="$filtered_long_in_pr_fast" '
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
    if ($0 ~ /^(Test|Fuzz|Example)/) {
      has_l = 1
      if ($0 in dur) {
        w = dur[$0]
      } else if ($0 ~ /(PG|Integration)$/) {
        w = 8
      } else {
        w = 1
      }
      printf "%d l %s\n", w, $0
    }
    next
  }
  FILENAME == ARGV[5] {
    if ($0 ~ /^(Test|Fuzz|Example)/) {
      has_st = 1
      if ($0 in dur) {
        w = dur[$0]
      } else if ($0 ~ /(Migration|RLSOwner|Integration)/) {
        w = 6
      } else {
        w = 1
      }
      printf "%d r %s\n", w, $0
    }
    next
  }
  FILENAME == ARGV[6] {
    if ($0 ~ /^(Test|Fuzz|Example)/) {
      has_fc = 1
      if ($0 in dur) {
        w = dur[$0]
      } else if ($0 ~ /^TestRound/) {
        w = 3
      } else {
        w = 2
      }
      printf "%d f %s\n", w, $0
    }
    next
  }
  FILENAME == ARGV[7] {
    if ($0 == "" || ((has_t || filtered_long == 1) && $0 == long_pkg) || (has_s && $0 == svc_pkg) || (has_l && $0 == lc_pkg) || (has_st && $0 == st_pkg) || (has_fc && $0 == fc_pkg)) next
    w = 1
    if ($0 == "github.com/opengent7/opengent/server/internal/lifecycle") w = 168
    else if ($0 == "github.com/opengent7/opengent/server/internal/store") w = 74
    else if ($0 == "github.com/opengent7/opengent/server/internal/version") w = 63
    else if ($0 == "github.com/opengent7/opengent/server/internal/provider/docker") w = 33
    else if ($0 == "github.com/opengent7/opengent/server/internal/operator") w = 30
    else if ($0 == "github.com/opengent7/opengent/server/internal/modelgateway/replay") w = 22
    else if ($0 == "github.com/opengent7/opengent/server/internal/pubsub") w = 20
    else if ($0 == "github.com/opengent7/opengent/server/internal/eval") w = 15
    else if ($0 == "github.com/opengent7/opengent/server/internal/provider/k8s") w = 15
    else if ($0 == "github.com/opengent7/opengent/server/internal/tools/factoryctl") w = 125
    else if ($0 == "github.com/opengent7/opengent/server/internal/cache") w = 22
    else if ($0 == "github.com/opengent7/opengent/server/internal/http/handler") w = 8
    else if ($0 == "github.com/opengent7/opengent/server/internal/objectstore") w = 8
    else if ($0 == "github.com/opengent7/opengent/server/internal/gateway") w = 6
    else if ($0 == "github.com/opengent7/opengent/server/internal/oginit") w = 8
    else if ($0 == "github.com/opengent7/opengent/server/internal/nodeagent") w = 8
    else if ($0 == "github.com/opengent7/opengent/server/internal/runtimeagent") w = 7
    else if ($0 == "github.com/opengent7/opengent/server/internal/domain") w = 5
    else if ($0 == "github.com/opengent7/opengent/server/internal/provider/sandbox/vercel") w = 5
    else if ($0 == "github.com/opengent7/opengent/server/internal/provider/providertest") w = 5
    else if ($0 == "github.com/opengent7/opengent/server/internal/ratelimit") w = 5
    printf "%d p %s\n", w, $0
  }
' "$DURATIONS_FILE" "$tmpdir/test_list.raw" "$tmpdir/svc_list.raw" "$tmpdir/lc_list.raw" "$tmpdir/st_list.raw" "$tmpdir/fc_list.raw" "$tmpdir/pkg_list.raw" >"$tmpdir/items.raw"

if [ ! -s "$tmpdir/items.raw" ]; then
  if [ "$run_sdk" -eq 1 ]; then
    echo "shard $index/$total: 0 packages + 0 service tests + 0 lifecycle tests + 0 store tests + 0 factoryctl tests + 0 server/test tests + sdk/go (estimated 0s; all shards: 0)"
    if [ "${GO_SHARD_DRY_RUN:-0}" = "1" ]; then
      echo "SDK sdk/go"
      exit 0
    fi
    (cd ../sdk/go && "$GO_BIN" test ./...)
    exit $?
  fi
  if [ "$filtered_long_in_pr_fast" -eq 1 ]; then
    echo "shard $index/$total: 0 non-heavy tests in pr-fast scope (skipped)"
    exit 0
  fi
  echo "no integration packages or tests discovered" >&2
  exit 1
fi

LC_ALL=C sort -k1,1nr -k2,2 -k3,3 "$tmpdir/items.raw" >"$tmpdir/items.sorted"

awk -v total="$total" -v target="$index" \
    -v pkg_out="$tmpdir/shard_pkgs.txt" \
    -v svc_out="$tmpdir/shard_svc.txt" \
    -v lc_out="$tmpdir/shard_lc.txt" \
    -v st_out="$tmpdir/shard_st.txt" \
    -v fc_out="$tmpdir/shard_fc.txt" \
    -v tst_out="$tmpdir/shard_tests.txt" \
    -v tst_w_out="$tmpdir/shard_tests_weighted.txt" '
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
      if (kind == "t") {
        print name > tst_out
        printf "%d %s\n", w, name > tst_w_out
      }
      else if (kind == "s") print name > svc_out
      else if (kind == "l") print name > lc_out
      else if (kind == "r") print name > st_out
      else if (kind == "f") print name > fc_out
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
lc_tests=()
if [ -f "$tmpdir/shard_lc.txt" ]; then
  while IFS= read -r line; do [ -n "$line" ] && lc_tests+=("$line"); done <"$tmpdir/shard_lc.txt"
fi
st_tests=()
if [ -f "$tmpdir/shard_st.txt" ]; then
  while IFS= read -r line; do [ -n "$line" ] && st_tests+=("$line"); done <"$tmpdir/shard_st.txt"
fi
fc_tests=()
if [ -f "$tmpdir/shard_fc.txt" ]; then
  while IFS= read -r line; do [ -n "$line" ] && fc_tests+=("$line"); done <"$tmpdir/shard_fc.txt"
fi
tests=()
if [ -f "$tmpdir/shard_tests.txt" ]; then
  while IFS= read -r line; do [ -n "$line" ] && tests+=("$line"); done <"$tmpdir/shard_tests.txt"
fi

read -r shard_load all_loads <"$tmpdir/load_summary.txt"
echo "shard $index/$total: ${#pkgs[@]} packages + ${#svc_tests[@]} service tests + ${#lc_tests[@]} lifecycle tests + ${#st_tests[@]} store tests + ${#fc_tests[@]} factoryctl tests + ${#tests[@]} server/test tests (estimated ${shard_load}s; all shards: $all_loads)"

if [ "${GO_SHARD_DRY_RUN:-0}" = "1" ]; then
  if [ "${#pkgs[@]}" -gt 0 ]; then for p in "${pkgs[@]}"; do echo "PKG $p"; done; fi
  if [ "${#svc_tests[@]}" -gt 0 ]; then for t in "${svc_tests[@]}"; do echo "SVC $t"; done; fi
  if [ "${#lc_tests[@]}" -gt 0 ]; then for t in "${lc_tests[@]}"; do echo "LC $t"; done; fi
  if [ "${#st_tests[@]}" -gt 0 ]; then for t in "${st_tests[@]}"; do echo "ST $t"; done; fi
  if [ "${#fc_tests[@]}" -gt 0 ]; then for t in "${fc_tests[@]}"; do echo "FC $t"; done; fi
  if [ "${#tests[@]}" -gt 0 ]; then for t in "${tests[@]}"; do echo "TST $t"; done; fi
  if [ "$run_sdk" -eq 1 ]; then echo "SDK sdk/go"; fi
  exit 0
fi

replace_db_url() {
  "$NODE_BIN" -e 'const u = new URL(process.argv[1]); u.pathname = "/" + process.argv[2]; process.stdout.write(u.toString());' "$1" "$2"
}

ensure_app_role() {
  local base_url=$1
  if [ -n "${PG_CREATE_DB_CMD:-}" ]; then
    return 0
  fi
  # Serialize cluster-wide role initialization across concurrent shards using a transaction-scoped advisory lock
  # plus duplicate_object guard on the common admin database.
  local ensure_role_sql
  ensure_role_sql="DO \$\$
BEGIN
  PERFORM pg_advisory_xact_lock(hashtextextended('opengent:ci:opengent_app_role'::text, 0));
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'opengent_app') THEN
    CREATE ROLE opengent_app NOLOGIN;
  END IF;
EXCEPTION WHEN duplicate_object THEN
  NULL;
END
\$\$;"
  run_pg_admin_sql "$base_url" -c "$ensure_role_sql"
}

create_phase_dbs() {
  local base_url=$1
  shift
  [ "$#" -gt 0 ] || return 0
  if [ -n "${PG_CREATE_DB_CMD:-}" ]; then
    local db
    for db in "$@"; do
      "$PG_CREATE_DB_CMD" "$base_url" "$db"
      created_dbs+=("$db")
    done
    return 0
  fi
  local expected_dbs=("$@")
  local sql_args=() db out_file rc=0 line marker_db next_idx=0
  for db in "${expected_dbs[@]}"; do
    sql_args+=(-c "CREATE DATABASE \"$db\"" -c "SELECT '__OG_CREATED_DB__:$db'")
  done
  out_file="$tmpdir/create_dbs.out"
  run_pg_admin_sql_capture "$base_url" "${sql_args[@]}" >"$out_file" || rc=$?
  while IFS= read -r line; do
    case "$line" in
      __OG_CREATED_DB__:*)
        marker_db="${line#__OG_CREATED_DB__:}"
        if [ "$next_idx" -ge "${#expected_dbs[@]}" ] || [ "$marker_db" != "${expected_dbs[$next_idx]}" ]; then
          echo "go-test-shard.sh: unexpected CREATE DATABASE acknowledgment '$marker_db' (expected '${expected_dbs[$next_idx]:-<none>}')" >&2
          [ "$rc" -eq 0 ] && rc=1
          break
        fi
        created_dbs+=("${expected_dbs[$next_idx]}")
        next_idx=$((next_idx + 1))
        ;;
    esac
  done <"$out_file"
  if [ "$rc" -eq 0 ] && [ "$next_idx" -ne "${#expected_dbs[@]}" ]; then
    echo "go-test-shard.sh: incomplete CREATE DATABASE acknowledgments ($next_idx/${#expected_dbs[@]})" >&2
    return 1
  fi
  return "$rc"
}

base_db_url="${OPENGENT_TEST_DATABASE_URL:-}"
db_prefix=""
if [ -n "$base_db_url" ]; then
  run_id="$(od -An -tx1 -N4 /dev/urandom | tr -d ' \n')"
  db_prefix="og_s${index}_${run_id}"
fi

main_pkgs=()
dedicated_pkgs=()
dedicated_pkg_dbs=()
no_ext_pkgs=()

if [ -n "$base_db_url" ] && [ "${#pkgs[@]}" -gt 0 ]; then
  for p in "${pkgs[@]}"; do
    case "$p" in
      # pubsub/postgres_integration_test.go terminates all LISTEN sessions server-wide, and
      # storetest/storetest_test.go skips TestStartPostgresEphemeralSettings when OPENGENT_TEST_DATABASE_URL is set.
      github.com/opengent7/opengent/server/internal/pubsub|github.com/opengent7/opengent/server/internal/store/storetest)
        no_ext_pkgs+=("$p")
        ;;
      # Packages that may call storetest.StartPostgres directly get dedicated DBs so concurrent package runs never collide.
      github.com/opengent7/opengent/server/internal/eval)
        dedicated_pkgs+=("$p")
        dedicated_pkg_dbs+=("${db_prefix}_pkg_eval")
        ;;
      github.com/opengent7/opengent/server/internal/http/handler)
        dedicated_pkgs+=("$p")
        dedicated_pkg_dbs+=("${db_prefix}_pkg_handler")
        ;;
      github.com/opengent7/opengent/server/internal/modelgateway/replay)
        dedicated_pkgs+=("$p")
        dedicated_pkg_dbs+=("${db_prefix}_pkg_replay")
        ;;
      *)
        main_pkgs+=("$p")
        ;;
    esac
  done
elif [ "${#pkgs[@]}" -gt 0 ]; then
  main_pkgs=("${pkgs[@]}")
fi

server_test_sub_count=0
server_test_sub_loads=""
if [ -n "$base_db_url" ] && [ "${#tests[@]}" -gt 1 ] && [ "$test_sub_batches" -gt 1 ]; then
  max_sub="$test_sub_batches"
  if [ "${#tests[@]}" -lt "$max_sub" ]; then
    max_sub="${#tests[@]}"
  fi
  # 将会调用 buildRuntimeTestImage（共享 opengent-test-runtime:latest 标签）的测试固定在子批 0，
  # 其余 server/test 用例按权重做 LPT 均衡分配，避免同机并发 ImageBuild 争用镜像标签。
  awk -v max_b="$max_sub" -v out_dir="$tmpdir" '
    BEGIN {
      pinned["TestInstanceSnapshotAndRebuildOnDocker"] = 1
      pinned["TestInstanceLifecycleOnDocker"] = 1
      pinned["TestEvalForkSnapshotROMinIOEndToEnd"] = 1
      pinned["TestSnapshotRoundTripInInstance"] = 1
      pinned["TestRuntimeProcessesInHardenedContainer"] = 1
      pinned["TestProviderConformanceDockerNode"] = 1
      pinned["TestInstanceSnapshotAndRebuildOnOpenSandbox"] = 1
      pinned["TestOpenSandboxConformance"] = 1
      pinned["TestProviderConformanceKubernetesAPI"] = 1
      pinned["TestProviderConformanceKubernetesOperator"] = 1
      pinned["TestKubernetesAPIMode"] = 1
      for (b = 0; b < max_b; b++) {
        load[b] = 0
        cnt[b] = 0
      }
      n = 0
    }
    {
      n++
      iw[n] = int($1)
      iname[n] = $2
      ibatch[n] = -1
    }
    END {
      for (k = 1; k <= n; k++) {
        if (iname[k] in pinned) {
          ibatch[k] = 0
          load[0] += iw[k]
          cnt[0]++
        }
      }
      for (k = 1; k <= n; k++) {
        if (ibatch[k] >= 0) continue
        best = 0
        for (b = 1; b < max_b; b++) {
          if (load[b] < load[best]) best = b
        }
        ibatch[k] = best
        load[best] += iw[k]
        cnt[best]++
      }
      actual = 0
      loads_str = ""
      for (b = 0; b < max_b; b++) {
        if (cnt[b] > 0) {
          bmap[b] = actual
          loads_str = (actual == 0 ? load[b] : loads_str " " load[b])
          actual++
        }
      }
      for (k = 1; k <= n; k++) {
        out = sprintf("%s/server_test_batch_%d.txt", out_dir, bmap[ibatch[k]])
        print iname[k] > out
      }
      printf "%d %s\n", actual, loads_str
    }
  ' "$tmpdir/shard_tests_weighted.txt" >"$tmpdir/server_test_sub_summary.txt"
  read -r server_test_sub_count server_test_sub_loads <"$tmpdir/server_test_sub_summary.txt"
  if [ "$server_test_sub_count" -ge 2 ]; then
    echo "server/test intra-shard sub-batches: $server_test_sub_count (estimated loads: $server_test_sub_loads)"
  fi
fi

dbs_to_create=()
if [ -n "$base_db_url" ]; then
  [ "${#main_pkgs[@]}" -gt 0 ] && dbs_to_create+=("${db_prefix}_pkgs")
  [ "${#svc_tests[@]}" -gt 0 ] && dbs_to_create+=("${db_prefix}_svc")
  [ "${#lc_tests[@]}" -gt 0 ] && dbs_to_create+=("${db_prefix}_lc")
  [ "${#st_tests[@]}" -gt 0 ] && dbs_to_create+=("${db_prefix}_store")
  if [ "${#tests[@]}" -gt 0 ]; then
    if [ "$server_test_sub_count" -ge 2 ]; then
      for ((b = 0; b < server_test_sub_count; b++)); do
        dbs_to_create+=("${db_prefix}_test_${b}")
      done
    else
      dbs_to_create+=("${db_prefix}_test")
    fi
  fi
  if [ "${#dedicated_pkg_dbs[@]}" -gt 0 ]; then
    for d in "${dedicated_pkg_dbs[@]}"; do
      dbs_to_create+=("$d")
    done
  fi
  if [ "${#dbs_to_create[@]}" -gt 0 ]; then
    ensure_app_role "$base_db_url"
    created_dbs=()
    create_phase_dbs "$base_db_url" "${dbs_to_create[@]}"
  fi
fi

# 统计活跃阶段数：多阶段并行时按 CPU 核数限制 pkgs 包级并发（8+ 核 -p 4，4 核 -p 2），避免过度争抢编译与容器资源。
active_phases=0
[ "${#main_pkgs[@]}" -gt 0 ] && active_phases=$((active_phases + 1))
[ "${#dedicated_pkgs[@]}" -gt 0 ] && active_phases=$((active_phases + 1))
[ "${#no_ext_pkgs[@]}" -gt 0 ] && active_phases=$((active_phases + 1))
[ "${#svc_tests[@]}" -gt 0 ] && active_phases=$((active_phases + 1))
[ "${#lc_tests[@]}" -gt 0 ] && active_phases=$((active_phases + 1))
[ "${#st_tests[@]}" -gt 0 ] && active_phases=$((active_phases + 1))
[ "${#fc_tests[@]}" -gt 0 ] && active_phases=$((active_phases + 1))
[ "${#tests[@]}" -gt 0 ] && active_phases=$((active_phases + 1))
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
  local plog="$tmpdir/phase_${#phase_names[@]}.log"
  phase_names+=("$name")
  phase_logs+=("$plog")
  ("$@" >"$plog" 2>&1) &
  phase_pids+=("$!")
}

run_dedicated_pkgs() {
  local rc=0 failure=0 i=0 p d url
  for ((i = 0; i < ${#dedicated_pkgs[@]}; i++)); do
    p="${dedicated_pkgs[$i]}"
    d="${dedicated_pkg_dbs[$i]}"
    url="$(replace_db_url "$base_db_url" "$d")"
    failure=0
    OPENGENT_TEST_DATABASE_URL="$url" "$GO_BIN" test -tags=integration -timeout 20m -v "$p" || failure=$?
    if [ "$failure" -ne 0 ] && [ "$rc" -eq 0 ]; then
      rc=$failure
    fi
  done
  return "$rc"
}

run_sdk_go() {
  (cd ../sdk/go && "$GO_BIN" test ./...)
}

run_server_test_batches() {
  local bin="$tmpdir/server-test.bin"
  "$GO_BIN" test -tags=integration -c -o "$bin" ./test
  local sub_pids=() sub_logs=() sub_names=()
  local b batch_file batch_tests line sub_pattern sub_url sub_log
  for ((b = 0; b < server_test_sub_count; b++)); do
    batch_file="$tmpdir/server_test_batch_${b}.txt"
    batch_tests=()
    while IFS= read -r line; do [ -n "$line" ] && batch_tests+=("$line"); done <"$batch_file"
    sub_pattern="^($(IFS='|'; echo "${batch_tests[*]}"))\$"
    sub_url="$(replace_db_url "$base_db_url" "${db_prefix}_test_${b}")"
    sub_log="$tmpdir/server_test_sub_${b}.log"
    sub_names+=("sub-batch $b (${#batch_tests[@]} tests)")
    sub_logs+=("$sub_log")
    (
      cd "$REPO_ROOT/server/test"
      OPENGENT_TEST_DATABASE_URL="$sub_url" "$bin" -test.v -test.timeout=30m -test.run="$sub_pattern"
    ) >"$sub_log" 2>&1 &
    sub_pids+=("$!")
  done
  local rc=0 sub_rc=0 i
  for ((i = 0; i < ${#sub_pids[@]}; i++)); do
    sub_rc=0
    wait "${sub_pids[$i]}" || sub_rc=$?
    if [ "$sub_rc" -ne 0 ] && [ "$rc" -eq 0 ]; then
      rc=$sub_rc
    fi
    echo "--- server/test ${sub_names[$i]} (exit $sub_rc) ---"
    cat "${sub_logs[$i]}"
  done
  return "$rc"
}

if [ "${#main_pkgs[@]}" -gt 0 ]; then
  if [ -n "$base_db_url" ]; then
    pkgs_url="$(replace_db_url "$base_db_url" "${db_prefix}_pkgs")"
    start_phase "pkgs" env OPENGENT_TEST_DATABASE_URL="$pkgs_url" "$GO_BIN" test -tags=integration "${pkg_parallel_args[@]+"${pkg_parallel_args[@]}"}" -timeout 20m -v "${main_pkgs[@]}"
  else
    start_phase "pkgs" "$GO_BIN" test -tags=integration "${pkg_parallel_args[@]+"${pkg_parallel_args[@]}"}" -timeout 20m -v "${main_pkgs[@]}"
  fi
fi

if [ "${#dedicated_pkgs[@]}" -gt 0 ]; then
  start_phase "dedicated-pkgs" run_dedicated_pkgs
fi

if [ "${#no_ext_pkgs[@]}" -gt 0 ]; then
  start_phase "isolated-pkgs" env -u OPENGENT_TEST_DATABASE_URL "$GO_BIN" test -tags=integration -timeout 20m -v "${no_ext_pkgs[@]}"
fi

if [ "${#svc_tests[@]}" -gt 0 ]; then
  svc_pattern="^($(IFS='|'; echo "${svc_tests[*]}"))\$"
  if [ -n "$base_db_url" ]; then
    svc_url="$(replace_db_url "$base_db_url" "${db_prefix}_svc")"
    start_phase "service" env OPENGENT_TEST_DATABASE_URL="$svc_url" "$GO_BIN" test -tags=integration -timeout 20m -v -run "$svc_pattern" ./internal/service
  else
    start_phase "service" "$GO_BIN" test -tags=integration -timeout 20m -v -run "$svc_pattern" ./internal/service
  fi
fi

if [ "${#lc_tests[@]}" -gt 0 ]; then
  lc_pattern="^($(IFS='|'; echo "${lc_tests[*]}"))\$"
  if [ -n "$base_db_url" ]; then
    lc_url="$(replace_db_url "$base_db_url" "${db_prefix}_lc")"
    start_phase "lifecycle" env OPENGENT_TEST_DATABASE_URL="$lc_url" "$GO_BIN" test -tags=integration -timeout 20m -v -run "$lc_pattern" ./internal/lifecycle
  else
    start_phase "lifecycle" "$GO_BIN" test -tags=integration -timeout 20m -v -run "$lc_pattern" ./internal/lifecycle
  fi
fi

if [ "${#st_tests[@]}" -gt 0 ]; then
  st_pattern="^($(IFS='|'; echo "${st_tests[*]}"))\$"
  if [ -n "$base_db_url" ]; then
    st_url="$(replace_db_url "$base_db_url" "${db_prefix}_store")"
    start_phase "store" env OPENGENT_TEST_DATABASE_URL="$st_url" "$GO_BIN" test -tags=integration -timeout 20m -v -run "$st_pattern" ./internal/store
  else
    start_phase "store" "$GO_BIN" test -tags=integration -timeout 20m -v -run "$st_pattern" ./internal/store
  fi
fi

if [ "${#fc_tests[@]}" -gt 0 ]; then
  fc_pattern="^($(IFS='|'; echo "${fc_tests[*]}"))\$"
  start_phase "factoryctl" "$GO_BIN" test -tags=integration -timeout 20m -v -run "$fc_pattern" ./internal/tools/factoryctl
fi

if [ "${#tests[@]}" -gt 0 ]; then
  if [ -n "$base_db_url" ] && [ "$server_test_sub_count" -ge 2 ]; then
    start_phase "server/test" run_server_test_batches
  else
    tst_pattern="^($(IFS='|'; echo "${tests[*]}"))\$"
    if [ -n "$base_db_url" ]; then
      tst_url="$(replace_db_url "$base_db_url" "${db_prefix}_test")"
      start_phase "server/test" env OPENGENT_TEST_DATABASE_URL="$tst_url" "$GO_BIN" test -tags=integration -timeout 30m -v -run "$tst_pattern" ./test
    else
      start_phase "server/test" "$GO_BIN" test -tags=integration -timeout 30m -v -run "$tst_pattern" ./test
    fi
  fi
fi

if [ "$run_sdk" -eq 1 ]; then
  start_phase "sdk/go" run_sdk_go
fi

status=0
log="$tmpdir/go-test.log"
: >"$log"

for ((i = 0; i < ${#phase_pids[@]}; i++)); do
  phase_rc=0
  wait "${phase_pids[$i]}" || phase_rc=$?
  if [ "$phase_rc" -ne 0 ] && [ "$status" -eq 0 ]; then
    status=$phase_rc
  fi
  plog="${phase_logs[$i]}"
  pname="${phase_names[$i]}"
  cat "$plog" >>"$log"
  if [ "$phase_rc" -eq 0 ]; then
    echo "::group::phase: $pname (ok)"
    sed -E '/^\s*(=== (RUN|PAUSE|CONT|NAME)|--- PASS)/d' "$plog"
    echo "::endgroup::"
  else
    echo "phase $pname FAILED (exit $phase_rc):" >&2
    sed -E '/^\s*(=== (RUN|PAUSE|CONT|NAME)|--- PASS)/d' "$plog"
  fi
done

echo "::group::test durations (seconds)"
grep -E '^--- (PASS|FAIL): ' "$log" | sed -E 's/^--- (PASS|FAIL): (\S+) \(([0-9.]+)s\)/\3 \2/' | sort -rn 2>/dev/null || true
echo "::endgroup::"
exit "$status"
