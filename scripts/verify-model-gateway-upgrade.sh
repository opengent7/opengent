#!/usr/bin/env bash
# 模型网关的升级 / 回滚实测（plan-model-gateway-plugins.md §10“自有内核交付”，ops-deploy-helm.md“发布检查：模型网关”）。
#
# 从 git 构建四个版本的 server 与 gateway：
#   old    = 加入 20261021120000_llm_usage.sql 的合并之前的 main（模型网关与 LLM 用量迁移之前）
#   mid    = 加入 20261022090000_llm_usage_cost.sql 的合并之前的 main（小时汇总的旧唯一键，用于滚动升级窗口）
#   preimg = 加入 20261023150000_custom_images.sql 的合并之前的 main（以严格模式解析套餐配额，待确认第 94 项）
#   new    = 当前检出（含未提交的改动）
# 启动一个临时 PostgreSQL 容器（随机端口、标签 opengent.test=mgup），然后运行
# server/test/mgupgrade 中的 TestModelGatewayUpgradeRollback：旧版本准备数据 → 升级（滚动窗口）→ 开关关闭时 /m/ 404、/p/ 正常 →
# 打开模型网关并经 /m/ 调用假上游、核对账本与小时汇总 → mid 版本写小时汇总失败 → 回滚 A（关闭开关）→ 回滚 B（goose down-to mid、
# 运行 mid；down-to old、运行 old）→ 再次升级；以及 TestPlanQuotasRollingUpgrade：preimg 在新版本迁移后的数据库上读取套餐配额、
# 新建项目，新版本的生效配额不变，down / up 与回退到 preimg。二进制直接在本机运行，只监听 127.0.0.1 的随机端口，不使用 Compose。
#
# 用法：scripts/verify-model-gateway-upgrade.sh
# 可选：
#   MGUP_BASE=origin/main       查找 old / mid 的主线（first-parent）
#   MGUP_OLD_REF / MGUP_MID_REF / MGUP_PREIMG_REF 直接指定 old / mid / preimg 的提交
#   MGUP_RUN='^TestPlanQuotasRollingUpgrade$'  只运行其中一个测试（go test -run，默认两个都运行）
#   MGUP_PG_IMAGE=postgres:18-alpine
#   MGUP_KEEP=1                 保留临时目录（各进程日志、CA、实例证书与测试输出），默认结束时删除
# 结束时只删除本脚本创建的容器、git worktree 与临时目录。
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
BASE=${MGUP_BASE:-origin/main}
MIGRATIONS=server/internal/store/migrations

# 主线上第一个包含 $1（迁移文件）的提交的父提交：迁移经合并进入 main 时为该合并的第一个父提交。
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

# 测试与它启动的进程不继承开发环境中的 OPENGENT_* 变量。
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
