#!/usr/bin/env bash
# 提交 PR 前的一键快速准备与按需制品门禁（将日常提 PR 与发版级 Runtime / 平台全量镜像构建推送解耦）：
#   1. 基于 scripts/detect-publish-targets.sh 展示本次 PR 合并后实际受影响的增量发布清单（未改动组件自动跳过）；
#   2. 仅当本次 PR 改动了 t3code / t3 构建脚本（或显式传 --ensure-t3）且远端缺失 opengent/t3code:<10位提交> 时，
#      执行跨仓一致性门禁与单次双架构构建并推送制品；已存在或未改动则 0 镜像构建、0 镜像推送；
#   3. 改动 sdk/typescript 时顺带校验 t3code/packages/opengent-sdk 副本同步；
#   4. 默认运行秒级文档与关联路径检查（check-doc-links.mjs）及改动 server/api/openapi.yaml 时的 api-compat；
#   5. 多架构 Runtime（3.6 GB）与受影响的平台组件镜像可在合并/手动发布时通过 make publish-changed 按需发布，不在提 PR 阶段全量构建。
#
# 用法：
#   scripts/pr-prep.sh [--base REF] [--ensure-t3] [--skip-checks] [--allow-dirty] [--dry-run]
set -euo pipefail
cd "$(dirname "$0")/.."

base_ref=""
ensure_t3=0
skip_checks=0
allow_dirty=0
dry_run=0

while [ $# -gt 0 ]; do
  case "$1" in
    --base) base_ref=$2; shift 2 ;;
    --ensure-t3) ensure_t3=1; shift ;;
    --skip-checks) skip_checks=1; shift ;;
    --allow-dirty) allow_dirty=1; shift ;;
    --dry-run) dry_run=1; shift ;;
    -h|--help) sed -n '2,12p' "$0"; exit 0 ;;
    *) echo "unknown option: $1" >&2; exit 2 ;;
  esac
done

if [ "$allow_dirty" -ne 1 ]; then
  dirty=$(git status --porcelain --ignore-submodules=none)
  if [ -n "$dirty" ]; then
    echo "pr-prep: working tree has uncommitted changes (commit/stash first, or pass --allow-dirty):" >&2
    printf '%s\n' "$dirty" >&2
    exit 1
  fi
fi

if [ -z "$base_ref" ]; then
  if git rev-parse --verify --quiet origin/main >/dev/null; then
    base_ref="origin/main"
  elif git rev-parse --verify --quiet main >/dev/null; then
    base_ref="main"
  else
    base_ref="HEAD~1"
  fi
fi

merge_base=$(git merge-base "$base_ref" HEAD 2>/dev/null || printf '%s' "$base_ref")
head_short=$(git rev-parse --short=10 HEAD)

echo "==> pr-prep: base=$base_ref (merge-base ${merge_base:0:10}), head=$head_short"
./scripts/detect-publish-targets.sh --base "$merge_base" --head HEAD --format text
plan_env=$(./scripts/detect-publish-targets.sh --base "$merge_base" --head HEAD --format env)
eval "$plan_env"

need_t3=$ensure_t3
[ "${NEED_T3_ARTIFACT:-0}" -eq 1 ] && need_t3=1
need_sdk_sync=${NEED_SDK_SYNC:-0}
need_api_compat=${NEED_API_COMPAT:-0}

if [ "$need_t3" -eq 1 ]; then
  gitlink_rev=$(git ls-tree HEAD t3code | awk '{print substr($3, 1, 10)}')
  [ -n "$gitlink_rev" ] || { echo "pr-prep: cannot resolve t3code gitlink at HEAD" >&2; exit 1; }
  repo=${T3_ARTIFACT_REPO:-registry.cn-hangzhou.aliyuncs.com/opengent/t3code}
  image="${repo}:${gitlink_rev}"

  preflight_flags=(--require-pushed --require-sdk-sync)
  if [ "$allow_dirty" -ne 1 ]; then
    preflight_flags=(--require-clean "${preflight_flags[@]}" --require-gitlink-match)
  fi
  if [ "$dry_run" -eq 1 ]; then
    echo "==> pr-prep: [dry-run] would run ./scripts/t3code-preflight.sh ${preflight_flags[*]}"
  else
    ./scripts/t3code-preflight.sh "${preflight_flags[@]}"
  fi

  if [ "${T3_PUBLISH_OVERWRITE:-}" != "1" ] && { docker buildx imagetools inspect "$image" >/dev/null 2>&1 || docker manifest inspect "$image" >/dev/null 2>&1; }; then
    echo "==> pr-prep: [skip] $image already exists in registry (0s image build/push)"
  elif [ "$dry_run" -eq 1 ]; then
    echo "==> pr-prep: [dry-run] would build and publish missing $image (./scripts/build-t3-runtime.sh all && ./scripts/publish-t3-runtime.sh)"
  else
    echo "==> pr-prep: $image missing in registry; building & publishing t3code archive artifact..."
    ./scripts/build-t3-runtime.sh all
    ./scripts/publish-t3-runtime.sh
    ./scripts/t3code-preflight.sh --require-artifact
  fi
elif [ "$need_sdk_sync" -eq 1 ]; then
  if [ "$dry_run" -eq 1 ]; then
    echo "==> pr-prep: [dry-run] sdk/typescript changed; would run ./scripts/sync-t3code-sdk.sh --check"
  else
    echo "==> pr-prep: sdk/typescript changed; checking t3code SDK copy sync..."
    ./scripts/sync-t3code-sdk.sh --check
  fi
else
  echo "==> pr-prep: [skip] t3code artifact unchanged — 0 image build/push required"
fi

if [ "$skip_checks" -ne 1 ]; then
  if [ "$dry_run" -eq 1 ]; then
    echo "==> pr-prep: [dry-run] would run node scripts/check-doc-links.mjs"
    [ "$need_api_compat" -eq 1 ] && echo "==> pr-prep: [dry-run] would run make api-compat"
  else
    if command -v node >/dev/null 2>&1; then
      echo "==> pr-prep: checking doc links..."
      node scripts/check-doc-links.mjs
    fi
    if [ "$need_api_compat" -eq 1 ]; then
      echo "==> pr-prep: server/api/openapi.yaml changed; checking published operation compatibility..."
      make api-compat
    fi
  fi
fi

if [ "${HAS_ANY_IMAGE:-0}" -eq 1 ]; then
  echo "==> pr-prep: ready for PR (post-merge incremental publish: make publish-changed BASE=${merge_base:0:10} PUSH=1 TAG_LATEST=1)"
else
  echo "==> pr-prep: ready for PR (0 images affected by this PR; no image publish needed)"
fi
