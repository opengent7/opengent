#!/usr/bin/env bash
# 提交 PR 前的一键快速准备与按需制品门禁（将日常提 PR 与发版级 Runtime / 平台全量镜像构建推送解耦）：
#   1. 按相对基线分支（默认 origin/main）的改动范围决定动作：
#      - 未改动 t3code 且未改动 sdk/typescript：0 镜像构建、0 镜像推送；
#      - 改动了 t3code 或 sdk/typescript：执行跨仓一致性门禁（clean / pushed / sdk-sync / gitlink-match），
#        并先查询远端是否已有 opengent/t3code:<10位提交>；已存在则秒级跳过，缺失时才执行单次双架构构建与三层并发推送；
#   2. 默认运行秒级文档与关联路径检查（check-doc-links.mjs）及改动 server/api 时的 api-compat；
#   3. 多架构 Runtime 镜像（3.6 GB）与 6 个平台组件镜像属于发版/线上部署步骤，不在提 PR 阶段构建或推送。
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
    -h|--help) sed -n '2,11p' "$0"; exit 0 ;;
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
changed_files=$(git diff --name-only "$merge_base" HEAD)

need_t3=$ensure_t3
need_api_compat=0
if printf '%s\n' "$changed_files" | grep -Eq '^(t3code$|sdk/typescript/)'; then
  need_t3=1
fi
if printf '%s\n' "$changed_files" | grep -Eq '^server/api/openapi\.yaml$'; then
  need_api_compat=1
fi

echo "==> pr-prep: base=$base_ref (merge-base ${merge_base:0:10}), head=$(git rev-parse --short=10 HEAD)"

if [ "$need_t3" -eq 1 ]; then
  gitlink_rev=$(git ls-tree HEAD t3code | awk '{print substr($3, 1, 10)}')
  [ -n "$gitlink_rev" ] || { echo "pr-prep: cannot resolve t3code gitlink at HEAD" >&2; exit 1; }
  repo=${T3_ARTIFACT_REPO:-registry.cn-hangzhou.aliyuncs.com/opengent/t3code}
  image="${repo}:${gitlink_rev}"

  preflight_flags=(--require-pushed --require-sdk-sync)
  if [ "$allow_dirty" -ne 1 ]; then
    preflight_flags=(--require-clean "${preflight_flags[@]}" --require-gitlink-match)
  fi
  ./scripts/t3code-preflight.sh "${preflight_flags[@]}"

  if docker buildx imagetools inspect "$image" >/dev/null 2>&1 || docker manifest inspect "$image" >/dev/null 2>&1; then
    echo "==> pr-prep: [skip] $image already exists in registry (0s image build/push)"
  elif [ "$dry_run" -eq 1 ]; then
    echo "==> pr-prep: [dry-run] would build and publish missing $image (./scripts/build-t3-runtime.sh all && ./scripts/publish-t3-runtime.sh)"
  else
    echo "==> pr-prep: $image missing in registry; building & publishing t3code archive artifact..."
    ./scripts/build-t3-runtime.sh all
    ./scripts/publish-t3-runtime.sh
    ./scripts/t3code-preflight.sh --require-artifact
  fi
else
  echo "==> pr-prep: [skip] t3code and sdk/typescript unchanged — no image build or push required"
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

echo "==> pr-prep: ready for PR (note: multi-arch runtime & platform component images are release/deploy steps, skipped for PRs)"
