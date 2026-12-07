#!/usr/bin/env bash
# 模型网关升级/回滚实测：从 git 构建 old / mid / preimg / new 四个版本的 server 与 gateway，
# 启动临时 PostgreSQL（标签 opengent.test=mgup）并运行 server/test/mgupgrade 集成测试。
#   old    = 20261021120000_llm_usage.sql 之前的 main
#   mid    = 20261022090000_llm_usage_cost.sql 之前的 main（小时汇总旧唯一键）
#   preimg = 20261023150000_custom_images.sql 之前的 main（严格解析套餐配额）
#   new    = 当前工作区
#
# 可选：MGUP_BASE（默认 origin/main）、MGUP_{OLD,MID,PREIMG}_REF、MGUP_RUN、MGUP_PG_IMAGE、MGUP_KEEP=1（保留临时目录）。
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
BASE=${MGUP_BASE:-origin/main}
MIGRATIONS=server/internal/store/migrations

# 取首次引入迁移文件 $1 的主线提交的父提交。
before_migration() {
	local added merge
	added=$(git -C "$ROOT" log --diff-filter=A --format=%H "$BASE" -- "$MIGRATIONS/$1" | tail -1)
	[ -n "$added" ] || { echo "migration $1 not found on $BASE" >&2; exit 1; }
	merge=$(git -C "$ROOT" log --first-parent --ancestry-path --format=%H "$added..$BASE" | tail -1)
	if [ -n "$merge" ] && git -C "$ROOT" merge-base --is-ancestor "$added" "$merge^1"; then
		merge=""
	fi
	git -C "$ROOT" rev-parse "${merge:-$added}^1"
}

OLD_REF=${MGUP_OLD_REF:-$(before_migration 20261021120000_llm_usage.sql)}
MID_REF=${MGUP_MID_REF:-$(before_migration 20261022090000_llm_usage_cost.sql)}
PREIMG_REF=${MGUP_PREIMG_REF:-$(before_migration 20261023150000_custom_images.sql)}
TMP=$(mktemp -d "${TMPDIR:-/tmp}/mgup.XXXXXX")
PG=opengent-mgup-pg-$$
WORKTREES=()

cleanup() {
	docker rm -f "$PG" >/dev/null 2>&1 || true
	for w in "${WORKTREES[@]}"; do
		git -C "$ROOT" worktree remove --force "$w" >/dev/null 2>&1 || true
	done
	git -C "$ROOT" worktree prune >/dev/null 2>&1 || true
	if [ "${MGUP_KEEP:-0}" = 1 ]; then
		echo "kept $TMP"
	else
		rm -rf "$TMP"
	fi
}
trap cleanup EXIT

last_migration() { ls "$1/$MIGRATIONS" | sed -n 's/^\([0-9]\{14\}\)_.*\.sql$/\1/p' | sort | tail -1; }

echo "old = $(git -C "$ROOT" log -1 --format='%h %s' "$OLD_REF")"
echo "mid = $(git -C "$ROOT" log -1 --format='%h %s' "$MID_REF")"
echo "preimg = $(git -C "$ROOT" log -1 --format='%h %s' "$PREIMG_REF")"
echo "new = working tree $(git -C "$ROOT" rev-parse --short HEAD)"
for v in old mid preimg; do
	case $v in
	old) ref=OLD_REF ;;
	mid) ref=MID_REF ;;
	preimg) ref=PREIMG_REF ;;
	esac
	git -C "$ROOT" worktree add --detach "$TMP/src-$v" "${!ref}" >/dev/null 2>&1
	WORKTREES+=("$TMP/src-$v")
done
OLD_VERSION=$(last_migration "$TMP/src-old")
MID_VERSION=$(last_migration "$TMP/src-mid")
PREIMG_VERSION=$(last_migration "$TMP/src-preimg")
echo "old last migration $OLD_VERSION, mid last migration $MID_VERSION, preimg last migration $PREIMG_VERSION, new last migration $(last_migration "$ROOT")"

echo "building binaries…"
pids=()
for v in old mid preimg new; do
	src="$TMP/src-$v"
	[ "$v" = new ] && src=$ROOT
	(cd "$src/server" && go build -o "$TMP/bin/$v/" ./cmd/server ./cmd/gateway) &
	pids+=($!)
done
for p in "${pids[@]}"; do wait "$p"; done

docker run -d --name "$PG" --label opengent.test=mgup -e POSTGRES_USER=opengent -e POSTGRES_PASSWORD=mgup-pass \
	-e POSTGRES_DB=opengent -p 127.0.0.1::5432 "${MGUP_PG_IMAGE:-postgres:18-alpine}" >/dev/null
for _ in $(seq 60); do
	docker exec "$PG" pg_isready -U opengent -d opengent >/dev/null 2>&1 && break
	sleep 1
done
PORT=$(docker port "$PG" 5432/tcp | head -1 | sed 's/.*://')

# 剥离宿主环境中的 OPENGENT_*，避免污染测试进程。
unset_args=()
while IFS= read -r name; do unset_args+=(-u "$name"); done < <(env | sed -n 's/^\(OPENGENT_[A-Za-z0-9_]*\)=.*/\1/p')
mkdir -p "$TMP/work"
cd "$ROOT/server"
set +e
env ${unset_args[@]+"${unset_args[@]}"} \
	OPENGENT_TEST_MG_UPGRADE=1 \
	OPENGENT_TEST_MG_UPGRADE_BIN="$TMP/bin" \
	OPENGENT_TEST_MG_UPGRADE_DB="postgres://opengent:mgup-pass@127.0.0.1:$PORT/opengent?sslmode=disable" \
	OPENGENT_TEST_MG_UPGRADE_OLD_VERSION="$OLD_VERSION" \
	OPENGENT_TEST_MG_UPGRADE_MID_VERSION="$MID_VERSION" \
	OPENGENT_TEST_MG_UPGRADE_PREIMG_VERSION="$PREIMG_VERSION" \
	OPENGENT_TEST_MG_UPGRADE_WORK="$TMP/work" \
	go test -tags integration -count=1 -v -timeout 30m -run "${MGUP_RUN:-^(TestModelGatewayUpgradeRollback|TestPlanQuotasRollingUpgrade)$}" ./test/mgupgrade/ 2>&1 | tee "$TMP/test.log"
status=${PIPESTATUS[0]}
echo
echo "summary:"
grep -E 'STEP|ERROR:|^(--- |ok|FAIL)' "$TMP/test.log" || true
exit "$status"
