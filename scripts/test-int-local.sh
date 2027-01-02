#!/usr/bin/env bash
# 本机集成测试加速运行器（共享单实例 tmpfs PostgreSQL + 隔离数据库 + 有界并发，Docker 网络相关包仍串行保稳）。
# 解决 `go test -tags=integration -p 1 ./...` 串行耗时 25–48 分钟且重复启停 15+ 个磁盘 Postgres 容器的问题。
#
# 用法：
#   scripts/test-int-local.sh [选项] [--] [go-package...]
#     --timeout DURATION     传给 go test 的超时（Go duration 格式，默认取 TEST_INT_TIMEOUT 或 45m）
#     --parallel N           非 Docker-网络阶段包级并发度（1..64，默认取 TEST_INT_PARALLEL 或按 CPU 核数有界 2..4）
#     --serial               退回纯串行 `go test -tags=integration -p 1`（同 TEST_INT_SERIAL=1）
#     --dry-run              仅打印分组与待执行计划，不启动容器也不运行 go test
#   环境变量：
#     OPENGENT_TEST_DATABASE_URL  外部已准备的 PostgreSQL URL/DSN（设置时直接复用且不创建/销毁容器）
#     OPENGENT_TEST_PG_IMAGE      临时 Postgres 镜像（默认 postgres:18-alpine）
#     OPENGENT_TEST_PG_TMPFS      设为 0 时禁用 tmpfs 挂载（默认 1，与 storetest 一致）
#     TEST_INT_TIMEOUT            默认超时（45m）
#     TEST_INT_PARALLEL           默认并发度（1..64，默认 2..4）
#     TEST_INT_SERIAL             设为 1 时退回全量串行 -p 1
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
GO_BIN="${GO_BIN:-go}"
DOCKER_BIN="${DOCKER_BIN:-docker}"
NODE_BIN="${NODE_BIN:-node}"
PG_IMAGE="${OPENGENT_TEST_PG_IMAGE:-postgres:18-alpine}"
PG_TMPFS="${OPENGENT_TEST_PG_TMPFS:-1}"

TIMEOUT="${TEST_INT_TIMEOUT:-45m}"
SERIAL="${TEST_INT_SERIAL:-0}"
PARALLEL_RAW="${TEST_INT_PARALLEL:-}"
PARALLEL_EXPLICIT=0
DRY_RUN=0
EXPLICIT_PKGS=()

while [ $# -gt 0 ]; do
  case "$1" in
    --timeout)
      [ $# -ge 2 ] || { echo "test-int-local: --timeout requires a value" >&2; exit 2; }
      TIMEOUT=$2
      shift 2
      ;;
    --parallel)
      [ $# -ge 2 ] || { echo "test-int-local: --parallel requires a value" >&2; exit 2; }
      PARALLEL_RAW=$2
      PARALLEL_EXPLICIT=1
      shift 2
      ;;
    --serial)
      SERIAL=1
      shift
      ;;
    --dry-run)
      DRY_RUN=1
      shift
      ;;
    -h|--help)
      sed -n '2,17p' "$0"
      exit 0
      ;;
    --)
      shift
      while [ $# -gt 0 ]; do
        EXPLICIT_PKGS+=("$1")
        shift
      done
      ;;
    -*)
      echo "test-int-local: unknown option: $1" >&2
      exit 2
      ;;
    *)
      EXPLICIT_PKGS+=("$1")
      shift
      ;;
  esac
done

validate_go_duration() {
  local val=$1
  OG_DUR="$val" "$NODE_BIN" -e '
    let s = process.env.OG_DUR || "";
    const MAX_NS = 9223372036854775807n;
    const UNITS = {
      ns: 1n,
      us: 1000n,
      "\u00b5s": 1000n,
      "\u03bcs": 1000n,
      ms: 1000000n,
      s: 1000000000n,
      m: 60000000000n,
      h: 3600000000000n,
    };
    if (!s) process.exit(1);
    if (s.startsWith("+")) s = s.slice(1);
    if (!s) process.exit(1);
    if (s === "0") process.exit(0);
    let i = 0;
    let total = 0n;
    while (i < s.length) {
      let intPart = "";
      while (i < s.length && s[i] >= "0" && s[i] <= "9") intPart += s[i++];
      let fracPart = "";
      let fracOverflow = false;
      if (i < s.length && s[i] === ".") {
        i++;
        let fVal = 0n;
        let fScale = 1n;
        while (i < s.length && s[i] >= "0" && s[i] <= "9") {
          const ch = s[i++];
          fracPart += ch;
          if (!fracOverflow) {
            const d = BigInt(ch.charCodeAt(0) - 48);
            if (fVal > (MAX_NS - d) / 10n || fScale > MAX_NS / 10n) {
              fracOverflow = true;
            } else {
              fVal = fVal * 10n + d;
              fScale *= 10n;
            }
          }
        }
      }
      if (!intPart && !fracPart) process.exit(1);
      let unitStart = i;
      while (i < s.length && !(s[i] >= "0" && s[i] <= "9") && s[i] !== ".") i++;
      const unit = s.slice(unitStart, i);
      const mult = UNITS[unit];
      if (mult === undefined) process.exit(1);
      const whole = intPart ? BigInt(intPart) : 0n;
      if (whole > MAX_NS / mult) process.exit(1);
      let add = whole * mult;
      if (fracPart) {
        let fVal = 0n;
        let fScale = 1;
        let overflow = false;
        for (let k = 0; k < fracPart.length; k++) {
          const d = BigInt(fracPart.charCodeAt(k) - 48);
          if (!overflow) {
            if (fVal > (MAX_NS - d) / 10n) {
              overflow = true;
            } else {
              fVal = fVal * 10n + d;
              fScale *= 10;
            }
          }
        }
        const fracNs = BigInt(Math.trunc(Number(fVal) * (Number(mult) / fScale)));
        if (add > MAX_NS - fracNs) process.exit(1);
        add += fracNs;
      }
      if (total > MAX_NS - add) process.exit(1);
      total += add;
    }
    process.exit(0);
  '
}

if ! validate_go_duration "$TIMEOUT"; then
  echo "test-int-local: invalid Go duration for --timeout / TEST_INT_TIMEOUT" >&2
  exit 2
fi

case "$SERIAL" in
  0|1) ;;
  *)
    echo "test-int-local: TEST_INT_SERIAL must be 0 or 1" >&2
    exit 2
    ;;
esac

case "$PG_TMPFS" in
  0|1) ;;
  *)
    echo "test-int-local: OPENGENT_TEST_PG_TMPFS must be 0 or 1" >&2
    exit 2
    ;;
esac

HOOK_COUNT=0
[ -n "${PG_CREATE_DB_CMD:-}" ] && HOOK_COUNT=$((HOOK_COUNT + 1))
[ -n "${PG_DROP_DB_CMD:-}" ] && HOOK_COUNT=$((HOOK_COUNT + 1))
[ -n "${PG_SWEEP_DB_CMD:-}" ] && HOOK_COUNT=$((HOOK_COUNT + 1))
if [ "$HOOK_COUNT" -ne 0 ] && [ "$HOOK_COUNT" -ne 3 ]; then
  echo "test-int-local: PG_CREATE_DB_CMD, PG_DROP_DB_CMD, and PG_SWEEP_DB_CMD must all be set together" >&2
  exit 2
fi

detect_cpu_count() {
  if command -v nproc >/dev/null 2>&1; then
    nproc 2>/dev/null || echo 4
  elif command -v sysctl >/dev/null 2>&1; then
    sysctl -n hw.ncpu 2>/dev/null || echo 4
  elif [ -x /usr/sbin/sysctl ]; then
    /usr/sbin/sysctl -n hw.ncpu 2>/dev/null || echo 4
  else
    echo 4
  fi
}

if [ "$PARALLEL_EXPLICIT" -eq 1 ] || [ -n "$PARALLEL_RAW" ]; then
  case "$PARALLEL_RAW" in
    [1-9]|[1-9][0-9])
      if [ "$PARALLEL_RAW" -gt 64 ]; then
        echo "test-int-local: --parallel / TEST_INT_PARALLEL must be 1..64" >&2
        exit 2
      fi
      ;;
    *)
      echo "test-int-local: --parallel / TEST_INT_PARALLEL must be a canonical positive integer (1..64)" >&2
      exit 2
      ;;
  esac
  PARALLEL="$PARALLEL_RAW"
else
  cpu_count=$(detect_cpu_count)
  case "$cpu_count" in
    ''|*[!0-9]*|0) cpu_count=4 ;;
  esac
  PARALLEL=$((cpu_count / 4))
  [ "$PARALLEL" -lt 2 ] && PARALLEL=2
  [ "$PARALLEL" -gt 4 ] && PARALLEL=4
fi

if [ "$SERIAL" = "1" ]; then
  if [ "${#EXPLICIT_PKGS[@]}" -eq 0 ]; then
    EXPLICIT_PKGS=("./...")
  fi
  echo "test-int-local: serial mode (-p 1, timeout=$TIMEOUT, targets=${EXPLICIT_PKGS[*]})"
  if [ "$DRY_RUN" -eq 1 ]; then
    echo "  [dry-run] cd server && $GO_BIN test -tags=integration -p 1 -timeout $TIMEOUT ${EXPLICIT_PKGS[*]}"
    exit 0
  fi
  cd "$REPO_ROOT/server"
  exec "$GO_BIN" test -tags=integration -p 1 -timeout "$TIMEOUT" "${EXPLICIT_PKGS[@]}"
fi

cd "$REPO_ROOT/server"

if [ "${#EXPLICIT_PKGS[@]}" -eq 0 ]; then
  LIST_TARGETS=("./...")
else
  LIST_TARGETS=("${EXPLICIT_PKGS[@]}")
fi

RUN_TMPDIR=$(mktemp -d "${TMPDIR:-/tmp}/og-test-int-local.XXXXXXXX")
chmod 700 "$RUN_TMPDIR"

CID_FILE="$RUN_TMPDIR/pg.cid"
PG_SERVICE_FILE="$RUN_TMPDIR/pg_service.conf"
EXTERNAL_DB_URL="${OPENGENT_TEST_DATABASE_URL:-}"
BASE_DB_URL=""
RUN_ID=$(od -An -tx1 -N8 /dev/urandom | tr -d ' \n')
DB_PREFIX="og_loc_${RUN_ID}"
STORE_RUN_PREFIX="l_${RUN_ID}"
CREATED_DBS=()
ACTIVE_PIDS=()
CLEANUP_RAN=0
SIGNAL_RECEIVED=0

dsn_tool() {
  local action=$1 dsn=$2 arg=${3:-}
  OG_DSN="$dsn" OG_ACTION="$action" OG_ARG="$arg" "$NODE_BIN" -e '
    const rawEnv = process.env.OG_DSN || "";
    const raw = rawEnv.trim();
    const action = process.env.OG_ACTION || "";
    const arg = process.env.OG_ARG || "";

    function fail() {
      process.stderr.write("test-int-local: invalid OPENGENT_TEST_DATABASE_URL format\n");
      process.exit(2);
    }

    function isSafeDBName(name) {
      return /^[a-z0-9_]{1,63}$/.test(name);
    }

    function parseLibpq(dsn) {
      const pairs = [];
      let i = 0;
      const n = dsn.length;
      while (i < n) {
        while (i < n && /\s/.test(dsn[i])) i++;
        if (i >= n) break;
        const ks = i;
        while (i < n && dsn[i] !== "=" && !/\s/.test(dsn[i])) i++;
        const key = dsn.slice(ks, i);
        if (!key || !/^[A-Za-z_][A-Za-z0-9_]*$/.test(key)) fail();
        while (i < n && /\s/.test(dsn[i])) i++;
        if (i >= n || dsn[i] !== "=") fail();
        i++;
        while (i < n && /\s/.test(dsn[i])) i++;
        let val = "";
        if (i < n && dsn[i] === "\x27") {
          i++;
          let closed = false;
          while (i < n) {
            if (dsn[i] === "\\") {
              if (i + 1 >= n) fail();
              val += dsn[i + 1];
              i += 2;
              continue;
            }
            if (dsn[i] === "\x27") {
              i++;
              closed = true;
              break;
            }
            val += dsn[i++];
          }
          if (!closed) fail();
        } else {
          if (i >= n) fail();
          while (i < n && !/\s/.test(dsn[i])) {
            if (dsn[i] === "\\") {
              if (i + 1 >= n) fail();
              val += dsn[i + 1];
              i += 2;
              continue;
            }
            val += dsn[i++];
          }
        }
        pairs.push([key, val]);
      }
      if (pairs.length === 0) fail();
      return pairs;
    }

    function quoteLibpq(v) {
      if (v === "" || /[\s\x27\\=]/.test(v)) {
        return "\x27" + v.replace(/\\/g, "\\\\").replace(/\x27/g, "\\\x27") + "\x27";
      }
      return v;
    }

    function formatLibpq(pairs) {
      return pairs.map(([k, v]) => `${k}=${quoteLibpq(v)}`).join(" ");
    }

    function isLoopbackHost(h) {
      const bare = h.replace(/^\[|\]$/g, "").toLowerCase();
      return bare === "127.0.0.1" || bare === "localhost" || bare === "::1";
    }

    function parseQueryStrict(rawQuery) {
      const entries = [];
      if (!rawQuery) return entries;
      const q = rawQuery.startsWith("?") ? rawQuery.slice(1) : rawQuery;
      if (!q) return entries;
      for (const part of q.split("&")) {
        if (part === "") continue;
        const eq = part.indexOf("=");
        const rawK = eq >= 0 ? part.slice(0, eq) : part;
        const rawV = eq >= 0 ? part.slice(eq + 1) : "";
        const k = decodeURIComponent(rawK.replace(/\+/g, " "));
        const v = decodeURIComponent(rawV.replace(/\+/g, " "));
        entries.push([k, v]);
      }
      return entries;
    }

    function encodeQuery(entries) {
      return entries
        .map(([k, v]) => `${encodeURIComponent(k)}=${encodeURIComponent(v)}`)
        .join("&");
    }

    try {
      if (!raw || /[\r\n]/.test(rawEnv)) fail();
      const isUri = /^postgres(?:ql)?:\/\//i.test(raw);
      if (isUri) {
        const u = new URL(raw);
        if (u.protocol !== "postgres:" && u.protocol !== "postgresql:") fail();
        const qEntries = parseQueryStrict(u.search);
        if (u.port && (!/^[0-9]+$/.test(u.port) || Number(u.port) < 1 || Number(u.port) > 65535)) fail();
        const userDec = u.username ? decodeURIComponent(u.username) : "";
        const passDec = u.password ? decodeURIComponent(u.password) : "";
        const pathDb = u.pathname && u.pathname !== "/" ? decodeURIComponent(u.pathname.slice(1)) : "";
        const hasHostAddr = qEntries.some(([k]) => k.toLowerCase() === "hostaddr");
        if (hasHostAddr) fail();
        const hostInQuery = qEntries.some(([k, v]) => k.toLowerCase() === "host" && v !== "");
        if (!u.hostname && !hostInQuery) fail();
        if (/[\r\n]/.test(userDec) || /[\r\n]/.test(passDec) || /[\r\n]/.test(pathDb)) fail();
        for (const [k, v] of qEntries) {
          if (/[\r\n]/.test(k) || /[\r\n]/.test(v)) fail();
          if (k.toLowerCase() === "port" && (!/^[0-9]+$/.test(v) || Number(v) < 1 || Number(v) > 65535)) fail();
        }

        if (action === "validate") {
          process.exit(0);
        }
        if (action === "replace-db") {
          if (!isSafeDBName(arg)) fail();
          const filtered = qEntries.filter(([k]) => {
            const lk = k.toLowerCase();
            return lk !== "dbname" && lk !== "database";
          });
          u.pathname = "/" + arg;
          const qs = encodeQuery(filtered);
          u.search = qs ? "?" + qs : "";
          const verify = new URL(u.toString());
          if (verify.pathname !== "/" + arg) fail();
          process.stdout.write(u.toString());
          process.exit(0);
        }
        if (action === "pg-service") {
          const params = new Map();
          if (u.hostname) params.set("host", u.hostname.replace(/^\[|\]$/g, ""));
          if (u.port) params.set("port", u.port);
          if (userDec) params.set("user", userDec);
          if (passDec) params.set("password", passDec);
          if (pathDb) params.set("dbname", pathDb);
          for (const [k, v] of qEntries) {
            const lk = k.toLowerCase();
            if (lk === "database") params.set("dbname", v);
            else params.set(k, v);
          }
          if (arg === "docker-host") {
            const h = params.get("host");
            if (h && isLoopbackHost(h)) params.set("host", "host.docker.internal");
          }
          const lines = ["[ogadmin]"];
          for (const [k, v] of params.entries()) {
            lines.push(`${k}=${v}`);
          }
          process.stdout.write(lines.join("\n") + "\n");
          process.exit(0);
        }
        fail();
      } else {
        const pairs = parseLibpq(raw);
        let hasHost = false;
        for (const [k, v] of pairs) {
          if (/[\r\n]/.test(k) || /[\r\n]/.test(v)) fail();
          const lk = k.toLowerCase();
          if (lk === "hostaddr") fail();
          if (lk === "host" && v !== "") hasHost = true;
          if (lk === "port" && (!/^[0-9]+$/.test(v) || Number(v) < 1 || Number(v) > 65535)) fail();
        }
        if (!hasHost) fail();
        if (action === "validate") {
          process.exit(0);
        }
        if (action === "replace-db") {
          if (!isSafeDBName(arg)) fail();
          const filtered = pairs.filter(([k]) => {
            const lk = k.toLowerCase();
            return lk !== "dbname" && lk !== "database";
          });
          filtered.push(["dbname", arg]);
          process.stdout.write(formatLibpq(filtered));
          process.exit(0);
        }
        if (action === "pg-service") {
          const params = new Map();
          for (const [k, v] of pairs) {
            const lk = k.toLowerCase();
            if (lk === "database") params.set("dbname", v);
            else params.set(k, v);
          }
          if (arg === "docker-host") {
            const h = params.get("host");
            if (h && isLoopbackHost(h)) params.set("host", "host.docker.internal");
          }
          const lines = ["[ogadmin]"];
          for (const [k, v] of params.entries()) {
            lines.push(`${k}=${v}`);
          }
          process.stdout.write(lines.join("\n") + "\n");
          process.exit(0);
        }
        fail();
      }
    } catch {
      fail();
    }
  '
}

remove_active_pid() {
  local target=$1 pid next=()
  for pid in ${ACTIVE_PIDS[@]+"${ACTIVE_PIDS[@]}"}; do
    if [ "$pid" != "$target" ]; then
      next+=("$pid")
    fi
  done
  ACTIVE_PIDS=(${next[@]+"${next[@]}"})
}

terminate_group() {
  local pid=$1 tries=0
  kill -TERM -- -"$pid" 2>/dev/null || true
  while [ "$tries" -lt 10 ]; do
    if ! kill -0 -- -"$pid" 2>/dev/null; then
      break
    fi
    sleep 0.05
    tries=$((tries + 1))
  done
  kill -KILL -- -"$pid" 2>/dev/null || true
}

terminate_children() {
  local pid
  for pid in ${ACTIVE_PIDS[@]+"${ACTIVE_PIDS[@]}"}; do
    kill -TERM -- -"$pid" 2>/dev/null || true
  done
  for pid in ${ACTIVE_PIDS[@]+"${ACTIVE_PIDS[@]}"}; do
    terminate_group "$pid"
    wait "$pid" 2>/dev/null || true
  done
  ACTIVE_PIDS=()
}

read_owned_cid() {
  if [ -s "$CID_FILE" ]; then
    tr -d '\r\n ' <"$CID_FILE" 2>/dev/null || true
  fi
}

prepare_pg_service_file() {
  local base_url=$1 mode=${2:-}
  umask 077
  dsn_tool pg-service "$base_url" "$mode" >"$PG_SERVICE_FILE"
  chmod 600 "$PG_SERVICE_FILE"
}

run_pg_admin_sql() {
  local base_url=$1
  shift
  [ "$#" -gt 0 ] || return 0
  local owned_cid
  owned_cid=$(read_owned_cid)
  if [ -n "$owned_cid" ]; then
    "$DOCKER_BIN" exec "$owned_cid" psql -U opengent -d opengent -v ON_ERROR_STOP=1 "$@" >/dev/null
  elif command -v psql >/dev/null 2>&1; then
    prepare_pg_service_file "$base_url" ""
    PGSERVICEFILE="$PG_SERVICE_FILE" PGSERVICE=ogadmin psql -v ON_ERROR_STOP=1 "$@" >/dev/null
  elif [ "$(uname -s)" = "Darwin" ]; then
    prepare_pg_service_file "$base_url" "docker-host"
    "$DOCKER_BIN" run --rm \
      --add-host=host.docker.internal:host-gateway \
      -v "$PG_SERVICE_FILE:/tmp/pg_service.conf:ro" \
      -e PGSERVICEFILE=/tmp/pg_service.conf \
      -e PGSERVICE=ogadmin \
      "$PG_IMAGE" \
      psql -v ON_ERROR_STOP=1 "$@" >/dev/null
  else
    prepare_pg_service_file "$base_url" ""
    "$DOCKER_BIN" run --rm --network host \
      -v "$PG_SERVICE_FILE:/tmp/pg_service.conf:ro" \
      -e PGSERVICEFILE=/tmp/pg_service.conf \
      -e PGSERVICE=ogadmin \
      "$PG_IMAGE" \
      psql -v ON_ERROR_STOP=1 "$@" >/dev/null
  fi
}

query_pg_admin_lines() {
  local base_url=$1 sql=$2
  local owned_cid
  owned_cid=$(read_owned_cid)
  if [ -n "$owned_cid" ]; then
    "$DOCKER_BIN" exec "$owned_cid" psql -U opengent -d opengent -tA -v ON_ERROR_STOP=1 -c "$sql"
  elif command -v psql >/dev/null 2>&1; then
    prepare_pg_service_file "$base_url" ""
    PGSERVICEFILE="$PG_SERVICE_FILE" PGSERVICE=ogadmin psql -tA -v ON_ERROR_STOP=1 -c "$sql"
  elif [ "$(uname -s)" = "Darwin" ]; then
    prepare_pg_service_file "$base_url" "docker-host"
    "$DOCKER_BIN" run --rm \
      --add-host=host.docker.internal:host-gateway \
      -v "$PG_SERVICE_FILE:/tmp/pg_service.conf:ro" \
      -e PGSERVICEFILE=/tmp/pg_service.conf \
      -e PGSERVICE=ogadmin \
      "$PG_IMAGE" \
      psql -tA -v ON_ERROR_STOP=1 -c "$sql"
  else
    prepare_pg_service_file "$base_url" ""
    "$DOCKER_BIN" run --rm --network host \
      -v "$PG_SERVICE_FILE:/tmp/pg_service.conf:ro" \
      -e PGSERVICEFILE=/tmp/pg_service.conf \
      -e PGSERVICE=ogadmin \
      "$PG_IMAGE" \
      psql -tA -v ON_ERROR_STOP=1 -c "$sql"
  fi
}

drop_single_db() {
  local base_url=$1 db=$2
  if [ -n "${PG_DROP_DB_CMD:-}" ]; then
    OG_PG_ADMIN_DSN="$base_url" "$PG_DROP_DB_CMD" "$db"
    return $?
  fi
  run_pg_admin_sql "$base_url" -c "DROP DATABASE IF EXISTS \"$db\" WITH (FORCE)"
}

cleanup_external_dbs() {
  local base_url=$1 failed=0 db nested_dbs=""
  for db in ${CREATED_DBS[@]+"${CREATED_DBS[@]}"}; do
    if ! drop_single_db "$base_url" "$db" 2>/dev/null; then
      echo "test-int-local: failed to drop temporary external database '$db'" >&2
      failed=1
    fi
  done
  if [ -n "${PG_SWEEP_DB_CMD:-}" ]; then
    if ! OG_PG_ADMIN_DSN="$base_url" "$PG_SWEEP_DB_CMD" "$STORE_RUN_PREFIX" 2>/dev/null; then
      echo "test-int-local: failed to sweep nested storetest databases for run prefix '$STORE_RUN_PREFIX'" >&2
      failed=1
    fi
  elif [ -z "${PG_DROP_DB_CMD:-}" ]; then
    local sweep_sql="SELECT datname FROM pg_database WHERE datname LIKE 'og_migrated_template_${STORE_RUN_PREFIX}_%' OR datname LIKE 'og_t_${STORE_RUN_PREFIX}_%'"
    if nested_dbs=$(query_pg_admin_lines "$base_url" "$sweep_sql" 2>/dev/null); then
      while IFS= read -r db; do
        [ -n "$db" ] || continue
        case "$db" in
          *[!a-z0-9_]*) continue ;;
        esac
        if ! drop_single_db "$base_url" "$db" 2>/dev/null; then
          echo "test-int-local: failed to drop nested storetest database '$db'" >&2
          failed=1
        fi
      done <<<"$nested_dbs"
    else
      echo "test-int-local: failed to query nested storetest databases for cleanup" >&2
      failed=1
    fi
  fi
  return "$failed"
}

cleanup() {
  local exit_rc=$?
  if [ "$CLEANUP_RAN" -eq 1 ]; then
    return "$exit_rc"
  fi
  CLEANUP_RAN=1
  local cleanup_rc=0
  terminate_children
  if [ -n "$EXTERNAL_DB_URL" ] && [ -n "$BASE_DB_URL" ] && { [ "${#CREATED_DBS[@]}" -gt 0 ] || [ -n "${PG_SWEEP_DB_CMD:-}" ]; }; then
    if ! cleanup_external_dbs "$BASE_DB_URL"; then
      cleanup_rc=1
    fi
  fi
  local owned_cid
  owned_cid=$(read_owned_cid)
  if [ -n "$owned_cid" ]; then
    if ! "$DOCKER_BIN" rm -f "$owned_cid" >/dev/null 2>&1; then
      echo "test-int-local: failed to remove managed Postgres container" >&2
      cleanup_rc=1
    fi
  fi
  if [ -n "$RUN_TMPDIR" ] && [ -d "$RUN_TMPDIR" ]; then
    rm -rf "$RUN_TMPDIR"
  fi
  if [ "$SIGNAL_RECEIVED" -eq 0 ] && [ "$exit_rc" -eq 0 ] && [ "$cleanup_rc" -ne 0 ]; then
    exit 1
  fi
  return "$exit_rc"
}

on_signal() {
  local sig=$1 code=$2
  SIGNAL_RECEIVED=1
  cleanup || true
  trap - "$sig" EXIT
  kill -s "$sig" "$$" 2>/dev/null || exit "$code"
  exit "$code"
}

trap 'cleanup' EXIT
trap 'on_signal INT 130' INT
trap 'on_signal TERM 143' TERM
trap 'on_signal HUP 129' HUP

GO_LIST_FMT='{{.ImportPath}}{{"\t"}}{{range $i, $p := .Imports}}{{if $i}},{{end}}{{$p}}{{end}}{{"\t"}}{{range $i, $p := .TestImports}}{{if $i}},{{end}}{{$p}}{{end}}{{"\t"}}{{range $i, $p := .XTestImports}}{{if $i}},{{end}}{{$p}}{{end}}'
"$GO_BIN" list -tags=integration -f "$GO_LIST_FMT" "${LIST_TARGETS[@]}" >"$RUN_TMPDIR/pkgs.tsv"
if [ ! -s "$RUN_TMPDIR/pkgs.tsv" ]; then
  echo "test-int-local: go list -tags=integration returned empty package list" >&2
  exit 1
fi

PURE_UNIT_PKGS=()
PG_HEAVY_LIFECYCLE=()
PG_HEAVY_SERVICE=()
PG_HEAVY_STORE=()
PG_HEAVY_HANDLER=()
PG_OTHER_PKGS=()
NO_EXT_DB_PKGS=()
DOCKER_SERIAL_PG_PKGS=()
DOCKER_SERIAL_NOPG_PKGS=()

while IFS=$'\t' read -r import_path imports test_imports xtest_imports; do
  [ -n "$import_path" ] || continue
  all_imports="${imports},${test_imports},${xtest_imports}"
  uses_pg=0
  case ",${all_imports}," in
    *,github.com/opengent7/opengent/server/internal/store/storetest,*|*,github.com/testcontainers/testcontainers-go/modules/postgres,*)
      uses_pg=1
      ;;
  esac
  case "$import_path" in
    github.com/opengent7/opengent/server/internal/pubsub|github.com/opengent7/opengent/server/internal/store/storetest)
      NO_EXT_DB_PKGS+=("$import_path")
      ;;
    github.com/opengent7/opengent/server/internal/provider/docker|github.com/opengent7/opengent/server/internal/nodeagent)
      DOCKER_SERIAL_NOPG_PKGS+=("$import_path")
      ;;
    github.com/opengent7/opengent/server/test)
      DOCKER_SERIAL_PG_PKGS+=("$import_path")
      ;;
    github.com/opengent7/opengent/server/internal/lifecycle)
      PG_HEAVY_LIFECYCLE+=("$import_path")
      ;;
    github.com/opengent7/opengent/server/internal/service)
      PG_HEAVY_SERVICE+=("$import_path")
      ;;
    github.com/opengent7/opengent/server/internal/store)
      PG_HEAVY_STORE+=("$import_path")
      ;;
    github.com/opengent7/opengent/server/internal/http/handler)
      PG_HEAVY_HANDLER+=("$import_path")
      ;;
    *)
      if [ "$uses_pg" -eq 1 ]; then
        PG_OTHER_PKGS+=("$import_path")
      else
        PURE_UNIT_PKGS+=("$import_path")
      fi
      ;;
  esac
done <"$RUN_TMPDIR/pkgs.tsv"

PG_PARALLEL_PKGS=(
  ${PG_HEAVY_LIFECYCLE[@]+"${PG_HEAVY_LIFECYCLE[@]}"}
  ${PG_HEAVY_SERVICE[@]+"${PG_HEAVY_SERVICE[@]}"}
  ${PG_HEAVY_STORE[@]+"${PG_HEAVY_STORE[@]}"}
  ${PG_HEAVY_HANDLER[@]+"${PG_HEAVY_HANDLER[@]}"}
  ${PG_OTHER_PKGS[@]+"${PG_OTHER_PKGS[@]}"}
)

NEEDS_SHARED_PG=0
if [ "${#PG_PARALLEL_PKGS[@]}" -gt 0 ] || [ "${#DOCKER_SERIAL_PG_PKGS[@]}" -gt 0 ]; then
  NEEDS_SHARED_PG=1
fi
DOCKER_SERIAL_TOTAL=$(( ${#DOCKER_SERIAL_PG_PKGS[@]} + ${#DOCKER_SERIAL_NOPG_PKGS[@]} ))

if [ "$NEEDS_SHARED_PG" -eq 1 ] && [ -n "$EXTERNAL_DB_URL" ]; then
  dsn_tool validate "$EXTERNAL_DB_URL"
fi

echo "test-int-local: parallel=$PARALLEL timeout=$TIMEOUT tmpfs=$PG_TMPFS pure_unit=${#PURE_UNIT_PKGS[@]} pg_parallel=${#PG_PARALLEL_PKGS[@]} isolated_no_ext=${#NO_EXT_DB_PKGS[@]} docker_serial=$DOCKER_SERIAL_TOTAL shared_pg=$NEEDS_SHARED_PG"

if [ "$DRY_RUN" -eq 1 ]; then
  if [ "$NEEDS_SHARED_PG" -eq 1 ]; then
    if [ -n "$EXTERNAL_DB_URL" ]; then
      echo "  [dry-run] reuse external OPENGENT_TEST_DATABASE_URL (isolated per-package DBs)"
    else
      echo "  [dry-run] start shared Postgres $PG_IMAGE container (tmpfs=$PG_TMPFS, PGDATA=/var/lib/postgresql/data on 127.0.0.1:0:5432)"
    fi
  fi
  [ "${#PURE_UNIT_PKGS[@]}" -gt 0 ] && echo "  [dry-run] phase pure-unit (-p $PARALLEL): ${#PURE_UNIT_PKGS[@]} package(s)"
  for p in ${PG_PARALLEL_PKGS[@]+"${PG_PARALLEL_PKGS[@]}"}; do
    echo "  [dry-run] phase pg-parallel (slot<=$PARALLEL): $p"
  done
  for p in ${NO_EXT_DB_PKGS[@]+"${NO_EXT_DB_PKGS[@]}"}; do
    echo "  [dry-run] phase isolated-no-ext: $p"
  done
  for p in ${DOCKER_SERIAL_NOPG_PKGS[@]+"${DOCKER_SERIAL_NOPG_PKGS[@]}"}; do
    echo "  [dry-run] phase docker-serial (-p 1, no-pg): $p"
  done
  for p in ${DOCKER_SERIAL_PG_PKGS[@]+"${DOCKER_SERIAL_PG_PKGS[@]}"}; do
    echo "  [dry-run] phase docker-serial (-p 1, shared-pg): $p"
  done
  exit 0
fi

replace_db_url() {
  dsn_tool replace-db "$1" "$2"
}

ensure_app_role() {
  local base_url=$1
  if [ -n "${PG_CREATE_DB_CMD:-}" ]; then
    return 0
  fi
  local sql="DO \$\$
BEGIN
  PERFORM pg_advisory_xact_lock(hashtextextended('opengent:local:opengent_app_role'::text, 0));
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'opengent_app') THEN
    CREATE ROLE opengent_app NOLOGIN;
  END IF;
EXCEPTION WHEN duplicate_object THEN
  NULL;
END
\$\$;"
  run_pg_admin_sql "$base_url" -c "$sql"
}

create_single_db() {
  local base_url=$1 db=$2
  CREATED_DBS+=("$db")
  if [ -n "${PG_CREATE_DB_CMD:-}" ]; then
    OG_PG_ADMIN_DSN="$base_url" "$PG_CREATE_DB_CMD" "$db"
    return $?
  fi
  run_pg_admin_sql "$base_url" -c "CREATE DATABASE \"$db\""
}

if [ "$NEEDS_SHARED_PG" -eq 1 ]; then
  if [ -n "$EXTERNAL_DB_URL" ]; then
    BASE_DB_URL="$EXTERNAL_DB_URL"
  else
    if ! "$DOCKER_BIN" info >/dev/null 2>&1; then
      echo "test-int-local: Docker daemon unavailable (required to start shared Postgres container)" >&2
      exit 2
    fi
    PG_CONTAINER_NAME="og-testint-pg-${RUN_ID}"
    DOCKER_RUN_ARGS=(
      run -d --rm
      --cidfile "$CID_FILE"
      --name "$PG_CONTAINER_NAME"
      -e POSTGRES_USER=opengent
      -e POSTGRES_PASSWORD=opengent
      -e POSTGRES_DB=opengent
      -e PGDATA=/var/lib/postgresql/data
      -p 127.0.0.1:0:5432
    )
    if [ "$PG_TMPFS" = "1" ]; then
      DOCKER_RUN_ARGS+=(--tmpfs /var/lib/postgresql/data:rw,size=4g)
    fi
    if ! "$DOCKER_BIN" "${DOCKER_RUN_ARGS[@]}" \
      "$PG_IMAGE" \
      postgres -c fsync=off -c synchronous_commit=off -c full_page_writes=off \
      -c max_connections=500 -c checkpoint_timeout=1h -c max_wal_size=2GB >/dev/null; then
      echo "test-int-local: failed to start shared Postgres container" >&2
      exit 1
    fi
    OWNED_CID=$(read_owned_cid)
    if [ -z "$OWNED_CID" ]; then
      echo "test-int-local: docker run did not produce an owned container ID" >&2
      exit 1
    fi
    pg_port=""
    for _ in $(seq 1 60); do
      if "$DOCKER_BIN" exec "$OWNED_CID" pg_isready -h 127.0.0.1 -p 5432 -U opengent -d opengent >/dev/null 2>&1; then
        pg_port=$("$DOCKER_BIN" port "$OWNED_CID" 5432/tcp | head -n 1 | awk -F: '{print $NF}')
        if [ -n "$pg_port" ]; then
          break
        fi
      fi
      sleep 0.25
    done
    if [ -z "$pg_port" ]; then
      echo "test-int-local: shared Postgres container failed to become ready" >&2
      exit 1
    fi
    BASE_DB_URL="postgres://opengent:opengent@127.0.0.1:${pg_port}/opengent?sslmode=disable"
    echo "test-int-local: shared Postgres ready on 127.0.0.1:${pg_port} ($PG_CONTAINER_NAME, tmpfs=$PG_TMPFS)"
  fi
  ensure_app_role "$BASE_DB_URL"
fi

SUPERVISED_DB_MODE="unset"
SUPERVISED_DB_URL=""
run_supervised_sync() {
  local tag=$1
  shift
  local done_file="$RUN_TMPDIR/sync-${tag}.done"
  rm -f "$done_file"
  set -m
  (
    rc=0
    export OPENGENT_TEST_DB_RUN_PREFIX="$STORE_RUN_PREFIX"
    if [ "$SUPERVISED_DB_MODE" = "set" ]; then
      export OPENGENT_TEST_DATABASE_URL="$SUPERVISED_DB_URL"
    else
      unset OPENGENT_TEST_DATABASE_URL
    fi
    "$@" || rc=$?
    : >"$done_file"
    exit "$rc"
  ) &
  local pid=$!
  set +m
  ACTIVE_PIDS+=("$pid")
  local rc=0
  wait "$pid" || rc=$?
  if [ ! -f "$done_file" ]; then
    terminate_group "$pid"
    [ "$rc" -eq 0 ] && rc=1
  fi
  remove_active_pid "$pid"
  return "$rc"
}

OVERALL_RC=0

if [ "${#PURE_UNIT_PKGS[@]}" -gt 0 ]; then
  echo "==> [phase 1/3] non-PG packages (${#PURE_UNIT_PKGS[@]} packages, -p $PARALLEL)"
  p1_rc=0
  SUPERVISED_DB_MODE="unset"
  SUPERVISED_DB_URL=""
  run_supervised_sync "phase1" "$GO_BIN" test -tags=integration -p "$PARALLEL" -timeout "$TIMEOUT" "${PURE_UNIT_PKGS[@]}" || p1_rc=$?
  if [ "$p1_rc" -ne 0 ] && [ "$OVERALL_RC" -eq 0 ]; then
    OVERALL_RC=$p1_rc
  fi
fi

if [ "${#PG_PARALLEL_PKGS[@]}" -gt 0 ] || [ "${#NO_EXT_DB_PKGS[@]}" -gt 0 ]; then
  echo "==> [phase 2/3] PG & isolated integration packages (${#PG_PARALLEL_PKGS[@]} shared-PG + ${#NO_EXT_DB_PKGS[@]} isolated, concurrency=$PARALLEL)"
  JOB_LOGS=()
  JOB_PIDS=()
  JOB_RCS_BY_INDEX=()
  ACTIVE_SLOTS=()
  job_idx=0

  reap_finished_slots() {
    local next_slots=() slot apid aidx rrc
    for slot in ${ACTIVE_SLOTS[@]+"${ACTIVE_SLOTS[@]}"}; do
      apid=${slot%%:*}
      aidx=${slot#*:}
      if [ -f "$RUN_TMPDIR/job-${aidx}.done" ]; then
        rrc=0
        wait "$apid" || rrc=$?
        JOB_RCS_BY_INDEX[$aidx]="$rrc"
        remove_active_pid "$apid"
      elif ! kill -0 "$apid" 2>/dev/null; then
        rrc=0
        wait "$apid" || rrc=$?
        if [ ! -f "$RUN_TMPDIR/job-${aidx}.done" ]; then
          terminate_group "$apid"
          [ "$rrc" -eq 0 ] && rrc=1
        fi
        JOB_RCS_BY_INDEX[$aidx]="$rrc"
        remove_active_pid "$apid"
      else
        next_slots+=("$slot")
      fi
    done
    ACTIVE_SLOTS=(${next_slots[@]+"${next_slots[@]}"})
  }

  wait_for_slot() {
    while [ "${#ACTIVE_SLOTS[@]}" -ge "$PARALLEL" ]; do
      reap_finished_slots
      if [ "${#ACTIVE_SLOTS[@]}" -ge "$PARALLEL" ]; then
        sleep 0.05
      fi
    done
  }

  for pkg in ${PG_PARALLEL_PKGS[@]+"${PG_PARALLEL_PKGS[@]}"}; do
    wait_for_slot
    db_name="${DB_PREFIX}_p${job_idx}"
    create_single_db "$BASE_DB_URL" "$db_name"
    pkg_db_url=$(replace_db_url "$BASE_DB_URL" "$db_name")
    jlog="$RUN_TMPDIR/job-${job_idx}.log"
    jdone="$RUN_TMPDIR/job-${job_idx}.done"
    set -m
    (
      rc=0
      OPENGENT_TEST_DATABASE_URL="$pkg_db_url" OPENGENT_TEST_DB_RUN_PREFIX="$STORE_RUN_PREFIX" \
        "$GO_BIN" test -tags=integration -timeout "$TIMEOUT" "$pkg" || rc=$?
      : >"$jdone"
      exit "$rc"
    ) >"$jlog" 2>&1 &
    jpid=$!
    set +m
    ACTIVE_PIDS+=("$jpid")
    ACTIVE_SLOTS+=("${jpid}:${job_idx}")
    JOB_LOGS+=("$jlog")
    JOB_PIDS+=("$jpid")
    JOB_RCS_BY_INDEX+=("")
    job_idx=$((job_idx + 1))
  done

  for pkg in ${NO_EXT_DB_PKGS[@]+"${NO_EXT_DB_PKGS[@]}"}; do
    wait_for_slot
    jlog="$RUN_TMPDIR/job-${job_idx}.log"
    jdone="$RUN_TMPDIR/job-${job_idx}.done"
    set -m
    (
      rc=0
      env -u OPENGENT_TEST_DATABASE_URL OPENGENT_TEST_DB_RUN_PREFIX="$STORE_RUN_PREFIX" \
        "$GO_BIN" test -tags=integration -timeout "$TIMEOUT" "$pkg" || rc=$?
      : >"$jdone"
      exit "$rc"
    ) >"$jlog" 2>&1 &
    jpid=$!
    set +m
    ACTIVE_PIDS+=("$jpid")
    ACTIVE_SLOTS+=("${jpid}:${job_idx}")
    JOB_LOGS+=("$jlog")
    JOB_PIDS+=("$jpid")
    JOB_RCS_BY_INDEX+=("")
    job_idx=$((job_idx + 1))
  done

  for i in "${!JOB_PIDS[@]}"; do
    jrc="${JOB_RCS_BY_INDEX[$i]}"
    if [ -z "$jrc" ]; then
      jrc=0
      wait "${JOB_PIDS[$i]}" || jrc=$?
      if [ ! -f "$RUN_TMPDIR/job-${i}.done" ]; then
        terminate_group "${JOB_PIDS[$i]}"
        [ "$jrc" -eq 0 ] && jrc=1
      fi
      remove_active_pid "${JOB_PIDS[$i]}"
    fi
    cat "${JOB_LOGS[$i]}"
    if [ "$jrc" -ne 0 ] && [ "$OVERALL_RC" -eq 0 ]; then
      OVERALL_RC=$jrc
    fi
  done
  ACTIVE_PIDS=()
fi

if [ "$DOCKER_SERIAL_TOTAL" -gt 0 ]; then
  echo "==> [phase 3/3] Docker-network serial packages ($DOCKER_SERIAL_TOTAL packages, -p 1)"
  s_nopg_idx=0
  for pkg in ${DOCKER_SERIAL_NOPG_PKGS[@]+"${DOCKER_SERIAL_NOPG_PKGS[@]}"}; do
    s_rc=0
    SUPERVISED_DB_MODE="unset"
    SUPERVISED_DB_URL=""
    run_supervised_sync "phase3-nopg-${s_nopg_idx}" "$GO_BIN" test -tags=integration -p 1 -timeout "$TIMEOUT" "$pkg" || s_rc=$?
    if [ "$s_rc" -ne 0 ] && [ "$OVERALL_RC" -eq 0 ]; then
      OVERALL_RC=$s_rc
    fi
    s_nopg_idx=$((s_nopg_idx + 1))
  done
  s_idx=0
  for pkg in ${DOCKER_SERIAL_PG_PKGS[@]+"${DOCKER_SERIAL_PG_PKGS[@]}"}; do
    db_name="${DB_PREFIX}_s${s_idx}"
    create_single_db "$BASE_DB_URL" "$db_name"
    pkg_db_url=$(replace_db_url "$BASE_DB_URL" "$db_name")
    s_rc=0
    SUPERVISED_DB_MODE="set"
    SUPERVISED_DB_URL="$pkg_db_url"
    run_supervised_sync "phase3-pg-${s_idx}" "$GO_BIN" test -tags=integration -p 1 -timeout "$TIMEOUT" "$pkg" || s_rc=$?
    if [ "$s_rc" -ne 0 ] && [ "$OVERALL_RC" -eq 0 ]; then
      OVERALL_RC=$s_rc
    fi
    s_idx=$((s_idx + 1))
  done
fi

exit "$OVERALL_RC"
